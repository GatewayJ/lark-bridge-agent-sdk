package codexcli

import (
	"context"
	"errors"
	"fmt"
	"time"

	agentport "github.com/GatewayJ/lark-bridge-agent-sdk/internal/ports/agent"
)

type setupTraceKey struct{}
type setupTrace struct {
	logger  Logger
	runID   string
	attempt int
}

func recordSetup(ctx context.Context, stage string, start time.Time, requestID int, err error) {
	trace, ok := ctx.Value(setupTraceKey{}).(setupTrace)
	if !ok || trace.logger == nil {
		return
	}
	fields := map[string]any{"runId": trace.runID, "stage": stage, "durationMs": time.Since(start).Milliseconds(), "attempt": trace.attempt}
	if requestID != 0 {
		fields["requestId"] = requestID
	}
	if err != nil {
		fields["timeout"] = errors.Is(err, context.DeadlineExceeded)
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			fields["cause"] = "timeout"
		case errors.Is(err, context.Canceled):
			fields["cause"] = "cancelled"
		case errors.Is(err, errServerClosed):
			fields["cause"] = "server_closed"
		default:
			fields["cause"] = fmt.Sprintf("%T", err)
		}
		trace.logger.Warn("codex.setup.failed", fields)
	} else if logger, ok := trace.logger.(interface{ Info(string, map[string]any) }); ok {
		logger.Info("codex.setup.completed", fields)
	}
}

func setupError(stage string, err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("Codex 初始化在 %s 阶段超时 (%w)", stage, err)
	}
	return fmt.Errorf("Codex 初始化在 %s 阶段失败 (%w)", stage, err)
}

// 此处只准备会话。任务提交后，重新连接也不能重发 turn/start。
func (r *serverRun) prepareThread(ctx context.Context, a *Adapter, m *residentServer, opts agentport.AgentRunOptions, instructions string, box *turnInbox) (*appServer, *serverThread, threadConfig, error) {
	var cfg threadConfig
	for attempt := 1; ; attempt++ {
		setup := context.WithValue(ctx, setupTraceKey{}, setupTrace{a.loggerSnapshot(), opts.RunID, attempt})
		start := time.Now()
		s, err := m.connection(setup)
		recordSetup(setup, "connection", start, 0, err)
		if err != nil {
			return nil, nil, cfg, setupError("connection", err)
		}
		cfg, err = s.config(setup, opts, instructions)
		var t *serverThread
		if err == nil {
			t, err = s.attach(setup, opts.ThreadID, cfg, r.compact, box)
		}
		if err == nil {
			return s, t, cfg, nil
		}
		if attempt >= 2 || !errors.Is(err, errServerClosed) || ctx.Err() != nil {
			return nil, nil, cfg, err
		}
	}
}
