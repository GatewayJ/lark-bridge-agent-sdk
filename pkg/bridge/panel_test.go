package bridge

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// Use the callback values produced by the renderer, including buttons inside
// collapsible sections, column sets and forms.
func panelCallback(t *testing.T, card map[string]any, cmd string) map[string]any {
	t.Helper()
	var find func(any) map[string]any
	find = func(x any) map[string]any {
		switch node := x.(type) {
		case map[string]any:
			if node["type"] == "callback" {
				if value, ok := node["value"].(map[string]any); ok && value["cmd"] == cmd {
					return value
				}
			}
			for _, v := range node {
				if got := find(v); got != nil {
					return got
				}
			}
		case []any:
			for _, v := range node {
				if got := find(v); got != nil {
					return got
				}
			}
		}
		return nil
	}
	got := find(card)
	if got == nil {
		t.Fatalf("missing callback %q in %s", cmd, mustBridgeCardJSON(t, card))
	}
	return got
}

func TestManagedPanelNavigationAndAccess(t *testing.T) {
	ctx := context.Background()
	path := writeManagedRuntimeConfig(t, nil, true)
	updateManagedRuntimeAccess(t, path, func(a *ConfigProfileAccess) {
		a.Admins = []string{"ou_admin"}
		a.AllowedUsers = []string{"ou_admin"}
	})
	client, err := NewCodexClient(CodexClientOptions{Binary: "missing-test-cli", DefaultWorkingDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer client.ReleaseCommandState()
	transport := NewFakeLarkTransport(LarkBotIdentity{})
	intake := newManagedLarkIntake(managedLarkIntakeOptions{
		Client: client, Transport: transport, Managed: LarkManagedOptions{CardActionSettle: time.Millisecond,
			CommandOptions: CommandOptions{ProfileName: "codex", ConfigPath: path}},
	})
	defer intake.Close()
	open := func(cmd string, n int) map[string]any {
		t.Helper()
		if err := intake.HandleLarkEvent(ctx, LarkNormalizedEvent{
			Kind: LarkEventMessage, Scope: LarkIntakeScope{Key: "oc_dm", ChatMode: LarkChatModeP2P},
			Message: &LarkMessageInput{MessageID: fmt.Sprint(n), ChatID: "oc_dm", ChatType: LarkChatTypeP2P, Sender: LarkActor{OpenID: "ou_admin"}, Content: cmd},
		}); err != nil {
			t.Fatal(err)
		}
		return waitBridgeSentCards(t, transport, n)[n-1].Card
	}
	home := open("/config", 1)
	if mustBridgeCardJSON(t, home) != mustBridgeCardJSON(t, open("/help", 2)) {
		t.Fatal("different home cards")
	}
	var count int
	click := func(card map[string]any, cmd string, values map[string]any) {
		t.Helper()
		count++
		result, err := intake.Dispatch(ctx, LarkCardActionInput{
			EventID: fmt.Sprintf("evt_%d", count), MessageID: "om_panel", ChatID: "oc_dm", ChatType: LarkChatTypeP2P, ResolvedMode: LarkChatModeP2P, Operator: LarkActor{OpenID: "ou_admin"},
			ActionValue: panelCallback(t, card, cmd), FormValue: values})
		if err != nil || result.Outcome != CardDispatchCommand {
			t.Fatalf("%s: %+v %v", cmd, result, err)
		}
	}
	updates := 0
	navigate := func(card map[string]any, cmd string, values map[string]any) map[string]any {
		t.Helper()
		click(card, cmd, values)
		updates++
		update := waitBridgeUpdatedCards(t, transport, updates)[updates-1]
		if update.MessageID != "om_panel" {
			t.Fatalf("updated %s", update.MessageID)
		}
		return update.Card
	}
	for _, link := range []struct{ cmd, child string }{
		{"model", "model.submit"}, {"panel.timeout", "panel.timeoutSave"}, {"config.form", "config.submit"}, {"account", "account.change"},
		{"panel.services", "reconnect.--wait"}, {"panel.comments", "panel.comments"},
	} {
		page := navigate(home, link.cmd, nil)
		panelCallback(t, page, link.child)
		home = navigate(page, "config", nil)
		panelCallback(t, home, "panel.access")
	}
	workspace := navigate(home, "panel.workspaces", nil)
	workspace = navigate(workspace, "panel.save", map[string]any{"name": "project"})
	panelCallback(t, workspace, "panel.use")
	home = navigate(workspace, "config", nil)
	access := navigate(home, "panel.access", nil)
	access = navigate(access, "panel.grant", map[string]any{"role": "user", "person": "ou_member"})
	if !strings.Contains(mustBridgeCardJSON(t, access), "ou_member") {
		t.Fatal("access card did not refresh")
	}
	updateManagedRuntimeAccess(t, path, func(a *ConfigProfileAccess) { a.Admins = nil })
	click(access, "panel.revoke", map[string]any{"role": "user", "person": "ou_member"})
	if got := waitBridgeSentMessages(t, transport, 1)[0].Content.Markdown; !strings.Contains(got, "管理员") {
		t.Fatalf("stale admin card: %s", got)
	}
	snapshot, err := LoadConfig(path, ConfigLoadOptions{Profile: "codex", AgentKind: ConfigAgentCodex})
	if err != nil || !containsString(snapshot.Root.Profiles["codex"].Access.AllowedUsers, "ou_member") {
		t.Fatalf("unexpected access change: %v", err)
	}
	if strings.Contains(mustBridgeCardJSON(t, open("/config", 3)), "panel.access") {
		t.Fatal("admin controls still visible")
	}
}

func TestPanelAccessBoundaries(t *testing.T) {
	ctx := context.Background()
	path := writeManagedRuntimeConfig(t, []string{"oc_other"}, true)
	updateManagedRuntimeAccess(t, path, func(a *ConfigProfileAccess) {
		a.Admins = []string{"ou_admin"}
		a.AllowedUsers = []string{"ou_secret"}
	})
	c, err := NewCodexClient(CodexClientOptions{DefaultWorkingDir: t.TempDir(), Admins: []string{"ou_admin"}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.ReleaseCommandState()
	opts := CommandOptions{ProfileName: "codex", ConfigPath: path}
	i := newManagedLarkIntake(managedLarkIntakeOptions{Client: c, Transport: NewFakeLarkTransport(LarkBotIdentity{}), Managed: LarkManagedOptions{CommandOptions: opts}})
	defer i.Close()
	req := CommandRequest{FromCard: true, ChatID: "oc_chat", ActorID: "ou_admin", SenderID: "ou_admin", ChatMode: CommandChatModeGroup, FormValue: map[string]any{"role": "user", "person": "ou_member"}}
	call := func(cmd, args string) CommandResponse {
		t.Helper()
		req.Command, req.Args = cmd, args
		runtime, err := i.loadRuntimeConfig()
		if err != nil {
			t.Fatal(err)
		}
		r, err := c.HandleCommandWithProfile(ctx, req, opts, runtime.profile)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	for _, step := range []struct{ cmd, args, button string }{
		{"config", "", "panel.access"}, {"panel", "access", "panel.addGroup"}, {"panel", "addGroup", "panel.removeGroup"}, {"panel", "access", "panel.removeGroup"}, {"panel", "removeGroup", "panel.addGroup"},
	} {
		r := call(step.cmd, step.args)
		card := i.commandResponseCard(ctx, r)
		panelCallback(t, card, step.button)
		raw := mustBridgeCardJSON(t, card) + fmt.Sprint(r.Access)
		for _, secret := range []string{"ou_secret", "ou_admin", "oc_other", "panel.grant", "panel.allGroups", "config.form", "account.change"} {
			if strings.Contains(raw, secret) {
				t.Fatalf("%s exposed %q", step.args, secret)
			}
		}
	}
	for _, step := range [][2]string{{"panel", "grant"}, {"panel", "allGroups"}, {"config", "form"}, {"invite", "all group"}} {
		if r := call(step[0], step[1]); !strings.Contains(r.Markdown, "私聊") || r.Access != nil {
			t.Fatalf("group action %v: %+v", step, r)
		}
	}
	opts.ConfigPath = ""
	req.ChatMode = CommandChatModeP2P
	raw := mustBridgeCardJSON(t, i.commandResponseCard(ctx, call("panel", "access")))
	if !strings.Contains(raw, "ConfigPath") || strings.Contains(raw, "panel.grant") || strings.Contains(raw, "panel.revoke") || strings.Contains(raw, "panel.allGroups") {
		t.Fatal(raw)
	}
	for _, step := range [][2]string{{"panel", "grant"}, {"panel", "revoke"}, {"invite", "user"}, {"remove", "user"}} {
		if r := call(step[0], step[1]); r.Access != nil || !strings.Contains(r.Markdown, "ConfigPath") {
			t.Fatalf("read-only action %v: %+v", step, r)
		}
	}
}
