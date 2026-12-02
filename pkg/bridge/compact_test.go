package bridge

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/runexecutor"
	appsession "github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/session"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/domain/access"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/domain/runpolicy"
	agentport "github.com/GatewayJ/lark-bridge-agent-sdk/internal/ports/agent"
)

type managedCompactAgent struct {
	agentport.AgentAdapter
	started chan agentport.AgentRunOptions
	finish  chan struct{}
}

func (a *managedCompactAgent) PrepareRun(context.Context, agentport.AgentRunOptions) error {
	return nil
}
func (a *managedCompactAgent) Compact(ctx context.Context, opts agentport.AgentRunOptions) (agentport.AgentRun, error) {
	r := &managedCompactRun{events: make(chan agentport.AgentEvent, 1), done: make(chan struct{})}
	runCtx, cancel := context.WithCancel(ctx)
	r.cancel = cancel
	a.started <- opts
	go func() {
		defer close(r.done)
		defer close(r.events)
		reason := agentport.TerminationNormal
		select {
		case <-a.finish:
		case <-runCtx.Done():
			reason = agentport.TerminationInterrupted
		}
		r.events <- agentport.AgentEvent{Type: agentport.EventDone, TerminationReason: reason}
	}()
	return r, nil
}

type managedCompactRun struct {
	events chan agentport.AgentEvent
	done   chan struct{}
	cancel context.CancelFunc
}

func (r *managedCompactRun) RunID() string                       { return "compact" }
func (r *managedCompactRun) Events() <-chan agentport.AgentEvent { return r.events }
func (r *managedCompactRun) Stop(context.Context) error          { r.cancel(); return nil }
func (r *managedCompactRun) WaitForExit(ctx context.Context) (bool, error) {
	select {
	case <-r.done:
		return true, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

func TestManagedCompactContinuesAfterMessageAcknowledgement(t *testing.T) {
	cwd, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewCodexClient(CodexClientOptions{DefaultWorkingDir: cwd, AllowedUsers: []string{"ou_user"}})
	if err != nil {
		t.Fatal(err)
	}
	policy, err := runpolicy.Evaluate(runpolicy.Input{
		Scope:        runpolicy.ScopeContext{Source: runpolicy.SourceIM, ChatID: "oc_dm", ActorID: "ou_user"},
		RequestedCWD: cwd, CWDRealpath: cwd, Access: access.Decision{OK: true, Reason: access.ReasonOwner}, Capability: client.cap, ProfileConfig: client.profile, Now: time.Now(),
	})
	if err != nil || !policy.OK {
		t.Fatalf("policy=%#v err=%v", policy, err)
	}
	_, err = client.catalog.UpsertActive(appsession.UpsertCatalogInput{
		CatalogIdentity: appsession.CatalogIdentity{ScopeID: "oc_dm", AgentID: client.cap.AgentID, CWDRealpath: cwd, PolicyFingerprint: policy.Allow.PolicyFingerprint}, ThreadID: "thread-compact",
	})
	if err != nil {
		t.Fatal(err)
	}
	agent := &managedCompactAgent{AgentAdapter: client.agent, started: make(chan agentport.AgentRunOptions, 1), finish: make(chan struct{})}
	client.executor = runexecutor.New(runexecutor.Options{Agent: agent})
	transport := NewFakeLarkTransport(LarkBotIdentity{})
	intake := newManagedLarkIntake(managedLarkIntakeOptions{Client: client, Transport: transport})
	defer intake.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	returned := make(chan error, 1)
	go func() {
		returned <- intake.HandleLarkEvent(ctx, LarkNormalizedEvent{
			Kind: LarkEventMessage, Scope: LarkIntakeScope{Key: "oc_dm", ChatMode: LarkChatModeP2P},
			Message: &LarkMessageInput{MessageID: "om_compact", ChatID: "oc_dm", ChatType: LarkChatTypeP2P, Sender: LarkActor{OpenID: "ou_user"}, Content: "/compact"},
		})
	}()
	select {
	case err := <-returned:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("compaction blocked message acknowledgement")
	}
	cancel()
	select {
	case opts := <-agent.started:
		if opts.ThreadID != "thread-compact" {
			t.Fatalf("thread=%s", opts.ThreadID)
		}
	case <-time.After(time.Second):
		t.Fatal("compaction did not start")
	}
	if messages := transport.SentMessageSnapshot(); len(messages) != 0 {
		t.Fatalf("premature completion: %#v", messages)
	}
	close(agent.finish)
	messages := waitBridgeSentMessages(t, transport, 1)
	if !strings.Contains(messages[0].Content.Markdown, "已完成压缩") {
		t.Fatalf("reply=%#v", messages)
	}
}
