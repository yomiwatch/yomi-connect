package api_test

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yomiwatch/yomi-connect-sdk-go/protocol"
)

// customIP is what the custom URL hosts in the tests resolve to.
const customIP = "203.0.113.50"

type lookupStub struct {
	mu    sync.Mutex
	addrs []netip.Addr
	err   error
	hosts []string
}

func (l *lookupStub) LookupIP(_ context.Context, host string) ([]netip.Addr, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.hosts = append(l.hosts, host)
	return l.addrs, l.err
}

func (l *lookupStub) set(err error, addrs ...string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.err, l.addrs = err, nil
	for _, a := range addrs {
		l.addrs = append(l.addrs, netip.MustParseAddr(a))
	}
}

// A custom URL is only the server's web address once Connect has had the
// proof route on that URL sign a fresh nonce with the server's key.
func TestCustomURLVerified(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	e.yomi.addHost("media.mydomain.example", c.ID)
	if err := c.SetCustomURL(ctx, "https://media.mydomain.example"); err != nil {
		t.Fatal(err)
	}
	srv, _ := e.st.GetServer(ctx, c.ID)
	if !srv.CustomVerified() || srv.CustomCheck != protocol.PublicCheckOK {
		t.Fatalf("stored %+v", srv)
	}
	if e.dials.n() != 1 || e.dials.calls[0] != [2]string{"tcp4", customIP + ":443"} {
		t.Fatalf("dials %v", e.dials.calls)
	}
	host, nonce, _ := strings.Cut(e.yomi.proofs[0], " ")
	if host != "media.mydomain.example" || !protocol.ValidNonce(nonce) {
		t.Fatalf("proof request %q", e.yomi.proofs[0])
	}
	if !e.svc.KnownOrigin(ctx, "https://media.mydomain.example") {
		t.Fatal("verified custom URL not known")
	}
	// Setting the same URL again keeps the verification without a check.
	if err := c.SetCustomURL(ctx, "https://media.mydomain.example"); err != nil {
		t.Fatal(err)
	}
	if e.dials.n() != 1 {
		t.Fatalf("checked again: %v", e.dials.calls)
	}
}

func TestCustomURLPortAndHost(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	e.yomi.addHost("media.mydomain.example", c.ID)
	if err := c.SetCustomURL(ctx, "https://Media.MyDomain.Example:8443"); err != nil {
		t.Fatal(err)
	}
	if e.dials.calls[0] != [2]string{"tcp4", customIP + ":8443"} {
		t.Fatalf("dials %v", e.dials.calls)
	}
	if host, _, _ := strings.Cut(e.yomi.proofs[0], " "); host != "media.mydomain.example:8443" {
		t.Fatalf("proof Host %q", host)
	}
	if !e.svc.KnownOrigin(ctx, "https://media.mydomain.example:8443") || e.svc.KnownOrigin(ctx, "https://media.mydomain.example") {
		t.Fatal("wrong origins known")
	}
}

func TestCustomURLUnverified(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	// No Yomi server with this key answers on the URL (someone else's site).
	if err := c.SetCustomURL(ctx, "https://phish.example"); err != nil {
		t.Fatal(err)
	}
	srv, _ := e.st.GetServer(ctx, c.ID)
	if srv.CustomVerified() || srv.CustomCheck != protocol.PublicCheckNoProof || srv.CustomCheckedAt.IsZero() {
		t.Fatalf("stored %+v", srv)
	}
	if e.svc.KnownOrigin(ctx, "https://phish.example") {
		t.Fatal("unverified custom URL is known")
	}
	// A proof signed with another key does not count either.
	other := e.register(t)
	e.yomi.addHost("phish2.example", other.ID)
	if err := c.SetCustomURL(ctx, "https://phish2.example"); err != nil {
		t.Fatal(err)
	}
	if e.svc.KnownOrigin(ctx, "https://phish2.example") {
		t.Fatal("proof of another server accepted")
	}
}

// Connect never dials a custom URL host that resolves to a private,
// loopback or otherwise non-public address, or that does not resolve.
func TestCustomURLNotPublic(t *testing.T) {
	for _, tc := range []struct {
		err   error
		addrs []string
	}{
		{nil, []string{"192.168.1.5"}},
		{nil, []string{"127.0.0.1"}},
		{nil, []string{"100.64.0.1"}},
		{nil, nil},
		{errors.New("no such host"), nil},
	} {
		e := newEnv(t)
		c := e.register(t)
		e.yomi.addHost("media.mydomain.example", c.ID)
		e.lookup.set(tc.err, tc.addrs...)
		if err := c.SetCustomURL(ctx, "https://media.mydomain.example"); err != nil {
			t.Fatal(err)
		}
		if e.dials.n() != 0 {
			t.Fatalf("%v: dialed %v", tc.addrs, e.dials.calls)
		}
		if e.svc.KnownOrigin(ctx, "https://media.mydomain.example") {
			t.Fatalf("%v: known", tc.addrs)
		}
	}
	// The first public IPv4 address is used.
	e := newEnv(t)
	c := e.register(t)
	e.yomi.addHost("media.mydomain.example", c.ID)
	e.lookup.set(nil, "10.0.0.1", "198.51.100.4")
	c.SetCustomURL(ctx, "https://media.mydomain.example")
	if e.dials.n() != 1 || e.dials.calls[0][1] != "198.51.100.4:443" || !e.svc.KnownOrigin(ctx, "https://media.mydomain.example") {
		t.Fatalf("dials %v", e.dials.calls)
	}
}

func TestCustomURLChangedIsUnverified(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	e.yomi.addHost("media.mydomain.example", c.ID)
	if err := c.SetCustomURL(ctx, "https://media.mydomain.example"); err != nil {
		t.Fatal(err)
	}
	if err := c.SetCustomURL(ctx, "https://new.mydomain.example"); err != nil {
		t.Fatal(err)
	}
	srv, _ := e.st.GetServer(ctx, c.ID)
	if srv.CustomVerified() {
		t.Fatalf("stored %+v", srv)
	}
	if e.svc.KnownOrigin(ctx, "https://media.mydomain.example") || e.svc.KnownOrigin(ctx, "https://new.mydomain.example") {
		t.Fatal("old or new URL known")
	}
	// Switching to a LAN address drops the custom URL and its verification.
	if err := c.SetCustomURL(ctx, "https://media.mydomain.example"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PutAddress(ctx, protocol.AddressRequest{LANIP: "192.168.2.6", Port: 8098}); err != nil {
		t.Fatal(err)
	}
	if srv, _ := e.st.GetServer(ctx, c.ID); !srv.CustomVerifiedAt.IsZero() || srv.CustomCheck != "" {
		t.Fatalf("after LAN address %+v", srv)
	}
	if e.svc.KnownOrigin(ctx, "https://media.mydomain.example") {
		t.Fatal("old custom URL known")
	}
}

func TestCustomURLBlocked(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	e.yomi.addHost("media.mydomain.example", c.ID)
	if err := c.SetCustomURL(ctx, "https://media.mydomain.example"); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Block(ctx, c.ID, "phishing"); err != nil {
		t.Fatal(err)
	}
	if e.svc.KnownOrigin(ctx, "https://media.mydomain.example") {
		t.Fatal("blocked server known")
	}
	if err := e.svc.Unblock(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	// Unblocked, it needs a new check first.
	if e.svc.KnownOrigin(ctx, "https://media.mydomain.example") {
		t.Fatal("known right after unblock")
	}
	if _, err := e.svc.CheckCustomDue(ctx); err != nil {
		t.Fatal(err)
	}
	if !e.svc.KnownOrigin(ctx, "https://media.mydomain.example") {
		t.Fatal("not known after the check")
	}
}

// The hourly run checks verified custom URLs again once a day, and retries
// unverified ones every hour (a proxy that was not up yet, a server that
// set its URL before it listened).
func TestCheckCustomDue(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	if err := c.SetCustomURL(ctx, "https://media.mydomain.example"); err != nil {
		t.Fatal(err)
	}
	e.yomi.addHost("media.mydomain.example", c.ID) // the proxy is up now
	if n, _ := e.svc.CheckCustomDue(ctx); n != 0 {
		t.Fatalf("retried within the hour: %d", n)
	}
	e.clock.Add(time.Hour + time.Second)
	if n, err := e.svc.CheckCustomDue(ctx); n != 1 || err != nil {
		t.Fatalf("checked %d, %v", n, err)
	}
	if !e.svc.KnownOrigin(ctx, "https://media.mydomain.example") {
		t.Fatal("not verified by the retry")
	}
	e.clock.Add(23 * time.Hour)
	if n, _ := e.svc.CheckCustomDue(ctx); n != 0 {
		t.Fatalf("verified URL checked again within a day: %d", n)
	}
	e.yomi.setMode("no_proof")
	e.clock.Add(time.Hour + time.Second)
	if n, _ := e.svc.CheckCustomDue(ctx); n != 1 {
		t.Fatalf("daily check: %d", n)
	}
	if e.svc.KnownOrigin(ctx, "https://media.mydomain.example") {
		t.Fatal("still known after a failed daily check")
	}
}

// Checks of custom URLs share the per-address budget with checks of public
// addresses.
func TestCustomURLCheckLimitPerIP(t *testing.T) {
	e := newEnv(t)
	e.useChecks(t, "203.0.113.7:4000")
	c, priv := e.newServerKey(t)
	e.yomi.addHost("media.mydomain.example", c.ID)
	body := `{"customURL":"https://media.mydomain.example"}`
	if rec := e.addressRec(priv, c.ID, "203.0.113.7:4000", "", body); rec.Code != 204 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	srv, _ := e.st.GetServer(ctx, c.ID)
	if srv.CustomVerified() || srv.CustomCheck != protocol.PublicCheckRateLimited || e.dials.n() != 20 {
		t.Fatalf("dials %d, stored %+v", e.dials.n(), srv)
	}
}
