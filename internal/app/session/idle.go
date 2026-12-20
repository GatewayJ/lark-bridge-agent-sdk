package session

import "time"

// IdleTimeout resolves a thread override, including an explicit zero.
func (s *Store) IdleTimeout(scope string) time.Duration {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if m := s.data[scope].IdleTimeoutMinutes; m != nil {
		return time.Duration(*m) * time.Minute
	}
	return s.defaultIdle
}

// SetDefaultIdleTimeout mirrors the active profile without persisting it as
// a thread override. Runs with an explicit timeout keep their own setting.
func (s *Store) SetDefaultIdleTimeout(value time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if value == s.defaultIdle {
		return
	}
	s.defaultIdle = value
	for key := range s.idleWatchers {
		if s.data[key].IdleTimeoutMinutes == nil {
			s.notifyIdleLocked(key)
		}
	}
}

// WatchIdleTimeout supports concurrent runs on the same comment. Notifications
// coalesce because the consumer reads the latest setting after each change.
func (s *Store) WatchIdleTimeout(scope string) (<-chan struct{}, func()) {
	if s == nil {
		return nil, func() {}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ch := make(chan struct{}, 1)
	if s.idleWatchers == nil {
		s.idleWatchers = make(map[string]map[chan struct{}]struct{})
	}
	if s.idleWatchers[scope] == nil {
		s.idleWatchers[scope] = make(map[chan struct{}]struct{})
	}
	s.idleWatchers[scope][ch] = struct{}{}
	return ch, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.idleWatchers[scope], ch)
		if len(s.idleWatchers[scope]) == 0 {
			delete(s.idleWatchers, scope)
		}
	}
}

func (s *Store) notifyIdleLocked(scope string) {
	for ch := range s.idleWatchers[scope] {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}
