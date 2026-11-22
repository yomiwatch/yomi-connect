// Package pairing keeps track of pairing codes in memory.
package pairing

import (
	"errors"
	"sync"
	"time"

	"github.com/yomiwatch/yomi-connect/internal/ids"
)

const (
	validity   = 10 * time.Minute // how long a pairing code is valid
	retention  = 10 * time.Minute // kept this long after expiry, so Poll can return ErrExpired
	pollWindow = time.Minute      // still retrievable this long after a successful poll

	// DefaultMaxPending is the default maximum number of pending codes.
	DefaultMaxPending = 10000
	cleanupEvery      = time.Second // clean up at most this often
)

var (
	ErrUnknown = errors.New("pairing: unknown")
	ErrExpired = errors.New("pairing: expired")
	ErrClaimed = errors.New("pairing: already claimed")
	ErrPending = errors.New("pairing: not claimed yet")
	ErrFull    = errors.New("pairing: too many pending codes")
)

type item struct {
	code, token string
	expires     time.Time
	serverURL   string
	claimed     bool
	polledAt    time.Time // zero until the first successful poll
}

// Manager manages pairing codes; safe for concurrent use.
type Manager struct {
	// MaxPending is the maximum number of pending (unclaimed, unexpired)
	// codes; beyond that Start returns ErrFull. Set it before use.
	MaxPending int

	mu          sync.Mutex
	now         func() time.Time
	byCode      map[string]*item
	byToken     map[string]*item
	lastCleanup time.Time
}

// New creates a Manager that uses now as its clock.
func New(now func() time.Time) *Manager {
	return &Manager{MaxPending: DefaultMaxPending, now: now, byCode: map[string]*item{}, byToken: map[string]*item{}}
}

// gone reports whether an item no longer exists (past its poll window or retention).
func gone(it *item, now time.Time) bool {
	if !it.polledAt.IsZero() {
		return now.After(it.polledAt.Add(pollWindow))
	}
	return now.After(it.expires.Add(retention))
}

func (m *Manager) drop(it *item) {
	delete(m.byToken, it.token)
	delete(m.byCode, it.code)
}

// cleanup removes expired items, at most once per second; call with m.mu
// held. The lookup functions check gone themselves, so the outcome does not
// depend on cleanup.
func (m *Manager) cleanup(now time.Time) {
	if d := now.Sub(m.lastCleanup); !m.lastCleanup.IsZero() && d >= 0 && d < cleanupEvery {
		return
	}
	m.lastCleanup = now
	for _, it := range m.byToken {
		if gone(it, now) {
			m.drop(it)
		}
	}
}

// pending counts the pending codes; call with m.mu held.
func (m *Manager) pending(now time.Time) int {
	n := 0
	for _, it := range m.byToken {
		if !it.claimed && !now.After(it.expires) {
			n++
		}
	}
	return n
}

// Start returns a new, unique code with a secret pollToken, or ErrFull if
// MaxPending codes are already pending.
func (m *Manager) Start() (code, pollToken string, expires time.Time, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	m.cleanup(now)
	// Only count if it could be full at all.
	if len(m.byToken) >= m.MaxPending && m.pending(now) >= m.MaxPending {
		return "", "", time.Time{}, ErrFull
	}
	for {
		code = ids.NewCode()
		if _, taken := m.byCode[code]; !taken {
			break
		}
	}
	for {
		pollToken = ids.NewToken()
		if _, taken := m.byToken[pollToken]; !taken {
			break
		}
	}
	expires = now.Add(validity)
	it := &item{code: code, token: pollToken, expires: expires}
	m.byCode[code] = it
	m.byToken[pollToken] = it
	return code, pollToken, expires, nil
}

// Claim attaches serverURL to a (normalized) code.
func (m *Manager) Claim(code, serverURL string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	m.cleanup(now)
	it, ok := m.byCode[code]
	if ok && gone(it, now) {
		m.drop(it)
		ok = false
	}
	if !ok {
		return ErrUnknown
	}
	if it.claimed {
		return ErrClaimed
	}
	if now.After(it.expires) {
		return ErrExpired
	}
	it.claimed = true
	it.serverURL = serverURL
	return nil
}

// Poll returns the server URL once the code has been claimed.
func (m *Manager) Poll(pollToken string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	m.cleanup(now)
	it, ok := m.byToken[pollToken]
	if ok && gone(it, now) {
		m.drop(it)
		ok = false
	}
	if !ok {
		return "", ErrUnknown
	}
	if !it.claimed {
		if now.After(it.expires) {
			return "", ErrExpired
		}
		return "", ErrPending
	}
	if it.polledAt.IsZero() {
		it.polledAt = now
	}
	return it.serverURL, nil
}
