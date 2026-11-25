package api

import (
	"hash/maphash"
	"sync"
)

// serverLocks serialises changes per server (DNS and database together),
// with a fixed number of striped mutexes so memory stays bounded. Two
// servers may share a stripe; that only costs some parallelism.
type serverLocks struct {
	seed    maphash.Seed
	stripes [256]sync.Mutex
}

func newServerLocks() *serverLocks { return &serverLocks{seed: maphash.MakeSeed()} }

// lock locks the stripe of id and returns its unlock function.
func (l *serverLocks) lock(id string) func() {
	m := &l.stripes[maphash.String(l.seed, id)%uint64(len(l.stripes))]
	m.Lock()
	return m.Unlock
}
