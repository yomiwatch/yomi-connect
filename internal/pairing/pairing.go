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

	// DefaultMaxPending is het standaardmaximum aan openstaande codes.
	DefaultMaxPending = 10000
	cleanupEvery      = time.Second // opruimen hoogstens zo vaak
)

var (
	ErrUnknown = errors.New("pairing: onbekend")
	ErrExpired = errors.New("pairing: verlopen")
	ErrClaimed = errors.New("pairing: al gekoppeld")
	ErrPending = errors.New("pairing: nog niet gekoppeld")
	ErrFull    = errors.New("pairing: te veel openstaande codes")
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
	// MaxPending is het maximum aan openstaande (niet geclaimde, niet
	// verlopen) codes; daarboven geeft Start ErrFull. Zet het vóór gebruik.
	MaxPending int

	mu          sync.Mutex
	now         func() time.Time
	byCode      map[string]*item
	byToken     map[string]*item
	lastCleanup time.Time
}

func New(now func() time.Time) *Manager {
	return &Manager{MaxPending: DefaultMaxPending, now: now, byCode: map[string]*item{}, byToken: map[string]*item{}}
}

// gone meldt of een item niet meer bestaat (voorbij poll-venster of bewaartijd).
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

// cleanup verwijdert verlopen items, hoogstens eens per seconde; aanroepen
// met m.mu vast. De opzoekfuncties controleren zelf met gone, zodat de
// uitkomst niet van het opruimen afhangt.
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

// pending telt de openstaande codes; aanroepen met m.mu vast.
func (m *Manager) pending(now time.Time) int {
	n := 0
	for _, it := range m.byToken {
		if !it.claimed && !now.After(it.expires) {
			n++
		}
	}
	return n
}

// Start geeft een nieuwe, unieke code met geheim pollToken, of ErrFull als
// er al MaxPending codes openstaan.
func (m *Manager) Start() (code, pollToken string, expires time.Time, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	m.cleanup(now)
	// Alleen tellen als het überhaupt vol zou kunnen zijn.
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

// Claim koppelt serverURL aan een (genormaliseerde) code.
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

// Poll geeft het serveradres zodra de code geclaimd is.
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
