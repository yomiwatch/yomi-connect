package pairing

import (
	"sync"
	"testing"
	"time"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newM() (*Manager, *clock) {
	c := &clock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	return New(c.now), c
}

func TestStartPending(t *testing.T) {
	m, c := newM()
	code, tok, exp, err := m.Start()
	if err != nil {
		t.Fatal(err)
	}
	if len(code) != 6 || tok == "" || !exp.Equal(c.now().Add(10*time.Minute)) {
		t.Fatalf("bad start: %q %q %v", code, tok, exp)
	}
	if _, err := m.Poll(tok); err != ErrPending {
		t.Fatalf("want ErrPending, got %v", err)
	}
}

func TestClaimThenPoll(t *testing.T) {
	m, _ := newM()
	code, tok, _, _ := m.Start()
	if err := m.Claim(code, "https://a.s.yomi.watch"); err != nil {
		t.Fatal(err)
	}
	if u, err := m.Poll(tok); err != nil || u != "https://a.s.yomi.watch" {
		t.Fatalf("got %q %v", u, err)
	}
	if err := m.Claim(code, "https://b"); err != ErrClaimed {
		t.Fatalf("want ErrClaimed, got %v", err)
	}
}

func TestClaimUnknownAndExpired(t *testing.T) {
	m, c := newM()
	if err := m.Claim("ZZZZZZ", "x"); err != ErrUnknown {
		t.Fatalf("got %v", err)
	}
	code, tok, _, _ := m.Start()
	c.add(10*time.Minute + time.Second)
	if err := m.Claim(code, "x"); err != ErrExpired {
		t.Fatalf("got %v", err)
	}
	if _, err := m.Poll(tok); err != ErrExpired {
		t.Fatalf("poll got %v", err)
	}
	c.add(11 * time.Minute)
	if _, err := m.Poll(tok); err != ErrUnknown {
		t.Fatalf("late poll got %v", err)
	}
}

func TestPollUnknown(t *testing.T) {
	m, _ := newM()
	if _, err := m.Poll("nope"); err != ErrUnknown {
		t.Fatalf("got %v", err)
	}
}

func TestPollWindowAfterSuccess(t *testing.T) {
	m, c := newM()
	code, tok, _, _ := m.Start()
	m.Claim(code, "https://a")
	c.add(5 * time.Minute)
	m.Poll(tok)
	c.add(59 * time.Second)
	if u, err := m.Poll(tok); err != nil || u != "https://a" {
		t.Fatalf("within window: %q %v", u, err)
	}
	c.add(2 * time.Second)
	if _, err := m.Poll(tok); err != ErrUnknown {
		t.Fatalf("after window: %v", err)
	}
}

func TestClaimedPastExpiryStillPolls(t *testing.T) {
	m, c := newM()
	code, tok, _, _ := m.Start()
	m.Claim(code, "https://a")
	c.add(15 * time.Minute)
	if u, err := m.Poll(tok); err != nil || u != "https://a" {
		t.Fatalf("got %q %v", u, err)
	}
}

func TestConcurrentStartsUnique(t *testing.T) {
	m, _ := newM()
	const n = 500
	codes := make([]string, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i], _, _, _ = m.Start()
		}(i)
	}
	wg.Wait()
	seen := map[string]bool{}
	for _, c := range codes {
		if seen[c] {
			t.Fatalf("duplicate %s", c)
		}
		seen[c] = true
	}
}

func TestDefaultMaxPending(t *testing.T) {
	m, _ := newM()
	if m.MaxPending != 10000 {
		t.Fatalf("MaxPending = %d", m.MaxPending)
	}
}

func TestStartFull(t *testing.T) {
	m, c := newM()
	m.MaxPending = 2
	m.Start()
	code, _, _, _ := m.Start()
	if _, _, _, err := m.Start(); err != ErrFull {
		t.Fatalf("derde start: %v, verwachtte ErrFull", err)
	}
	// Een geclaimde code staat niet meer open.
	if err := m.Claim(code, "https://a"); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := m.Start(); err != nil {
		t.Fatalf("na claim: %v", err)
	}
	if _, _, _, err := m.Start(); err != ErrFull {
		t.Fatalf("weer vol: %v", err)
	}
	// Verlopen codes staan ook niet meer open.
	c.add(10*time.Minute + time.Second)
	if _, _, _, err := m.Start(); err != nil {
		t.Fatalf("na verlopen: %v", err)
	}
}

func TestCleanupAmortized(t *testing.T) {
	m, c := newM()
	_, tokA, _, _ := m.Start()
	m.Start()
	c.add(20*time.Minute + time.Second) // beide voorbij bewaartijd
	m.mu.Lock()
	m.lastCleanup = c.now() // net opgeruimd
	m.mu.Unlock()
	m.Poll("x")
	m.mu.Lock()
	n := len(m.byToken)
	m.mu.Unlock()
	if n != 2 {
		t.Fatalf("binnen een seconde opgeruimd: %d items", n)
	}
	// Ook zonder opruimen is een verlopen item onbekend.
	if _, err := m.Poll(tokA); err != ErrUnknown {
		t.Fatalf("poll verlopen item: %v", err)
	}
	c.add(time.Second)
	m.Poll("x")
	m.mu.Lock()
	n = len(m.byToken)
	m.mu.Unlock()
	if n != 0 {
		t.Fatalf("na een seconde niet opgeruimd: %d items", n)
	}
}
