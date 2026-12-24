package codexcli

import (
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
	events := collectEvents(t, runResident(t, a, agentport.AgentRunOptions{RunID: "r", Prompt: "back"}))
	if len(events) != 4 || events[3].Type != agentport.EventDone || log.find("thread/start", 2) == nil || len(peerStatus(t, a).Turns) != 1 {
		t.Fatalf("unexpected recovery: %+v", events)
	}
}
