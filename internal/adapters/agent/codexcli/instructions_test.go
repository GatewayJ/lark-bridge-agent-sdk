package codexcli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	agentport "github.com/GatewayJ/lark-bridge-agent-sdk/internal/ports/agent"
)

func TestReadDeveloperInstructionsPreservesEffectiveConfig(t *testing.T) {
	var requests bytes.Buffer
	existing := "User rules\nwith quotes \"quoted\" and Unicode 规则"
	response, _ := json.Marshal(map[string]any{"id": 2, "result": map[string]any{"config": map[string]any{"developer_instructions": existing}}})
	got, err := readDeveloperInstructions(&requests, strings.NewReader("{\"id\":1,\"result\":{}}\n"+string(response)+"\n"), "/project")
	if err != nil || got != existing {
		t.Fatalf("instructions changed: %q %v", got, err)
	}
	if !strings.Contains(requests.String(), `"cwd":"/project"`) || !strings.Contains(requests.String(), `"includeLayers":false`) {
		t.Fatal("did not request effective project config")
	}
	for _, response := range []string{`{"id":2,"result":{}}`, `{"id":2,"error":{"message":"unsupported"}}`, `{"id":2,"result":{"config":{"developer_instructions":12}}}`} {
		if _, err := readDeveloperInstructions(&bytes.Buffer{}, strings.NewReader("{\"id\":1,\"result\":{}}\n"+response+"\n"), "/project"); err == nil {
			t.Fatal("invalid config accepted")
		}
	}
}

func TestAdapterUsesNativeInstructionsAndPreservesUserConfigOnResume(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake CLI")
	}
	root := t.TempDir()
	binary := filepath.Join(root, "codex")
	script := `#!/bin/sh
if [ "$1" = "app-server" ]; then
  IFS= read -r request
  printf '%s\n' '{"id":1,"result":{}}'
  IFS= read -r initialized
  IFS= read -r request
  printf '%s\n' '{"id":2,"result":{"config":{"developer_instructions":"USER_RULES"}}}'
  exit 0
fi
printf '%s\n' "$@" > args.txt
cat > prompt.txt
printf '%s\n' '{"type":"thread.started","thread_id":"same-thread"}' '{"type":"turn.completed"}'
`
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	for _, thread := range []string{"", "same-thread"} {
		adapter := New(Options{Binary: binary, ProfileStateDir: root})
		run, err := adapter.Run(context.Background(), agentport.AgentRunOptions{CWD: root, ThreadID: thread, Prompt: "USER_MESSAGE"})
		if err != nil {
			t.Fatal(err)
		}
		_ = collectEvents(t, run)
		if got := readFile(t, filepath.Join(root, "prompt.txt")); got != "USER_MESSAGE" {
			t.Fatal("bridge rules were inserted into user history")
		}
		args := readFile(t, filepath.Join(root, "args.txt"))
		if !strings.Contains(args, "developer_instructions=") || strings.Count(args, "USER_RULES") != 1 || strings.Count(args, "# lark-channel-bridge") != 1 {
			t.Fatal("native instructions missing or duplicated")
		}
		if thread != "" && !strings.Contains(args, "resume\n--json\n") {
			t.Fatal("thread resume was lost")
		}
	}
}

func TestDeveloperInstructionsCancellation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake CLI")
	}
	root := t.TempDir()
	binary := filepath.Join(root, "codex")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nsleep 30 &\nwait\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := New(Options{Binary: binary}).developerInstructions(ctx, root, os.Environ())
	if err == nil || ctx.Err() == nil {
		t.Fatal("query ignored cancellation")
	}
}
