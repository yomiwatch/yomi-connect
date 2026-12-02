package api

import (
	"container/heap"
	"sync"
	"time"

	"github.com/yomiwatch/yomi-connect-sdk-go/protocol"
)

// replayCache remembers accepted signed requests for as long as their
// timestamp is within the clock skew, so a captured request cannot be sent
// again. It is partitioned per server id, so pressure from one server only
// ever causes refusals for that server.
//
// Each server has at most perServer entries. When its bucket is full, its
// oldest entry is evicted and that server refuses every timestamp up to and
// including the evicted one from then on (its floor); that never lets a
// replay through. Only entries with a timestamp <= now are evicted, so a
// floor never lies in the future: if a server's oldest entry is in the
// future, its new request is refused instead.
//
// In total at most maxTotal entries are kept. When that is reached, the
// requesting server evicts from its own bucket; a server without entries
// evicts from the largest bucket instead, so the refusals land on the
// heaviest user.
type replayCache struct {
	mu        sync.Mutex
	perServer int
	maxTotal  int
	buckets   map[string]*replayBucket
	total     int
	lastSweep int64
}

type replayBucket struct {
	seen  map[string]struct{}
	order tsHeap
	floor int64 // timestamps <= floor are refused (if set)
	set   bool
}

func newReplayCache(perServer, maxTotal int) *replayCache {
	return &replayCache{perServer: perServer, maxTotal: maxTotal, buckets: map[string]*replayBucket{}}
}

type tsEntry struct {
	ts  int64
	key string
}

type tsHeap []tsEntry

func (h tsHeap) Len() int           { return len(h) }
func (h tsHeap) Less(i, j int) bool { return h[i].ts < h[j].ts }
func (h tsHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *tsHeap) Push(x any)        { *h = append(*h, x.(tsEntry)) }
func (h *tsHeap) Pop() any {
	old := *h
	e := old[len(old)-1]
	*h = old[:len(old)-1]
	return e
}

var skewSeconds = int64(protocol.MaxClockSkew / time.Second)

// add records the request (id, key) with timestamp ts and reports whether
// it may proceed: it was not seen before and the cache had room for it.
// now is the current Unix time; ts must already have passed the clock skew
// check.
func (c *replayCache) add(id, key string, ts, now int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sweep(now)
	b := c.buckets[id]
	if b == nil {
		b = &replayBucket{seen: map[string]struct{}{}}
		c.buckets[id] = b
	}
	c.expire(b, now)
	if _, dup := b.seen[key]; dup {
		return false
	}
	if b.set && ts <= b.floor {
		return false
	}
	if len(b.order) >= c.perServer && !c.evict(b, now) {
		return false
	}
	if c.total >= c.maxTotal {
		victim := b
		if len(b.order) == 0 {
			victim = c.largest()
		}
		if victim == nil || !c.evict(victim, now) {
			c.dropIfEmpty(id, b)
			return false
		}
	}
	if b.set && ts <= b.floor { // evicting raised this server's floor
		return false
	}
	b.seen[key] = struct{}{}
	heap.Push(&b.order, tsEntry{ts: ts, key: key})
	c.total++
	return true
}

// evict removes the oldest entry of b and raises b's floor to it. Entries
// with a future timestamp are never evicted (the floor must not pass now).
func (c *replayCache) evict(b *replayBucket, now int64) bool {
	if len(b.order) == 0 || b.order[0].ts > now {
		return false
	}
	e := c.pop(b)
	if !b.set || e.ts > b.floor {
		b.floor, b.set = e.ts, true
	}
	return true
}

// expire drops entries of b whose timestamp fell out of the skew window:
// they can never be accepted again, so they need not be remembered.
func (c *replayCache) expire(b *replayBucket, now int64) {
	for len(b.order) > 0 && b.order[0].ts < now-skewSeconds {
		c.pop(b)
	}
}

func (c *replayCache) pop(b *replayBucket) tsEntry {
	e := heap.Pop(&b.order).(tsEntry)
	delete(b.seen, e.key)
	c.total--
	return e
}

// sweep expires all buckets and frees idle ones, at most once per second.
// A bucket's floor only matters while timestamps at or below it are within
// the skew window, which is no longer the case once all entries expired
// (the floor is at most the oldest evicted timestamp, older than any kept
// entry).
func (c *replayCache) sweep(now int64) {
	if now == c.lastSweep {
		return
	}
	c.lastSweep = now
	for id, b := range c.buckets {
		c.expire(b, now)
		c.dropIfEmpty(id, b)
	}
}

// dropIfEmpty frees an empty bucket whose floor can no longer matter.
func (c *replayCache) dropIfEmpty(id string, b *replayBucket) {
	if len(b.order) == 0 && (!b.set || b.floor < c.lastSweep-skewSeconds) {
		delete(c.buckets, id)
	}
}

// largest returns the bucket with the most entries (nil if none); only
// used when the total bound is hit by a server without entries.
func (c *replayCache) largest() *replayBucket {
	var best *replayBucket
	for _, b := range c.buckets {
		if best == nil || len(b.order) > len(best.order) {
			best = b
		}
	}
	if best != nil && len(best.order) == 0 {
		return nil
	}
	return best
}
