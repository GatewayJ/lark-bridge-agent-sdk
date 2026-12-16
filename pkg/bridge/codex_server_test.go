package bridge

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestBridgeCodexServerLifecycleAndHistory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake CLI")
	}
	root := t.TempDir()
	log := filepath.Join(root, "lifecycle")
	binary := filepath.Join(root, "codex")
	script := `#!/bin/sh
[ "$1" = "app-server" ] || exit 1
echo started >> "$LOGFILE"
while IFS= read -r request; do
  case "$request" in
    *'"method":"initialize"'*) result='{}';;
    *'"method":"initialized"'*) continue;;
    *'"method":"thread/list"'*) result='{"data":[{"id":"active","cwd":"/work"}]}';;
    *'"method":"account/rateLimits/read"'*) result='{"rateLimits":{"primary":{"usedPercent":15}}}';;
    *) exit 3;;
  esac
  id=$(printf '%s' "$request" | sed -E 's/.*"id":([0-9]+).*/\1/')
  printf '{"id":%s,"result":%s}\n' "$id" "$result"
done
echo stopped >> "$LOGFILE"
`
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	b, err := New(Options{Home: root, Profile: "work", CodexClient: &CodexClientOptions{Binary: binary, DefaultWorkingDir: root, AdditionalEnv: map[string]string{"LOGFILE": log}}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	defer b.Shutdown(ctx)
	for i := 0; i < 2; i++ {
		if err := b.Start(ctx); err != nil {
			t.Fatal(err)
		}
		c := b.client
		entries, err := c.ListCodexThreads(ctx, CodexHistoryOptions{Limit: 1})
		if err != nil || len(entries) != 1 || entries[0].ThreadID != "active" {
			t.Fatalf("history %+v, %v", entries, err)
		}
		usage, err := c.codexHistoryProvider(c.profile).Usage(ctx, c.codexHistoryListOptions(CodexHistoryOptions{}, c.profile))
		if err != nil || !strings.Contains(usage, "15%") {
			t.Fatalf("usage %q, %v", usage, err)
		}
		other := c.profile
		cfg := *other.Codex
		cfg.BinaryPath = filepath.Join(root, "missing")
		other.Codex = &cfg
		if _, err := c.ListCodexThreadsWithProfile(ctx, CodexHistoryOptions{}, other); err == nil {
			t.Fatal("used current profile for foreign history")
		}
		if err := b.Shutdown(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if data, err := os.ReadFile(log); err != nil || string(data) != "started\nstopped\nstarted\nstopped\n" {
		t.Fatalf("server lifecycle %q %v", data, err)
	}
}

func TestCodexSandboxIsFixed(t *testing.T) {
	client, err := NewCodexClient(CodexClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if client.profile.Permissions.DefaultAccess != "full" || client.profile.Permissions.MaxAccess != "full" {
		t.Fatalf("wrong sandbox defaults: %+v", client.profile.Permissions)
	}
	for _, mode := range []AccessMode{AccessReadOnly, AccessWorkspace} {
		for _, options := range []CodexClientOptions{{DefaultAccess: mode}, {MaxAccess: mode}} {
			if _, err := NewCodexClient(options); !errors.Is(err, errCodexSandbox) {
				t.Fatalf("accepted sandbox change: %v", err)
			}
		}
	}
	cfg := client.profile
	cfg.Permissions.DefaultAccess = "workspace"
	ctx := context.Background()
	if _, err := client.RunWithProfile(ctx, RunInput{ScopeID: "scope"}, cfg); !errors.Is(err, errCodexSandbox) {
		t.Fatalf("run override: %v", err)
	}
	defer client.ReleaseCommandState()
	if _, err := client.HandleCommandWithProfile(ctx, CommandRequest{Command: "compact"}, CommandOptions{}, cfg); !errors.Is(err, errCodexSandbox) {
		t.Fatalf("command override: %v", err)
	}
	opts := BootstrapProfileOptions{RootDir: t.TempDir(), AppID: "cli_test", AppSecret: PlainSecret("test"), Permissions: ConfigPermissionConfig{DefaultAccess: AccessWorkspace}}
	if _, err := BootstrapProfileConfig(opts); !errors.Is(err, errCodexSandbox) {
		t.Fatalf("bootstrap override: %v", err)
	}
	root := ConfigRoot{Profiles: map[string]ConfigProfile{"bot": {AgentKind: ConfigAgentCodex, Permissions: ConfigPermissionConfig{MaxAccess: AccessWorkspace}}}}
	if err := SaveConfig(filepath.Join(t.TempDir(), "config.json"), root); !errors.Is(err, errCodexSandbox) {
		t.Fatalf("saved override: %v", err)
	}
}
