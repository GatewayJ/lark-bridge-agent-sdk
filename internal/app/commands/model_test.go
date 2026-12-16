package commands

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	appsession "github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/session"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/domain/access"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/domain/permissions"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/domain/profile"
)

func TestModelCommandFollowsCurrentSession(t *testing.T) {
	for _, kind := range []profile.AgentKind{profile.AgentCodex, profile.AgentClaude} {
		t.Run(string(kind), func(t *testing.T) {
			cfg, cap, cwd := commandTestConfig(t, kind, permissions.AccessReadOnly)
			cfg.Access.AllowedUsers = []string{"ou-user"}
			cfg.Access.Admins = nil
			catalog := appsession.NewCatalog("")
			service := New(Options{ProfileConfig: cfg, Capability: cap, SessionCatalog: catalog, Sessions: appsession.NewStore("")})
			identity := identityForTest(t, cfg, cap, "scope-1", cwd)
			command := func(text, want string) Response {
				t.Helper()
				resp, err := service.Handle(context.Background(), commandRequest(text, "scope-1", cwd, ChatModeP2P))
				if err != nil || !resp.Handled || !strings.Contains(resp.Markdown, want) {
					t.Fatalf("%s = %#v, %v, want %q", text, resp, err, want)
				}
				return resp
			}
			command("/help", "/model")
			command("/model", "CLI 默认模型")
			command("/model provider/model:latest", "provider/model:latest")
			if _, active := catalog.ActiveFor(identity); active {
				t.Fatal("choosing a model created a resumable session")
			}
			command("/reset", "新会话")
			command("/model", "CLI 默认模型")
			command("/model sonnet[1m]", "sonnet[1m]")
			input := appsession.UpsertCatalogInput{CatalogIdentity: identity}
			target := resumeTarget{}
			if kind == profile.AgentCodex {
				input.ThreadID, target.threadID = "thread-1", "thread-2"
			} else {
				input.SessionID, target.sessionID = "session-1", "session-2"
			}
			if _, err := catalog.UpsertActive(input); err != nil {
				t.Fatal(err)
			}
			command("/model", "sonnet[1m]")
			command("/model gpt-5.2", "gpt-5.2")
			command("/model --help", "格式无效")
			command("/model two models", "格式无效")
			denied := commandRequest("/model other", "scope-1", cwd, ChatModeP2P)
			denied.Access = access.Decision{Reason: access.ReasonDeniedUser}
			if resp, err := service.Handle(context.Background(), denied); err != nil || !strings.Contains(resp.Markdown, "无权") {
				t.Fatalf("denied = %#v, %v", resp, err)
			}
			status := command("/status", "gpt-5.2").Status
			if status == nil || status.Model != "gpt-5.2" {
				t.Fatalf("status = %#v", status)
			}
			command("/model default", "CLI 默认模型")
			if entry, ok := catalog.ActiveFor(identity); !ok || entry.Model != "" || entry.ThreadID != input.ThreadID || entry.SessionID != input.SessionID {
				t.Fatalf("reset changed session: %#v", entry)
			}
			command("/model custom", "custom")
			token := service.opts.ResumeStore.Issue(identity, target)
			command("/resume use "+token, resumeAppliedReply)
			command("/model", "CLI 默认模型")
			command("/model custom", "custom")
			command("/new", "新会话")
			command("/model", "CLI 默认模型")
		})
	}
}

func TestModelCommandReportsPersistenceFailure(t *testing.T) {
	cfg, cap, cwd := commandTestConfig(t, profile.AgentCodex, permissions.AccessReadOnly)
	catalog := appsession.NewCatalog(t.TempDir())
	service := New(Options{ProfileConfig: cfg, Capability: cap, SessionCatalog: catalog, RuntimeControls: ownerControls()})
	resp, err := service.Handle(context.Background(), commandRequest("/model custom", "scope-1", cwd, ChatModeP2P))
	if err != nil || !strings.Contains(resp.Markdown, "失败") || len(catalog.Entries()) != 0 {
		t.Fatalf("failed save = %#v, %v, entries = %#v", resp, err, catalog.Entries())
	}
}

func TestModelSurvivesFailedSessionChange(t *testing.T) {
	for _, action := range []string{"/reset", "/new", "/resume use"} {
		t.Run(action, func(t *testing.T) {
			cfg, cap, cwd := commandTestConfig(t, profile.AgentCodex, permissions.AccessReadOnly)
			path := filepath.Join(t.TempDir(), "catalog.json")
			catalog := appsession.NewCatalog(path)
			identity := identityForTest(t, cfg, cap, "scope-1", cwd)
			service := New(Options{ProfileConfig: cfg, Capability: cap, SessionCatalog: catalog, RuntimeControls: ownerControls()})
			if action != "/reset" {
				if _, err := catalog.UpsertActive(appsession.UpsertCatalogInput{CatalogIdentity: identity, ThreadID: "current"}); err != nil {
					t.Fatal(err)
				}
			}
			if err := catalog.SetModel(identity, "custom"); err != nil {
				t.Fatal(err)
			}
			before := catalog.CurrentFor(identity)
			if err := os.Rename(path, path+".saved"); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
			text := action
			if action == "/resume use" {
				text += " " + service.opts.ResumeStore.Issue(identity, resumeTarget{threadID: "other"})
			}
			resp, err := service.Handle(context.Background(), commandRequest(text, "scope-1", cwd, ChatModeP2P))
			if got := catalog.CurrentFor(identity); got != before {
				t.Fatalf("failed %s changed model %q to %q and thread %q to %q", action, before.Model, got.Model, before.ThreadID, got.ThreadID)
			}
			if err != nil || !resp.Handled || !strings.Contains(resp.Markdown, "失败") {
				t.Fatalf("failed %s = %#v, %v", action, resp, err)
			}
		})
	}
}
