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

func TestMaxKeysFailsClosed(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	l := New(2, time.Hour, clk.now)
	l.MaxKeys = 2
	if !l.Allow("a") || !l.Allow("b") {
		t.Fatal("first two keys refused")
	}
	// Full: a new key is refused and counts as exhausted ...
	if l.Allow("c") {
		t.Fatal("new key allowed while full")
	}
	if !l.Exhausted("c") {
		t.Fatal("new key not exhausted while full")
	}
	if len(l.windows) != 2 {
		t.Fatalf("windows = %d", len(l.windows))
	}
	// ... while tracked keys keep their own budget.
	if !l.Allow("a") || l.Allow("a") {
		t.Fatal("tracked key: wrong budget")
	}
	if l.Exhausted("b") {
		t.Fatal("tracked key b exhausted")
	}
	// Once the windows end they are swept and new keys fit again.
	clk.t = clk.t.Add(time.Hour + time.Second)
	if !l.Allow("c") {
		t.Fatal("new key refused after windows ended")
	}
	if l.Exhausted("d") {
		t.Fatal("d exhausted with room to spare")
	}
}

func TestDefaultMaxKeys(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	l := New(1, time.Hour, clk.now)
	for i := 0; i < DefaultMaxKeys; i++ {
		l.windows[strconv.Itoa(i)] = &window{start: clk.t, count: 1}
	}
	if l.Allow("new") {
		t.Fatal("allowed beyond DefaultMaxKeys")
	}
}
