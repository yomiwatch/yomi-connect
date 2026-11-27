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

// DefaultMaxKeys is the default maximum number of keys a Limiter tracks.
const DefaultMaxKeys = 100_000

// Limiter allows at most limit requests per key within a window of per. A
// window starts at the key's first allowed request. Safe for concurrent use.
//
// Memory is bounded: at most MaxKeys keys are tracked. When the map is full
// (after removing ended windows), a new key evicts an arbitrary tracked key
// (fail open). Failing closed would let anyone with enough addresses (an
// IPv6 /48 holds 65,536 /64 keys) lock every new caller out until the
// windows end. An evicted key starts a fresh window, which only gives its
// owner a new budget; whoever fills the table already has that many
// budgets. Limits that must hold regardless (the global caps) use a single
// key and are never evicted.
type Limiter struct {
	// MaxKeys is the maximum number of tracked keys; set it before use.
	// Zero or less means DefaultMaxKeys.
	MaxKeys int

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
	if !ok && l.full() {
		l.evictOne()
	}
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

// full reports whether no new key can be tracked; call with the lock held.
func (l *Limiter) full() bool {
	max := l.MaxKeys
	if max <= 0 {
		max = DefaultMaxKeys
	}
	return len(l.windows) >= max
}

// evictOne removes one tracked key; call with the lock held. Map iteration
// starts at a random position, so an attacker cannot aim at one key.
func (l *Limiter) evictOne() {
	for k := range l.windows {
		delete(l.windows, k)
		return
	}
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
// current window, without counting a request. An untracked key is never
// exhausted.
func (l *Limiter) Exhausted(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	l.sweep(now)
	w, ok := l.windows[key]
	if !ok {
		return false
	}
	if !now.Before(w.start.Add(l.per)) {
		return false
	}
	return w.count >= l.limit
}
