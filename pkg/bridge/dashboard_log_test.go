package bridge

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/commands"
)

func TestDashboardActionLog(t *testing.T) {
	client, err := NewCodexClient(CodexClientOptions{Binary: "missing-test-cli", DefaultWorkingDir: t.TempDir(), AllowedUsers: []string{"ou_probe"}})
	if err != nil {
		t.Fatal(err)
	}
	defer client.ReleaseCommandState()
	events := make(chan map[string]any, 4)
	i := newManagedLarkIntake(managedLarkIntakeOptions{Client: client, Transport: NewFakeLarkTransport(LarkBotIdentity{}), Managed: LarkManagedOptions{CardActionSettle: time.Millisecond}, OnInfo: func(_ context.Context, event string, fields map[string]any) {
		if event == "dashboard.action" {
			events <- fields
		}
	}})
	defer i.Close()
	for n, mode := range []string{"custom", "invalid"} {
		in := CardActionDispatchInput{ChatID: "oc_probe", MessageID: "om_probe", EventID: fmt.Sprint(n), ChatType: LarkChatTypeP2P, ResolvedMode: LarkChatModeP2P, Operator: LarkActor{OpenID: "ou_probe"}, ActionValue: map[string]any{"dashboard": "timeout", "cmd": "panel.timeoutSave"}, FormValue: map[string]any{"timeout_mode": mode, "minutes": "5", "secret": "sensitive-value"}}
		r, err := i.Dispatch(context.Background(), in)
		if err != nil || r.Outcome != CardDispatchCommand {
			t.Fatalf("dispatch failed: %v", err)
		}
		select {
		case fields := <-events:
			want := []string{"success", "failed"}[n]
			if fields["outcome"] != want || fields["command"] != "panel.timeoutSave" || fields["delivery"] != "update" || fields["section"] != "timeout" {
				t.Fatalf("log: %v", fields)
			}
			for _, k := range []string{"executionMs", "queueMs", "renderMs", "settleMs", "updateMs", "totalMs"} {
				if v, ok := fields[k].(int64); !ok || v < 0 {
					t.Errorf("missing duration %s", k)
				}
			}
			if strings.Contains(fmt.Sprint(fields), "sensitive-value") {
				t.Fatal("form data in log")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("missing log")
		}
	}
}

func TestDashboardOperations(t *testing.T) {
	for _, section := range []string{"status", "history"} {
		op := newDashboardOperation(CardActionDispatchInput{ActionValue: map[string]any{"cmd": "config", "dashboard": section, "navigate": true}}, time.Now())
		if op.mode != commands.DashboardEdit {
			t.Error("opening a section triggered remote refresh")
		}
	}
	for _, tc := range []struct {
		section, refresh, cmd string
		mode                  commands.DashboardMode
	}{
		{"status", "status", "config", commands.DashboardRefreshStatus},
		{"history", "history", "config", commands.DashboardRefreshHistory},
		{"model", "", "config", commands.DashboardModel},
		{"status", "", "config", commands.DashboardRefreshStatus},
		{"history", "", "config", commands.DashboardRefreshHistory},
		{"workspaces", "", "panel.use", commands.DashboardWorkspace},
		{"account", "status", "account.submit", commands.DashboardEdit},
		{"sensitive-value", "", "sensitive-value", commands.DashboardEdit},
	} {
		op := newDashboardOperation(CardActionDispatchInput{ActionValue: map[string]any{"cmd": tc.cmd, "dashboard": tc.section, "refresh": tc.refresh}}, time.Now())
		if op.mode != tc.mode || strings.Contains(op.command+op.section, "sensitive-value") {
			t.Fatal("invalid operation")
		}
	}
}

func TestHTTPSProxyValidationAndHistory(t *testing.T) {
	if _, err := NewCodexClient(CodexClientOptions{HTTPSProxy: "http://user:private@example.com"}); err == nil || strings.Contains(err.Error(), "private") {
		t.Fatal("invalid credentials handling")
	}
	const proxy = "http://127.0.0.1:8888"
	c, err := NewCodexClient(CodexClientOptions{HTTPSProxy: proxy})
	if err != nil {
		t.Fatal(err)
	}
	if opts := c.codexHistoryListOptions(CodexHistoryOptions{}, c.profile); opts.HTTPSProxy != proxy {
		t.Fatal("missing history proxy")
	}
}
