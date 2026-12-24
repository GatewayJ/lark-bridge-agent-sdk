package codexcli

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	agentport "github.com/GatewayJ/lark-bridge-agent-sdk/internal/ports/agent"
)

// TestServerPeer runs in a child test binary with real stdio and process exit.
// It deliberately interleaves notifications, acknowledgements and RPC replies.
func TestServerPeer(t *testing.T) {
	if os.Getenv("BRIDGE_TEST_PEER") == "" {
		t.Skip("subprocess only")
	}
	defer os.Exit(0)
	out := json.NewEncoder(os.Stdout)
	input := bufio.NewScanner(os.Stdin)
	input.Buffer(make([]byte, 1024), maxScannerToken)
	counter := 0
	turns := map[string]string{}
	profile := os.Getenv("LARK_CHANNEL_PROFILE")
	var blockedID, configReads int
	for input.Scan() {
		var req struct {
			ID     int
			Method string
			Params struct {
				ThreadID, TurnID, Model, Effort, CWD, DeveloperInstructions, Sandbox, ApprovalPolicy string
				SandboxPolicy                                                                        struct{ Type string }
				Input                                                                                []struct{ Text, Type, Path string }
			}
		}
		if json.Unmarshal(input.Bytes(), &req) != nil {
			os.Exit(3)
		}
		reply := func(result any) { _ = out.Encode(map[string]any{"id": req.ID, "result": result}) }
		p := req.Params
		thread := p.ThreadID
		notify := func(method string, body map[string]any) {
			body["threadId"] = thread
			_ = out.Encode(map[string]any{"method": method, "params": body})
		}
		end := func(turn, status string) {
			notify("turn/completed", map[string]any{"turn": map[string]string{"id": turn, "status": status}})
		}
		switch req.Method {
		case "initialize":
			reply(map[string]string{"userAgent": "bridge-test"})
			notify("mcpServer/startupStatus/updated", map[string]any{"error": "optional server failed"})
		case "initialized":
		case "model/list":
			reply(map[string]any{"data": []any{map[string]any{"model": "not-default", "isDefault": false}, map[string]any{
				"model": "catalog-default", "isDefault": true, "defaultReasoningEffort": "medium",
				"supportedReasoningEfforts": []map[string]string{{"reasoningEffort": "medium"}, {"reasoningEffort": "ultra"}},
			}}})
		case "config/read":
			configReads++
			if profile == "config-unavailable" || profile == "config-retry" && configReads == 1 {
				continue
			}
			if profile == "no-default" {
				reply(map[string]any{"config": map[string]string{"developer_instructions": "user-rule"}})
				continue
			}
			reply(map[string]any{"config": map[string]string{"model": "profile-default", "developer_instructions": "user-rule"}})
		case "thread/start", "thread/resume":
			if profile == "slow-setup" {
				continue
			}
			if profile == "crash-once" {
				marker := filepath.Join(p.CWD, "first-setup")
				if _, err := os.Stat(marker); os.IsNotExist(err) {
					if os.WriteFile(marker, []byte("1"), 0600) != nil {
						os.Exit(12)
					}
					os.Exit(11)
				}
			}
			if p.ApprovalPolicy != "never" || p.Sandbox != "danger-full-access" || p.CWD == "" || !strings.HasPrefix(p.DeveloperInstructions, "user-rule\n\n# lark-channel-bridge") {
				os.Exit(4)
			}
			if req.Method == "thread/start" {
				counter++
				thread = fmt.Sprintf("thread-%d", counter)
			}
			if thread == "unexpected" {
				thread = "wrong"
			}
			if profile == "no-default" && req.Method == "thread/resume" && p.Model == "" {
				os.Exit(10)
			}
			sandbox := "dangerFullAccess"
			if thread == "restricted" {
				sandbox = "readOnly"
			}
			reply(map[string]any{"thread": map[string]string{"id": thread}, "model": p.Model, "sandbox": map[string]string{"type": sandbox}})
		case "thread/unsubscribe":
			reply(map[string]string{"status": "unsubscribed"})
			notify("thread/closed", map[string]any{})
		case "thread/list":
			reply(map[string]any{"pid": os.Getpid(), "profile": os.Getenv("LARK_CHANNEL_PROFILE"), "home": os.Getenv("CODEX_HOME"), "turns": turns, "blocked": blockedID != 0})
		case "account/rateLimits/read":
			reply(map[string]any{"status": "ok"})
			if blockedID != 0 {
				_ = out.Encode(map[string]any{"id": blockedID, "result": map[string]string{"status": "released"}})
				blockedID = 0
			}
		case "test/block":
			blockedID = req.ID
		case "thread/compact/start", "turn/start":
			counter++
			turn := fmt.Sprintf("turn-%d", counter)
			turns[thread] = turn
			notify("turn/started", map[string]any{"turn": map[string]any{"id": turn, "status": "inProgress"}})
			end("stale", "failed")
			if req.Method == "thread/compact/start" {
				if thread == "compact-wait" {
					reply(map[string]any{})
					continue
				}
				notify("item/completed", map[string]any{"turnId": turn, "item": map[string]string{"type": "contextCompaction"}})
				end(turn, "completed")
				reply(map[string]any{})
				continue
			}
			if len(p.Input) == 0 || p.Input[0].Type != "text" || p.SandboxPolicy.Type != "dangerFullAccess" || p.ApprovalPolicy != "never" {
				os.Exit(5)
			}
			text := p.Input[0].Text
			if strings.HasPrefix(text, "expect-effort-") && text != "expect-effort-"+p.Effort {
				os.Exit(21)
			}
			if text == "stall" {
				continue
			}
			if text == "crash" {
				os.Exit(6)
			}
			if text == "image" && (len(p.Input) != 2 || p.Input[1].Type != "localImage" || p.Input[1].Path != "/image.png") {
				os.Exit(7)
			}
			if text == "reject" {
				_ = out.Encode(map[string]any{"id": req.ID, "error": "rejected"})
				continue
			}
			if text == "hold" {
				reply(map[string]any{"turn": map[string]string{"id": turn}})
				notify("item/completed", map[string]any{"turnId": turn, "item": map[string]string{"type": "agentMessage", "text": "ready", "phase": "commentary"}})
				continue
			}
			notify("error", map[string]any{"turnId": turn, "willRetry": true, "error": "retrying"})
			notify("item/completed", map[string]any{"turnId": "stale", "item": map[string]string{"type": "agentMessage", "text": "wrong turn"}})
			if text == "tools" {
				notify("item/started", map[string]any{"turnId": turn, "item": map[string]any{"type": "commandExecution", "id": "cmd", "command": "echo test"}})
				notify("item/completed", map[string]any{"turnId": turn, "item": map[string]any{"type": "commandExecution", "id": "cmd", "exitCode": 1, "aggregatedOutput": "test"}})
				notify("item/completed", map[string]any{"turnId": turn, "item": map[string]any{"type": "agentMessage", "text": `<bridge_card>{"id":"card","card":{"title":"hello"}}</bridge_card>`}})
			}
			for _, n := range []int{30, 30, 35} {
				notify("thread/tokenUsage/updated", map[string]any{"turnId": turn, "tokenUsage": map[string]any{"total": map[string]int{"inputTokens": n}, "last": map[string]int{"inputTokens": 5, "outputTokens": 1, "cachedInputTokens": 2}}})
			}
			notify("item/completed", map[string]any{"turnId": turn, "item": map[string]string{"type": "agentMessage", "text": p.Model + " " + text, "phase": "final_answer"}})
			end(turn, "completed")
			reply(map[string]any{"turn": map[string]string{"id": turn}})
		case "turn/interrupt":
			if turns[thread] != p.TurnID || p.TurnID == "" {
				os.Exit(8)
			}
			delete(turns, thread)
			reply(map[string]any{})
			end(p.TurnID, "interrupted")
		default:
			os.Exit(9)
		}
	}
}

func newTestResident(t *testing.T, name string) *Adapter {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX launcher")
	}
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := writeRawExecutable(t, "codex", `[ "$1" = "app-server" ] || exit 1
exec "$BRIDGE_TEST_PEER" -test.run '^TestServerPeer$'`)
	inherit := false
	a := New(Options{Binary: script, ProfileStateDir: t.TempDir(), InheritCodexHome: &inherit, AdditionalEnv: map[string]string{"BRIDGE_TEST_PEER": bin, "LARK_CHANNEL_PROFILE": name}})
	if err := a.StartServer(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := a.ShutdownServer(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return a
}

type peerInfo struct {
	Blocked       bool
	PID           int
	Home, Profile string
	Turns         map[string]string
}

func peerStatus(t *testing.T, a *Adapter) peerInfo {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	raw, err := a.HistoryCall()(ctx, "thread/list", nil)
	var info peerInfo
	if err != nil || json.Unmarshal(raw, &info) != nil || info.PID <= 0 {
		t.Fatalf("query peer: %s %v", raw, err)
	}
	return info
}

func runResident(t *testing.T, a *Adapter, opts agentport.AgentRunOptions) agentport.AgentRun {
	t.Helper()
	opts.CWD = a.profileStateDir
	run, err := a.Run(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = run.Stop(context.Background()) })
	return run
}

func TestResidentModelsProfilesAndEvents(t *testing.T) {
	a, b := newTestResident(t, "one"), newTestResident(t, "two")
	one, two := peerStatus(t, a), peerStatus(t, b)
	if one.PID == two.PID || one.Profile != "one" || two.Profile != "two" || one.Home != filepath.Join(a.profileStateDir, "codex-home") || one.Home == two.Home {
		t.Fatalf("profile isolation: %+v %+v", one, two)
	}
	var thread string
	for i, prompt := range []string{"tools", "image", "reset"} {
		model := "override"
		if i == 2 {
			model = ""
		}
		opts := agentport.AgentRunOptions{Prompt: prompt, ThreadID: thread, Model: model}
		if i == 1 {
			opts.Images = []string{"/image.png"}
		}
		events := collectEvents(t, runResident(t, a, opts))
		if len(events) < 4 || events[0].ThreadID == nil {
			t.Fatalf("missing thread: %+v", events)
		}
		if i == 0 {
			thread = *events[0].ThreadID
			if len(events) != 7 || events[1].Type != agentport.EventToolUse || events[2].Type != agentport.EventToolResult || !*events[2].IsError || valueOrEmpty(events[2].Output) != "test" || events[3].Type != agentport.EventUserAction {
				t.Fatalf("tool/card events: %+v", events)
			}
		} else if *events[0].ThreadID != thread || len(events) != 4 {
			t.Fatalf("unexpected thread or extra events: %+v", events)
		}
		last := events[len(events)-3:]
		if model == "" {
			model = "profile-default"
		}
		if valueOrEmpty(last[0].Delta) != model+" "+prompt || last[0].Phase != agentport.TextFinalAnswer || last[1].Type != agentport.EventUsage || *last[1].InputTokens != 10 || *last[1].CachedInputTokens != 4 || last[2].TerminationReason != agentport.TerminationNormal {
			t.Fatalf("wrong reply/usage: %+v", last)
		}
	}
	if peerStatus(t, a).PID != one.PID {
		t.Fatal("normal turns restarted server")
	}
	if err := a.ShutdownServer(context.Background()); err != nil || peerStatus(t, b).PID != two.PID {
		t.Fatal("shutdown affected another profile")
	}
}

func TestResidentInterruptAndRecovery(t *testing.T) {
	a := newTestResident(t, "solo")
	before := peerStatus(t, a)
	held := runResident(t, a, agentport.AgentRunOptions{Prompt: "hold", ThreadID: "busy"})
	select {
	case <-time.After(5 * time.Second):
		t.Fatal("missing thread event")
	case <-held.Events():
	}
	select {
	case <-time.After(5 * time.Second):
		t.Fatal("missing ready event")
	case event := <-held.Events():
		if valueOrEmpty(event.Delta) != "ready" {
			t.Fatal("not ready")
		}
	}
	duplicate := collectEvents(t, runResident(t, a, agentport.AgentRunOptions{ThreadID: "busy", Prompt: "unexpected"}))
	if len(duplicate) != 1 || duplicate[0].Type != agentport.EventError {
		t.Fatal("duplicate thread accepted")
	}
	other := runResident(t, a, agentport.AgentRunOptions{ThreadID: "other", Prompt: "other"})
	if err := held.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if events := collectEvents(t, held); len(events) != 1 || events[0].TerminationReason != agentport.TerminationInterrupted {
		t.Fatalf("interrupt: %+v", events)
	}
	if events := collectEvents(t, other); len(events) != 4 || valueOrEmpty(events[1].Delta) != "profile-default other" {
		t.Fatalf("cross-thread events: %+v", events)
	}
	after := peerStatus(t, a)
	if after.PID != before.PID || after.Turns["busy"] != "" {
		t.Fatalf("wrong interrupt target: %+v", after)
	}
	for _, opts := range []agentport.AgentRunOptions{{ThreadID: "unexpected"}, {ThreadID: "restricted"}, {Prompt: "reject"}, {Prompt: "crash", ThreadID: "other"}} {
		events := collectEvents(t, runResident(t, a, opts))
		if len(events) == 0 || events[len(events)-1].Type != agentport.EventError {
			t.Fatalf("missing failure: %+v", events)
		}
	}
	if status := peerStatus(t, a); status.PID == before.PID || len(status.Turns) != 0 {
		t.Fatal("expected replacement without replay")
	}
	events := collectEvents(t, runResident(t, a, agentport.AgentRunOptions{Prompt: "back", ThreadID: "other"}))
	if len(events) != 4 || valueOrEmpty(events[0].ThreadID) != "other" || valueOrEmpty(events[1].Delta) != "profile-default back" {
		t.Fatalf("resume: %+v", events)
	}
}

func TestResidentCompactAndInterrupt(t *testing.T) {
	a := newTestResident(t, "compact")
	for _, id := range []string{"compact-ok", "compact-wait"} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		run, err := a.Compact(ctx, agentport.AgentRunOptions{CWD: a.profileStateDir, ThreadID: id})
		if err != nil {
			t.Fatal(err)
		}
		want := agentport.TerminationNormal
		if id == "compact-wait" {
			for peerStatus(t, a).Turns[id] == "" {
				if ctx.Err() != nil {
					t.Fatal(ctx.Err())
				}
				time.Sleep(10 * time.Millisecond)
			}
			if err := run.Stop(ctx); err != nil {
				t.Fatal(err)
			}
			want = agentport.TerminationInterrupted
		}
		if events := collectEvents(t, run); len(events) != 1 || events[0].TerminationReason != want {
			t.Fatalf("compact: %+v", events)
		}
	}
}

func TestResidentStopBeforeAckAndDefaultOnResume(t *testing.T) {
	a := newTestResident(t, "no-default")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	id := "delayed"
	run := runResident(t, a, agentport.AgentRunOptions{ThreadID: id, Model: "selected", Prompt: "stall"})
	for peerStatus(t, a).Turns[id] == "" {
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := run.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if events := collectEvents(t, run); len(events) != 2 || events[1].TerminationReason != agentport.TerminationInterrupted {
		t.Fatalf("missing interruption: %+v", events)
	}
	if peerStatus(t, a).Turns[id] != "" {
		t.Fatal("remote turn still active")
	}
	s, err := a.server().connection(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s.expireIdle(time.Now().Add(6 * time.Minute))
	events := collectEvents(t, runResident(t, a, agentport.AgentRunOptions{ThreadID: id, Prompt: "default"}))
	if len(events) != 4 || valueOrEmpty(events[1].Delta) != "catalog-default default" {
		t.Fatalf("wrong model on resume: %+v", events)
	}
}

func TestResidentRPCRepliesOutOfOrder(t *testing.T) {
	a := newTestResident(t, "history")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	call := a.HistoryCall()
	first := make(chan string, 1)
	go func() {
		raw, _ := call(ctx, "test/block", nil)
		first <- string(raw)
	}()
	for !peerStatus(t, a).Blocked {
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		time.Sleep(10 * time.Millisecond)
	}
	raw, err := call(ctx, "account/rateLimits/read", nil)
	if err != nil || !strings.Contains(string(raw), "ok") || !strings.Contains(<-first, "released") {
		t.Fatalf("mismatched replies: %s %v", raw, err)
	}
}

func TestResidentRejectsSandboxOverrides(t *testing.T) {
	a := newTestResident(t, "sandbox")
	opts := agentport.AgentRunOptions{ThreadID: "restricted", CWD: a.profileStateDir, Sandbox: "workspace-write"}
	if _, err := a.Run(context.Background(), opts); err == nil {
		t.Fatal("run accepted a sandbox override")
	}
	if _, err := a.Compact(context.Background(), opts); err == nil {
		t.Fatal("compact accepted a sandbox override")
	}
	opts.Sandbox = ""
	run, err := a.Compact(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	events := collectEvents(t, run)
	if len(events) != 1 || events[0].Type != agentport.EventError || !strings.Contains(valueOrEmpty(events[0].Message), "unexpected Codex sandbox") {
		t.Fatalf("accepted mismatched sandbox: %+v", events)
	}
	if len(peerStatus(t, a).Turns) != 0 {
		t.Fatal("sandbox mismatch dispatched a turn")
	}
}

func TestResidentModelPicker(t *testing.T) {
	for profile, want := range map[string]string{"one": "profile-default", "no-default": "catalog-default"} {
		a := newTestResident(t, profile)
		catalog := a.Models(context.Background(), t.TempDir())
		def, models := catalog.DefaultModel, catalog.Models
		if def != want || len(models) != 2 || models[0].Model != "not-default" || models[1].Model != "catalog-default" {
			t.Fatalf("models for %s = %q %v", profile, def, models)
		}
	}
}

func TestResidentEffortReset(t *testing.T) {
	a := newTestResident(t, "no-default")
	first := collectEvents(t, runResident(t, a, agentport.AgentRunOptions{Prompt: "expect-effort-ultra", Effort: "ultra"}))
	if len(first) < 2 || first[0].ThreadID == nil || first[len(first)-1].TerminationReason != agentport.TerminationNormal {
		t.Fatalf("override: %+v", first)
	}
	second := collectEvents(t, runResident(t, a, agentport.AgentRunOptions{Prompt: "expect-effort-medium", ThreadID: *first[0].ThreadID}))
	if len(second) < 2 || second[len(second)-1].TerminationReason != agentport.TerminationNormal {
		t.Fatalf("reset: %+v", second)
	}
}
