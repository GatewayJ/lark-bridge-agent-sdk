package commands

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/runexecutor"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/domain/runpolicy"
	agentport "github.com/GatewayJ/lark-bridge-agent-sdk/internal/ports/agent"
)

type probeAgent struct {
	commandCompactAgent
	events  chan agentport.AgentEvent
	stopped bool
}

func (a *probeAgent) Run(context.Context, agentport.AgentRunOptions) (agentport.AgentRun, error) {
	return a, nil
}
func (a *probeAgent) RunID() string                       { return "test-doctor" }
func (a *probeAgent) Events() <-chan agentport.AgentEvent { return a.events }
func (a *probeAgent) Stop(ctx context.Context) error {
	a.stopped = true
	close(a.events)
	return ctx.Err()
}
func (a *probeAgent) WaitForExit(context.Context) (bool, error) { return true, nil }

func TestDoctorStopsTimedOutProbe(t *testing.T) {
	a := &probeAgent{events: make(chan agentport.AgentEvent)}
	executor := runexecutor.New(runexecutor.Options{Agent: a})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	result := New(Options{}).runDoctorEcho(ctx, executor, Request{ScopeID: "scope"}, runpolicy.Allow{})
	if !strings.Contains(result, "诊断超时") || !a.stopped || len(executor.ActiveScopes()) != 0 || executor.PoolSnapshot().Active != 0 {
		t.Fatalf("probe=%s stopped=%v scopes=%v", result, a.stopped, executor.ActiveScopes())
	}
}

type checkProbeDeadline struct{ t *testing.T }

func (c checkProbeDeadline) Submit(ctx context.Context, input runexecutor.SubmitRunInput) (*runexecutor.RunExecution, error) {
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline).Round(time.Second) != 15*time.Second || input.ScopeID != "scope:doctor" || !input.Nowait {
		c.t.Error("invalid probe limits")
	}
	return nil, context.Canceled
}
func TestDoctorDeadline(t *testing.T) {
	New(Options{}).runDoctorEcho(context.Background(), checkProbeDeadline{t}, Request{ScopeID: "scope"}, runpolicy.Allow{})
}
