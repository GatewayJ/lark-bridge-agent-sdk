package codexcli

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	agentport "github.com/GatewayJ/lark-bridge-agent-sdk/internal/ports/agent"
)

type nativeRequest struct {
	model, input string
	at           time.Time
}

type nativeFixture struct {
	mu                       sync.Mutex
	requests                 []nativeRequest
	compactions              int
	hold                     chan struct{}
	root, config, configPath string
	newAdapter               func() *Adapter
}

// Use an isolated CODEX_HOME and local Responses endpoint. No model service is contacted.
func newNativeFixture(t *testing.T) *nativeFixture {
	binary := os.Getenv("LARK_BRIDGE_TEST_CODEX")
	if binary == "" {
		t.Skip("set LARK_BRIDGE_TEST_CODEX to test an installed CLI")
	}
	f := &nativeFixture{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		at := time.Now()
		body, err := io.ReadAll(r.Body)
		if err != nil || !json.Valid(body) {
			http.Error(w, "invalid JSON", 400)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/compact") {
			f.mu.Lock()
			f.compactions++
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"SUMMARY_KEEP"}]}]}`)
			return
		}
		var request struct {
			Input json.RawMessage `json:"input"`
			Model string          `json:"model"`
		}
		if json.Unmarshal(body, &request) != nil {
			http.Error(w, "invalid input", 400)
			return
		}
		f.mu.Lock()
		f.requests = append(f.requests, nativeRequest{request.Model, string(request.Input), at})
		id := len(f.requests)
		hold := f.hold
		f.mu.Unlock()
		if hold != nil && strings.Contains(string(request.Input), "WAIT_FOR_STOP") {
			w.Header().Set("Content-Type", "text/event-stream")
			w.(http.Flusher).Flush()
			select {
			case hold <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
			case <-time.After(20 * time.Second):
			}
			return
		}
		item := map[string]any{"id": fmt.Sprintf("msg_%d", id), "type": "message", "status": "completed", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "SUMMARY_KEEP", "annotations": []any{}}}}
		response := map[string]any{"id": fmt.Sprintf("resp_%d", id), "object": "response", "status": "completed", "output": []any{item}, "usage": map[string]any{"input_tokens": 100, "output_tokens": 1, "total_tokens": 101}}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range []map[string]any{
			{"type": "response.created", "response": map[string]any{"id": response["id"], "status": "in_progress", "output": []any{}}},
			{"type": "response.output_item.added", "output_index": 0, "item": map[string]any{"id": item["id"], "type": "message", "role": "assistant", "status": "in_progress", "content": []any{}}},
			{"type": "response.content_part.added", "item_id": item["id"], "output_index": 0, "content_index": 0, "part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}}},
			{"type": "response.output_text.delta", "item_id": item["id"], "output_index": 0, "content_index": 0, "delta": "SUMMARY_KEEP"},
			{"type": "response.output_item.done", "output_index": 0, "item": item},
			{"type": "response.completed", "response": response},
		} {
			raw, _ := json.Marshal(event)
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event["type"], raw)
		}
	}))
	t.Cleanup(server.Close)
	root := t.TempDir()
	home := filepath.Join(root, "home")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf("model = \"gpt-5.2\"\nmodel_provider = \"bridge_test\"\ndeveloper_instructions = \"PRESERVE_USER_RULE\"\n[features]\nplugins = false\napps = false\n[model_providers.bridge_test]\nname = \"Bridge test\"\nbase_url = %q\nwire_api = \"responses\"\nrequires_openai_auth = false\n", server.URL+"/v1")
	configPath := filepath.Join(home, "config.toml")
	if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	newAdapter := func() *Adapter {
		return New(Options{Binary: binary, ProfileStateDir: filepath.Join(root, "profile"), CodexHome: home, AdditionalEnv: map[string]string{"NO_PROXY": "127.0.0.1,localhost", "no_proxy": "127.0.0.1,localhost"}})
	}
	f.root, f.config, f.configPath, f.newAdapter = root, config, configPath, newAdapter
	return f
}

func collectNative(t *testing.T, ctx context.Context, run agentport.AgentRun, label string) []agentport.AgentEvent {
	t.Helper()
	var events []agentport.AgentEvent
	for {
		select {
		case event, ok := <-run.Events():
			if !ok {
				if exited, err := run.WaitForExit(ctx); !exited || err != nil {
					t.Fatalf("%s exit: %v", label, err)
				}
				return events
			}
			events = append(events, event)
		case <-ctx.Done():
			t.Fatalf("%s timed out: %v", label, events)
		}
	}
}

func TestNativeCodexPromptContext(t *testing.T) {
	f := newNativeFixture(t)
	adapter := f.newAdapter()
	thread := ""
	for i := 0; i < 20; i++ {
		if i == 10 {
			adapter = f.newAdapter()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		model := ""
		if i < 5 || i >= 10 {
			model = "gpt-5.1"
		}
		run, err := adapter.Run(ctx, agentport.AgentRunOptions{RunID: fmt.Sprint(i), CWD: f.root, ThreadID: thread, Prompt: fmt.Sprintf("USER_TURN_%d", i), Sandbox: "read-only", Model: model})
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = run.Stop(context.Background()) })
		if process, ok := run.(*processRun); ok {
			t.Cleanup(func() {
				if t.Failed() {
					t.Logf("CLI stderr: %s", process.stderrDetail())
				}
			})
		}
		for _, event := range collectNative(t, ctx, run, fmt.Sprintf("turn %d", i)) {
			if event.Type == agentport.EventError {
				t.Fatalf("turn %d: %v", i, valueOrEmpty(event.Message))
			}
			if event.ThreadID != nil {
				if thread != "" && thread != *event.ThreadID {
					t.Fatalf("turn %d changed the thread ID", i)
				}
				thread = *event.ThreadID
			}
		}
		cancel()
		if thread == "" {
			t.Fatal("missing thread ID")
		}
		f.mu.Lock()
		gotModel := f.requests[len(f.requests)-1].model
		f.mu.Unlock()
		if want := cmp.Or(model, "gpt-5.2"); gotModel != want {
			t.Fatalf("turn %d used model %q, want %q", i, gotModel, want)
		}
		if i == 4 {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			compaction, err := adapter.Compact(ctx, agentport.AgentRunOptions{RunID: "compact", CWD: f.root, ThreadID: thread, Sandbox: "read-only", Model: model})
			if err != nil {
				cancel()
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = compaction.Stop(context.Background()) })
			for _, event := range collectNative(t, ctx, compaction, "compaction") {
				if event.Type == agentport.EventError {
					t.Fatalf("compaction: %s", valueOrEmpty(event.Message))
				}
			}
			cancel()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) < 20 {
		t.Fatalf("missing model requests: %d", len(f.requests))
	}
	for index, request := range f.requests {
		input := request.input
		if strings.Count(input, "# lark-channel-bridge") != 1 || strings.Count(input, "PRESERVE_USER_RULE") != 1 {
			t.Fatalf("request %d duplicated or lost instructions", index)
		}
	}
	if got := readFile(t, f.configPath); got != f.config {
		t.Fatal("user configuration was changed")
	}
	t.Logf("validated %d model requests, %d remote compactions, process restart and preserved user instructions", len(f.requests), f.compactions)
}

func valueOrEmpty(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
