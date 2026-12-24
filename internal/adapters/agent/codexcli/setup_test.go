package codexcli

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	agentport "github.com/GatewayJ/lark-bridge-agent-sdk/internal/ports/agent"
)

type setupLog struct {
	mu      sync.Mutex
	entries []map[string]any
}

func (l *setupLog) Warn(event string, fields map[string]any) { l.Info(event, fields) }
func (l *setupLog) Info(event string, fields map[string]any) {
	if !strings.HasPrefix(event, "codex.setup.") {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, fields)
}
func (l *setupLog) find(stage string, attempt int) map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, entry := range l.entries {
		if entry["stage"] == stage && entry["attempt"] == attempt {
			return entry
		}
	}
	return nil
}
func TestSetupDeadlineNamesStageAndDoesNotStartTurn(t *testing.T) {
	if New(Options{}).setupTimeout != 120*time.Second || New(Options{SetupTimeout: time.Minute}).setupTimeout != time.Minute {
		t.Fatal("setup budget")
	}
	a := newTestResident(t, "slow-setup")
	a.setupTimeout = 180 * time.Millisecond
	log := &setupLog{}
	a.SetLogger(log)
	events := collectEvents(t, runResident(t, a, agentport.AgentRunOptions{RunID: "r", Prompt: "private", ThreadID: "slow"}))
	if len(events) != 1 || events[0].Type != agentport.EventError || !strings.Contains(valueOrEmpty(events[0].Message), "thread/resume") || !strings.Contains(valueOrEmpty(events[0].Message), "超时") {
		t.Fatalf("events=%+v", events)
	}
	entry := log.find("thread/resume", 1)
	if entry["timeout"] != true || entry["cause"] != "timeout" || entry["runId"] != "r" || entry["durationMs"] == nil || entry["requestId"] == nil || log.find("config/read", 1) == nil || log.find("connection", 1) == nil {
		t.Fatalf("missing stage data: %v", entry)
	}
	if len(peerStatus(t, a).Turns) != 0 {
		t.Fatal("turn submitted")
	}
}

func TestSetupReconnectsBeforeTurn(t *testing.T) {
	a := newTestResident(t, "crash-once")
	log := &setupLog{}
	a.SetLogger(log)
	events := collectEvents(t, runResident(t, a, agentport.AgentRunOptions{RunID: "r", Prompt: "back", Model: "catalog-default"}))
	if len(events) != 4 || events[3].Type != agentport.EventDone || log.find("thread/start", 2) == nil || log.find("model/list", 2)["rpcAttempt"] != 1 || len(peerStatus(t, a).Turns) != 1 {
		t.Fatalf("unexpected recovery: %+v", events)
	}
}

func TestModelListSurvivesConfigReadTimeout(t *testing.T) {
	t.Parallel()
	a := newTestResident(t, "config-unavailable")
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	catalog := a.Models(ctx, a.profileStateDir)
	if ctx.Err() != nil || catalog.DefaultModel != "catalog-default" || len(catalog.Models) != 2 {
		t.Fatalf("model lookup lost its deadline: %v %+v", ctx.Err(), catalog)
	}
}

func TestSetupLogsConfigAttemptsWithinConnection(t *testing.T) {
	t.Parallel()
	a := newTestResident(t, "config-retry")
	log := &setupLog{}
	a.SetLogger(log)
	events := collectEvents(t, runResident(t, a, agentport.AgentRunOptions{RunID: "r", Prompt: "test"}))
	if len(events) == 0 || events[len(events)-1].Type != agentport.EventDone {
		t.Fatalf("unexpected events: %+v", events)
	}
	log.mu.Lock()
	defer log.mu.Unlock()
	var reads []map[string]any
	for _, entry := range log.entries {
		if entry["stage"] == "config/read" {
			reads = append(reads, entry)
		}
	}
	if len(reads) != 2 || reads[0]["attempt"] != 1 || reads[1]["attempt"] != 1 ||
		reads[0]["rpcAttempt"] != 1 || reads[1]["rpcAttempt"] != 2 || reads[0]["timeout"] != true ||
		reads[1]["cause"] != nil || reads[0]["requestId"] == reads[1]["requestId"] {
		t.Fatalf("config/read logs: %+v", reads)
	}
}
