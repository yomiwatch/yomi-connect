package api

import (
	"strconv"
	"testing"
)

func TestReplayCacheRejectsDuplicates(t *testing.T) {
	c := newReplayCache(10, 100)
	if !c.add("a", "k", 1000, 1000) {
		t.Fatal("first add refused")
	}
	if c.add("a", "k", 1000, 1100) {
		t.Fatal("duplicate accepted")
	}
	if !c.add("a", "other", 1000, 1100) {
		t.Fatal("other key refused")
	}
	// Keys are per server.
	if !c.add("b", "k", 1000, 1100) {
		t.Fatal("same key for another server refused")
	}
}

// (a) One server flooding its bucket with future timestamps (within the
// skew) cannot cause refusals for another server, and no floor lies in the
// future.
func TestReplayCacheFloodDoesNotAffectOthers(t *testing.T) {
	const now = 10_000
	c := newReplayCache(64, 1_000_000)
	for i := 0; i < 100_000; i++ {
		c.add("attacker", "k"+strconv.Itoa(i), now+299, now)
	}
	if b := c.buckets["attacker"]; len(b.order) != 64 || (b.set && b.floor > now) {
		t.Fatalf("attacker bucket: %d entries, floor %d (set %v)", len(b.order), b.floor, b.set)
	}
	if !c.add("victim", "v", now, now) {
		t.Fatal("other server refused during the flood")
	}
	if c.total != 65 {
		t.Fatalf("total %d", c.total)
	}
}

// The total bound is hit: a server without entries evicts from the largest
// bucket, not its own (it has none), and is served.
func TestReplayCacheTotalBoundHitsLargest(t *testing.T) {
	const now = 10_000
	c := newReplayCache(10, 12)
	for i := 0; i < 10; i++ {
		c.add("heavy", "h"+strconv.Itoa(i), now-int64(10-i), now)
	}
	c.add("light", "l0", now, now)
	c.add("light", "l1", now, now)
	if c.total != 12 {
		t.Fatalf("total %d", c.total)
	}
	if !c.add("new", "n", now, now) {
		t.Fatal("new server refused at the total bound")
	}
	if c.total != 12 || len(c.buckets["heavy"].order) != 9 || len(c.buckets["light"].order) != 2 {
		t.Fatalf("total %d, heavy %d, light %d", c.total, len(c.buckets["heavy"].order), len(c.buckets["light"].order))
	}
	// The evicted heavy entry cannot be replayed.
	if c.add("heavy", "h0", now-10, now) {
		t.Fatal("evicted entry replayed")
	}
}

// (b) Per-server overflow never lets a replay through.
func TestReplayCachePerServerOverflowNoReplay(t *testing.T) {
	const now = 10_000
	c := newReplayCache(3, 100)
	for i := 0; i < 3; i++ {
		if !c.add("a", "k"+strconv.Itoa(i), now-int64(3-i), now) {
			t.Fatalf("add %d refused", i)
		}
	}
	// Full: the oldest (ts now-3) is evicted; ts <= now-3 is refused from
	// then on, so the evicted key cannot be replayed.
	if !c.add("a", "k3", now, now) {
		t.Fatal("new entry refused")
	}
	if len(c.buckets["a"].seen) != 3 {
		t.Fatalf("size %d", len(c.buckets["a"].seen))
	}
	for _, k := range []string{"k0", "k1", "k2", "k3", "fresh-but-old"} {
		ts := int64(now - 3)
		if k == "k1" {
			ts = now - 2
		}
		if k == "k2" {
			ts = now - 1
		}
		if k == "k3" {
			ts = now
		}
		if c.add("a", k, ts, now) {
			t.Errorf("%s at ts %d accepted", k, ts)
		}
	}
	// Current timestamps keep working.
	for i := 0; i < 100; i++ {
		if !c.add("a", "n"+strconv.Itoa(i), now+1+int64(i), now+1+int64(i)) {
			t.Fatalf("current add %d refused", i)
		}
	}
	// Future entries are never evicted: with a full bucket of future
	// timestamps a new request is refused rather than the floor moving
	// into the future.
	d := newReplayCache(2, 100)
	d.add("a", "f1", now+200, now)
	d.add("a", "f2", now+200, now)
	if d.add("a", "f3", now, now) {
		t.Fatal("accepted by evicting a future entry")
	}
	if b := d.buckets["a"]; b.set && b.floor > now {
		t.Fatalf("future floor %d", b.floor)
	}
	if !d.add("b", "x", now, now) {
		t.Fatal("other server refused")
	}
}

// (c) Buckets whose entries all expired are freed.
func TestReplayCacheFreesIdleBuckets(t *testing.T) {
	const now = 10_000
	c := newReplayCache(2, 100)
	for i := 0; i < 5; i++ { // overflows: sets a floor
		c.add("a", "k"+strconv.Itoa(i), now, now)
	}
	c.add("b", "k", now, now)
	c.add("x", "k", now+700, now+700) // triggers a sweep later on
	if len(c.buckets) != 1 || c.buckets["x"] == nil || c.total != 1 {
		t.Fatalf("buckets %d, total %d", len(c.buckets), c.total)
	}
}
