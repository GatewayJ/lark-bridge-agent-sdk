package runexecutor

import (
	"context"
	"errors"
	"testing"

	agentport "github.com/GatewayJ/lark-bridge-agent-sdk/internal/ports/agent"
)

type compactAgent struct {
	*fakeAgent
	compactCalls int
}

func (a *compactAgent) Compact(ctx context.Context, opts agentport.AgentRunOptions) (agentport.AgentRun, error) {
	a.compactCalls++
	a.runOpts = opts
	return a.runs[0], nil
}

func TestCompactSharesRunScopeAndPool(t *testing.T) {
	run := newFakeRun("compact-1")
	close(run.exited)
	agent := &compactAgent{fakeAgent: &fakeAgent{runs: []*fakeRun{run}}}
	active := NewActiveRuns()
	pool := NewProcessPool(func() int { return 1 })
	opts := testOptions(agent.fakeAgent, pool, active)
	opts.Agent = agent
	executor := New(opts)
	input := testInput("scope-1")
	input.ThreadID = "thread-1"
	execution, err := executor.Compact(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if agent.compactCalls != 1 || agent.runCalls != 0 || agent.runOpts.ThreadID != "thread-1" {
		t.Fatalf("compact dispatch = %#v", agent)
	}
	for _, submit := range []func(context.Context, SubmitRunInput) (*RunExecution, error){executor.Submit, executor.Compact} {
		_, err := submit(context.Background(), input)
		var rejected *RunRejected
		if !errors.As(err, &rejected) || rejected.Code != RunRejectedAlreadyActive {
			t.Fatalf("scope conflict = %v", err)
		}
	}
	other := testInput("scope-2")
	other.Nowait = true
	_, err = executor.Compact(context.Background(), other)
	var rejected *RunRejected
	if !errors.As(err, &rejected) || rejected.Code != RunRejectedPoolFull {
		t.Fatalf("pool conflict = %v", err)
	}
	run.events <- doneEvent()
	_ = collectSubscription(t, execution.Subscribe(context.Background()), 1)
	waitUntil(t, func() bool { return active.Get("scope-1") == nil && pool.Snapshot().Active == 0 })
}

func TestCompactUnsupportedAgentDoesNotStartRun(t *testing.T) {
	agent := &fakeAgent{}
	executor := New(Options{Agent: agent})
	if _, err := executor.Compact(context.Background(), testInput("scope-1")); err == nil {
		t.Fatal("expected unsupported compaction")
	}
	if agent.runCalls != 0 {
		t.Fatal("compaction started a normal run")
	}
}
