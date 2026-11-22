// Package ratelimit beperkt het aantal verzoeken per sleutel (bijv. IP of server-id)
// met een vast venster.
package ratelimit

import (
	"sync"
	"time"
)

type window struct {
	start time.Time
	count int
}

// Limiter staat maximaal limit verzoeken per sleutel toe binnen een venster van per.
// Een venster begint bij het eerste toegestane verzoek van de sleutel. Veilig voor
// gelijktijdig gebruik.
type Limiter struct {
	limit int
	per   time.Duration
	now   func() time.Time

	mu      sync.Mutex
	windows map[string]*window
}

// New maakt een Limiter. now levert de huidige tijd (voor tests).
func New(limit int, per time.Duration, now func() time.Time) *Limiter {
	return &Limiter{
		limit:   limit,
		per:     per,
		now:     now,
		windows: make(map[string]*window),
	}
}

// Allow meldt of een verzoek van sleutel key binnen de limiet valt, en telt het mee als dat zo is.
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

// sweep verwijdert sleutels waarvan het venster is afgelopen. Moet met de lock worden aangeroepen.
func (l *Limiter) sweep(now time.Time) {
	for k, w := range l.windows {
		if !now.Before(w.start.Add(l.per)) {
			delete(l.windows, k)
		}
	}
}

// Exhausted meldt of de limiet voor key in het huidige venster bereikt is,
// zonder een verzoek mee te tellen.
func (l *Limiter) Exhausted(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	w, ok := l.windows[key]
	if !ok || !l.now().Before(w.start.Add(l.per)) {
		return false
	}
	return w.count >= l.limit
}
