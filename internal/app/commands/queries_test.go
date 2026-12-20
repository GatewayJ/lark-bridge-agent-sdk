package commands

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	appsession "github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/session"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/domain/permissions"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/domain/profile"
	agentport "github.com/GatewayJ/lark-bridge-agent-sdk/internal/ports/agent"
)

type modelFunc func(context.Context, string) agentport.ModelCatalog

func (f modelFunc) Models(ctx context.Context, cwd string) agentport.ModelCatalog { return f(ctx, cwd) }

func TestDashboardQueryPolicy(t *testing.T) {
	cfg, cap, cwd := commandTestConfig(t, profile.AgentCodex, permissions.AccessFull)
	now := time.Now()
	var models, usage, history int
	fail := false
	opts := Options{ProfileConfig: cfg, Capability: cap, Queries: &QueryCache{}, SessionCatalog: appsession.NewCatalog(""), ResumeStore: NewResumeStore(nil), Now: func() time.Time { return now },
		Models: modelFunc(func(ctx context.Context, dir string) agentport.ModelCatalog {
			models++
			if fail {
				return agentport.ModelCatalog{}
			}
			return testModelProvider{}.Models(ctx, dir)
		}),
		CodexUsage: func(context.Context) (string, error) {
			usage++
			if fail {
				return "", context.DeadlineExceeded
			}
			return "quota", nil
		},
		CodexHistory: CodexHistoryProviderFunc(func(context.Context, CodexHistoryQuery) ([]CodexThreadHistoryEntry, error) {
			history++
			if fail {
				return nil, errors.New("private provider error")
			}
			return []CodexThreadHistoryEntry{{ThreadID: "thread-a", Preview: "entry"}}, nil
		})}
	req := commandRequest("/config", "scope", cwd, ChatModeP2P)
	read := func(mode DashboardMode, want [3]int) Dashboard {
		t.Helper()
		d, err := New(opts).DashboardForAction(context.Background(), req, mode)
		if got := [3]int{models, usage, history}; got != want || err != nil {
			t.Fatalf("mode %d: queries=%v want=%v err=%v", mode, got, want, err)
		}
		return d
	}
	first := read(DashboardOpen, [3]int{1, 1, 1})
	next := read(DashboardOpen, [3]int{1, 1, 1})
	if first.History.Entries[0].Token == next.History.Entries[0].Token || next.Queries.Usage.Source != "cache" {
		t.Fatal("cached token or missing usage cache")
	}
	now = now.Add(time.Minute)
	read(DashboardEdit, [3]int{1, 1, 1})
	read(DashboardOpen, [3]int{1, 2, 2})
	now = now.Add(4 * time.Minute)
	read(DashboardOpen, [3]int{2, 3, 3})
	last := read(DashboardRefreshStatus, [3]int{3, 4, 3})
	read(DashboardRefreshHistory, [3]int{3, 4, 4})
	fail = true
	now = now.Add(2 * time.Second)
	stale := read(DashboardRefreshStatus, [3]int{4, 5, 4})
	if stale.Status.CodexUsage != "quota" || stale.Queries.Usage.Source != "stale" || stale.Queries.Usage.Failure != "timeout" || stale.Queries.Usage.UpdatedAt != last.Queries.Usage.UpdatedAt || !stale.Model.Dynamic || stale.Queries.Models.Source != "stale" {
		t.Fatalf("fallback=%+v", stale.Queries)
	}
	stale = read(DashboardRefreshHistory, [3]int{4, 5, 5})
	if len(stale.History.Entries) != 1 || stale.Queries.History.Source != "stale" {
		t.Fatal("lost history on failed refresh")
	}
	read(DashboardOpen, [3]int{4, 5, 5})
	req.CommandText = "/status"
	status, err := New(opts).Handle(context.Background(), req)
	if err != nil || !strings.Contains(status.Markdown, "刷新失败") || !strings.Contains(status.Markdown, "quota") {
		t.Fatalf("quota fallback: %v", err)
	}
	now = now.Add(maxSnapshotAge)
	expired := read(DashboardEdit, [3]int{4, 6, 5})
	if expired.Queries.Usage.Source != "unavailable" || len(expired.History.Entries) != 0 {
		t.Fatal("old data survived maximum age")
	}
	fail = false
	read(DashboardOpen, [3]int{5, 7, 6})
	req.ScopeID = "second-scope"
	read(DashboardOpen, [3]int{5, 7, 7})
	req.ActorID = "second-actor"
	read(DashboardOpen, [3]int{5, 7, 8})
	req.WorkingDir = t.TempDir()
	read(DashboardWorkspace, [3]int{6, 7, 9})
	opts.ProfileName = "second-profile"
	read(DashboardOpen, [3]int{7, 8, 10})
	opts.ProfileConfig.Codex.CodexHome = t.TempDir()
	read(DashboardOpen, [3]int{8, 9, 11})
	req.ChatMode = ChatModeGroup
	d := read(DashboardRefreshStatus, [3]int{9, 9, 11})
	if d.Status.CodexUsage != "" || d.History != nil {
		t.Fatal("private data in group")
	}
}

func TestDashboardQueryDeadlinesAreIndependent(t *testing.T) {
	cfg, cap, cwd := commandTestConfig(t, profile.AgentCodex, permissions.AccessFull)
	started := make(chan time.Duration, 3)
	release := make(chan struct{})
	check := func(ctx context.Context) {
		deadline, ok := ctx.Deadline()
		if !ok {
			t.Error("missing deadline")
		}
		started <- time.Until(deadline).Round(time.Second)
		select {
		case <-release:
		case <-ctx.Done():
			t.Error("queries did not start concurrently")
		}
	}
	s := New(Options{ProfileConfig: cfg, Capability: cap, Models: modelFunc(func(ctx context.Context, dir string) agentport.ModelCatalog {
		check(ctx)
		return testModelProvider{}.Models(ctx, dir)
	}),
		CodexUsage: func(ctx context.Context) (string, error) { check(ctx); return "", context.DeadlineExceeded },
		CodexHistory: CodexHistoryProviderFunc(func(ctx context.Context, _ CodexHistoryQuery) ([]CodexThreadHistoryEntry, error) {
			check(ctx)
			return []CodexThreadHistoryEntry{{ThreadID: "thread-a"}}, nil
		})})
	done := make(chan Dashboard, 1)
	go func() {
		d, err := s.Dashboard(context.Background(), commandRequest("/config", "scope", cwd, ChatModeP2P))
		if err != nil {
			t.Error(err)
		}
		done <- d
	}()
	deadlines := map[time.Duration]bool{}
	for n := 0; n < 3; n++ {
		select {
		case timeout := <-started:
			deadlines[timeout] = true
		case <-time.After(time.Second):
			close(release)
			<-done
			t.Fatal("queries blocked each other")
		}
	}
	close(release)
	d := <-done
	if !deadlines[4*time.Second] || !deadlines[3*time.Second] || !deadlines[5*time.Second] || d.Queries.Usage.Failure != "timeout" || !d.Model.Dynamic || len(d.History.Entries) != 1 {
		t.Fatalf("deadlines=%v queries=%+v", deadlines, d.Queries)
	}
}

func TestQueryCacheConcurrentReadersAndCancellation(t *testing.T) {
	var cache queryCache[string]
	key := queryKey{profile: "one"}
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	lookup := func(ctx context.Context, mode queryMode) string {
		value, _ := cache.read(ctx, key, mode, time.Minute, time.Second, time.Now, func(ctx context.Context) (string, error) {
			if calls.Add(1) == 1 {
				close(started)
			}
			select {
			case <-release:
				return "shared", nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		})
		return value
	}
	var wg sync.WaitGroup
	for n := 0; n < 16; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if lookup(context.Background(), queryNormal) != "shared" {
				t.Error("missing shared response")
			}
		}()
	}
	<-started
	if lookup(context.Background(), queryCached) != "" {
		t.Error("unexpected local result")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if lookup(ctx, queryRefresh) != "" || ctx.Err() == nil {
		t.Error("waiting reader ignored cancellation")
	}
	close(release)
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("provider called %d times", calls.Load())
	}
	ctx, cancel = context.WithCancel(context.Background())
	cancel()
	lookup(ctx, queryRefresh)
	if calls.Load() != 1 {
		t.Fatal("canceled request contacted provider")
	}
	for n := 0; n <= queryCapacity; n++ {
		key.limit = n
		lookup(context.Background(), queryNormal)
	}
	if len(cache.entries) != queryCapacity {
		t.Fatal("cache not bounded")
	}
}

func TestModelDefaultsSurviveListFailure(t *testing.T) {
	cfg, cap, cwd := commandTestConfig(t, profile.AgentCodex, permissions.AccessFull)
	s := New(Options{ProfileConfig: cfg, Capability: cap, Models: modelFunc(func(context.Context, string) agentport.ModelCatalog {
		return agentport.ModelCatalog{DefaultModel: "configured-model", ConfiguredEffort: "medium"}
	})})
	d, err := s.Dashboard(context.Background(), commandRequest("/config", "scope", cwd, ChatModeP2P))
	if err != nil || d.Status.Model != "configured-model" || d.Status.Effort != "medium" || d.Model.Dynamic || d.Queries.Models.Source != "unavailable" {
		t.Fatalf("configured defaults missing: %v", err)
	}
}
