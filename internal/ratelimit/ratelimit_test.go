package ratelimit

import (
	"strconv"
	"testing"
	"time"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

func TestLimiterWindow(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	l := New(5, time.Hour, clk.now)

	for i := 0; i < 5; i++ {
		if !l.Allow("a") {
			t.Fatalf("request %d: want true", i+1)
		}
	}
	if l.Allow("a") {
		t.Fatal("6th request: want false")
	}

	clk.t = clk.t.Add(time.Hour)
	if !l.Allow("a") {
		t.Fatal("after 1h: want true")
	}
}

func TestLimiterKeysIndependent(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	l := New(2, time.Hour, clk.now)

	l.Allow("a")
	l.Allow("a")
	if l.Allow("a") {
		t.Fatal("key a over limit: want false")
	}
	if !l.Allow("b") {
		t.Fatal("key b: want true")
	}
}

func TestExhaustedDoesNotCount(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	l := New(2, time.Hour, clk.now)
	for i := 0; i < 5; i++ {
		if l.Exhausted("a") {
			t.Fatal("Exhausted before use")
		}
	}
	l.Allow("a")
	if l.Exhausted("a") {
		t.Fatal("Exhausted after 1 of 2")
	}
	l.Allow("a")
	if !l.Exhausted("a") {
		t.Fatal("not Exhausted after 2 of 2")
	}
	clk.t = clk.t.Add(time.Hour)
	if l.Exhausted("a") {
		t.Fatal("Exhausted after window ended")
	}
}

func TestSweepAmortized(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	l := New(2, time.Hour, clk.now)
	l.Allow("a")
	clk.t = clk.t.Add(time.Hour)
	l.lastSweep = clk.t // just swept
	l.Allow("b")
	if _, ok := l.windows["a"]; !ok {
		t.Fatal("swept within a second")
	}
	clk.t = clk.t.Add(time.Second)
	l.Allow("c")
	if _, ok := l.windows["a"]; ok {
		t.Fatal("not swept after a second")
	}
	if len(l.windows) != 2 {
		t.Fatalf("windows = %d, expected b and c", len(l.windows))
	}
}

func TestMaxKeysEvicts(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	l := New(2, time.Hour, clk.now)
	l.MaxKeys = 2
	if !l.Allow("a") || !l.Allow("b") || !l.Allow("a") {
		t.Fatal("first requests refused")
	}
	// Full: an untracked key is not exhausted, and a new key gets in by
	// evicting one of the tracked keys (fail open).
	if l.Exhausted("c") {
		t.Fatal("untracked key exhausted while full")
	}
	if !l.Allow("c") {
		t.Fatal("new key refused while full")
	}
	if len(l.windows) != 2 {
		t.Fatalf("windows = %d, expected 2", len(l.windows))
	}
	if _, ok := l.windows["c"]; !ok {
		t.Fatal("new key not tracked")
	}
	// The new key has its own budget.
	if !l.Allow("c") || l.Allow("c") {
		t.Fatal("new key: wrong budget")
	}
}

// Flooding the table with new keys never locks out a fresh caller.
func TestFloodDoesNotLockOut(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	l := New(1, time.Hour, clk.now)
	l.MaxKeys = 100
	for i := 0; i < 1000; i++ {
		l.Allow("flood-" + strconv.Itoa(i))
	}
	if len(l.windows) > 100 {
		t.Fatalf("windows = %d, beyond MaxKeys", len(l.windows))
	}
	if !l.Allow("tv") {
		t.Fatal("fresh caller refused after a flood")
	}
}

func TestDefaultMaxKeys(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	l := New(1, time.Hour, clk.now)
	for i := 0; i < DefaultMaxKeys; i++ {
		l.windows[strconv.Itoa(i)] = &window{start: clk.t, count: 1}
	}
	if !l.Allow("new") {
		t.Fatal("new key refused at DefaultMaxKeys")
	}
	if len(l.windows) != DefaultMaxKeys {
		t.Fatalf("windows = %d, expected DefaultMaxKeys", len(l.windows))
	}
}
