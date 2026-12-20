package session

import (
	"path/filepath"
	"testing"
	"time"
)

func TestWatchIdleTimeout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.json")
	s := NewStore(path)
	const key = "comment:abc"
	a, unsubscribe := s.WatchIdleTimeout(key)
	b, stop := s.WatchIdleTimeout(key)
	defer stop()
	check := func(ch <-chan struct{}, want bool) {
		t.Helper()
		select {
		case <-ch:
			if !want {
				t.Fatal("unexpected notification")
			}
		default:
			if want {
				t.Fatal("missing notification")
			}
		}
	}
	s.SetDefaultIdleTimeout(time.Minute)
	check(a, true)
	check(b, true)
	unsubscribe()
	s.SetIdleTimeoutMinutes(key, 0)
	check(a, false)
	check(b, true)
	s.SetDefaultIdleTimeout(3 * time.Minute)
	check(b, false)
	if s.IdleTimeout(key) != 0 {
		t.Fatal("explicit zero ignored")
	}
	reloaded := NewStore(path)
	reloaded.SetDefaultIdleTimeout(time.Minute)
	if err := reloaded.Load(); err != nil || reloaded.IdleTimeout(key) != 0 {
		t.Fatalf("reload: %v", err)
	}
	s.ClearIdleTimeoutOverride(key)
	check(b, true)
	if s.IdleTimeout(key) != 3*time.Minute {
		t.Fatal("global timeout not restored")
	}
}
