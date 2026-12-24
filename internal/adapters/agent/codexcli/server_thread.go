package codexcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/domain/permissions"
	agentport "github.com/GatewayJ/lark-bridge-agent-sdk/internal/ports/agent"
)

type threadConfig struct {
	cwd          string
	instructions string
	model        string
	effort       string
}

func (s *appServer) config(ctx context.Context, opts agentport.AgentRunOptions, instructions string, maxAttempts int) (threadConfig, error) {
	cfg := threadConfig{cwd: opts.CWD, model: opts.Model}
	var data json.RawMessage
	var err error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		query, cancel := context.WithTimeout(ctx, 3*time.Second)
		if trace, ok := ctx.Value(setupTraceKey{}).(setupTrace); ok {
			trace.rpcAttempt = attempt
			query = context.WithValue(query, setupTraceKey{}, trace)
		}
		data, err = s.call(query, "config/read", map[string]any{"cwd": opts.CWD, "includeLayers": false})
		cancel()
		if ctx.Err() != nil {
			return cfg, setupError("config/read", ctx.Err())
		}
		if errors.Is(err, errServerClosed) {
			return cfg, setupError("config/read", err)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			break
		}
	}
	var resp struct {
		Config *struct {
			Model        string
			Effort       string `json:"model_reasoning_effort"`
			Instructions string `json:"developer_instructions"`
		}
	}
	if err == nil && json.Unmarshal(data, &resp) == nil && resp.Config != nil {
		cfg.effort = resp.Config.Effort
		cfg.instructions = mergeInstructions(resp.Config.Instructions, instructions)
		if cfg.model == "" {
			cfg.model = resp.Config.Model
		}
	} else if ctx.Err() != nil {
		return cfg, setupError("config/read", ctx.Err())
	}
	// An omitted model on resume retains the last override, even after
	// app-server restarts. Only a new thread can resolve it implicitly.
	if cfg.model == "" && opts.ThreadID != "" {
		cfg.model, err = s.defaultModel(ctx)
		if err != nil {
			return cfg, setupError("model/list", err)
		}
	}
	return cfg, nil
}

func (a *Adapter) Models(ctx context.Context, cwd string) agentport.ModelCatalog {
	m := a.server()
	if m == nil {
		return agentport.ModelCatalog{}
	}
	s, err := m.connection(ctx)
	if err != nil {
		return agentport.ModelCatalog{}
	}
	// 模型查询共用 4 秒时限，读取配置后要给 model/list 保留时间。
	cfg, _ := s.config(ctx, agentport.AgentRunOptions{CWD: cwd}, "", 1)
	catalog, err := s.listModels(ctx, false)
	if err != nil {
		return agentport.ModelCatalog{DefaultModel: cfg.model, ConfiguredEffort: cfg.effort}
	}
	if cfg.model != "" {
		catalog.DefaultModel = cfg.model
	}
	catalog.ConfiguredEffort = cfg.effort
	return catalog
}

func (s *appServer) defaultModel(ctx context.Context) (string, error) {
	catalog, err := s.listModels(ctx, true)
	if err == nil && catalog.DefaultModel == "" {
		err = errors.New("Codex did not report a default model")
	}
	return catalog.DefaultModel, err
}

func (s *appServer) listModels(ctx context.Context, includeHidden bool) (agentport.ModelCatalog, error) {
	// Reuse the full catalog for turn defaults. Picker requests always refresh the visible models.
	if includeHidden {
		s.mu.Lock()
		cached, updated := s.modelCatalog, s.modelsUpdated
		s.mu.Unlock()
		if time.Since(updated) < time.Minute {
			return cached, nil
		}
	}
	params := map[string]any{"includeHidden": includeHidden}
	var catalog agentport.ModelCatalog
	for {
		data, err := s.call(ctx, "model/list", params)
		if err != nil {
			return catalog, err
		}
		var result struct {
			Data       []agentport.ModelInfo
			NextCursor string
		}
		if err := json.Unmarshal(data, &result); err != nil {
			return catalog, err
		}
		for _, m := range result.Data {
			if m.Model == "" {
				continue
			}
			catalog.Models = append(catalog.Models, m)
			if m.IsDefault {
				catalog.DefaultModel = m.Model
			}
		}
		if result.NextCursor == "" || result.NextCursor == params["cursor"] {
			if includeHidden {
				s.mu.Lock()
				s.modelCatalog, s.modelsUpdated = catalog, time.Now()
				s.mu.Unlock()
			}
			return catalog, nil
		}
		params["cursor"] = result.NextCursor
	}
}

type serverThread struct {
	id       string
	config   threadConfig
	inbox    *turnInbox
	lastUsed time.Time
	closed   chan struct{}
}

type turnInbox struct {
	stopping <-chan struct{}
	released chan struct{}
	armed    bool
	started  chan string
	messages chan rpcMessage
	overflow chan struct{}
}

func (s *appServer) notify(msg rpcMessage) {
	switch msg.Method {
	case "item/started", "item/completed", "turn/started", "turn/completed", "thread/tokenUsage/updated", "thread/compacted", "error", "thread/closed":
	default:
		return
	}
	var route struct {
		ThreadID string
		Turn     struct{ ID string }
	}
	if json.Unmarshal(msg.Params, &route) != nil || route.ThreadID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.threads[route.ThreadID]
	if t == nil {
		return
	}
	if msg.Method == "thread/closed" {
		s.removeThread(t)
		return
	}
	if box := t.inbox; box != nil && box.armed {
		if msg.Method == "turn/started" && route.Turn.ID != "" {
			select {
			case box.started <- route.Turn.ID:
			default:
			}
		}
		select {
		case box.messages <- msg:
		case <-box.overflow:
		default:
			close(box.overflow)
		}
	}
}

// removeThread is called under s.mu. A late cleanup must not evict a new lease.
func (s *appServer) removeThread(t *serverThread) {
	if s.threads[t.id] == t {
		delete(s.threads, t.id)
		close(t.closed)
	}
}

func (s *appServer) unsubscribe(ctx context.Context, t *serverThread) error {
	data, err := s.call(ctx, "thread/unsubscribe", map[string]string{"threadId": t.id})
	if err != nil {
		return err
	}
	var result struct{ Status string }
	if json.Unmarshal(data, &result) != nil {
		return errors.New("invalid thread/unsubscribe response")
	}
	if result.Status == "notLoaded" {
		s.mu.Lock()
		s.removeThread(t)
		s.mu.Unlock()
		return nil
	}
	// A resume of a still-loaded thread may silently retain the old permissions.
	select {
	case <-t.closed:
		return nil
	case <-s.done:
		return errServerClosed
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *appServer) release(t *serverThread) {
	s.mu.Lock()
	defer s.mu.Unlock()
	close(t.inbox.released)
	t.inbox = nil
	t.lastUsed = time.Now()
}

// Only the supervisor expires subscriptions. An empty lastUsed with no
// inbox means unsubscribe is in progress and a resume must wait for closure.
func (s *appServer) expireIdle(now time.Time) {
	s.mu.Lock()
	var expired []*serverThread
	for _, t := range s.threads {
		if t.inbox == nil && !t.lastUsed.IsZero() && now.Sub(t.lastUsed) >= 5*time.Minute {
			t.lastUsed = time.Time{}
			expired = append(expired, t)
		}
	}
	s.mu.Unlock()
	for _, t := range expired {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := s.unsubscribe(ctx, t); err != nil {
				s.mu.Lock()
				s.removeThread(t)
				s.mu.Unlock()
			}
		}()
	}
}

func (t *serverThread) reusable(cfg threadConfig, compact bool) bool {
	// turn/start sets the model explicitly. Compaction inherits thread settings.
	return t.config.cwd == cfg.cwd &&
		t.config.instructions == cfg.instructions && (!compact || cfg.model == t.config.model)
}

func (s *appServer) reserve(ctx context.Context, id string, cfg threadConfig, compact bool, box *turnInbox) (*serverThread, error) {
	for {
		s.mu.Lock()
		t := s.threads[id]
		switch {
		case t == nil:
			t = &serverThread{id: id, inbox: box, closed: make(chan struct{})}
			if id != "" {
				s.threads[id] = t
			}
			s.mu.Unlock()
			return t, nil
		case t.inbox != nil:
			active := t.inbox
			s.mu.Unlock()
			// /stop frees the run slot before turn/interrupt is acknowledged.
			// Wait for that turn to release the thread before the next input.
			select {
			case <-active.stopping:
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-s.done:
					return nil, errServerClosed
				case <-t.closed:
				case <-active.released:
				}
			default:
				return nil, errors.New("Codex thread already has an active turn")
			}
		case t.lastUsed.IsZero():
			s.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-s.done:
				return nil, errServerClosed
			case <-t.closed:
			}
		case t.reusable(cfg, compact):
			t.inbox = box
			s.mu.Unlock()
			return t, nil
		default:
			t.lastUsed = time.Time{}
			s.mu.Unlock()
			if err := s.unsubscribe(ctx, t); err != nil {
				s.mu.Lock()
				s.removeThread(t)
				s.mu.Unlock()
				return nil, err
			}
		}
	}
}

func (s *appServer) attach(ctx context.Context, id string, cfg threadConfig, compact bool, box *turnInbox) (*serverThread, error) {
	start := time.Now()
	t, err := s.reserve(ctx, id, cfg, compact, box)
	recordSetup(ctx, "thread/reserve", start, 0, err)
	if err != nil {
		return nil, setupError("thread/reserve", err)
	}
	if !t.lastUsed.IsZero() {
		return t, nil
	}
	method := "thread/start"
	params := map[string]any{"cwd": cfg.cwd, "sandbox": permissions.CodexSandboxDangerFullAccess, "approvalPolicy": "never"}
	if cfg.instructions != "" {
		params["developerInstructions"] = cfg.instructions
	}
	if id != "" {
		method = "thread/resume"
		params["threadId"] = id
		params["excludeTurns"] = true
	}
	if cfg.model != "" {
		params["model"] = cfg.model
	}
	data, err := s.call(ctx, method, params)
	var result struct {
		Thread  struct{ ID string }
		Model   string
		Sandbox struct{ Type string }
	}
	if err == nil && (json.Unmarshal(data, &result) != nil || result.Thread.ID == "" || (id != "" && result.Thread.ID != id)) {
		err = errors.New("Codex returned an unexpected thread")
	}
	if err == nil && result.Sandbox.Type != "dangerFullAccess" {
		err = fmt.Errorf("unexpected Codex sandbox %q", result.Sandbox.Type)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.removeThread(t)
		return nil, setupError(method, err)
	}
	if id == "" {
		if s.threads[result.Thread.ID] != nil {
			return nil, errors.New("duplicate Codex thread id")
		}
		t.id = result.Thread.ID
		s.threads[t.id] = t
	} else if s.threads[id] != t {
		return nil, errors.New("Codex thread closed on resume")
	}
	t.config = cfg
	t.config.model = result.Model
	return t, nil
}
