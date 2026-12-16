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
	a.history.Forget(opts.CWD, opts.ThreadID)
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
	ID     json.RawMessage  `json:"id"`
	Method string           `json:"method"`
	Result json.RawMessage  `json:"result"`
	Error  *json.RawMessage `json:"error"`
	Params json.RawMessage  `json:"params"`
}

type compactNotification struct {
	ThreadID  string           `json:"threadId"`
	TurnID    string           `json:"turnId"`
	WillRetry bool             `json:"willRetry"`
	Error     *json.RawMessage `json:"error"`
	Item      struct {
		Type string `json:"type"`
	} `json:"item"`
	Turn struct {
		ID     string           `json:"id"`
		Status string           `json:"status"`
		Error  *json.RawMessage `json:"error"`
	} `json:"turn"`
}

func compactFailure(summary string, raw *json.RawMessage) error {
	if raw == nil {
		return errors.New(summary)
	}
	var detail struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(*raw, &detail); err != nil {
		_ = json.Unmarshal(*raw, &detail.Message)
	}
	if detail.Message != "" {
		summary += ": " + detail.Message
	}
	return errors.New(summary)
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
				return compactFailure("Codex compaction request failed", msg.Error)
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
				if opts.Model != "" {
					params["model"] = opts.Model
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
		if compacting && msg.Method != "" {
			// Other app-server notifications have their own params schemas.
			switch msg.Method {
			case "error", "item/completed", "thread/compacted", "turn/completed":
			default:
				continue
			}
			var params compactNotification
			if err := json.Unmarshal(msg.Params, &params); err != nil {
				return fmt.Errorf("invalid Codex %s notification: %w", msg.Method, err)
			}
			if params.ThreadID != opts.ThreadID {
				continue
			}
			switch msg.Method {
			case "error":
				if !params.WillRetry {
					return compactFailure("Codex compaction failed", params.Error)
				}
			case "item/completed":
				if params.Item.Type == "contextCompaction" {
					compactedTurn = params.TurnID
				}
			case "thread/compacted":
				compactedTurn = params.TurnID
			case "turn/completed":
				if params.Turn.Status != "completed" {
					return compactFailure("Codex compaction did not complete: "+params.Turn.Status, params.Turn.Error)
				}
				completedTurn = params.Turn.ID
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
