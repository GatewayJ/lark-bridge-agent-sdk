package commands

import (
	"context"
	"errors"
	"sync"
	"time"

	appsession "github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/session"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/domain/capability"
	agentport "github.com/GatewayJ/lark-bridge-agent-sdk/internal/ports/agent"
)

// QueryCache is owned by one client. Only provider results are shared. Card
// permissions, session selections and one-time resume tokens are rebuilt.
type QueryCache struct {
	models  queryCache[agentport.ModelCatalog]
	usage   queryCache[string]
	history queryCache[[]CodexThreadHistoryEntry]
}

type queryKey struct {
	profile, binary, home, proxy string
	inherit                      bool
	cwd, actor, sender           string
	identity                     appsession.CatalogIdentity
	limit                        int
}

func (s *Service) queryKey() queryKey {
	k := queryKey{profile: s.opts.ProfileName}
	if cfg := s.opts.ProfileConfig.Codex; cfg != nil {
		k.binary, k.home, k.proxy, k.inherit = cfg.BinaryPath, cfg.CodexHome, cfg.HTTPSProxy, cfg.InheritCodexHome
	}
	return k
}

type queryMode int

const (
	queryNormal queryMode = iota
	queryRefresh
	queryCached
)

type QueryInfo struct {
	Source, Failure string
	UpdatedAt       time.Time
	Duration        time.Duration
}

type DashboardQueries struct {
	Models, Usage, History QueryInfo
}

type queryCache[T any] struct {
	mu      sync.Mutex
	entries map[queryKey]*queryEntry[T]
}

type queryEntry[T any] struct {
	value              T
	updated, attempted time.Time
	failure            string
	pending            chan struct{}
}

const (
	queryCapacity  = 64
	retryDelay     = 10 * time.Second
	maxSnapshotAge = 15 * time.Minute
)

func (e *queryEntry[T]) snapshot(now time.Time, ttl time.Duration) (T, QueryInfo) {
	if e == nil || e.updated.IsZero() || now.Sub(e.updated) >= maxSnapshotAge {
		var empty T
		info := QueryInfo{Source: "unavailable"}
		if e != nil {
			info.Failure = e.failure
		}
		return empty, info
	}
	info := QueryInfo{Source: "cache", UpdatedAt: e.updated, Failure: e.failure}
	if e.failure != "" || now.Sub(e.updated) >= ttl {
		info.Source = "stale"
	}
	return e.value, info
}

func (c *queryCache[T]) allocateLocked(key queryKey) *queryEntry[T] {
	if c.entries == nil {
		c.entries = make(map[queryKey]*queryEntry[T])
	}
	if len(c.entries) >= queryCapacity {
		var oldest *queryEntry[T]
		var victim queryKey
		for k, candidate := range c.entries {
			if candidate.pending == nil && (oldest == nil || candidate.attempted.Before(oldest.attempted)) {
				oldest, victim = candidate, k
			}
		}
		if oldest == nil {
			return nil
		}
		delete(c.entries, victim)
	}
	e := &queryEntry[T]{}
	c.entries[key] = e
	return e
}

// A local edit never waits for another card's network refresh. Concurrent
// readers may join a request while keeping their own cancellation deadline.
func (c *queryCache[T]) read(ctx context.Context, key queryKey, mode queryMode, ttl, timeout time.Duration, now func() time.Time, load func(context.Context) (T, error)) (value T, info QueryInfo) {
	started := time.Now()
	defer func() { info.Duration = time.Since(started) }()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	c.mu.Lock()
	entry := c.entries[key]
	at := now()
	value, info = entry.snapshot(at, ttl)
	coolingDown := entry != nil && entry.failure != "" && at.Sub(entry.attempted) < retryDelay
	if mode == queryCached || ctx.Err() != nil || mode == queryNormal && (info.Source == "cache" || coolingDown) {
		c.mu.Unlock()
		return
	}
	if entry != nil && entry.pending != nil {
		done := entry.pending
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			info.Failure = queryFailure(ctx.Err())
			if !info.UpdatedAt.IsZero() {
				info.Source = "stale"
			}
		case <-done:
			c.mu.Lock()
			value, info = entry.snapshot(now(), ttl)
			c.mu.Unlock()
			if info.Source == "cache" {
				info.Source = "shared"
			}
		}
		return
	}
	if entry == nil {
		entry = c.allocateLocked(key)
		if entry == nil {
			c.mu.Unlock()
			info.Failure = "busy"
			return
		}
	}
	entry.pending = make(chan struct{})
	c.mu.Unlock()

	fresh, err := load(ctx)
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	close(entry.pending)
	entry.pending = nil
	if !errors.Is(err, context.Canceled) {
		entry.attempted, entry.failure = now(), queryFailure(err)
		if err == nil {
			entry.value, entry.updated = fresh, entry.attempted
			return fresh, QueryInfo{Source: "live", UpdatedAt: entry.updated}
		}
	}
	value, info = entry.snapshot(now(), ttl)
	info.Failure = queryFailure(err)
	if !info.UpdatedAt.IsZero() {
		info.Source = "stale"
	}
	return
}

func queryFailure(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	default:
		return "provider"
	}
}

func (s *Service) modelCatalog(ctx context.Context, cwd string, mode queryMode) (agentport.ModelCatalog, QueryInfo) {
	if s.opts.Models == nil || s.opts.Capability.AgentID != capability.IDCodex {
		return agentport.ModelCatalog{}, QueryInfo{}
	}
	key := s.queryKey()
	key.cwd = cwd
	var defaults agentport.ModelCatalog
	catalog, info := s.opts.Queries.models.read(ctx, key, mode, 5*time.Minute, 4*time.Second, s.opts.Now, func(ctx context.Context) (agentport.ModelCatalog, error) {
		catalog := s.opts.Models.Models(ctx, cwd)
		if len(catalog.Models) == 0 {
			defaults = catalog
			return catalog, errors.New("empty model catalog")
		}
		return catalog, nil
	})
	// Config may still contain the chosen defaults when model/list fails.
	if info.Source == "unavailable" {
		return defaults, info
	}
	return catalog, info
}

func (s *Service) codexUsage(ctx context.Context, mode queryMode) (string, QueryInfo) {
	return s.opts.Queries.usage.read(ctx, s.queryKey(), mode, time.Minute, 5*time.Second, s.opts.Now, func(ctx context.Context) (string, error) {
		value, err := s.opts.CodexUsage(ctx)
		if err == nil && value == "" {
			err = errors.New("empty Codex usage")
		}
		return value, err
	})
}

func (s *Service) codexThreads(ctx context.Context, req Request, identity appsession.CatalogIdentity, limit int, mode queryMode) ([]CodexThreadHistoryEntry, QueryInfo) {
	key := s.queryKey()
	key.actor, key.sender, key.identity, key.limit = req.ActorID, req.SenderID, identity, limit
	return s.opts.Queries.history.read(ctx, key, mode, time.Minute, 3*time.Second, s.opts.Now, func(ctx context.Context) ([]CodexThreadHistoryEntry, error) {
		return s.opts.CodexHistory.ListCodexThreads(ctx, CodexHistoryQuery{CWD: identity.CWDRealpath, Limit: limit})
	})
}
