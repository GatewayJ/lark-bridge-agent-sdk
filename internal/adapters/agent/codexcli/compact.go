package codexcli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/adapters/agent/promptcontext"
	compatcodex "github.com/GatewayJ/lark-bridge-agent-sdk/internal/compat/codex"
	agentport "github.com/GatewayJ/lark-bridge-agent-sdk/internal/ports/agent"
)

const compactTimeout = 10 * time.Minute

func (a *Adapter) Compact(ctx context.Context, opts agentport.AgentRunOptions) (agentport.AgentRun, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if opts.ThreadID == "" || opts.CWD == "" {
		return nil, errors.New("thread ID and cwd are required for compaction")
	}
	env, err := a.envOverrides()
	if err != nil {
		return nil, err
	}
	var instructions *string
	prepared, prepareErr := promptcontext.Prepare(promptcontext.Options{ProfileStateDir: a.profileStateDir, CWD: opts.CWD, Identity: a.promptIdentity()})
	if prepareErr == nil {
		if existing, err := a.developerInstructions(ctx, opts.CWD, mergeEnv(os.Environ(), env)); err == nil {
			merged := mergeInstructions(existing, prepared.Instructions)
			instructions = &merged
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cmd := exec.Command(a.binary, "app-server", "--listen", "stdio://")
	cmd.Dir = opts.CWD
	cmd.Env = mergeEnv(os.Environ(), env)
	prepareProcessCommand(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return newFailedRun(opts.RunID, fmt.Sprintf("failed to start Codex compaction: %s", err)), nil
	}
	run := &processRun{
		runID: opts.RunID, cmd: cmd,
		events: make(chan agentport.AgentEvent, 1), done: make(chan struct{}),
		stderrDone: make(chan struct{}), stopGrace: a.stopGrace,
	}
	go run.captureStderr(stderr)
	go run.streamCompact(ctx, stdin, stdout, opts, instructions)
	return run, nil
}

func (r *processRun) streamCompact(ctx context.Context, stdin io.WriteCloser, stdout io.Reader, opts agentport.AgentRunOptions, instructions *string) {
	defer close(r.events)
	defer close(r.done)
	compactCtx, cancel := context.WithTimeout(ctx, compactTimeout)
	defer cancel()
	stopCancellation := context.AfterFunc(compactCtx, func() { _ = killProcess(r.cmd.Process) })
	defer stopCancellation()

	err := compactProtocol(stdin, stdout, opts, instructions)
	_ = stdin.Close()
	// Allow app-server to flush the thread and shut down after stdin EOF.
	forceExit := time.AfterFunc(r.stopGrace, func() { _ = killProcess(r.cmd.Process) })
	r.waitProcess()
	forceExit.Stop()
	<-r.stderrDone

	reason := agentport.TerminationNormal
	switch {
	case errors.Is(compactCtx.Err(), context.DeadlineExceeded):
		err = errors.New("Codex compaction timed out")
		reason = agentport.TerminationTimeout
	case compactCtx.Err() != nil || r.getStopReason() == compatcodex.CodexFinishInterrupted:
		err = errors.New("Codex compaction interrupted")
		reason = agentport.TerminationInterrupted
	case err != nil:
		reason = agentport.TerminationFailed
	}
	if err != nil {
		r.events <- agentport.AgentEvent{Type: agentport.EventError, Message: stringPtr(err.Error()), TerminationReason: reason}
		return
	}
	r.events <- agentport.AgentEvent{Type: agentport.EventDone, TerminationReason: reason}
}

type compactMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
	Params struct {
		ThreadID  string `json:"threadId"`
		TurnID    string `json:"turnId"`
		WillRetry bool   `json:"willRetry"`
		Error     struct {
			Message string `json:"message"`
		} `json:"error"`
		Item struct {
			Type string `json:"type"`
		} `json:"item"`
		Turn struct {
			ID     string `json:"id"`
			Status string `json:"status"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		} `json:"turn"`
	} `json:"params"`
}

// compactProtocol waits for the compaction item and its successful turn. The
// thread/compact/start response only acknowledges that the request was queued.
func compactProtocol(stdin io.Writer, stdout io.Reader, opts agentport.AgentRunOptions, instructions *string) error {
	encoder := json.NewEncoder(stdin)
	send := func(id int, method string, params any) error {
		return encoder.Encode(map[string]any{"id": id, "method": method, "params": params})
	}
	if err := send(1, "initialize", map[string]any{
		"clientInfo": map[string]string{"name": "lark_bridge_compact", "version": "1.0.0"},
	}); err != nil {
		return err
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), maxScannerToken)
	stage := 1
	compacting := false
	acknowledged := false
	compactedTurn := ""
	completedTurn := ""
	for scanner.Scan() {
		var msg compactMessage
		if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
			return fmt.Errorf("invalid Codex app-server response: %w", err)
		}
		if len(msg.ID) > 0 && msg.Method != "" {
			// A compaction must not wait indefinitely for an interactive approval.
			if err := encoder.Encode(map[string]any{"id": msg.ID, "error": map[string]any{
				"code": -32601, "message": "interactive requests are unavailable during compaction",
			}}); err != nil {
				return err
			}
			continue
		}
		if string(msg.ID) == fmt.Sprint(stage) {
			if msg.Error != nil {
				return fmt.Errorf("Codex compaction request failed: %s", msg.Error.Message)
			}
			if len(msg.Result) == 0 || string(msg.Result) == "null" {
				return errors.New("Codex app-server response is missing its result")
			}
			switch stage {
			case 1:
				if err := encoder.Encode(map[string]any{"method": "initialized", "params": map[string]any{}}); err != nil {
					return err
				}
				params := map[string]any{"threadId": opts.ThreadID, "cwd": opts.CWD, "excludeTurns": true, "approvalPolicy": "never"}
				if instructions != nil {
					params["developerInstructions"] = *instructions
				}
				if opts.Sandbox != "" {
					params["sandbox"] = opts.Sandbox
				}
				if err := send(2, "thread/resume", params); err != nil {
					return err
				}
			case 2:
				var resumed struct {
					Thread struct {
						ID string `json:"id"`
					} `json:"thread"`
				}
				if err := json.Unmarshal(msg.Result, &resumed); err != nil || resumed.Thread.ID != opts.ThreadID {
					return errors.New("Codex resumed an unexpected thread")
				}
				if err := send(3, "thread/compact/start", map[string]string{"threadId": opts.ThreadID}); err != nil {
					return err
				}
				compacting = true
			case 3:
				acknowledged = true
			}
			stage++
		}
		if compacting && msg.Params.ThreadID == opts.ThreadID {
			switch msg.Method {
			case "error":
				if !msg.Params.WillRetry {
					return fmt.Errorf("Codex compaction failed: %s", msg.Params.Error.Message)
				}
			case "item/completed":
				if msg.Params.Item.Type == "contextCompaction" {
					compactedTurn = msg.Params.TurnID
				}
			case "thread/compacted":
				compactedTurn = msg.Params.TurnID
			case "turn/completed":
				if msg.Params.Turn.Status != "completed" {
					detail := msg.Params.Turn.Status
					if msg.Params.Turn.Error != nil {
						detail += ": " + msg.Params.Turn.Error.Message
					}
					return fmt.Errorf("Codex compaction did not complete: %s", detail)
				}
				completedTurn = msg.Params.Turn.ID
			}
		}
		if acknowledged && compactedTurn != "" && completedTurn == compactedTurn {
			return nil
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read Codex compaction response: %w", err)
	}
	return errors.New("Codex app-server exited before compaction completed")
}
