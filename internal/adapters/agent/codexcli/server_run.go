package codexcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/compat/agentoutput"
	compatcodex "github.com/GatewayJ/lark-bridge-agent-sdk/internal/compat/codex"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/domain/permissions"
	agentport "github.com/GatewayJ/lark-bridge-agent-sdk/internal/ports/agent"
)

type serverRun struct {
	id         string
	ctx        context.Context
	cancel     context.CancelFunc
	events     chan agentport.AgentEvent
	done       chan struct{}
	grace      time.Duration
	compact    bool
	threadID   string
	turnID     string
	stopErr    error
	output     agentoutput.Stream
	translator *compatcodex.CodexJsonlTranslator
}

func (a *Adapter) runOnServer(ctx context.Context, m *residentServer, opts agentport.AgentRunOptions, compact bool) (agentport.AgentRun, error) {
	if opts.Sandbox != permissions.CodexSandboxDangerFullAccess {
		return nil, fmt.Errorf("Codex sandbox is fixed to %s", permissions.CodexSandboxDangerFullAccess)
	}
	var cancel context.CancelFunc
	if compact {
		ctx, cancel = context.WithTimeout(ctx, compactTimeout)
	} else {
		ctx, cancel = context.WithCancel(ctx)
	}
	r := &serverRun{
		id: opts.RunID, ctx: ctx, cancel: cancel, compact: compact, grace: a.stopGrace,
		events: make(chan agentport.AgentEvent, 32), done: make(chan struct{}),
		translator: compatcodex.NewCodexJsonlTranslator(),
	}
	if opts.StopGraceMs > 0 {
		r.grace = time.Duration(opts.StopGraceMs) * time.Millisecond
	}
	go func() {
		defer close(r.events)
		defer close(r.done)
		defer cancel()
		err := r.execute(a, m, opts)
		r.finish(err)
	}()
	return r, nil
}

func (r *serverRun) RunID() string                       { return r.id }
func (r *serverRun) Events() <-chan agentport.AgentEvent { return r.events }
func (r *serverRun) Stop(ctx context.Context) error {
	r.cancel()
	select {
	case <-r.done:
		return r.stopErr
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (r *serverRun) WaitForExit(ctx context.Context) (bool, error) {
	select {
	case <-r.done:
		return true, r.stopErr
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

func (r *serverRun) emit(events []agentport.AgentEvent) {
	for _, event := range events {
		select {
		case r.events <- event:
		case <-r.ctx.Done():
			return
		}
	}
}

func (r *serverRun) finish(err error) {
	event := agentport.AgentEvent{Type: agentport.EventDone, TerminationReason: agentport.TerminationNormal}
	if r.threadID != "" && !r.compact {
		event.ThreadID = stringPtr(r.threadID)
	}
	switch {
	case r.stopErr != nil:
		event = terminalError(r.stopErr.Error())
	case errors.Is(r.ctx.Err(), context.DeadlineExceeded):
		event = terminalError("Codex turn timed out")
		event.TerminationReason = agentport.TerminationTimeout
	case r.ctx.Err() != nil || errors.Is(err, context.Canceled):
		if r.compact {
			event = terminalError("Codex compaction interrupted")
		}
		event.TerminationReason = agentport.TerminationInterrupted
	case err != nil:
		event = terminalError(err.Error())
	}
	r.emit(r.output.Finish(nil, event.TerminationReason == agentport.TerminationNormal))
	select {
	case r.events <- event:
	default:
		r.emit([]agentport.AgentEvent{event})
	}
}

func (r *serverRun) execute(a *Adapter, m *residentServer, opts agentport.AgentRunOptions) error {
	setup, cancel := context.WithTimeout(r.ctx, a.setupTimeout)
	defer cancel()
	trace := setupTrace{logger: a.loggerSnapshot(), runID: opts.RunID, attempt: 1}
	setup = context.WithValue(setup, setupTraceKey{}, trace)
	start := time.Now()
	prepared, prepareErr := a.preparePrompt(opts)
	recordSetup(setup, "prompt", start, 0, prepareErr)
	if setup.Err() != nil {
		return setupError("prompt", setup.Err())
	}
	box := &turnInbox{
		stopping: r.ctx.Done(), released: make(chan struct{}),
		started: make(chan string, 1), messages: make(chan rpcMessage, 128), overflow: make(chan struct{}),
	}
	s, t, cfg, err := r.prepareThread(setup, m, opts, prepared.Instructions, box)
	// 只在准备会话时重新连接，任务提交后不能重发 turn/start。
	if errors.Is(err, errServerClosed) && setup.Err() == nil {
		trace.attempt++
		setup = context.WithValue(setup, setupTraceKey{}, trace)
		s, t, cfg, err = r.prepareThread(setup, m, opts, prepared.Instructions, box)
	}
	if err != nil {
		return err
	}
	defer s.release(t)
	if cfg.instructions == "" && !r.compact {
		prepared.Prompt = prepared.FallbackInstructions(opts.ThreadID) + "\n\n## user_message\n\n" + prepared.Prompt
	}
	r.threadID = t.id
	if err := r.ctx.Err(); err != nil {
		return err
	}
	method := "turn/start"
	params := map[string]any{"threadId": t.id}
	if r.compact {
		a.history.Forget(opts.CWD, t.id)
		method = "thread/compact/start"
	} else {
		a.promptInfo(map[string]any{"runId": opts.RunID, "nativeInstructions": cfg.instructions != "", "instructionBytes": len(prepared.Instructions), "originalInputBytes": prepared.OriginalBytes, "inputBytes": len(prepared.Prompt), "contextBytes": prepared.ContextBytes, "externalizedBytes": prepared.ExternalizedBytes, "resourceFallback": prepareErr != nil})

		input := []map[string]string{{"type": "text", "text": prepared.Prompt}}
		for _, path := range opts.Images {
			input = append(input, map[string]string{"type": "localImage", "path": path})
		}
		params["input"] = input
		params["approvalPolicy"] = "never"
		params["sandboxPolicy"] = map[string]string{"type": "dangerFullAccess"}
		model := cfg.model
		if model == "" {
			model = t.config.model
		}
		effort := opts.Effort
		// A resumed thread retains its previous effort when turn/start omits it.
		if effort == "" && (opts.ThreadID != "" || opts.Model != "") {
			query, stop := context.WithTimeout(setup, 3*time.Second)
			catalog, _ := s.listModels(query, true)
			stop()
			if setup.Err() != nil {
				return setupError("model/list", setup.Err())
			}
			catalog.ConfiguredEffort = cfg.effort
			_, effort = catalog.Efforts(model)
		}
		if effort != "" {
			params["effort"] = effort
		}
		r.translate(map[string]any{"type": "thread.started", "thread_id": t.id, "model": model})
		if model != "" {
			params["model"] = model
		}
	}
	if setup.Err() != nil {
		return setupError("turn preparation", setup.Err())
	}
	cancel()
	// Ignore replayed notifications while loading the thread. Arm before
	// sending so even events preceding the turn/start response are retained.
	s.mu.Lock()
	box.armed = true
	s.mu.Unlock()
	if err = r.startTurn(s, box, method, params); err != nil {
		return err
	}
	if model, ok := params["model"].(string); ok {
		t.config.model = model
	}
	err = r.stream(s, t, box)
	if err == nil && !r.compact && r.ctx.Err() == nil {
		prepared.Pending.Remember(t.id)
	}
	return err
}

// turn/started can precede the RPC reply. On /stop either one gives us the
// exact turn to interrupt, even when the other is delayed.
func (r *serverRun) startTurn(s *appServer, box *turnInbox, method string, params map[string]any) error {
	if err := r.ctx.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	type response struct {
		raw json.RawMessage
		err error
	}
	reply := make(chan response, 1)
	go func() {
		raw, err := s.call(ctx, method, params)
		reply <- response{raw, err}
	}()
	var started <-chan string
	var deadline <-chan time.Time
	stop := r.ctx.Done()
	for {
		select {
		case <-stop:
			stop = nil
			started = box.started
			timer := time.NewTimer(r.grace)
			defer timer.Stop()
			deadline = timer.C
		case <-deadline:
			r.stopErr = errors.New("Codex did not confirm turn start before cancellation")
			return r.stopErr
		case r.turnID = <-started:
			return nil
		case result := <-reply:
			if result.err != nil {
				if errors.Is(result.err, context.DeadlineExceeded) {
					select {
					case r.turnID = <-box.started:
						return nil
					default:
						return errors.New("Codex turn acknowledgement timed out")
					}
				}
				return result.err
			}
			if r.compact {
				return nil
			}
			var value struct{ Turn struct{ ID string } }
			if json.Unmarshal(result.raw, &value) != nil || value.Turn.ID == "" {
				return errors.New("missing Codex turn ID")
			}
			r.turnID = value.Turn.ID
			return nil
		}
	}
}

func (r *serverRun) translate(record map[string]any) {
	for _, event := range r.translator.Translate(record) {
		if event.Type != agentport.EventDone {
			r.emit(r.output.Push(event))
		}
	}
}

func (r *serverRun) interrupt(s *appServer, ctx context.Context) error {
	_, err := s.call(ctx, "turn/interrupt", map[string]string{"threadId": r.threadID, "turnId": r.turnID})
	return err
}

type serverNotification struct {
	TurnID    string
	WillRetry bool
	Error     *json.RawMessage
	Turn      struct {
		ID, Status string
		Error      *json.RawMessage
	}
	Item       map[string]any
	TokenUsage *struct{ Last, Total tokenCounts }
}

type tokenCounts struct{ InputTokens, OutputTokens, CachedInputTokens, ReasoningOutputTokens int }

func (r *serverRun) stream(s *appServer, t *serverThread, box *turnInbox) error {
	var usage, previous tokenCounts
	var hasUsage, compacted bool
	stop := r.ctx.Done()
	var interruptCtx context.Context
	var deadline <-chan struct{}
	interruptSent := false
	for {
		if interruptCtx != nil && !interruptSent && r.turnID != "" {
			interruptSent = true
			r.stopErr = r.interrupt(s, interruptCtx)
		}
		select {
		case <-s.done:
			return errServerClosed
		case <-t.closed:
			return errors.New("Codex thread closed during a turn")
		case <-stop:
			stop = nil
			var cancel context.CancelFunc
			interruptCtx, cancel = context.WithTimeout(context.Background(), r.grace)
			defer cancel()
			deadline = interruptCtx.Done()
		case <-deadline:
			if r.stopErr == nil {
				r.stopErr = errors.New("Codex did not confirm turn interruption")
			}
			return r.stopErr
		case <-box.overflow:
			if r.turnID != "" {
				ctx, cancel := context.WithTimeout(context.Background(), r.grace)
				_ = r.interrupt(s, ctx)
				cancel()
			}
			return errors.New("Codex turn notification queue full")
		case msg := <-box.messages:
			var n serverNotification
			if err := json.Unmarshal(msg.Params, &n); err != nil {
				return fmt.Errorf("invalid Codex %s notification: %w", msg.Method, err)
			}
			id := n.TurnID
			if n.Turn.ID != "" {
				id = n.Turn.ID
			}
			if r.compact && r.turnID == "" && (msg.Method == "turn/started" || msg.Method == "thread/compacted" || n.Item["type"] == "contextCompaction") {
				r.turnID = id
			}
			if id == "" || id != r.turnID {
				continue
			}
			switch msg.Method {
			case "error":
				if !n.WillRetry {
					return rpcFailure("Codex turn failed", n.Error)
				}
			case "thread/compacted":
				compacted = true
			case "item/started", "item/completed":
				if n.Item["type"] == "contextCompaction" && msg.Method == "item/completed" {
					compacted = true
				}
				if !r.compact {
					r.item(msg.Method, n.Item)
				}
			case "thread/tokenUsage/updated":
				if v := n.TokenUsage; v != nil && (!hasUsage || v.Total != previous) {
					usage.InputTokens += v.Last.InputTokens
					usage.OutputTokens += v.Last.OutputTokens
					usage.CachedInputTokens += v.Last.CachedInputTokens
					usage.ReasoningOutputTokens += v.Last.ReasoningOutputTokens
					previous, hasUsage = v.Total, true
				}
			case "turn/completed":
				switch n.Turn.Status {
				case "interrupted":
					r.stopErr = nil
					return context.Canceled
				case "completed":
					r.stopErr = nil
					if r.compact && !compacted {
						return errors.New("Codex turn ended without compaction")
					}
					if hasUsage && !r.compact {
						r.output.Push(agentport.AgentEvent{Type: agentport.EventUsage, InputTokens: &usage.InputTokens, OutputTokens: &usage.OutputTokens, CachedInputTokens: &usage.CachedInputTokens, ReasoningOutputTokens: &usage.ReasoningOutputTokens})
					}
					return nil
				default:
					return rpcFailure("Codex turn "+n.Turn.Status, n.Turn.Error)
				}
			}
		}
	}
}

func (r *serverRun) item(method string, item map[string]any) {
	switch item["type"] {
	case "agentMessage":
		item["type"] = "agent_message"
	case "commandExecution":
		item["type"] = "command_execution"
		item["aggregated_output"] = item["aggregatedOutput"]
		item["exit_code"] = item["exitCode"]
	default:
		return
	}
	r.translate(map[string]any{"type": strings.Replace(method, "/", ".", 1), "item": item})
}
