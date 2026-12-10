package api_test

import (
	"context"
	"crypto/ed25519"
	"errors"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/yomiwatch/yomi-connect-sdk-go/protocol"
	"github.com/yomiwatch/yomi-connect/internal/api"
	"github.com/yomiwatch/yomi-connect/internal/dns"
	"github.com/yomiwatch/yomi-connect/internal/store"
)

// The public A record is only written after Connect connected to the
// request's source on the public port, saw a valid certificate for the
// server's name and got a signature with the server's key from the proof
// route.
func TestPublicAddressVerifiedBeforePublishing(t *testing.T) {
	e := newEnv(t)
	c, priv := e.newServerKey(t)
	res := addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", publicBody))
	if res.PublicIP != "203.0.113.7" || res.PublicCheck != protocol.PublicCheckOK {
		t.Fatalf("response %+v", res)
	}
	if got := e.mem.A(c.ID + "." + zone); got != "203.0.113.7" {
		t.Fatalf("A = %q", got)
	}
	if e.dials.n() != 1 || e.dials.calls[0] != [2]string{"tcp4", "203.0.113.7:8098"} {
		t.Fatalf("dials %v", e.dials.calls)
	}
	if e.yomi.proofCount() != 1 {
		t.Fatalf("proof requests %v", e.yomi.proofs)
	}
	host, nonce, _ := strings.Cut(e.yomi.proofs[0], " ")
	if host != c.ID+"."+zone+":8098" || !protocol.ValidNonce(nonce) {
		t.Fatalf("proof request %q", e.yomi.proofs[0])
	}
	srv, _ := e.st.GetServer(ctx, c.ID)
	if !srv.PublicVerified() || !srv.PublicVerifiedAt.Equal(e.clock.Now().UTC().Truncate(time.Second)) {
		t.Fatalf("stored %+v", srv)
	}
}

// Every way the check can fail keeps the name on the LAN IP, says why, and
// gives the LAN URL to pairing TVs.
func TestPublicAddressUnverifiedStaysOnLAN(t *testing.T) {
	plain, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	go func() {
		for {
			conn, err := plain.Accept()
			if err != nil {
				return
			}
			conn.Write([]byte("HTTP/1.1 400 Bad Request\r\n\r\n"))
			conn.Close()
		}
	}()
	for _, tc := range []struct {
		name, mode string
		dial       func(e *env) func(context.Context) (net.Conn, error)
		want       string
	}{
		{"refused", "", func(*env) func(context.Context) (net.Conn, error) { return refused }, protocol.PublicCheckRefused},
		{"timeout", "", func(*env) func(context.Context) (net.Conn, error) {
			return func(context.Context) (net.Conn, error) { return nil, errors.New("i/o timeout") }
		}, protocol.PublicCheckTimeout},
		{"no tls", "", func(*env) func(context.Context) (net.Conn, error) { return dialTo(plain.Addr().String()) }, protocol.PublicCheckNoTLS},
		{"wrong certificate", "wrong_cert", nil, protocol.PublicCheckWrongCertificate},
		{"no proof route (older server)", "no_proof", nil, protocol.PublicCheckNoProof},
		{"signature with another key", "bad_sig", nil, protocol.PublicCheckNoProof},
		{"not JSON", "garbage", nil, protocol.PublicCheckNoProof},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.yomi.setMode(tc.mode)
			if tc.dial != nil {
				e.dials.dial = tc.dial(e)
			}
			c, priv := e.newServerKey(t)
			res := addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", publicBody))
			want := protocol.AddressResponse{Hostname: c.ID + "." + zone, LANHostname: "lan." + c.ID + "." + zone, PublicCheck: tc.want}
			if res != want {
				t.Fatalf("response %+v, want %+v", res, want)
			}
			if got := e.mem.A(c.ID + "." + zone); got != "192.168.2.6" {
				t.Fatalf("A = %q", got)
			}
			if got := pairWith(t, e, c).ServerURL; got != "https://"+c.ID+"."+zone+":8098" {
				t.Fatalf("serverURL %q", got)
			}
		})
	}
}

// A certificate from a CA that is not trusted is a wrong certificate too.
func TestPublicAddressNeedsTrustedCertificate(t *testing.T) {
	e := newEnvCfg(t, dns.NewMemory(), func(c *api.Config) { c.VerifyRoots = nil })
	c, priv := e.newServerKey(t)
	res := addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", publicBody))
	if res.PublicIP != "" || res.PublicCheck != protocol.PublicCheckWrongCertificate {
		t.Fatalf("response %+v", res)
	}
}

// A verified address is not checked again on every update; a new public IP
// or port is, and a failure there points the name back at the LAN IP.
func TestPublicAddressRecheckedOnChange(t *testing.T) {
	e := newEnv(t)
	c, priv := e.newServerKey(t)
	addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", publicBody))
	res := addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", publicBody))
	if e.dials.n() != 1 || res.PublicIP != "203.0.113.7" || res.PublicCheck != protocol.PublicCheckOK {
		t.Fatalf("dials %d, response %+v", e.dials.n(), res)
	}
	res = addressResponse(t, e.addressRec(priv, c.ID, "198.51.100.9:4000", "", publicBody))
	if e.dials.n() != 2 || e.dials.calls[1][1] != "198.51.100.9:8098" || res.PublicIP != "198.51.100.9" {
		t.Fatalf("dials %v, response %+v", e.dials.calls, res)
	}
	e.yomi.setMode("no_proof")
	res = addressResponse(t, e.addressRec(priv, c.ID, "198.51.100.9:4000", "", `{"lanIP":"192.168.2.6","port":8098,"publicPort":9443}`))
	if e.dials.n() != 3 || e.dials.calls[2][1] != "198.51.100.9:9443" || res.PublicIP != "" || res.PublicCheck != protocol.PublicCheckNoProof {
		t.Fatalf("dials %v, response %+v", e.dials.calls, res)
	}
	if got := e.mem.A(c.ID + "." + zone); got != "192.168.2.6" {
		t.Fatalf("A = %q", got)
	}
}

// After a failed check of the same address, Connect waits 10 minutes before
// checking again; the update reports the last result meanwhile.
func TestPublicAddressRetryAfterFailure(t *testing.T) {
	e := newEnv(t)
	e.yomi.setMode("no_proof")
	c, priv := e.newServerKey(t)
	addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", publicBody))
	e.yomi.setMode("")
	e.clock.Add(5 * time.Minute)
	res := addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", publicBody))
	if e.dials.n() != 1 || res.PublicIP != "" || res.PublicCheck != protocol.PublicCheckNoProof {
		t.Fatalf("dials %d, response %+v", e.dials.n(), res)
	}
	e.clock.Add(5 * time.Minute)
	res = addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", publicBody))
	if e.dials.n() != 2 || res.PublicIP != "203.0.113.7" || res.PublicCheck != protocol.PublicCheckOK {
		t.Fatalf("dials %d, response %+v", e.dials.n(), res)
	}
	if got := e.mem.A(c.ID + "." + zone); got != "203.0.113.7" {
		t.Fatalf("A = %q", got)
	}
}

// Checks are limited like reachability checks: 10 per hour per server.
func TestPublicCheckRateLimit(t *testing.T) {
	e := newEnv(t)
	c, priv := e.newServerKey(t)
	for i := range 10 {
		// Alternate the port so every update needs a check.
		body := `{"lanIP":"192.168.2.6","port":8098,"publicPort":` + []string{"8098", "9443"}[i%2] + `}`
		if res := addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", body)); res.PublicCheck != protocol.PublicCheckOK {
			t.Fatalf("check %d: %+v", i, res)
		}
	}
	res := addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", publicBody))
	if e.dials.n() != 10 || res.PublicIP != "" || res.PublicCheck != protocol.PublicCheckRateLimited {
		t.Fatalf("dials %d, response %+v", e.dials.n(), res)
	}
	if got := e.mem.A(c.ID + "." + zone); got != "192.168.2.6" {
		t.Fatalf("A = %q", got)
	}
	e.clock.Add(time.Hour)
	if res := addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", publicBody)); res.PublicCheck != protocol.PublicCheckOK {
		t.Fatalf("after an hour: %+v", res)
	}
}

// Turning internet access off needs no check.
func TestPublicOffNeedsNoCheck(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	res, err := c.PutAddress(ctx, protocol.AddressRequest{LANIP: "192.168.2.6", Port: 8098})
	if err != nil || res.PublicCheck != "" || e.dials.n() != 0 {
		t.Fatalf("response %+v, %v, dials %d", res, err, e.dials.n())
	}
}

// Once a day Connect checks every published public address again, also for
// servers that stopped sending updates; a failure points the name back at
// the LAN IP.
func TestReverifyDaily(t *testing.T) {
	e := newEnv(t)
	okSrv, okPriv := e.newServerKey(t)
	badSrv, badPriv := e.newServerKey(t)
	addressResponse(t, e.addressRec(okPriv, okSrv.ID, "203.0.113.7:4000", "", publicBody))
	addressResponse(t, e.addressRec(badPriv, badSrv.ID, "198.51.100.9:4000", "", publicBody))
	e.clock.Add(23 * time.Hour)
	if checked, unpublished, err := e.svc.ReverifyDue(ctx); checked != 0 || unpublished != 0 || err != nil {
		t.Fatalf("before a day: %d, %d, %v", checked, unpublished, err)
	}
	e.clock.Add(2 * time.Hour)
	e.yomi.add(badSrv.ID, newKey(t)) // now answers with another key
	checked, unpublished, err := e.svc.ReverifyDue(ctx)
	if checked != 2 || unpublished != 1 || err != nil {
		t.Fatalf("ReverifyDue = %d, %d, %v", checked, unpublished, err)
	}
	if got := e.mem.A(okSrv.ID + "." + zone); got != "203.0.113.7" {
		t.Fatalf("ok A = %q", got)
	}
	if got := e.mem.A(badSrv.ID + "." + zone); got != "192.168.2.6" {
		t.Fatalf("bad A = %q", got)
	}
	ok, _ := e.st.GetServer(ctx, okSrv.ID)
	bad, _ := e.st.GetServer(ctx, badSrv.ID)
	if !ok.PublicVerifiedAt.Equal(e.clock.Now().UTC().Truncate(time.Second)) || bad.PublicVerified() || bad.PublicCheck != protocol.PublicCheckNoProof {
		t.Fatalf("ok %+v, bad %+v", ok, bad)
	}
	if got := pairWith(t, e, badSrv).ServerURL; got != "https://"+badSrv.ID+"."+zone+":8098" {
		t.Fatalf("serverURL %q", got)
	}
	// Nothing is due right after.
	if checked, _, _ := e.svc.ReverifyDue(ctx); checked != 0 {
		t.Fatalf("checked %d again", checked)
	}
}

// signedRec sends a signed request straight to the handler.
func (e *env) signedRec(priv ed25519.PrivateKey, id, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = "203.0.113.7:4000"
	req.Header.Set("Authorization", protocol.SignRequest(priv, id, method, path, e.clock.Now(), []byte(body)))
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func TestBlockRemovesNamesAndRefusesServer(t *testing.T) {
	e := newEnv(t)
	c, priv := e.newServerKey(t)
	addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", publicBody))
	if err := c.SetChallenge(ctx, "token-1"); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Block(ctx, c.ID, "phishing, report 2026-11-26"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{c.ID + "." + zone, "lan." + c.ID + "." + zone} {
		if got := e.mem.A(name); got != "" {
			t.Fatalf("%s A = %q", name, got)
		}
	}
	if got := e.mem.TXT("_acme-challenge." + c.ID + "." + zone); len(got) != 0 {
		t.Fatalf("TXT = %v", got)
	}
	srv, _ := e.st.GetServer(ctx, c.ID)
	if !srv.Blocked() || srv.BlockedReason != "phishing, report 2026-11-26" {
		t.Fatalf("stored %+v", srv)
	}
	ps := startPair(t, e)
	for _, r := range []struct{ method, path, body string }{
		{"PUT", "/v1/servers/" + c.ID + "/address", publicBody},
		{"PUT", "/v1/servers/" + c.ID + "/acme-challenge", `{"value":"token-2"}`},
		{"POST", "/v1/servers/" + c.ID + "/reachability", `{"port":8098}`},
		{"POST", "/v1/pair/claim", `{"code":"` + ps.Code + `"}`},
		{"GET", "/v1/config", ""},
	} {
		rec := e.signedRec(priv, c.ID, r.method, r.path, r.body)
		if rec.Code != 403 || errorCode(rec) != protocol.CodeServerBlocked {
			t.Errorf("%s %s: %d %s", r.method, r.path, rec.Code, rec.Body)
		}
	}
	if e.mem.A(c.ID+"."+zone) != "" || len(e.mem.TXT("_acme-challenge."+c.ID+"."+zone)) != 0 {
		t.Fatal("a refused request changed DNS")
	}
	// Another server's signature still does not reveal the block.
	_, other := e.newServerKey(t)
	rec := e.signedRec(other, c.ID, "GET", "/v1/config", "")
	if rec.Code != 401 {
		t.Fatalf("wrong key: %d %s", rec.Code, rec.Body)
	}
	if err := e.svc.Block(ctx, "abcdefghjk", ""); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("Block unknown: %v", err)
	}
}

// Unblocking restores both names at the LAN IP; the public address needs a
// new check on the server's next update.
func TestUnblockRestoresLANNames(t *testing.T) {
	e := newEnv(t)
	c, priv := e.newServerKey(t)
	addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", publicBody))
	if err := e.svc.Block(ctx, c.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Unblock(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{c.ID + "." + zone, "lan." + c.ID + "." + zone} {
		if got := e.mem.A(name); got != "192.168.2.6" {
			t.Fatalf("%s A = %q", name, got)
		}
	}
	if rec := e.signedRec(priv, c.ID, "GET", "/v1/config", ""); rec.Code != 200 {
		t.Fatalf("config after unblock: %d %s", rec.Code, rec.Body)
	}
	res := addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", publicBody))
	if res.PublicIP != "203.0.113.7" || e.dials.n() != 2 {
		t.Fatalf("response %+v, dials %d", res, e.dials.n())
	}
	if err := e.svc.Unblock(ctx, "abcdefghjk"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("Unblock unknown: %v", err)
	}
}

// blockingDNS blocks the server (as the operator's command in another
// process would) right after the API wrote an A record.
type blockingDNS struct {
	*dns.Memory
	st   *store.Store
	id   string
	once bool
}

func (b *blockingDNS) SetA(ctx context.Context, name, ip string) error {
	err := b.Memory.SetA(ctx, name, ip)
	if !b.once && b.id != "" {
		b.once = true
		b.st.Block(ctx, b.id, "", time.Now())
		b.Memory.DeleteA(ctx, "lan."+b.id+"."+zone)
	}
	return err
}

// A block that lands while an address update is under way still wins: the
// update notices it when it stores the address and removes what it wrote.
func TestBlockDuringAddressUpdate(t *testing.T) {
	d := &blockingDNS{Memory: dns.NewMemory()}
	e := newEnvWith(t, d)
	d.st = e.st
	c, priv := e.newServerKey(t)
	d.id = c.ID
	rec := e.addressRec(priv, c.ID, "203.0.113.7:4000", "", publicBody)
	if rec.Code != 403 || errorCode(rec) != protocol.CodeServerBlocked {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	for _, name := range []string{c.ID + "." + zone, "lan." + c.ID + "." + zone} {
		if got := d.A(name); got != "" {
			t.Fatalf("%s A = %q", name, got)
		}
	}
}

// A blocked server is not re-verified (its records are gone).
func TestReverifySkipsBlocked(t *testing.T) {
	e := newEnv(t)
	c, priv := e.newServerKey(t)
	addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", publicBody))
	if err := e.svc.Block(ctx, c.ID, ""); err != nil {
		t.Fatal(err)
	}
	e.clock.Add(25 * time.Hour)
	if checked, _, err := e.svc.ReverifyDue(ctx); checked != 0 || err != nil {
		t.Fatalf("checked %d, %v", checked, err)
	}
	if got := e.mem.A(c.ID + "." + zone); got != "" {
		t.Fatalf("A = %q", got)
	}
}

func TestPublicOnlyVerifiedBeforePublishing(t *testing.T) {
	e := newEnv(t)
	c, priv := e.newServerKey(t)
	res := addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", publicOnlyBody))
	if res.PublicIP != "203.0.113.7" || res.PublicCheck != protocol.PublicCheckOK || res.LANHostname != "" {
		t.Fatalf("response %+v", res)
	}
	if got := e.mem.A(c.ID + "." + zone); got != "203.0.113.7" {
		t.Fatalf("A = %q", got)
	}
}

func TestPublicOnlyUnverifiedHasNoRecord(t *testing.T) {
	e := newEnv(t)
	c, priv := e.newServerKey(t)
	e.yomi.setMode("no_proof")
	res := addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", publicOnlyBody))
	if res.PublicCheck == protocol.PublicCheckOK || res.PublicIP != "" {
		t.Fatalf("response %+v", res)
	}
	if got := e.mem.A(c.ID + "." + zone); got != "" {
		t.Fatalf("A = %q", got)
	}
}

// Without a LAN IP there is nothing to fall back to: a failing re-check
// deletes the name instead of setting it to "".
func TestPublicOnlyReverifyFailureDeletesRecord(t *testing.T) {
	e := newStrictEnv(t)
	c, priv := e.newServerKey(t)
	addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", publicOnlyBody))
	if got := e.mem.A(c.ID + "." + zone); got != "203.0.113.7" {
		t.Fatalf("A = %q", got)
	}
	e.clock.Add(25 * time.Hour)
	e.yomi.add(c.ID, newKey(t)) // now answers with another key
	checked, unpublished, err := e.svc.ReverifyDue(ctx)
	if checked != 1 || unpublished != 1 || err != nil {
		t.Fatalf("ReverifyDue = %d, %d, %v", checked, unpublished, err)
	}
	if got := e.mem.A(c.ID + "." + zone); got != "" {
		t.Fatalf("A = %q", got)
	}
	srv, _ := e.st.GetServer(ctx, c.ID)
	if srv.PublicVerified() || srv.PublicCheck != protocol.PublicCheckNoProof {
		t.Fatalf("stored %+v", srv)
	}
}

func TestPublicOnlyUnblock(t *testing.T) {
	e := newStrictEnv(t)
	c, priv := e.newServerKey(t)
	addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", publicOnlyBody))
	if err := e.svc.Block(ctx, c.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Unblock(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{c.ID + "." + zone, "lan." + c.ID + "." + zone} {
		if got := e.mem.A(name); got != "" {
			t.Fatalf("%s A = %q", name, got)
		}
	}
	srv, _ := e.st.GetServer(ctx, c.ID)
	if srv.LANRecordSet || srv.PublicVerified() || srv.Blocked() {
		t.Fatalf("stored %+v", srv)
	}
	// The next update brings the check and the name back.
	res := addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", publicOnlyBody))
	if res.PublicIP != "203.0.113.7" || e.mem.A(c.ID+"."+zone) != "203.0.113.7" {
		t.Fatalf("response %+v", res)
	}
}

// useChecks has two new servers each use their 10 checks of a public
// address from remote, 20 in all.
func (e *env) useChecks(t *testing.T, remote string) {
	t.Helper()
	for range 2 {
		c, priv := e.newServerKey(t)
		for i := range 10 {
			body := `{"lanIP":"192.168.2.6","port":8098,"publicPort":` + []string{"8098", "9443"}[i%2] + `}`
			if res := addressResponse(t, e.addressRec(priv, c.ID, remote, "", body)); res.PublicCheck != protocol.PublicCheckOK {
				t.Fatalf("check %d: %+v", i, res)
			}
		}
	}
}

// Checks are also limited per source address (20 per hour), so one address
// with many registered servers cannot use up the global budget for everyone.
func TestPublicCheckLimitPerIP(t *testing.T) {
	e := newEnv(t)
	e.useChecks(t, "203.0.113.7:4000")
	c, priv := e.newServerKey(t)
	res := addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", publicBody))
	if res.PublicIP != "" || res.PublicCheck != protocol.PublicCheckRateLimited || e.dials.n() != 20 {
		t.Fatalf("dials %d, response %+v", e.dials.n(), res)
	}
	// Another address has its own budget.
	if res := addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.8:4000", "", publicBody)); res.PublicCheck != protocol.PublicCheckOK {
		t.Fatalf("other address: %+v", res)
	}
	e.clock.Add(time.Hour)
	o, privO := e.newServerKey(t)
	if res := addressResponse(t, e.addressRec(privO, o.ID, "203.0.113.7:4000", "", publicBody)); res.PublicCheck != protocol.PublicCheckOK {
		t.Fatalf("after an hour: %+v", res)
	}
}

// Connect reads at most a few KB of the proof route's answer, headers
// included, so a server cannot make it buffer an endless header line.
func TestPublicCheckBoundsTheAnswer(t *testing.T) {
	e := newEnv(t)
	e.yomi.setMode("huge_header")
	c, priv := e.newServerKey(t)
	res := addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", publicBody))
	if res.PublicIP != "" || res.PublicCheck != protocol.PublicCheckNoProof {
		t.Fatalf("response %+v", res)
	}
}
