package codexcli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	agentport "github.com/GatewayJ/lark-bridge-agent-sdk/internal/ports/agent"
)

// Compare the two real adapter paths on matched histories, alternating order.
// The provider reports synthetic usage. Compare actual inputs, never infer
// token savings from those counters or enforce machine-specific time limits.
func TestNativeCodexResident(t *testing.T) {
	f := newNativeFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()
	client := [2]*Adapter{f.newAdapter(), f.newAdapter()}
	started := time.Now()
	if err := client[1].StartServer(ctx); err != nil {
		t.Fatal(err)
	}
	defer client[1].ShutdownServer(context.Background())
	t.Logf("initialize=%v", time.Since(started))
	var threads [2]string
	var defaultModel string
	for i := 0; i < 11; i++ {
		model := ""
		if i >= 3 && i < 6 {
			model = "gpt-5.1"
		}
		var pair [2]nativeRequest
		for j := 0; j < 2; j++ {
			k := (i + j) % 2
			label := []string{"exec", "resident"}[k]
			f.mu.Lock()
			index := len(f.requests)
			f.mu.Unlock()
			opts := agentport.AgentRunOptions{RunID: fmt.Sprint(i), CWD: f.root, ThreadID: threads[k], Sandbox: "danger-full-access", Model: model, Prompt: fmt.Sprintf("USER_TURN_%02d", i)}
			start := time.Now()
			run, err := client[k].Run(ctx, opts)
			if err != nil {
				t.Fatal(err)
			}
			events := collectNative(t, ctx, run, label)
			elapsed := time.Since(start)
			var final, done bool
			for _, e := range events {
				if e.Type == agentport.EventError {
					t.Fatalf("%s turn %d: %s", label, i, valueOrEmpty(e.Message))
				}
				if e.ThreadID != nil {
					if threads[k] != "" && threads[k] != *e.ThreadID {
						t.Fatal("thread changed")
					}
					threads[k] = *e.ThreadID
				}
				if e.Type == agentport.EventText && e.Phase == agentport.TextFinalAnswer && valueOrEmpty(e.Delta) == "SUMMARY_KEEP" {
					final = true
				}
				if e.Type == agentport.EventDone && e.TerminationReason == agentport.TerminationNormal {
					done = true
				}
			}
			if threads[k] == "" || !final || !done {
				t.Fatalf("%s turn %d missing thread, answer or completion", label, i)
			}
			f.mu.Lock()
			count := len(f.requests) - index
			if count == 1 {
				pair[k] = f.requests[index]
			}
			f.mu.Unlock()
			if count != 1 {
				t.Fatalf("%s turn %d: got %d model requests", label, i, count)
			}
			req := pair[k]
			if i == 0 && k == 0 {
				defaultModel = req.model
			}
			want := model
			if want == "" {
				want = defaultModel
			}
			if req.model == "" || req.model != want || strings.Count(req.input, "USER_TURN_") != i+1 || strings.Count(req.input, "# lark-channel-bridge") != 1 || strings.Count(req.input, "PRESERVE_USER_RULE") != 1 {
				t.Fatalf("%s turn %d: wrong model (%q vs %q), instructions or history", label, i, req.model, want)
			}
			t.Logf("%s turn=%d provider=%.2fms done=%.2fms input=%d", label, i, float64(req.at.Sub(start))/1e6, float64(elapsed)/1e6, len(req.input))
		}
		if nativeInput(t, pair[0].input) != nativeInput(t, pair[1].input) {
			t.Fatalf("turn %d: model inputs differ after removing generated IDs", i)
		}
		if threads[0] == threads[1] {
			t.Fatal("distinct sessions shared a thread")
		}
	}
	s, err := client[1].server().connection(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := killProcess(s.cmd.Process); err != nil {
		t.Fatal(err)
	}
	<-s.done
	opts := agentport.AgentRunOptions{CWD: f.root, ThreadID: threads[1], Sandbox: "danger-full-access", Prompt: "RESUME_AFTER_CRASH"}
	run, err := client[1].Run(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	checkNativeCompletion(t, ctx, run)
	f.mu.Lock()
	resumed := f.requests[len(f.requests)-1]
	f.mu.Unlock()
	if !strings.Contains(resumed.input, "RESUME_AFTER_CRASH") || !strings.Contains(resumed.input, "USER_TURN_10") || resumed.model != defaultModel {
		t.Fatal("resume lost history or model")
	}
	opts.Model = "gpt-5.1"
	run, err = client[1].Compact(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	checkNativeCompletion(t, ctx, run)
	f.mu.Lock()
	compaction := f.requests[len(f.requests)-1]
	f.mu.Unlock()
	if compaction.model != opts.Model {
		t.Fatalf("compact used %q, want %q", compaction.model, opts.Model)
	}
	opts.Model = ""
	opts.Prompt = "AFTER_COMPACT"
	run, err = client[1].Run(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	checkNativeCompletion(t, ctx, run)
	f.mu.Lock()
	defer f.mu.Unlock()
	last := f.requests[len(f.requests)-1]
	if last.model != defaultModel || !strings.Contains(last.input, "SUMMARY_KEEP") || !strings.Contains(last.input, "AFTER_COMPACT") {
		t.Fatal("missing compacted history or default model")
	}
}

func nativeInput(t *testing.T, input string) string {
	t.Helper()
	var items []map[string]any
	if err := json.Unmarshal([]byte(input), &items); err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		delete(item, "id")
	}
	value, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	return string(value)
}

func checkNativeCompletion(t *testing.T, ctx context.Context, run agentport.AgentRun) {
	t.Helper()
	for _, e := range collectNative(t, ctx, run, "resident") {
		if e.Type == agentport.EventError {
			t.Fatal(valueOrEmpty(e.Message))
		}
		if e.Type == agentport.EventDone && e.TerminationReason == agentport.TerminationNormal {
			return
		}
	}
	t.Fatal("expected completion")
}

func TestNativeCodexResidentInterrupt(t *testing.T) {
	f := newNativeFixture(t)
	hold := make(chan struct{}, 1)
	f.mu.Lock()
	f.hold = hold
	f.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	a := f.newAdapter()
	if err := a.StartServer(ctx); err != nil {
		t.Fatal(err)
	}
	defer a.ShutdownServer(context.Background())
	s, err := a.server().connection(ctx)
	if err != nil {
		t.Fatal(err)
	}
	opts := agentport.AgentRunOptions{CWD: f.root, Sandbox: "danger-full-access", Prompt: "WAIT_FOR_STOP"}
	held, err := a.Run(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-hold:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	opts.Prompt = "INDEPENDENT"
	other, err := a.Run(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := held.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	events := collectNative(t, ctx, held, "interrupt")
	if len(events) == 0 || events[len(events)-1].TerminationReason != agentport.TerminationInterrupted {
		t.Fatal("missing interrupted status")
	}
	checkNativeCompletion(t, ctx, other)
	after, err := a.server().connection(ctx)
	if err != nil || s != after {
		t.Fatal("interrupt replaced the shared server")
	}
}
