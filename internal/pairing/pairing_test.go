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
	code, tok, exp, err := m.Start("p", "")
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
	code, tok, _, _ := m.Start("p", "")
	if _, err := m.Claim(code, Claimed{ServerURL: "https://a.s.yomi.watch"}); err != nil {
		t.Fatal(err)
	}
	if u, err := m.Poll(tok); err != nil || u.ServerURL != "https://a.s.yomi.watch" {
		t.Fatalf("got %+v %v", u, err)
	}
	if _, err := m.Claim(code, Claimed{ServerURL: "https://b"}); err != ErrClaimed {
		t.Fatalf("want ErrClaimed, got %v", err)
	}
}

func TestClaimReturnsSecretHash(t *testing.T) {
	m, _ := newM()
	code, _, _, _ := m.Start("p", "hash-a")
	plain, _, _, _ := m.Start("p", "")
	if h, err := m.Claim(code, Claimed{ServerURL: "https://a"}); err != nil || h != "hash-a" {
		t.Fatalf("got %q %v", h, err)
	}
	if h, err := m.Claim(plain, Claimed{ServerURL: "https://a"}); err != nil || h != "" {
		t.Fatalf("unbound: got %q %v", h, err)
	}
	if h, err := m.Claim(code, Claimed{ServerURL: "https://b"}); err != ErrClaimed || h != "" {
		t.Fatalf("second claim: got %q %v", h, err)
	}
}

func TestClaimUnknownAndExpired(t *testing.T) {
	m, c := newM()
	if _, err := m.Claim("ZZZZZZ", Claimed{ServerURL: "x"}); err != ErrUnknown {
		t.Fatalf("got %v", err)
	}
	code, tok, _, _ := m.Start("p", "")
	c.add(10*time.Minute + time.Second)
	if _, err := m.Claim(code, Claimed{ServerURL: "x"}); err != ErrExpired {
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
	code, tok, _, _ := m.Start("p", "")
	m.Claim(code, Claimed{ServerURL: "https://a"})
	c.add(5 * time.Minute)
	m.Poll(tok)
	c.add(59 * time.Second)
	if u, err := m.Poll(tok); err != nil || u.ServerURL != "https://a" {
		t.Fatalf("within window: %q %v", u, err)
	}
	c.add(2 * time.Second)
	if _, err := m.Poll(tok); err != ErrUnknown {
		t.Fatalf("after window: %v", err)
	}
}

func TestClaimedPastExpiryStillPolls(t *testing.T) {
	m, c := newM()
	code, tok, _, _ := m.Start("p", "")
	m.Claim(code, Claimed{ServerURL: "https://a"})
	c.add(15 * time.Minute)
	if u, err := m.Poll(tok); err != nil || u.ServerURL != "https://a" {
		t.Fatalf("got %+v %v", u, err)
	}
}

func TestConcurrentStartsUnique(t *testing.T) {
	m, _ := newM()
	m.MaxPerPrefix = 1000
	const n = 500
	codes := make([]string, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i], _, _, _ = m.Start("p", "")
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
	if m.MaxPending != 10000 || m.MaxPerPrefix != 20 {
		t.Fatalf("MaxPending = %d, MaxPerPrefix = %d", m.MaxPending, m.MaxPerPrefix)
	}
}

func TestStartFull(t *testing.T) {
	m, c := newM()
	m.MaxPending = 2
	m.Start("p", "")
	code, _, _, _ := m.Start("p", "")
	if _, _, _, err := m.Start("p", ""); err != ErrFull {
		t.Fatalf("third start: %v, expected ErrFull", err)
	}
	// A claimed code is no longer pending.
	if _, err := m.Claim(code, Claimed{ServerURL: "https://a"}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := m.Start("p", ""); err != nil {
		t.Fatalf("after claim: %v", err)
	}
	if _, _, _, err := m.Start("p", ""); err != ErrFull {
		t.Fatalf("full again: %v", err)
	}
	// Expired codes are no longer pending either.
	c.add(10*time.Minute + time.Second)
	if _, _, _, err := m.Start("p", ""); err != nil {
		t.Fatalf("after expiry: %v", err)
	}
}

func TestCleanupDropsOldItems(t *testing.T) {
	m, c := newM()
	_, tokA, _, _ := m.Start("p", "")
	c.add(time.Minute)
	_, tokB, _, _ := m.Start("p", "")
	c.add(19*time.Minute + time.Second) // A past retention, B not yet
	if _, err := m.Poll(tokA); err != ErrUnknown {
		t.Fatalf("poll A: %v", err)
	}
	if _, err := m.Poll(tokB); err != ErrExpired {
		t.Fatalf("poll B: %v", err)
	}
	m.mu.Lock()
	n, q := len(m.byToken), len(m.queue)
	m.mu.Unlock()
	if n != 1 || q != 1 {
		t.Fatalf("items %d, queue %d; expected 1 and 1", n, q)
	}
	c.add(time.Minute)
	m.Poll("x")
	m.mu.Lock()
	n, q = len(m.byToken), len(m.queue)
	m.mu.Unlock()
	if n != 0 || q != 0 {
		t.Fatalf("items %d, queue %d after retention", n, q)
	}
}

func TestStartPrefixFull(t *testing.T) {
	m, c := newM()
	m.MaxPerPrefix = 2
	m.Start("a", "")
	code, _, _, _ := m.Start("a", "")
	if _, _, _, err := m.Start("a", ""); err != ErrPrefixFull {
		t.Fatalf("third start for a: %v, expected ErrPrefixFull", err)
	}
	// Another prefix has its own budget.
	if _, _, _, err := m.Start("b", ""); err != nil {
		t.Fatalf("start for b: %v", err)
	}
	// Claiming frees a slot for the prefix.
	if _, err := m.Claim(code, Claimed{ServerURL: "https://a"}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := m.Start("a", ""); err != nil {
		t.Fatalf("after claim: %v", err)
	}
	if _, _, _, err := m.Start("a", ""); err != ErrPrefixFull {
		t.Fatalf("full again: %v", err)
	}
	// Expiry frees all slots.
	c.add(10*time.Minute + time.Second)
	if _, _, _, err := m.Start("a", ""); err != nil {
		t.Fatalf("after expiry: %v", err)
	}
}

// pendingCount recounts pending codes the slow way, to check the running
// counts.
func (m *Manager) pendingCount(now time.Time) (int, map[string]int) {
	n, per := 0, map[string]int{}
	for _, it := range m.byToken {
		if !it.claimed && !now.After(it.expires) {
			n++
			per[it.prefix]++
		}
	}
	return n, per
}

func TestRunningCountsMatch(t *testing.T) {
	m, c := newM()
	var codes []string
	for i := 0; i < 40; i++ {
		code, _, _, err := m.Start(string(rune('a'+i%3)), "")
		if err != nil {
			t.Fatal(err)
		}
		codes = append(codes, code)
		if i%5 == 0 {
			m.Claim(codes[i/2], Claimed{ServerURL: "https://x"})
		}
		c.add(30 * time.Second)
		m.mu.Lock()
		m.advance(c.now())
		n, per := m.pendingCount(c.now())
		if n != m.pendingN || len(per) != len(m.perPrefix) {
			t.Fatalf("step %d: pending %d vs %d, prefixes %v vs %v", i, n, m.pendingN, per, m.perPrefix)
		}
		for k, v := range per {
			if m.perPrefix[k] != v {
				t.Fatalf("step %d: prefix %s: %d vs %d", i, k, v, m.perPrefix[k])
			}
		}
		m.mu.Unlock()
	}
}

func TestPollGivesBothURLs(t *testing.T) {
	m, _ := newM()
	code, tok, _, _ := m.Start("p", "")
	want := Claimed{ServerURL: "https://a.s.yomi.watch:8098", LANURL: "https://lan.a.s.yomi.watch:8098"}
	if _, err := m.Claim(code, want); err != nil {
		t.Fatal(err)
	}
	if got, err := m.Poll(tok); err != nil || got != want {
		t.Fatalf("got %+v %v, want %+v", got, err, want)
	}
}
