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
	logger     Logger
	runID      string
	attempt    int
	rpcAttempt int
}

func recordSetup(ctx context.Context, stage string, start time.Time, requestID int, err error) {
	trace, ok := ctx.Value(setupTraceKey{}).(setupTrace)
	if !ok || trace.logger == nil {
		return
	}
	fields := map[string]any{"runId": trace.runID, "stage": stage, "durationMs": time.Since(start).Milliseconds(), "attempt": trace.attempt}
	if requestID != 0 {
		fields["requestId"] = requestID
		fields["rpcAttempt"] = max(1, trace.rpcAttempt)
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

func (r *serverRun) prepareThread(ctx context.Context, m *residentServer, opts agentport.AgentRunOptions, instructions string, box *turnInbox) (*appServer, *serverThread, threadConfig, error) {
	start := time.Now()
	s, err := m.connection(ctx)
	recordSetup(ctx, "connection", start, 0, err)
	if err != nil {
		return nil, nil, threadConfig{}, setupError("connection", err)
	}
	cfg, err := s.config(ctx, opts, instructions, 2)
	if err != nil {
		return nil, nil, cfg, err
	}
	t, err := s.attach(ctx, opts.ThreadID, cfg, r.compact, box)
	return s, t, cfg, err
}
