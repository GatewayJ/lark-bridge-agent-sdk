package bridge

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/runexecutor"
	appsession "github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/session"
	agentport "github.com/GatewayJ/lark-bridge-agent-sdk/internal/ports/agent"
)

type delayedSessionAgent struct {
	agentport.AgentAdapter
	run agentport.AgentRun
}

func (a delayedSessionAgent) PrepareRun(context.Context, agentport.AgentRunOptions) error {
	return nil
}

func (a delayedSessionAgent) Run(context.Context, agentport.AgentRunOptions) (agentport.AgentRun, error) {
	return a.run, nil
}

func TestInterruptedRunCannotReplaceCurrentModelAndThread(t *testing.T) {
	client, err := NewCodexClient(CodexClientOptions{DefaultWorkingDir: t.TempDir(), AllowedUsers: []string{"ou_user"}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	old := &managedCompactRun{events: make(chan agentport.AgentEvent, 2), done: make(chan struct{}), cancel: func() {}}
	client.executor = runexecutor.New(runexecutor.Options{Agent: delayedSessionAgent{client.agent, old}})
	scope := Scope{Source: SourceIM, ChatID: "oc_chat", ActorID: "ou_user"}
	run, err := client.Run(ctx, RunInput{
		ScopeID: scope.ChatID, Scope: scope, Prompt: "hello",
		Access: client.EvaluateAccess(AccessInput{Scope: scope, ChatMode: LarkChatModeP2P}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !client.executor.Interrupt(ctx, scope.ChatID) {
		t.Fatal("expected the previous run to be interrupted")
	}
	identity := appsession.CatalogIdentity{
		ScopeID: scope.ChatID, AgentID: client.cap.AgentID, CWDRealpath: run.Metadata().CWDRealpath,
		PolicyFingerprint: run.Metadata().PolicyFingerprint,
	}
	if _, err := client.catalog.UpsertActive(appsession.UpsertCatalogInput{CatalogIdentity: identity, ThreadID: "current", FromHistory: true}); err != nil {
		t.Fatal(err)
	}
	if err := client.catalog.SetModel(identity, "current-model"); err != nil {
		t.Fatal(err)
	}
	old.events <- agentport.AgentEvent{Type: agentport.EventSystem, ThreadID: bridgeStringPtr("previous")}
	old.events <- agentport.AgentEvent{Type: agentport.EventDone, TerminationReason: agentport.TerminationInterrupted}
	close(old.events)
	close(old.done)
	collectBridgeEvents(t, run)
	if got := client.catalog.CurrentFor(identity); got.ThreadID != "current" || got.Model != "current-model" {
		t.Fatalf("late event changed thread to %q and model to %q", got.ThreadID, got.Model)
	}
}

func TestManagedModelCommandKeepsQueuedMessagesAndSession(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fake uses POSIX sh")
	}
	binary := writeBridgeFakeCodex(t, `
printf '%s\n' "$@" > args.txt
if [ "$1" = "-p" ]; then
  printf '%s\n' '{"type":"system","subtype":"init","session_id":"claude-session","model":"reported-default"}' '{"type":"result","result":"done"}'
else
  cat > /dev/null
  printf '%s\n' '{"type":"thread.started","thread_id":"codex-thread","model":"reported-default"}' '{"type":"agent_message","message":"done"}' '{"type":"turn.completed"}'
fi
`)
	for _, agent := range []string{"codex", "claude"} {
		t.Run(agent, func(t *testing.T) {
			ctx := context.Background()
			cwd := t.TempDir()
			path := filepath.Join(t.TempDir(), "catalog.json")
			users := []string{"ou_user"}
			transport := NewFakeLarkTransport(LarkBotIdentity{})
			open := func() *managedLarkIntake {
				t.Helper()
				var client *Client
				var err error
				if agent == "codex" {
					client, err = NewCodexClient(CodexClientOptions{Binary: binary, DefaultWorkingDir: cwd, SessionCatalogPath: path, AllowedUsers: users})
				} else {
					client, err = NewClaudeClient(ClaudeClientOptions{Binary: binary, DefaultWorkingDir: cwd, SessionCatalogPath: path, AllowedUsers: users})
				}
				if err != nil {
					t.Fatal(err)
				}
				if err := client.LoadState(); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(client.ReleaseCommandState)
				return newManagedLarkIntake(managedLarkIntakeOptions{
					Client: client, Transport: transport,
					Managed: LarkManagedOptions{MessageQuietPeriod: time.Hour, MessageReplyMode: LarkReplyMarkdown},
				})
			}
			intake := open()
			id := 0
			send := func(text string) {
				t.Helper()
				id++
				err := intake.HandleLarkEvent(ctx, LarkNormalizedEvent{
					Kind: LarkEventMessage, Scope: LarkIntakeScope{Key: "oc_dm", ChatMode: LarkChatModeP2P},
					Message: &LarkMessageInput{MessageID: fmt.Sprint(id), ChatID: "oc_dm", ChatType: LarkChatTypeP2P, Sender: LarkActor{OpenID: "ou_user"}, Content: text},
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			flush := func() string {
				t.Helper()
				if err := intake.queue.Flush(ctx, "oc_dm"); err != nil {
					t.Fatal(err)
				}
				return readBridgeFile(t, filepath.Join(cwd, "args.txt"))
			}
			send("queued question")
			send("/model first-model")
			send("/model")
			if args := flush(); !strings.Contains(args, "--model\nfirst-model\n") {
				t.Fatalf("fresh arguments = %s", args)
			}
			cards := transport.SentCardSnapshot()
			if len(cards) == 0 {
				t.Fatal("missing model card")
			}
			body := cards[0].Card["body"].(map[string]any)
			form := body["elements"].([]any)[1].(map[string]any)
			fields := form["elements"].([]any)
			picker := fields[0].(map[string]any)
			if picker["tag"] != "select_static" || picker["initial_option"] != "first-model" || picker["name"] != "model" {
				t.Fatalf("picker = %v", picker)
			}
			if agent == "codex" {
				effort := fields[2].(map[string]any)
				if effort["name"] != "effort" || effort["initial_option"] != "default" {
					t.Fatalf("effort picker = %v", effort)
				}
			}
			button := fields[len(fields)-1].(map[string]any)
			action := button["behaviors"].([]any)[0].(map[string]any)["value"].(map[string]any)
			submit := func(value string) {
				t.Helper()
				values := map[string]any{"model": value}
				if agent == "codex" {
					values["effort"] = "high"
					if value == "default" {
						values["effort"] = "default"
					}
				}
				result, err := intake.Dispatch(ctx, CardActionDispatchInput{
					EventID: "evt_" + value, MessageID: "om_card", ChatID: "oc_dm",
					ChatType: LarkChatTypeP2P, ResolvedMode: LarkChatModeP2P,
					Operator: LarkActor{OpenID: "ou_user"}, ActionValue: action, FormValue: values,
				})
				if err != nil || result.Outcome != CardDispatchCommand {
					t.Fatalf("submit = %+v, %v", result, err)
				}
			}
			next := "gpt-5.2"
			if agent == "claude" {
				next = "sonnet"
			}
			submit(next)
			submit("")
			intake.Close()
			intake = open()
			defer intake.Close()
			send("continue")
			sessionID := "codex-thread"
			if agent == "claude" {
				sessionID = "claude-session"
			}
			if args := flush(); !strings.Contains(args, "--model\n"+next+"\n") || !strings.Contains(args, sessionID) {
				t.Fatalf("resumed arguments = %s", args)
			}
			if agent == "codex" && !strings.Contains(readBridgeFile(t, filepath.Join(cwd, "args.txt")), `model_reasoning_effort="high"`) {
				t.Fatal("missing effort on resume")
			}
			submit("default")
			send("continue with default")
			if args := flush(); strings.Contains(args, "--model\n") || strings.Contains(args, "model_reasoning_effort=") || !strings.Contains(args, sessionID) {
				t.Fatalf("default arguments = %s", args)
			}
			resp, err := intake.client.HandleCommand(ctx, CommandRequest{CommandText: "/status", ScopeID: "oc_dm", ChatID: "oc_dm", ActorID: "ou_user", ChatMode: CommandChatMode(LarkChatModeP2P)}, CommandOptions{})
			if err != nil || resp.Status == nil || resp.Status.Model != "reported-default" || !strings.Contains(resp.Markdown, "reported-default") {
				t.Fatalf("status = %+v, %v", resp, err)
			}
		})
	}
}
