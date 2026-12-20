package commands

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	appsession "github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/session"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/domain/permissions"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/domain/profile"
)

func TestPanelPermissionsAndSessionControls(t *testing.T) {
	cfg, cap, cwd := commandTestConfig(t, profile.AgentCodex, permissions.AccessFull)
	cfg.Access.AllowedUsers = []string{"ou_member"}
	store := appsession.NewStore("")
	executor := &fakeCommandExecutor{scopes: []string{"scope-1", "comment:abc"}}
	service := New(Options{ProfileConfig: cfg, Capability: cap, Sessions: store, SessionCatalog: appsession.NewCatalog(""), Executor: executor, GlobalIdleTimeout: 10 * time.Minute})
	call := func(cmd string, fields map[string]any) Response {
		t.Helper()
		req := commandRequest(cmd, "scope-1", cwd, ChatModeP2P)
		req.SenderID, req.ActorID = "ou_member", "ou_member"
		req.FromCard, req.FormValue = true, fields
		resp, err := service.Handle(context.Background(), req)
		if err != nil || !resp.Handled {
			t.Fatalf("%s: %+v %v", cmd, resp, err)
		}
		return resp
	}
	home := call("/config", nil)
	if home.Panel == nil || home.Panel.Admin || !reflect.DeepEqual(home.Panel, call("/help", nil).Panel) {
		t.Fatalf("home: %+v", home.Panel)
	}
	for _, cmd := range []string{"/config form", "/config submit", "/config cancel", "/panel services", "/panel exit", "/panel access", "/panel grant", "/panel revoke", "/panel workspaces", "/panel use", "/panel save", "/panel remove", "/panel directory", "/panel comments", "/panel commentStop", "/panel commentTimeout", "/account", "/doctor", "/reconnect", "/invite group"} {
		resp := call(cmd, nil)
		if resp.Panel != nil || !strings.Contains(resp.Markdown, "管理员") {
			t.Fatalf("unrestricted: %s %+v", cmd, resp)
		}
	}
	if call("/model", nil).Model == nil {
		t.Fatal("model button did not open picker")
	}
	for _, value := range []string{"11", "121", "comment:abc 5"} {
		call("/panel timeoutSave", map[string]any{"timeout_mode": "custom", "minutes": value})
		if view := call("/panel timeout", nil).Panel; view == nil || view.GlobalMinutes != 10 || view.Minutes == nil || *view.Minutes != 11 {
			t.Fatalf("timeout %s: %+v", value, view)
		}
	}
	call("/panel timeoutSave", map[string]any{"timeout_mode": "off"})
	if n, ok := store.GetIdleTimeoutMinutes("scope-1"); !ok || n != 0 {
		t.Fatal("expected disabled timeout")
	}
	call("/panel timeoutSave", map[string]any{"timeout_mode": "default"})
	if _, ok := store.GetIdleTimeoutMinutes("scope-1"); ok {
		t.Fatal("expected global timeout")
	}
	if stop := call("/panel stop", nil); stop.Stop == nil || stop.NoReply || !executor.interrupted["scope-1"] || executor.interrupted["comment:abc"] {
		t.Fatalf("stop: %+v", stop)
	}
}

func TestAdminPanelActions(t *testing.T) {
	cfg, cap, cwd := commandTestConfig(t, profile.AgentClaude, permissions.AccessFull)
	store := appsession.NewStore("")
	executor := &fakeCommandExecutor{scopes: []string{"comment:abc:run1"}}
	pathConfig := filepath.Join(t.TempDir(), "config.json")
	writeCommandRoot(t, pathConfig, "claude", cfg, nil)
	service := New(Options{ProfileConfig: cfg, ProfileName: "claude", ConfigPath: pathConfig, Capability: cap, Sessions: store, Executor: executor, Workspaces: newFakeWorkspaceStore(),
		Processes: ProcessListerFunc(func() []ProcessEntry {
			return []ProcessEntry{{ID: "abcd", PID: 8, StartedAt: time.Unix(1, 0)}, {ID: "1", PID: 9, StartedAt: time.Unix(2, 0)}}
		})})
	call := func(action string, fields map[string]any) Response {
		t.Helper()
		req := commandRequest("/panel "+action, "scope-1", cwd, ChatModeP2P)
		req.FromCard, req.FormValue = true, fields
		resp, err := service.Handle(context.Background(), req)
		if err != nil || !resp.Handled {
			t.Fatalf("%s: %+v %v", action, resp, err)
		}
		return resp
	}
	call("save", map[string]any{"name": "test repo"})
	if view := call("workspaces", nil).Panel; view == nil || len(view.Choices) != 1 || view.Choices[0].Value != "test repo" {
		t.Fatalf("workspaces: %+v", view)
	}
	path := t.TempDir()
	if r := call("directory", map[string]any{"path": path}); r.Workspace == nil || !r.Workspace.SessionCleared {
		t.Fatalf("directory: %+v", r)
	}
	if r := call("use", map[string]any{"workspace": "test repo"}); r.Workspace == nil || !r.Workspace.SessionCleared {
		t.Fatalf("use: %+v", r)
	}
	if r := call("remove", map[string]any{"workspace": "test repo"}); r.Workspace == nil || !r.Workspace.Removed {
		t.Fatalf("remove: %+v", r)
	}
	for _, role := range []string{"user", "admin"} {
		if r := call("grant", map[string]any{"person": "ou_test", "role": role}); r.Access == nil || len(r.Access.Added) != 1 {
			t.Fatalf("grant: %+v", r)
		}
		if r := call("revoke", map[string]any{"open_id": "ou_test", "role": role}); r.Access == nil || len(r.Access.Removed) != 1 {
			t.Fatalf("revoke: %+v", r)
		}
	}
	if r := call("grant", map[string]any{"person": "ou_test", "role": "all group"}); r.Access != nil {
		t.Fatal("accepted invalid role")
	}
	if r := call("services", nil); r.Panel == nil || len(r.Panel.Choices) != 2 {
		t.Fatal("missing processes")
	}
	if r := call("exit", map[string]any{"process": "1"}); r.Exit == nil || r.Exit.ResolvedPID != 9 {
		t.Fatalf("numeric process ID: %+v", r.Exit)
	}
	if r := call("exit", map[string]any{"process": "abc"}); r.Exit == nil || r.Exit.Found {
		t.Fatal("accepted partial ID")
	}
	if r := call("comments", nil); r.Panel == nil || len(r.Panel.Choices) != 1 {
		t.Fatal("missing comment scope")
	}
	call("commentTimeout", map[string]any{"timeout_mode": "custom", "minutes": "7", "comment": "comment:abc:run1"})
	if n, ok := store.GetIdleTimeoutMinutes("comment:abc"); !ok || n != 7 {
		t.Fatal("comment timeout")
	}
	clear(executor.interrupted)
	call("commentStop", map[string]any{"comment": "scope-1"})
	call("commentStop", map[string]any{"comment": "comment:abc:run1"})
	if !executor.interrupted["comment:abc:run1"] || executor.interrupted["scope-1"] {
		t.Fatal("wrong comment target")
	}
}

func TestDashboardResumeAndSharedStatus(t *testing.T) {
	cfg, cap, cwd := commandTestConfig(t, profile.AgentCodex, permissions.AccessFull)
	usageCalls, historyCalls := 0, 0
	s := New(Options{ProfileConfig: cfg, Capability: cap, SessionCatalog: appsession.NewCatalog(""), Sessions: appsession.NewStore(""),
		CodexUsage: func(context.Context) (string, error) { usageCalls++; return "quota", nil },
		CodexHistory: CodexHistoryProviderFunc(func(context.Context, CodexHistoryQuery) ([]CodexThreadHistoryEntry, error) {
			historyCalls++
			return []CodexThreadHistoryEntry{{ThreadID: "thread-2", Preview: "Project"}}, nil
		})})
	ctx := context.Background()
	req := commandRequest("/config", "scope-1", cwd, ChatModeP2P)
	d, err := s.Dashboard(ctx, req)
	if err != nil || d.History == nil || len(d.History.Entries) != 1 || d.Status.CodexUsage != "quota" {
		t.Fatalf("dashboard: %+v %v", d, err)
	}
	req.FromCard = true
	req.CommandText = "/panel resume"
	req.FormValue = map[string]any{"session": d.History.Entries[0].Token}
	r, err := s.Handle(ctx, req)
	if err != nil || r.Resume == nil || !r.Resume.Applied {
		t.Fatalf("resume: %+v %v", r, err)
	}
	req.CommandText = "/status"
	r, err = s.Handle(ctx, req)
	if err != nil || r.Status.SessionID != "thread-2" || r.Status.CodexUsage != d.Status.CodexUsage {
		t.Fatalf("status: %+v %v", r, err)
	}
	req.ChatMode = ChatModeGroup
	d, err = s.Dashboard(ctx, req)
	if err != nil || d.History != nil || d.Config != nil || usageCalls != 2 || historyCalls != 1 {
		t.Fatalf("unexpected private queries: %d %d %v", usageCalls, historyCalls, err)
	}
}
