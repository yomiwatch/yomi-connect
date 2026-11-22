package ratelimit

import (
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
			t.Fatal("Exhausted vóór gebruik")
		}
	}
	l.Allow("a")
	if l.Exhausted("a") {
		t.Fatal("Exhausted na 1 van 2")
	}
	l.Allow("a")
	if !l.Exhausted("a") {
		t.Fatal("niet Exhausted na 2 van 2")
	}
	clk.t = clk.t.Add(time.Hour)
	if l.Exhausted("a") {
		t.Fatal("Exhausted na afloop venster")
	}
}

func TestSweepAmortized(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	l := New(2, time.Hour, clk.now)
	l.Allow("a")
	clk.t = clk.t.Add(time.Hour)
	l.lastSweep = clk.t // net geveegd
	l.Allow("b")
	if _, ok := l.windows["a"]; !ok {
		t.Fatal("binnen een seconde geveegd")
	}
	clk.t = clk.t.Add(time.Second)
	l.Allow("c")
	if _, ok := l.windows["a"]; ok {
		t.Fatal("na een seconde niet geveegd")
	}
	if len(l.windows) != 2 {
		t.Fatalf("windows = %d, verwachtte b en c", len(l.windows))
	}
}
