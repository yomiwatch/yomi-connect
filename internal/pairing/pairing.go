// Package pairing houdt koppelcodes in het geheugen bij.
package pairing

import (
	"errors"
	"sync"
	"time"

	"github.com/flowan/yomi-connect/internal/ids"
)

const (
	validity   = 10 * time.Minute // geldigheid van een koppelcode
	retention  = 10 * time.Minute // bewaartijd na verlopen, zodat poll ErrExpired kan geven
	pollWindow = time.Minute      // na een geslaagde poll nog zo lang opvraagbaar
)

var (
	ErrUnknown = errors.New("pairing: onbekend")
	ErrExpired = errors.New("pairing: verlopen")
	ErrClaimed = errors.New("pairing: al gekoppeld")
	ErrPending = errors.New("pairing: nog niet gekoppeld")
)

type item struct {
	code, token string
	expires     time.Time
	serverURL   string
	claimed     bool
	polledAt    time.Time // nul tot de eerste geslaagde poll
}

// Manager beheert koppelcodes; veilig voor gelijktijdig gebruik.
type Manager struct {
	mu      sync.Mutex
	now     func() time.Time
	byCode  map[string]*item
	byToken map[string]*item
}

func New(now func() time.Time) *Manager {
	return &Manager{now: now, byCode: map[string]*item{}, byToken: map[string]*item{}}
}

// cleanup verwijdert verlopen items; aanroepen met m.mu vast.
func (m *Manager) cleanup(now time.Time) {
	for _, it := range m.byToken {
		drop := false
		if !it.polledAt.IsZero() {
			drop = now.After(it.polledAt.Add(pollWindow))
		} else {
			drop = now.After(it.expires.Add(retention))
		}
		if drop {
			delete(m.byToken, it.token)
			delete(m.byCode, it.code)
		}
	}
}

// Start geeft een nieuwe, unieke code met geheim pollToken.
func (m *Manager) Start() (code, pollToken string, expires time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	m.cleanup(now)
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
	return code, pollToken, expires
}

// Claim koppelt serverURL aan een (genormaliseerde) code.
func (m *Manager) Claim(code, serverURL string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	m.cleanup(now)
	it, ok := m.byCode[code]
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

// Poll geeft het serveradres zodra de code geclaimd is.
func (m *Manager) Poll(pollToken string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	m.cleanup(now)
	it, ok := m.byToken[pollToken]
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
