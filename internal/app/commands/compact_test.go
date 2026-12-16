package commands

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/runexecutor"
	appsession "github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/session"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/domain/access"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/domain/permissions"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/domain/profile"
	agentport "github.com/GatewayJ/lark-bridge-agent-sdk/internal/ports/agent"
)

type commandCompactAgent struct {
	calls  int
	opts   agentport.AgentRunOptions
	result agentport.AgentEvent
}

func (a *commandCompactAgent) ID() string                                { return "codex" }
func (a *commandCompactAgent) DisplayName() string                       { return "Codex" }
func (a *commandCompactAgent) IsAvailable(context.Context) (bool, error) { return true, nil }
func (a *commandCompactAgent) PrepareRun(context.Context, agentport.AgentRunOptions) error {
	return nil
}
func (a *commandCompactAgent) Run(context.Context, agentport.AgentRunOptions) (agentport.AgentRun, error) {
	panic("compact must not start a prompt run")
}
func (a *commandCompactAgent) Compact(_ context.Context, opts agentport.AgentRunOptions) (agentport.AgentRun, error) {
	a.calls++
	a.opts = opts
	events := make(chan agentport.AgentEvent, 1)
	events <- a.result
	close(events)
	return commandCompactRun{events: events}, nil
}

type commandCompactRun struct{ events <-chan agentport.AgentEvent }

func (r commandCompactRun) RunID() string                             { return "compact-run" }
func (r commandCompactRun) Events() <-chan agentport.AgentEvent       { return r.events }
func (r commandCompactRun) Stop(context.Context) error                { return nil }
func (r commandCompactRun) WaitForExit(context.Context) (bool, error) { return true, nil }

func TestCompactCommandPreservesSessionAndReportsResult(t *testing.T) {
	failure := "provider unavailable"
	for _, tc := range []struct {
		name  string
		event agentport.AgentEvent
		want  string
	}{
		{"success", agentport.AgentEvent{Type: agentport.EventDone, TerminationReason: agentport.TerminationNormal}, "已完成压缩"},
		{"failure", agentport.AgentEvent{Type: agentport.EventError, Message: &failure, TerminationReason: agentport.TerminationFailed}, failure},
		{"interrupted", agentport.AgentEvent{Type: agentport.EventDone, TerminationReason: agentport.TerminationInterrupted}, "已中断"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, cap, cwd := commandTestConfig(t, profile.AgentCodex, permissions.AccessReadOnly)
			// A profile reload can change defaults while the original client stays read-only.
			cfg.Permissions = permissions.PermissionConfig{DefaultAccess: permissions.AccessFull, MaxAccess: permissions.AccessFull}
			catalog := appsession.NewCatalog("")
			identity := identityForTest(t, cfg, cap, "scope-1", cwd)
			_, err := catalog.UpsertActive(appsession.UpsertCatalogInput{CatalogIdentity: identity, ThreadID: "thread-1"})
			if err != nil {
				t.Fatal(err)
			}
			if err := catalog.SetModel(identity, "custom"); err != nil {
				t.Fatal(err)
			}
			before, _ := catalog.ActiveFor(identity)
			agent := &commandCompactAgent{result: tc.event}
			service := New(Options{ProfileConfig: cfg, Capability: cap, RuntimeControls: ownerControls(), SessionCatalog: catalog, Executor: runexecutor.New(runexecutor.Options{Agent: agent})})
			response, err := service.Handle(context.Background(), commandRequest("/compact", "scope-1", cwd, ChatModeP2P))
			if err != nil || !response.Handled || !strings.Contains(response.Markdown, tc.want) {
				t.Fatalf("response = %#v, %v", response, err)
			}
			if agent.calls != 1 || agent.opts.ThreadID != "thread-1" || agent.opts.Model != "custom" || agent.opts.Prompt != "" || agent.opts.Sandbox != permissions.CodexSandboxReadOnly {
				t.Fatalf("compact options = %#v", agent.opts)
			}
			after, ok := catalog.ActiveFor(identity)
			if !ok || !reflect.DeepEqual(before, after) {
				t.Fatalf("session changed: before=%#v after=%#v", before, after)
			}
		})
	}
}

func TestCompactCommandRejectsInvalidContext(t *testing.T) {
	for _, tc := range []struct {
		name           string
		kind           profile.AgentKind
		command, scope string
		active, denied bool
		want           string
	}{
		{"no session", profile.AgentCodex, "/compact", "scope-1", false, false, "没有可压缩"},
		{"different scope", profile.AgentCodex, "/compact", "scope-2", true, false, "没有可压缩"},
		{"arguments", profile.AgentCodex, "/compact anything", "scope-1", true, false, "用法"},
		{"unsupported agent", profile.AgentClaude, "/compact", "scope-1", false, false, "尚未支持"},
		{"access denied", profile.AgentCodex, "/compact", "scope-1", true, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, cap, cwd := commandTestConfig(t, tc.kind, permissions.AccessFull)
			catalog := appsession.NewCatalog("")
			if tc.active {
				_, err := catalog.UpsertActive(appsession.UpsertCatalogInput{CatalogIdentity: identityForTest(t, cfg, cap, "scope-1", cwd), ThreadID: "thread-1"})
				if err != nil {
					t.Fatal(err)
				}
			}
			agent := &commandCompactAgent{}
			service := New(Options{ProfileConfig: cfg, Capability: cap, RuntimeControls: ownerControls(), SessionCatalog: catalog, Executor: runexecutor.New(runexecutor.Options{Agent: agent})})
			req := commandRequest(tc.command, tc.scope, cwd, ChatModeP2P)
			if tc.denied {
				req.Access = access.Decision{OK: false, Reason: "test-denied"}
			}
			response, err := service.Handle(context.Background(), req)
			if err != nil || !response.Handled || !strings.Contains(response.Markdown, tc.want) {
				t.Fatalf("response=%#v, %v", response, err)
			}
			if agent.calls != 0 {
				t.Fatal("invalid context reached compactor")
			}
		})
	}
}
