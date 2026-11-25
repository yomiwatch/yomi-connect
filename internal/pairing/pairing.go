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
	// DefaultMaxPerPrefix is the default maximum number of pending codes
	// per requester prefix (IPv4 address or IPv6 /48).
	DefaultMaxPerPrefix = 20
)

var (
	ErrUnknown = errors.New("pairing: unknown")
	ErrExpired = errors.New("pairing: expired")
	ErrClaimed = errors.New("pairing: already claimed")
	ErrPending = errors.New("pairing: not claimed yet")
	ErrFull    = errors.New("pairing: too many pending codes")
	// ErrPrefixFull means the requester's prefix already has MaxPerPrefix
	// pending codes.
	ErrPrefixFull = errors.New("pairing: too many pending codes for this requester")
)

type item struct {
	code, token string
	prefix      string
	secretHash  string // from the TV at Start; handed to the claiming server
	expires     time.Time
	serverURL   string
	claimed     bool
	pending     bool      // counted in pendingN and perPrefix
	polledAt    time.Time // zero until the first successful poll
}

// Manager manages pairing codes; safe for concurrent use.
//
// Pending (unclaimed, unexpired) codes are counted as they come and go, so
// the caps cost O(1): every code has the same validity, so creation order is
// expiry order and a queue suffices to notice expiry and drop old items.
type Manager struct {
	// MaxPending is the maximum number of pending codes; beyond that Start
	// returns ErrFull. Set it before use.
	MaxPending int
	// MaxPerPrefix is the maximum number of pending codes per prefix (see
	// Start); beyond that Start returns ErrPrefixFull. Set it before use.
	MaxPerPrefix int

	mu        sync.Mutex
	now       func() time.Time
	byCode    map[string]*item
	byToken   map[string]*item
	queue     []*item // in creation (= expiry) order
	expired   int     // queue[:expired] are past their expiry and no longer pending
	pendingN  int
	perPrefix map[string]int
}

// New creates a Manager that uses now as its clock.
func New(now func() time.Time) *Manager {
	return &Manager{
		MaxPending:   DefaultMaxPending,
		MaxPerPrefix: DefaultMaxPerPrefix,
		now:          now,
		byCode:       map[string]*item{},
		byToken:      map[string]*item{},
		perPrefix:    map[string]int{},
	}
}

// gone reports whether an item no longer exists (past its poll window or retention).
func gone(it *item, now time.Time) bool {
	if !it.polledAt.IsZero() {
		return now.After(it.polledAt.Add(pollWindow))
	}
	return now.After(it.expires.Add(retention))
}

// drop removes it from the lookup maps (only where they still point to it:
// a later item may reuse the code).
func (m *Manager) drop(it *item) {
	if m.byToken[it.token] == it {
		delete(m.byToken, it.token)
	}
	if m.byCode[it.code] == it {
		delete(m.byCode, it.code)
	}
}

// unpend stops counting it as pending; call with m.mu held.
func (m *Manager) unpend(it *item) {
	if !it.pending {
		return
	}
	it.pending = false
	m.pendingN--
	if n := m.perPrefix[it.prefix] - 1; n > 0 {
		m.perPrefix[it.prefix] = n
	} else {
		delete(m.perPrefix, it.prefix)
	}
}

// advance stops counting expired codes as pending and drops items past
// their retention, from the front of the queue; call with m.mu held. Each
// item is handled once, so the cost is amortized O(1). Items polled earlier
// are dropped by the lookups (gone) or here at the latest.
func (m *Manager) advance(now time.Time) {
	for m.expired < len(m.queue) && now.After(m.queue[m.expired].expires) {
		m.unpend(m.queue[m.expired])
		m.expired++
	}
	n := 0
	for n < m.expired && now.After(m.queue[n].expires.Add(retention)) {
		m.drop(m.queue[n])
		n++
	}
	if n > 0 {
		clear(m.queue[:n])
		m.queue = m.queue[n:]
		m.expired -= n
	}
}

// Start returns a new, unique code with a secret pollToken. prefix
// identifies the requester (e.g. the IPv4 address or the IPv6 /48).
// secretHash (may be empty) is stored with the code and returned by Claim;
// the caller validates it. It
// returns ErrFull if MaxPending codes are pending, or ErrPrefixFull if
// MaxPerPrefix codes are pending for prefix.
func (m *Manager) Start(prefix, secretHash string) (code, pollToken string, expires time.Time, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	m.advance(now)
	if m.pendingN >= m.MaxPending {
		return "", "", time.Time{}, ErrFull
	}
	if m.perPrefix[prefix] >= m.MaxPerPrefix {
		return "", "", time.Time{}, ErrPrefixFull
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
	it := &item{code: code, token: pollToken, prefix: prefix, secretHash: secretHash, expires: expires, pending: true}
	m.byCode[code] = it
	m.byToken[pollToken] = it
	m.queue = append(m.queue, it)
	m.pendingN++
	m.perPrefix[prefix]++
	return code, pollToken, expires, nil
}

// Claim attaches serverURL to a (normalized) code and returns the secret
// hash given to Start ("" if none).
func (m *Manager) Claim(code, serverURL string) (secretHash string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	m.advance(now)
	it, ok := m.byCode[code]
	if ok && gone(it, now) {
		m.drop(it)
		ok = false
	}
	if !ok {
		return "", ErrUnknown
	}
	if it.claimed {
		return "", ErrClaimed
	}
	if now.After(it.expires) {
		return "", ErrExpired
	}
	it.claimed = true
	it.serverURL = serverURL
	m.unpend(it)
	return it.secretHash, nil
}

// Poll returns the server URL once the code has been claimed.
func (m *Manager) Poll(pollToken string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	m.advance(now)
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
