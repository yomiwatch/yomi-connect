// Package ratelimit limits the number of requests per key (e.g. IP or server
// id) with a fixed window.
package ratelimit

import (
	"sync"
	"time"
)

type window struct {
	start time.Time
	count int
}

// Limiter allows at most limit requests per key within a window of per. A
// window starts at the key's first allowed request. Safe for concurrent use.
type Limiter struct {
	limit int
	per   time.Duration
	now   func() time.Time

	mu        sync.Mutex
	windows   map[string]*window
	lastSweep time.Time
}

const sweepEvery = time.Second // sweep at most this often

// New creates a Limiter. now provides the current time (for tests).
func New(limit int, per time.Duration, now func() time.Time) *Limiter {
	return &Limiter{
		limit:   limit,
		per:     per,
		now:     now,
		windows: make(map[string]*window),
	}
}

// Allow reports whether a request for key is within the limit, and counts it if so.
func (l *Limiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	l.sweep(now)

	w, ok := l.windows[key]
	if !ok || !now.Before(w.start.Add(l.per)) {
		w = &window{start: now}
		l.windows[key] = w
	}
	if w.count >= l.limit {
		return false
	}
	w.count++
	return true
}

// sweep removes keys whose window has ended, at most once per second. Must
// be called with the lock held. Allow and Exhausted check the window
// themselves, so the outcome does not depend on sweeping.
func (l *Limiter) sweep(now time.Time) {
	if d := now.Sub(l.lastSweep); !l.lastSweep.IsZero() && d >= 0 && d < sweepEvery {
		return
	}
	l.lastSweep = now
	for k, w := range l.windows {
		if !now.Before(w.start.Add(l.per)) {
			delete(l.windows, k)
		}
	}
}

// Exhausted reports whether the limit for key has been reached in the
// current window, without counting a request.
func (l *Limiter) Exhausted(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	w, ok := l.windows[key]
	if !ok || !l.now().Before(w.start.Add(l.per)) {
		return false
	}
	return w.count >= l.limit
}
