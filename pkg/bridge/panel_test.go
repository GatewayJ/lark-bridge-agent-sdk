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

type panelProcessList struct{}

func (panelProcessList) ListProcesses() []CommandProcessEntry {
	out := make([]CommandProcessEntry, 12)
	for n := range out {
		out[n] = CommandProcessEntry{ID: fmt.Sprintf("p%d", n), PID: n + 1}
	}
	return out
}

func TestManagedPanelNavigationAndAccess(t *testing.T) {
	ctx := context.Background()
	path := writeManagedRuntimeConfig(t, nil, true)
	updateManagedRuntimeProfile(t, path, func(p *ConfigProfile) { p.Codex.BinaryPath = "missing-test-cli" })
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
			CommandOptions: CommandOptions{ProfileName: "codex", ConfigPath: path, Processes: panelProcessList{}}},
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
	for _, cmd := range []string{"new", "compact", "panel.stop", "model.submit", "panel.timeoutSave", "config.submit", "panel.save", "panel.grant", "config"} {
		panelCallback(t, home, cmd)
	}
	// Exercise an on-demand section using the callback actually emitted on the row.
	var services map[string]any
	for _, node := range home["body"].(map[string]any)["elements"].([]any) {
		row := node.(map[string]any)
		if row["tag"] == "button" && strings.Contains(mustBridgeCardJSON(t, row), "服务管理") {
			services = row
		}
	}
	if services == nil {
		t.Fatal("expected deferred service controls in the large panel")
	}
	home = navigate(services, "config", nil)
	panelCallback(t, home, "panel.exit")
	panelCallback(t, home, "reconnect.--wait")
	home = navigate(home, "config", nil)
	home = navigate(home, "panel.timeoutSave", map[string]any{"timeout_mode": "custom", "minutes": "9"})
	if !strings.Contains(mustBridgeCardJSON(t, home), "9 分钟") {
		t.Fatal("missing timeout summary")
	}
	home = navigate(home, "model.submit", map[string]any{"model": "gpt-5", "effort": "high"})
	if !strings.Contains(mustBridgeCardJSON(t, home), "gpt-5 · high") {
		t.Fatal("missing model summary")
	}
	home = navigate(home, "config.submit", map[string]any{"message_reply": "text", "cot_messages": "brief"})
	if !strings.Contains(mustBridgeCardJSON(t, home), "纯文本 · 简略") {
		t.Fatal("missing message summary")
	}
	home = navigate(home, "config.submit", map[string]any{"max_concurrent_runs": "8", "run_idle_timeout_minutes": "17"})
	raw := mustBridgeCardJSON(t, home)
	if !strings.Contains(raw, "纯文本 · 简略") || !strings.Contains(raw, "并发 8 · 默认超时17 分钟") {
		t.Fatal("independent settings were lost")
	}
	home = navigate(home, "config.submit", map[string]any{"max_concurrent_runs": "-1"})
	if raw := mustBridgeCardJSON(t, home); !strings.Contains(raw, "1 至 50 之间的整数") || !strings.Contains(raw, "并发 8 · 默认超时17 分钟") {
		t.Fatal("invalid number accepted")
	}
	home = navigate(home, "panel.save", map[string]any{"name": "project"})
	panelCallback(t, home, "panel.use")
	access := home
	access = navigate(access, "panel.grant", map[string]any{"role": "user", "person": "ou_member"})
	if !strings.Contains(mustBridgeCardJSON(t, access), "ou_member") {
		t.Fatal("access card did not refresh")
	}
	updateManagedRuntimeAccess(t, path, func(a *ConfigProfileAccess) { a.Admins = nil })
	denied := navigate(access, "panel.revoke", map[string]any{"role": "user", "person": "ou_member"})
	if got := mustBridgeCardJSON(t, denied); !strings.Contains(got, "管理员") {
		t.Fatalf("stale admin card: %s", got)
	}
	snapshot, err := LoadConfig(path, ConfigLoadOptions{Profile: "codex", AgentKind: ConfigAgentCodex})
	if err != nil || !containsString(snapshot.Root.Profiles["codex"].Access.AllowedUsers, "ou_member") {
		t.Fatalf("unexpected access change: %v", err)
	}
	if strings.Contains(mustBridgeCardJSON(t, open("/config", 3)), "panel.grant") {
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
		{"panel", "access", "panel.addGroup"}, {"panel", "addGroup", "panel.removeGroup"}, {"panel", "access", "panel.removeGroup"}, {"panel", "removeGroup", "panel.addGroup"},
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

func TestDashboardCardFailureSendsText(t *testing.T) {
	c, err := NewCodexClient(CodexClientOptions{Binary: "missing-test-cli", DefaultWorkingDir: t.TempDir(), AllowedUsers: []string{"ou_user"}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.ReleaseCommandState()
	tr := &bridgeFailFirstSendTransport{bridgeScopeTransport: &bridgeScopeTransport{FakeLarkTransport: NewFakeLarkTransport(LarkBotIdentity{})}, failSendCount: 1}
	i := newManagedLarkIntake(managedLarkIntakeOptions{Client: c, Transport: tr})
	defer i.Close()
	err = i.HandleLarkEvent(context.Background(), LarkNormalizedEvent{Kind: LarkEventMessage, Scope: LarkIntakeScope{Key: "oc_dm", ChatMode: LarkChatModeP2P}, Message: &LarkMessageInput{MessageID: "om_config", ChatID: "oc_dm", ChatType: LarkChatTypeP2P, Sender: LarkActor{OpenID: "ou_user"}, Content: "/config"}})
	if err == nil {
		t.Fatal("card error not reported")
	}
	got := waitBridgeSentMessages(t, tr.FakeLarkTransport, 1)
	if len(got) != 1 || !strings.Contains(got[0].Content.Markdown, "/status") {
		t.Fatalf("missing fallback: %+v", got)
	}
}

func TestDashboardActionsOrderedAndDeduplicated(t *testing.T) {
	var q dashboardActions
	push := func(id, event string, want bool) {
		t.Helper()
		start, full := q.enqueue(dashboardAction{input: CardActionDispatchInput{MessageID: id, EventID: event}})
		if start != want || full {
			t.Fatalf("start=%v full=%v", start, full)
		}
	}
	push("a", "one", true)
	push("a", "one", false)
	push("a", "two", false)
	push("b", "three", true)
	for _, event := range []string{"one", "two"} {
		if job, ok := q.pop("a"); !ok || job.input.EventID != event {
			t.Fatal("out of order")
		}
	}
	if _, ok := q.pop("a"); ok {
		t.Fatal("duplicate event queued")
	}
	push("a", "one", false)
	push("a", "four", true)
	if job, ok := q.pop("b"); !ok || job.input.EventID != "three" {
		t.Fatal("independent card blocked")
	}
}
