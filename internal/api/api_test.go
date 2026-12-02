package api_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	mrand "math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yomiwatch/yomi-connect-sdk-go/client"
	"github.com/yomiwatch/yomi-connect-sdk-go/protocol"
	"github.com/yomiwatch/yomi-connect/internal/api"
	"github.com/yomiwatch/yomi-connect/internal/dns"
	"github.com/yomiwatch/yomi-connect/internal/ids"
	"github.com/yomiwatch/yomi-connect/internal/pairing"
	"github.com/yomiwatch/yomi-connect/internal/store"
)

const zone = "yomi.direct"

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type env struct {
	srv   *httptest.Server
	h     http.Handler
	svc   *api.Service
	st    *store.Store
	mem   *dns.Memory
	clock *clock
	// yomi answers the public-address check for servers made by register
	// and newServerKey; dials records where Connect connected to.
	yomi  *fakeYomi
	dials *dialRecorder
	// lookup answers Connect's DNS lookups of custom URL hosts.
	lookup *lookupStub
}

func newEnvWith(t *testing.T, d dns.Provider) *env { return newEnvCfg(t, d, nil) }

func newEnvCfg(t *testing.T, d dns.Provider, mod func(*api.Config)) *env {
	t.Helper()
	return newEnvFull(t, d, mod, nil)
}

func newEnvFull(t *testing.T, d dns.Provider, mod func(*api.Config), pmod func(*pairing.Manager)) *env {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	clk := &clock{t: time.Now()}
	yomi := newFakeYomi(t)
	dials := &dialRecorder{dial: dialTo(yomi.addr())}
	lookup := &lookupStub{addrs: []netip.Addr{netip.MustParseAddr(customIP)}}
	cfg := api.Config{
		LookupIP:       lookup.LookupIP,
		Zone:           zone,
		TMDBKey:        "tmdb-secret",
		AllowedOrigins: []string{"https://yomiwatch.github.io"},
		Now:            clk.Now,
		DialReach:      dials.DialReach,
		VerifyRoots:    yomi.roots,
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if mod != nil {
		mod(&cfg)
	}
	pm := pairing.New(clk.Now)
	if pmod != nil {
		pmod(pm)
	}
	h := api.New(cfg, st, d, pm)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	e := &env{srv: srv, h: h, svc: h, st: st, clock: clk, yomi: yomi, dials: dials, lookup: lookup}
	if m, ok := d.(*dns.Memory); ok {
		e.mem = m
	}
	return e
}

func newEnv(t *testing.T) *env { return newEnvWith(t, dns.NewMemory()) }

func newKey(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return priv
}

// register returns a registered client that uses the fake clock.
func (e *env) register(t *testing.T) *client.Client {
	t.Helper()
	priv := newKey(t)
	c := client.New(e.srv.URL, priv, "")
	c.Now = e.clock.Now
	res, err := c.Register(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	e.yomi.add(c.ID, priv)
	if c.ID == "" || res.ID != c.ID || res.Hostname != c.ID+"."+zone {
		t.Fatalf("register: %+v, c.ID=%q", res, c.ID)
	}
	return c
}

// wantError checks that err is a *client.Error with the given status and code
// and a non-empty message.
func wantError(t *testing.T, err error, status int, code string) {
	t.Helper()
	var ce *client.Error
	if !errors.As(err, &ce) {
		t.Fatalf("expected *client.Error with status %d, got %v", status, err)
	}
	if ce.Status != status || ce.Code != code {
		t.Fatalf("got %d %s (%q), expected %d %s", ce.Status, ce.Code, ce.Message, status, code)
	}
	if ce.Message == "" {
		t.Fatalf("empty error message for status %d", status)
	}
}

// readError decodes an error response body and checks the status and code.
func readError(t *testing.T, resp *http.Response, status int, code string) {
	t.Helper()
	var er protocol.ErrorResponse
	if err := json.NewDecoder(resp.Body).Decode(&er); err != nil {
		t.Fatalf("status %d: decoding error body: %v", resp.StatusCode, err)
	}
	if resp.StatusCode != status || er.Code != code || er.Message == "" {
		t.Fatalf("got %d %+v, expected %d %s", resp.StatusCode, er, status, code)
	}
}

var ctx = context.Background()

func TestRegisterAndSetAddress(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	if err := c.SetAddress(ctx, "192.168.2.6", 8443); err != nil {
		t.Fatal(err)
	}
	if got := e.mem.A(c.ID + "." + zone); got != "192.168.2.6" {
		t.Fatalf("A record = %q", got)
	}
	srv, err := e.st.GetServer(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if srv.LANIP != "192.168.2.6" || srv.Port != 8443 {
		t.Fatalf("stored: %+v", srv)
	}
}

func TestSetCustomURL(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	if err := c.SetCustomURL(ctx, "https://media.mydomain.example"); err != nil {
		t.Fatal(err)
	}
	srv, _ := e.st.GetServer(ctx, c.ID)
	if srv.CustomURL != "https://media.mydomain.example" {
		t.Fatalf("stored: %+v", srv)
	}
	wantError(t, c.SetCustomURL(ctx, "https://abc.yomi.direct"), 400, protocol.CodeInvalidCustomURL)
	wantError(t, c.SetCustomURL(ctx, "http://media.mydomain.example"), 400, protocol.CodeInvalidCustomURL)
}

func TestRegisterRejectsBadKey(t *testing.T) {
	e := newEnv(t)
	for body, code := range map[string]string{
		`{"publicKey":"abc"}`: protocol.CodeInvalidPublicKey,
		`{"publicKey":"` + base64.StdEncoding.EncodeToString(make([]byte, 32)) + `="}`:   protocol.CodeInvalidPublicKey,
		`{"publicKey":"` + base64.RawURLEncoding.EncodeToString(make([]byte, 31)) + `"}`: protocol.CodeInvalidPublicKey,
		`{}`:   protocol.CodeInvalidPublicKey,
		`nope`: protocol.CodeInvalidJSON,
	} {
		resp, err := http.Post(e.srv.URL+"/v1/servers", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		var er protocol.ErrorResponse
		json.NewDecoder(resp.Body).Decode(&er)
		resp.Body.Close()
		if resp.StatusCode != 400 || er.Code != code || er.Message == "" {
			t.Errorf("%s: status %d, error %+v, expected code %s", body, resp.StatusCode, er, code)
		}
	}
}

func TestSetAddressRejectsPublicIP(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	wantError(t, c.SetAddress(ctx, "8.8.8.8", 8443), 400, protocol.CodeInvalidLANIP)
	if got := e.mem.A(c.ID + "." + zone); got != "" {
		t.Fatalf("A record set: %q", got)
	}
	wantError(t, c.SetAddress(ctx, "192.168.2.6", 0), 400, protocol.CodeInvalidPort)
	wantError(t, c.SetAddress(ctx, "192.168.2.6", 65536), 400, protocol.CodeInvalidPort)
}

type failingDNS struct{}

func (failingDNS) SetA(context.Context, string, string) error      { return errors.New("broken") }
func (failingDNS) SetTXT(context.Context, string, string) error    { return errors.New("broken") }
func (failingDNS) DeleteTXT(context.Context, string, string) error { return errors.New("broken") }
func (failingDNS) DeleteA(context.Context, string) error           { return errors.New("broken") }
func (failingDNS) ClearTXT(context.Context, string) error          { return errors.New("broken") }

func TestSetAddressDNSFailure(t *testing.T) {
	e := newEnvWith(t, failingDNS{})
	c := e.register(t)
	wantError(t, c.SetAddress(ctx, "192.168.2.6", 8443), 502, protocol.CodeDNSFailed)
	srv, err := e.st.GetServer(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if srv.LANIP != "" || srv.Port != 0 {
		t.Fatalf("stored anyway: %+v", srv)
	}
	wantError(t, c.SetChallenge(ctx, "abc"), 502, protocol.CodeDNSFailed)
	wantError(t, c.ClearChallenge(ctx, "abc"), 502, protocol.CodeDNSFailed)
}

// signedRequest sends a signed request and returns the status and the
// decoded error code ("" if the body is not an error response).
func signedRequest(t *testing.T, e *env, priv ed25519.PrivateKey, id, method, path string, body []byte, ts time.Time) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, e.srv.URL+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", protocol.SignRequest(priv, id, method, path, ts, body))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var er protocol.ErrorResponse
	json.NewDecoder(resp.Body).Decode(&er)
	return resp.StatusCode, er.Code
}

func TestSignatureFromOtherServer(t *testing.T) {
	e := newEnv(t)
	privA := newKey(t)
	a := client.New(e.srv.URL, privA, "")
	a.Now = e.clock.Now
	if _, err := a.Register(ctx); err != nil {
		t.Fatal(err)
	}
	b := e.register(t)

	// A signs (correctly, with its own key and id) a request for B's path.
	body := []byte(`{"lanIP":"192.168.2.7","port":8443}`)
	st, code := signedRequest(t, e, privA, a.ID, "PUT", "/v1/servers/"+b.ID+"/address", body, e.clock.Now())
	if st != 403 || code != protocol.CodeForbidden {
		t.Fatalf("B's path: %d %s, expected 403 %s", st, code, protocol.CodeForbidden)
	}
	// A claims to be B, but signs with its own key.
	st, code = signedRequest(t, e, privA, b.ID, "PUT", "/v1/servers/"+b.ID+"/address", body, e.clock.Now())
	if st != 401 || code != protocol.CodeInvalidSignature {
		t.Fatalf("B's id with A's key: %d %s, expected 401 %s", st, code, protocol.CodeInvalidSignature)
	}
	if got := e.mem.A(b.ID + "." + zone); got != "" {
		t.Fatalf("B's A record changed: %q", got)
	}
	// Signature for a different path than requested.
	req, _ := http.NewRequest("PUT", e.srv.URL+"/v1/servers/"+a.ID+"/address", bytes.NewReader(body))
	req.Header.Set("Authorization", protocol.SignRequest(privA, a.ID, "PUT", "/v1/servers/"+a.ID+"/acme-challenge", e.clock.Now(), body))
	r2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	r2.Body.Close()
	if r2.StatusCode != 401 {
		t.Fatalf("other path signed: status %d", r2.StatusCode)
	}
	// Garbage signature with an existing id and someone else's path: 401, not
	// 403, so the existence of an id cannot be probed.
	req, _ = http.NewRequest("PUT", e.srv.URL+"/v1/servers/"+b.ID+"/address", bytes.NewReader(body))
	req.Header.Set("Authorization", "Yomi-Sig id="+a.ID+",ts="+strconv.FormatInt(e.clock.Now().Unix(), 10)+",sig=AAAA")
	r4, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	r4.Body.Close()
	if r4.StatusCode != 401 {
		t.Fatalf("garbage signature with other path: status %d, expected 401", r4.StatusCode)
	}
	// Unknown id, missing header.
	if st, code := signedRequest(t, e, privA, "unknown234", "GET", "/v1/config", nil, e.clock.Now()); st != 401 || code != protocol.CodeInvalidSignature {
		t.Fatalf("unknown id: %d %s", st, code)
	}
	r3, err := http.Get(e.srv.URL + "/v1/config")
	if err != nil {
		t.Fatal(err)
	}
	defer r3.Body.Close()
	readError(t, r3, 401, protocol.CodeInvalidSignature)

	// Wrong key via the client.
	wrong := client.New(e.srv.URL, newKey(t), a.ID)
	wrong.Now = e.clock.Now
	wantError(t, wrong.SetAddress(ctx, "192.168.2.6", 8443), 401, protocol.CodeInvalidSignature)

	// The service's clock is 301 s ahead of the client's.
	stale := client.New(e.srv.URL, privA, a.ID)
	signTime := e.clock.Now()
	stale.Now = func() time.Time { return signTime }
	if _, err := stale.Config(ctx); err != nil {
		t.Fatal(err)
	}
	e.clock.Add(301 * time.Second)
	_, err = stale.Config(ctx)
	wantError(t, err, 401, protocol.CodeInvalidSignature)
}

func startPair(t *testing.T, e *env) protocol.PairStartResponse {
	t.Helper()
	resp, err := http.Post(e.srv.URL+"/v1/pair", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 201 {
		t.Fatalf("pair start: %d", resp.StatusCode)
	}
	var ps protocol.PairStartResponse
	if err := json.NewDecoder(resp.Body).Decode(&ps); err != nil {
		t.Fatal(err)
	}
	if len(ps.Code) != 6 || ps.PollToken == "" || ps.ExpiresAt.IsZero() {
		t.Fatalf("pair start: %+v", ps)
	}
	return ps
}

func poll(t *testing.T, e *env, token string) (int, []byte) {
	t.Helper()
	resp, err := http.Get(e.srv.URL + "/v1/pair/" + token)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	buf.ReadFrom(resp.Body)
	return resp.StatusCode, buf.Bytes()
}

func TestPairingFlow(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	if err := c.SetAddress(ctx, "192.168.2.6", 8443); err != nil {
		t.Fatal(err)
	}
	ps := startPair(t, e)
	if st, body := poll(t, e, ps.PollToken); st != 202 || strings.TrimSpace(string(body)) != "{}" {
		t.Fatalf("pending poll: %d %s", st, body)
	}
	typed := strings.ToLower(protocol.FormatCode(ps.Code))
	if _, err := c.ClaimPairing(ctx, typed); err != nil {
		t.Fatal(err)
	}
	st, body := poll(t, e, ps.PollToken)
	if st != 200 {
		t.Fatalf("poll: %d %s", st, body)
	}
	var pr protocol.PairPollResponse
	if err := json.Unmarshal(body, &pr); err != nil {
		t.Fatal(err)
	}
	if want := "https://" + c.ID + "." + zone + ":8443"; pr.ServerURL != want {
		t.Fatalf("serverURL = %q, want %q", pr.ServerURL, want)
	}
}

func TestClaimWithoutAddress(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	ps := startPair(t, e)
	wantError(t, claimErr(c.ClaimPairing(ctx, ps.Code)), 412, protocol.CodeNoAddress)
}

func TestClaimTwice(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	if err := c.SetAddress(ctx, "192.168.2.6", 8443); err != nil {
		t.Fatal(err)
	}
	ps := startPair(t, e)
	if _, err := c.ClaimPairing(ctx, ps.Code); err != nil {
		t.Fatal(err)
	}
	wantError(t, claimErr(c.ClaimPairing(ctx, ps.Code)), 409, protocol.CodePairingCodeClaimed)
}

func TestClaimExpired(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	if err := c.SetAddress(ctx, "192.168.2.6", 8443); err != nil {
		t.Fatal(err)
	}
	ps := startPair(t, e)
	e.clock.Add(11 * time.Minute)
	wantError(t, claimErr(c.ClaimPairing(ctx, ps.Code)), 410, protocol.CodePairingCodeExpired)
	if st, _ := poll(t, e, ps.PollToken); st != 410 {
		t.Fatalf("poll after expiry: %d", st)
	}
}

func TestClaimUnknownOrInvalidCode(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	if err := c.SetAddress(ctx, "192.168.2.6", 8443); err != nil {
		t.Fatal(err)
	}
	wantError(t, claimErr(c.ClaimPairing(ctx, "AAAAAA")), 404, protocol.CodePairingCodeUnknown)
	wantError(t, claimErr(c.ClaimPairing(ctx, "0OI1L!")), 404, protocol.CodePairingCodeUnknown)
}

func TestPollUnknown(t *testing.T) {
	e := newEnv(t)
	st, body := poll(t, e, "doesnotexist")
	var er protocol.ErrorResponse
	if err := json.Unmarshal(body, &er); err != nil || st != 404 || er.Code != protocol.CodePairingUnknown || er.Message == "" {
		t.Fatalf("poll unknown: %d %s", st, body)
	}
}

func TestPairCORS(t *testing.T) {
	e := newEnv(t)
	for _, path := range []string{"/v1/pair", "/v1/pair/sometoken"} {
		req, _ := http.NewRequest("OPTIONS", e.srv.URL+path, nil)
		req.Header.Set("Origin", "https://yomiwatch.github.io")
		req.Header.Set("Access-Control-Request-Method", "POST")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			t.Fatalf("%s preflight: %d", path, resp.StatusCode)
		}
		if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "https://yomiwatch.github.io" {
			t.Fatalf("%s: Access-Control-Allow-Origin = %q", path, got)
		}
		if !strings.Contains(resp.Header.Get("Access-Control-Allow-Methods"), "POST") {
			t.Fatalf("%s: Allow-Methods = %q", path, resp.Header.Get("Access-Control-Allow-Methods"))
		}
	}
	// A real POST gets the header too.
	req, _ := http.NewRequest("POST", e.srv.URL+"/v1/pair", nil)
	req.Header.Set("Origin", "https://yomiwatch.github.io")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Header.Get("Access-Control-Allow-Origin") != "https://yomiwatch.github.io" {
		t.Fatal("POST /v1/pair without CORS header")
	}
	// Unknown origin: no header.
	req, _ = http.NewRequest("OPTIONS", e.srv.URL+"/v1/pair", nil)
	req.Header.Set("Origin", "https://evil.example")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("unknown origin got %q", got)
	}
	// Other endpoints: no CORS.
	req, _ = http.NewRequest("POST", e.srv.URL+"/v1/servers", strings.NewReader("{}"))
	req.Header.Set("Origin", "https://yomiwatch.github.io")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("/v1/servers got CORS %q", got)
	}
}

func TestPairCORSWildcard(t *testing.T) {
	st, _ := store.Open(":memory:")
	defer st.Close()
	h := api.New(api.Config{Zone: zone, AllowedOrigins: []string{"*"}, Now: time.Now}, st, dns.NewMemory(), pairing.New(time.Now))
	req := httptest.NewRequest("OPTIONS", "/v1/pair", nil)
	req.Header.Set("Origin", "https://anything.example")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("Access-Control-Allow-Origin = %q", got)
	}
}

func TestRegisterRateLimit(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 5; i++ {
		e.register(t)
	}
	c := client.New(e.srv.URL, newKey(t), "")
	_, err := c.Register(ctx)
	wantError(t, err, 429, protocol.CodeRateLimited)
	e.clock.Add(61 * time.Minute)
	e.register(t)
}

func registerFrom(h http.Handler, remote, xff string) int {
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	body := `{"publicKey":"` + base64.RawURLEncoding.EncodeToString(pub) + `"}`
	req := httptest.NewRequest("POST", "/v1/servers", strings.NewReader(body))
	req.RemoteAddr = remote
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

func TestClientIPFromTrustedProxy(t *testing.T) {
	e := newEnv(t)
	// Via the trusted proxy (loopback) the last X-Forwarded-For value counts.
	for i := 0; i < 5; i++ {
		if st := registerFrom(e.h, "127.0.0.1:5000", "10.9.9.9, 203.0.113.9"); st != 201 {
			t.Fatalf("registration %d: %d", i, st)
		}
	}
	if st := registerFrom(e.h, "127.0.0.1:5001", "203.0.113.9"); st != 429 {
		t.Fatalf("6th registration for 203.0.113.9: %d", st)
	}
	// Another client IP behind the same proxy has its own budget.
	if st := registerFrom(e.h, "127.0.0.1:5002", "203.0.113.10"); st != 201 {
		t.Fatalf("other IP behind proxy: %d", st)
	}
	// From an untrusted address the header does not count: spoofing does not help.
	for i := 0; i < 5; i++ {
		if st := registerFrom(e.h, "198.51.100.7:4000", "192.0.2."+string(rune('1'+i))); st != 201 {
			t.Fatalf("untrusted %d: %d", i, st)
		}
	}
	if st := registerFrom(e.h, "198.51.100.7:4000", "192.0.2.99"); st != 429 {
		t.Fatalf("6th untrusted: %d", st)
	}
	// And the header from an untrusted address does not use up that IP's budget.
	if st := registerFrom(e.h, "198.51.100.8:4000", "203.0.113.10"); st != 201 {
		t.Fatalf("untrusted with header of other IP: %d", st)
	}
}

func TestClaimRateLimit(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	if err := c.SetAddress(ctx, "192.168.2.6", 8443); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		wantError(t, claimErr(c.ClaimPairing(ctx, "AAAAAA")), 404, protocol.CodePairingCodeUnknown)
	}
	wantError(t, claimErr(c.ClaimPairing(ctx, "AAAAAA")), 429, protocol.CodeRateLimited)
}

func TestACMEChallenge(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	name := "_acme-challenge." + c.ID + "." + zone
	if err := c.SetChallenge(ctx, "value-1"); err != nil {
		t.Fatal(err)
	}
	if got := e.mem.TXT(name); len(got) != 1 || got[0] != "value-1" {
		t.Fatalf("TXT = %v", got)
	}
	if err := c.ClearChallenge(ctx, "value-1"); err != nil {
		t.Fatal(err)
	}
	if got := e.mem.TXT(name); len(got) != 0 {
		t.Fatalf("TXT after clearing = %v", got)
	}
	wantError(t, c.SetChallenge(ctx, ""), 400, protocol.CodeInvalidChallenge)
}

func TestConfigReturnsTMDBKey(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	cfg, err := c.Config(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TMDBKey != "tmdb-secret" {
		t.Fatalf("TMDBKey = %q", cfg.TMDBKey)
	}
}

func TestBodyTooLarge(t *testing.T) {
	e := newEnv(t)
	body := `{"publicKey":"` + strings.Repeat("A", 70*1024) + `"}`
	resp, err := http.Post(e.srv.URL+"/v1/servers", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	readError(t, resp, 413, protocol.CodeRequestTooLarge)
}

func TestUnsignedClientMethodsNeedID(t *testing.T) {
	c := client.New("http://127.0.0.1:1", newKey(t), "")
	if err := c.SetAddress(ctx, "192.168.2.6", 8443); err == nil {
		t.Fatal("expected error without id")
	}
}

// newServerClient creates a server directly in the store (bypassing the
// registration limit) and returns a client that uses the fake clock.
func (e *env) newServerClient(t *testing.T) *client.Client {
	t.Helper()
	c, _ := e.newServerKey(t)
	return c
}

func (e *env) newServerKey(t *testing.T) (*client.Client, ed25519.PrivateKey) {
	t.Helper()
	priv := newKey(t)
	id := ids.NewServerID()
	if err := e.st.CreateServer(ctx, id, priv.Public().(ed25519.PublicKey), e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	c := client.New(e.srv.URL, priv, id)
	c.Now = e.clock.Now
	e.yomi.add(id, priv)
	return c, priv
}

// claimer is a server with an address that claims from a given client IP
// (via X-Forwarded-For from the trusted loopback proxy).
type claimer struct {
	e    *env
	id   string
	priv ed25519.PrivateKey
}

func (e *env) newClaimer(t *testing.T) claimer {
	t.Helper()
	c, priv := e.newServerKey(t)
	if err := e.st.SetAddress(ctx, c.ID, store.Address{LANIP: "192.168.2.6", Port: 8443}); err != nil {
		t.Fatal(err)
	}
	return claimer{e: e, id: c.ID, priv: priv}
}

func (c claimer) claim(code, ip string) int { return c.claimRec(code, ip).Code }

func (c claimer) claimRec(code, ip string) *httptest.ResponseRecorder {
	body := []byte(`{"code":"` + code + `"}`)
	req := httptest.NewRequest("POST", "/v1/pair/claim", bytes.NewReader(body))
	req.RemoteAddr = "127.0.0.1:5000"
	req.Header.Set("X-Forwarded-For", ip)
	req.Header.Set("Authorization", protocol.SignRequest(c.priv, c.id, "POST", "/v1/pair/claim", c.e.clock.Now(), body))
	rec := httptest.NewRecorder()
	c.e.h.ServeHTTP(rec, req)
	return rec
}

func TestClaimRateLimitPerIP(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 10; i++ {
		c := e.newServerClient(t)
		wantError(t, claimErr(c.ClaimPairing(ctx, "AAAAAA")), 412, protocol.CodeNoAddress) // no address; still counts
	}
	c := e.newServerClient(t)
	wantError(t, claimErr(c.ClaimPairing(ctx, "AAAAAA")), 429, protocol.CodeRateLimited)
	e.clock.Add(61 * time.Second)
	wantError(t, claimErr(c.ClaimPairing(ctx, "AAAAAA")), 412, protocol.CodeNoAddress)
}

func TestIPv6SameSlash64SharesLimit(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 5; i++ {
		xff := "2001:db8:1:2::" + strconv.Itoa(i+1)
		if st := registerFrom(e.h, "127.0.0.1:5000", xff); st != 201 {
			t.Fatalf("registration %d: %d", i, st)
		}
	}
	if st := registerFrom(e.h, "127.0.0.1:5000", "2001:db8:1:2:ffff:ffff:ffff:ffff"); st != 429 {
		t.Fatalf("same /64: %d, expected 429", st)
	}
	if st := registerFrom(e.h, "127.0.0.1:5000", "2001:db8:1:3::1"); st != 201 {
		t.Fatalf("other /64: %d, expected 201", st)
	}
	// Directly (without a proxy) the /64 applies too.
	for i := 0; i < 5; i++ {
		if st := registerFrom(e.h, "[2001:db8:9:9::"+strconv.Itoa(i+1)+"]:4000", ""); st != 201 {
			t.Fatalf("direct %d: %d", i, st)
		}
	}
	if st := registerFrom(e.h, "[2001:db8:9:9::abcd]:4000", ""); st != 429 {
		t.Fatalf("direct same /64: %d", st)
	}
}

func TestGlobalFailedClaimCap(t *testing.T) {
	e := newEnvCfg(t, dns.NewMemory(), func(c *api.Config) { c.MaxFailedClaims = 3 })
	a := e.newServerClient(t)
	if err := a.SetAddress(ctx, "192.168.2.6", 8443); err != nil {
		t.Fatal(err)
	}
	b := e.newServerClient(t)
	if err := b.SetAddress(ctx, "192.168.2.7", 8443); err != nil {
		t.Fatal(err)
	}
	wantError(t, claimErr(a.ClaimPairing(ctx, "AAAAAA")), 404, protocol.CodePairingCodeUnknown)
	wantError(t, claimErr(a.ClaimPairing(ctx, "0OI1L!")), 404, protocol.CodePairingCodeUnknown) // malformed counts too
	wantError(t, claimErr(b.ClaimPairing(ctx, "AAAAAA")), 404, protocol.CodePairingCodeUnknown) // across servers
	wantError(t, claimErr(b.ClaimPairing(ctx, "AAAAAA")), 429, protocol.CodeRateLimited)

	// Even a valid code is refused while the window lasts.
	ps := startPair(t, e)
	wantError(t, claimErr(a.ClaimPairing(ctx, ps.Code)), 429, protocol.CodeRateLimited)
	if st, _ := poll(t, e, ps.PollToken); st != 202 {
		t.Fatalf("pairing touched: poll %d", st)
	}

	e.clock.Add(61 * time.Minute)
	ps = startPair(t, e)
	if _, err := a.ClaimPairing(ctx, ps.Code); err != nil {
		t.Fatal(err)
	}
}

func TestSuccessfulClaimsDoNotCountGlobally(t *testing.T) {
	e := newEnvCfg(t, dns.NewMemory(), func(c *api.Config) { c.MaxFailedClaims = 1 })
	a := e.newServerClient(t)
	if err := a.SetAddress(ctx, "192.168.2.6", 8443); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		ps := startPair(t, e)
		if _, err := a.ClaimPairing(ctx, ps.Code); err != nil {
			t.Fatalf("claim %d: %v", i, err)
		}
	}
	wantError(t, claimErr(a.ClaimPairing(ctx, "AAAAAA")), 404, protocol.CodePairingCodeUnknown)
	wantError(t, claimErr(a.ClaimPairing(ctx, "AAAAAA")), 429, protocol.CodeRateLimited)
}

func TestFailedClaimBudgetPerCaller(t *testing.T) {
	// Global cap at 21: if refused attempts counted, it would run out.
	e := newEnvCfg(t, dns.NewMemory(), func(c *api.Config) { c.MaxFailedClaims = 21 })
	a := e.newClaimer(t)
	for i := 0; i < 30; i++ {
		if i > 0 && i%10 == 0 {
			e.clock.Add(61 * time.Second) // past the 10/min limit
		}
		want := 404
		if i >= 20 {
			want = 429
		}
		if st := a.claim("AAAAAA", "203.0.113.1"); st != want {
			t.Fatalf("attempt %d: %d, expected %d", i+1, st, want)
		}
	}
	e.clock.Add(61 * time.Second)
	// Same server from another IP: the per-server budget is used up.
	if st := a.claim("AAAAAA", "203.0.113.2"); st != 429 {
		t.Fatalf("same server, other IP: %d", st)
	}
	// Other server from the same IP: the per-IP budget is used up.
	b := e.newClaimer(t)
	if st := b.claim("AAAAAA", "203.0.113.1"); st != 429 {
		t.Fatalf("other server, same IP: %d", st)
	}
	// A valid claim from elsewhere succeeds: the global cap is not exhausted.
	ps := startPair(t, e)
	if st := e.newClaimer(t).claim(ps.Code, "198.51.100.5"); st != 200 {
		t.Fatalf("valid claim from elsewhere: %d", st)
	}
	// After an hour there is budget again.
	e.clock.Add(61 * time.Minute)
	if st := a.claim("AAAAAA", "203.0.113.1"); st != 404 {
		t.Fatalf("after an hour: %d", st)
	}
}

func TestFailedClaimBudgetIPv6Slash48(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 20; i++ {
		ip := "2001:db8:1:" + strconv.FormatInt(int64(i), 16) + "::1" // a different /64 each time
		if st := e.newClaimer(t).claim("AAAAAA", ip); st != 404 {
			t.Fatalf("attempt %d: %d", i+1, st)
		}
	}
	if st := e.newClaimer(t).claim("AAAAAA", "2001:db8:1:ffff::abcd"); st != 429 {
		t.Fatalf("same /48: %d, expected 429", st)
	}
	if st := e.newClaimer(t).claim("AAAAAA", "2001:db8:2::1"); st != 404 {
		t.Fatalf("other /48: %d, expected 404", st)
	}
}

func TestDefaultGlobalFailedCap(t *testing.T) {
	if testing.Short() {
		t.Skip("3000 claims")
	}
	// 300 different server/IP pairs with 10 wrong codes each (within all
	// per-pair limits): 3000 failed claims in total.
	e := newEnv(t)
	for i := 0; i < 300; i++ {
		c := e.newClaimer(t)
		ip := "203.0." + strconv.Itoa(i/200) + "." + strconv.Itoa(i%200+1)
		for j := 0; j < 10; j++ {
			if st := c.claim("AAAAAA", ip); st != 404 {
				t.Fatalf("pair %d attempt %d: %d", i, j+1, st)
			}
		}
	}
	ps := startPair(t, e)
	if st := e.newClaimer(t).claim(ps.Code, "198.51.100.5"); st != 429 {
		t.Fatalf("after 3000 failed claims: %d, expected 429", st)
	}
}

// countingDNS counts SetA calls.
type countingDNS struct {
	*dns.Memory
	mu   sync.Mutex
	setA int
}

func (c *countingDNS) SetA(ctx context.Context, name, ip string) error {
	c.mu.Lock()
	c.setA++
	c.mu.Unlock()
	return c.Memory.SetA(ctx, name, ip)
}

func TestSetAddressSameIPSkipsDNS(t *testing.T) {
	d := &countingDNS{Memory: dns.NewMemory()}
	e := newEnvWith(t, d)
	c := e.register(t)
	if err := c.SetAddress(ctx, "192.168.2.6", 8443); err != nil {
		t.Fatal(err)
	}
	if err := c.SetAddress(ctx, "192.168.2.6", 9443); err != nil {
		t.Fatal(err)
	}
	if d.setA != 2 { // <id> and lan.<id>
		t.Fatalf("SetA %d times, expected 2", d.setA)
	}
	srv, _ := e.st.GetServer(ctx, c.ID)
	if srv.Port != 9443 {
		t.Fatalf("port not stored: %+v", srv)
	}
	if err := c.SetAddress(ctx, "192.168.2.7", 9443); err != nil {
		t.Fatal(err)
	}
	if d.setA != 4 || d.A(c.ID+"."+zone) != "192.168.2.7" || d.A("lan."+c.ID+"."+zone) != "192.168.2.7" {
		t.Fatalf("SetA %d times, A = %q", d.setA, d.A(c.ID+"."+zone))
	}
}

func TestAddressLimit(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	for i := 0; i < 40; i++ {
		if err := c.SetAddress(ctx, "192.168.2."+strconv.Itoa(i+1), 8443); err != nil {
			t.Fatalf("change %d: %v", i+1, err)
		}
	}
	wantError(t, c.SetAddress(ctx, "192.168.3.1", 8443), 429, protocol.CodeRateLimited)
	wantError(t, c.SetCustomURL(ctx, "https://media.mydomain.example"), 429, protocol.CodeRateLimited)
	if got := e.mem.A(c.ID + "." + zone); got != "192.168.2.40" {
		t.Fatalf("A = %q", got)
	}
	// Another server has its own budget.
	if err := e.register(t).SetAddress(ctx, "192.168.2.6", 8443); err != nil {
		t.Fatal(err)
	}
	e.clock.Add(61 * time.Minute)
	if err := c.SetAddress(ctx, "192.168.3.1", 8443); err != nil {
		t.Fatal(err)
	}
}

func TestACMEChallengeMaxValues(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	name := "_acme-challenge." + c.ID + "." + zone
	for _, v := range []string{"w1", "w2", "w3", "w4"} {
		if err := c.SetChallenge(ctx, v); err != nil {
			t.Fatal(err)
		}
	}
	wantError(t, c.SetChallenge(ctx, "w5"), 409, protocol.CodeTooManyChallenges)
	// The same value again is not a new value.
	if err := c.SetChallenge(ctx, "w4"); err != nil {
		t.Fatal(err)
	}
	if got := e.mem.TXT(name); len(got) != 4 {
		t.Fatalf("TXT = %v", got)
	}
	if err := c.ClearChallenge(ctx, "w1"); err != nil {
		t.Fatal(err)
	}
	if err := c.SetChallenge(ctx, "w5"); err != nil {
		t.Fatal(err)
	}
}

func TestPairStartFull(t *testing.T) {
	e := newEnvFull(t, dns.NewMemory(), nil, func(m *pairing.Manager) { m.MaxPending = 1 })
	startPair(t, e)
	resp, err := http.Post(e.srv.URL+"/v1/pair", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	readError(t, resp, 503, protocol.CodeTooManyPendingCodes)
	if resp.Header.Get("Retry-After") == "" {
		t.Fatal("503 without Retry-After")
	}
}

func TestSetAddressRejectsNonPrivate(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	for _, ip := range []string{"127.0.0.1", "169.254.1.1", "::1", "192.168.1.300"} {
		wantError(t, c.SetAddress(ctx, ip, 8443), 400, protocol.CodeInvalidLANIP)
	}
	if got := e.mem.A(c.ID + "." + zone); got != "" {
		t.Fatalf("A record set: %q", got)
	}
	srv, _ := e.st.GetServer(ctx, c.ID)
	if srv.LANIP != "" {
		t.Fatalf("stored: %+v", srv)
	}
}

func TestPollKeepsAddressAtClaimTime(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	if err := c.SetAddress(ctx, "192.168.2.6", 8443); err != nil {
		t.Fatal(err)
	}
	ps := startPair(t, e)
	if _, err := c.ClaimPairing(ctx, ps.Code); err != nil {
		t.Fatal(err)
	}
	if err := c.SetAddress(ctx, "192.168.2.7", 9443); err != nil {
		t.Fatal(err)
	}
	st, body := poll(t, e, ps.PollToken)
	var pr protocol.PairPollResponse
	json.Unmarshal(body, &pr)
	if want := "https://" + c.ID + "." + zone + ":8443"; st != 200 || pr.ServerURL != want {
		t.Fatalf("poll: %d %q, expected %q", st, pr.ServerURL, want)
	}
	if err := c.SetCustomURL(ctx, "https://media.mydomain.example"); err != nil {
		t.Fatal(err)
	}
	if _, body := poll(t, e, ps.PollToken); !strings.Contains(string(body), ":8443") {
		t.Fatalf("second poll: %s", body)
	}
}

func TestUnknownRoute(t *testing.T) {
	e := newEnv(t)
	for _, path := range []string{"/nope", "/v1/pair/claim"} {
		req, _ := http.NewRequest("OPTIONS", e.srv.URL+path, nil)
		if path == "/nope" {
			req.Method = "GET"
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		readError(t, resp, 404, protocol.CodeNotFound)
		resp.Body.Close()
	}
}

func TestAddressRequestNeedsExactlyOneKind(t *testing.T) {
	e := newEnv(t)
	priv := newKey(t)
	c := client.New(e.srv.URL, priv, "")
	c.Now = e.clock.Now
	if _, err := c.Register(ctx); err != nil {
		t.Fatal(err)
	}
	path := "/v1/servers/" + c.ID + "/address"
	for body, code := range map[string]string{
		`{}`: protocol.CodeInvalidAddressRequest,
		`{"lanIP":"192.168.2.6","port":8443,"customURL":"https://media.mydomain.example"}`: protocol.CodeInvalidAddressRequest,
		`{"port":8443,"customURL":"https://media.mydomain.example"}`:                       protocol.CodeInvalidAddressRequest,
		`not json`: protocol.CodeInvalidJSON,
	} {
		if st, got := signedRequest(t, e, priv, c.ID, "PUT", path, []byte(body), e.clock.Now()); st != 400 || got != code {
			t.Errorf("%s: %d %s, expected 400 %s", body, st, got, code)
		}
	}
}

func getHealthz(t *testing.T, h http.Handler) (int, http.Header, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Header(), strings.TrimSpace(rec.Body.String())
}

func TestHealthz(t *testing.T) {
	e := newEnvCfg(t, dns.NewMemory(), func(c *api.Config) {
		c.Version = "v1.2.3"
		c.AllowedOrigins = []string{"*"}
	})
	// Not rate-limited: far more requests than any per-IP limit.
	for range 500 {
		code, h, body := getHealthz(t, e.h)
		if code != http.StatusOK || body != `{"status":"ok","version":"v1.2.3"}` {
			t.Fatalf("got %d %s", code, body)
		}
		if h.Get("Access-Control-Allow-Origin") != "" || h.Get("Content-Type") != "application/json" {
			t.Fatalf("headers %v", h)
		}
	}
}

func TestHealthzDefaultVersion(t *testing.T) {
	e := newEnv(t)
	if code, _, body := getHealthz(t, e.h); code != http.StatusOK || body != `{"status":"ok","version":"dev"}` {
		t.Fatalf("got %d %s", code, body)
	}
}

func TestHealthzDatabaseDown(t *testing.T) {
	e := newEnv(t)
	e.st.Close()
	if code, _, body := getHealthz(t, e.h); code != http.StatusServiceUnavailable || body != `{"status":"unavailable"}` {
		t.Fatalf("got %d %s", code, body)
	}
}

// syncBuffer is a goroutine-safe log sink (the handler runs on the test
// server's goroutines).
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestDNSFailureIsLogged(t *testing.T) {
	var logs syncBuffer
	e := newEnvCfg(t, failingDNS{}, func(c *api.Config) {
		c.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	})
	c := e.register(t)
	wantError(t, c.SetAddress(ctx, "192.168.2.6", 8443), 502, protocol.CodeDNSFailed)
	wantError(t, c.SetChallenge(ctx, "abc"), 502, protocol.CodeDNSFailed)
	wantError(t, c.ClearChallenge(ctx, "abc"), 502, protocol.CodeDNSFailed)
	var ops []string
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		if rec["level"] != "ERROR" || rec["server"] != c.ID || rec["error"] != "broken" {
			t.Fatalf("log record %v", rec)
		}
		ops = append(ops, rec["op"].(string))
	}
	if strings.Join(ops, ",") != "set-a,set-txt,delete-txt" {
		t.Fatalf("ops = %v", ops)
	}
}

// serve sends a request straight to the handler from xff (via the trusted
// loopback proxy) and returns the recorder.
func serve(h http.Handler, method, path, xff string, body []byte, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req.RemoteAddr = "127.0.0.1:5000"
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func errorCode(rec *httptest.ResponseRecorder) string {
	var er protocol.ErrorResponse
	json.Unmarshal(rec.Body.Bytes(), &er)
	return er.Code
}

func pairFrom(e *env, ip string) int { return serve(e.h, "POST", "/v1/pair", ip, nil, nil).Code }

func TestPairStartPendingPerPrefix(t *testing.T) {
	e := newEnv(t)
	// 20 pending codes per /48, even from different /64s (each within its
	// own 30/h).
	for i := 0; i < 20; i++ {
		if st := pairFrom(e, "2001:db8:1:"+strconv.Itoa(i)+"::1"); st != 201 {
			t.Fatalf("start %d: %d", i+1, st)
		}
	}
	rec := serve(e.h, "POST", "/v1/pair", "2001:db8:1:ff::1", nil, nil)
	if rec.Code != 429 || errorCode(rec) != protocol.CodeRateLimited || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("21st in the /48: %d %s", rec.Code, errorCode(rec))
	}
	if st := pairFrom(e, "2001:db8:2::1"); st != 201 {
		t.Fatalf("other /48: %d", st)
	}
	// IPv4: per address.
	for i := 0; i < 20; i++ {
		if st := pairFrom(e, "203.0.113.7"); st != 201 {
			t.Fatalf("v4 start %d: %d", i+1, st)
		}
	}
	if st := pairFrom(e, "203.0.113.7"); st != 429 {
		t.Fatalf("21st v4: %d", st)
	}
	if st := pairFrom(e, "203.0.113.8"); st != 201 {
		t.Fatalf("other v4: %d", st)
	}
	// Expired codes no longer count.
	e.clock.Add(11 * time.Minute)
	if st := pairFrom(e, "2001:db8:1:ff::1"); st != 201 {
		t.Fatalf("after expiry: %d", st)
	}
}

func TestPairStartPer48Limit(t *testing.T) {
	e := newEnvFull(t, dns.NewMemory(), nil, func(m *pairing.Manager) { m.MaxPerPrefix = 1000 })
	for i := 0; i < 300; i++ {
		ip := "2001:db8:1:" + strconv.FormatInt(int64(i/25), 16) + "::" + strconv.Itoa(i%25+1) // 25 per /64
		if st := pairFrom(e, ip); st != 201 {
			t.Fatalf("start %d: %d", i+1, st)
		}
	}
	if st := pairFrom(e, "2001:db8:1:ffff::1"); st != 429 {
		t.Fatalf("301st in the /48: %d", st)
	}
	if st := pairFrom(e, "2001:db8:2::1"); st != 201 {
		t.Fatalf("other /48: %d", st)
	}
	// The per-/64 limit still applies on its own.
	for i := 0; i < 30; i++ {
		if st := pairFrom(e, "2001:db8:3::1"); st != 201 {
			t.Fatalf("v6 /64 start %d: %d", i+1, st)
		}
	}
	if st := pairFrom(e, "2001:db8:3::2"); st != 429 {
		t.Fatalf("31st in the /64: %d", st)
	}
}

// A /64 hammering beyond its own budget does not use up its /48's budget,
// so the other /64s of that /48 can still start pairing.
func TestPairStartRefused64DoesNotDrain48(t *testing.T) {
	e := newEnvFull(t, dns.NewMemory(), nil, func(m *pairing.Manager) { m.MaxPerPrefix = 1000 })
	for i := 0; i < 400; i++ {
		pairFrom(e, "2001:db8:1:1::1")
	}
	if st := pairFrom(e, "2001:db8:1:2::1"); st != 201 {
		t.Fatalf("other /64 in the /48: %d, expected 201", st)
	}
}

func TestPairStartWithoutContentType(t *testing.T) {
	e := newEnv(t)
	// The TV app sends a bare POST; no JSON content type is required.
	if rec := serve(e.h, "POST", "/v1/pair", "", nil, nil); rec.Code != 201 {
		t.Fatalf("bare POST: %d", rec.Code)
	}
	// A JSON body is read whatever the content type (text/plain avoids a
	// CORS preflight), so a hash is never dropped silently.
	body := []byte(`{"secretHash":"` + secretHash("s") + `"}`)
	if rec := serve(e.h, "POST", "/v1/pair", "", body, map[string]string{"Content-Type": "text/plain"}); rec.Code != 201 {
		t.Fatalf("text/plain JSON POST: %d", rec.Code)
	}
	// A body that is not JSON is refused rather than ignored.
	if rec := serve(e.h, "POST", "/v1/pair", "", []byte("x"), map[string]string{"Content-Type": "text/plain"}); rec.Code != 400 || errorCode(rec) != protocol.CodeInvalidJSON {
		t.Fatalf("text/plain non-JSON POST: %d %s", rec.Code, rec.Body)
	}
}

// newClaimerAt is newClaimer for a server registered at createdAt.
func (e *env) newClaimerAt(t *testing.T, createdAt time.Time) claimer {
	t.Helper()
	priv := newKey(t)
	id := ids.NewServerID()
	if err := e.st.CreateServer(ctx, id, priv.Public().(ed25519.PublicKey), createdAt); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetAddress(ctx, id, store.Address{LANIP: "192.168.2.6", Port: 8443}); err != nil {
		t.Fatal(err)
	}
	return claimer{e: e, id: id, priv: priv}
}

func TestGlobalFailedClaimPools(t *testing.T) {
	e := newEnvCfg(t, dns.NewMemory(), func(c *api.Config) {
		c.MaxFailedClaims = 2
		c.MaxEstablishedFailedClaims = 3
	})
	aged := e.clock.Now().Add(-25 * time.Hour)
	old := e.newClaimerAt(t, aged)
	young := e.newClaimerAt(t, e.clock.Now().Add(-23*time.Hour))
	// Fresh registrations use up the new pool.
	for i := 0; i < 2; i++ {
		if st := e.newClaimer(t).claim("AAAAAA", "203.0.113."+strconv.Itoa(i+1)); st != 404 {
			t.Fatalf("new server failed claim %d: %d", i+1, st)
		}
	}
	ps := startPair(t, e)
	if st := young.claim(ps.Code, "198.51.100.1"); st != 429 {
		t.Fatalf("new server (23h) with the new pool exhausted: %d, expected 429", st)
	}
	// Established servers still claim while the new pool is exhausted.
	if st := old.claim(ps.Code, "198.51.100.2"); st != 200 {
		t.Fatalf("established server with the new pool exhausted: %d, expected 200", st)
	}
	// Established servers on other IPs use up their own pool ...
	for i := 0; i < 3; i++ {
		if st := e.newClaimerAt(t, aged).claim("AAAAAA", "192.0.2."+strconv.Itoa(i+1)); st != 404 {
			t.Fatalf("established failed claim %d: %d", i+1, st)
		}
	}
	// ... after which established servers are blocked, even with a valid code.
	ps = startPair(t, e)
	if st := old.claim(ps.Code, "198.51.100.3"); st != 429 {
		t.Fatalf("established server with its pool exhausted: %d, expected 429", st)
	}
	// After the window the new pool is free again, and the established
	// pool does not affect new servers.
	e.clock.Add(61 * time.Minute)
	for i := 0; i < 3; i++ {
		if st := e.newClaimerAt(t, e.clock.Now().Add(-25*time.Hour)).claim("AAAAAA", "192.0.2."+strconv.Itoa(i+10)); st != 404 {
			t.Fatalf("established failed claim %d (new window): %d", i+1, st)
		}
	}
	ps = startPair(t, e)
	if st := e.newClaimer(t).claim(ps.Code, "198.51.100.4"); st != 200 {
		t.Fatalf("new server with the established pool exhausted: %d, expected 200", st)
	}
	if st := old.claim("AAAAAA", "198.51.100.5"); st != 429 {
		t.Fatalf("established pool not exhausted: %d", st)
	}
}

func TestEstablishedPoolDefaultsToMaxFailedClaims(t *testing.T) {
	e := newEnvCfg(t, dns.NewMemory(), func(c *api.Config) { c.MaxFailedClaims = 2 })
	aged := e.clock.Now().Add(-25 * time.Hour)
	for i := 0; i < 2; i++ {
		if st := e.newClaimerAt(t, aged).claim("AAAAAA", "192.0.2."+strconv.Itoa(i+1)); st != 404 {
			t.Fatalf("established failed claim %d: %d", i+1, st)
		}
	}
	if st := e.newClaimerAt(t, aged).claim("AAAAAA", "192.0.2.9"); st != 429 {
		t.Fatalf("third established failed claim: %d", st)
	}
}

func TestConfigRateLimit(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	for i := 0; i < 30; i++ {
		if _, err := c.Config(ctx); err != nil {
			t.Fatalf("config %d: %v", i+1, err)
		}
	}
	_, err := c.Config(ctx)
	wantError(t, err, 429, protocol.CodeRateLimited)
	// Per IP: 60 per hour across servers (31 used by c so far).
	for i := 0; i < 29; i++ {
		if _, err := e.newServerClient(t).Config(ctx); err != nil {
			t.Fatalf("other server %d: %v", i+1, err)
		}
	}
	_, err = e.newServerClient(t).Config(ctx)
	wantError(t, err, 429, protocol.CodeRateLimited)
	e.clock.Add(61 * time.Minute)
	if _, err := c.Config(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestRegisterPer48AndGlobalLimit(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 20; i++ {
		ip := "2001:db8:1:" + strconv.Itoa(i/5) + "::" + strconv.Itoa(i%5+1)
		if st := registerFrom(e.h, "127.0.0.1:5000", ip); st != 201 {
			t.Fatalf("registration %d: %d", i+1, st)
		}
	}
	if st := registerFrom(e.h, "127.0.0.1:5000", "2001:db8:1:ff::1"); st != 429 {
		t.Fatalf("21st in the /48: %d", st)
	}
	// Global: 500 per hour (20 used).
	for i := 0; i < 480; i++ {
		ip := "198.51." + strconv.Itoa(i/200) + "." + strconv.Itoa(i%200+1)
		if st := registerFrom(e.h, "127.0.0.1:5000", ip); st != 201 {
			t.Fatalf("registration %d: %d", i+21, st)
		}
	}
	if st := registerFrom(e.h, "127.0.0.1:5000", "192.0.2.1"); st != 429 {
		t.Fatalf("501st: %d", st)
	}
	e.clock.Add(61 * time.Minute)
	if st := registerFrom(e.h, "127.0.0.1:5000", "192.0.2.1"); st != 201 {
		t.Fatalf("after an hour: %d", st)
	}
}

func TestRegisterGlobalLimitIgnoresInvalidRequests(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 600; i++ {
		ip := "198.51." + strconv.Itoa(i/200) + "." + strconv.Itoa(i%200+1)
		if rec := serve(e.h, "POST", "/v1/servers", ip, []byte(`{"publicKey":"x"}`), nil); rec.Code != 400 {
			t.Fatalf("invalid %d: %d", i, rec.Code)
		}
	}
	if st := registerFrom(e.h, "127.0.0.1:5000", "192.0.2.1"); st != 201 {
		t.Fatalf("valid registration after invalid ones: %d", st)
	}
}

func registerKey(h http.Handler, key []byte, xff string) *httptest.ResponseRecorder {
	body := []byte(`{"publicKey":"` + base64.RawURLEncoding.EncodeToString(key) + `"}`)
	return serve(h, "POST", "/v1/servers", xff, body, nil)
}

func TestRegisterRefusesTakenKey(t *testing.T) {
	e := newEnv(t)
	pub := newKey(t).Public().(ed25519.PublicKey)
	if rec := registerKey(e.h, pub, "203.0.113.1"); rec.Code != 201 {
		t.Fatalf("first: %d", rec.Code)
	}
	rec := registerKey(e.h, pub, "203.0.113.2")
	if rec.Code != 409 || errorCode(rec) != protocol.CodePublicKeyTaken {
		t.Fatalf("second: %d %s", rec.Code, errorCode(rec))
	}
}

func TestRegisterRejectsSmallOrderKeys(t *testing.T) {
	e := newEnv(t)
	for i, key := range smallOrderKeys(t) {
		rec := registerKey(e.h, key, "203.0.113."+strconv.Itoa(i+1))
		if rec.Code != 400 || errorCode(rec) != protocol.CodeInvalidPublicKey {
			t.Errorf("key %x: %d %s", key, rec.Code, errorCode(rec))
		}
	}
}

// smallOrderKeys returns encodings of points of order 1, 2, 4 and 8 (the
// libsodium blocklist), also with the sign bit set.
func smallOrderKeys(t *testing.T) [][]byte {
	t.Helper()
	hexKeys := []string{
		"0000000000000000000000000000000000000000000000000000000000000000", // order 4
		"0100000000000000000000000000000000000000000000000000000000000000", // identity
		"26e8958fc2b227b045c3f489f2ef98f0d5dfac05d3c63339b13802886d53fc05", // order 8
		"c7176a703d4dd84fba3c0b760d10670f2a2053fa2c39ccc64ec7fd7792ac037a", // order 8
		"ecffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f", // order 2 (y = p-1)
		"edffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f", // y = p (non-canonical 0)
		"eeffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f", // y = p+1 (non-canonical 1)
	}
	var out [][]byte
	for _, h := range hexKeys {
		k, err := hex.DecodeString(h)
		if err != nil {
			t.Fatal(err)
		}
		signed := append([]byte(nil), k...)
		signed[31] |= 0x80
		out = append(out, k, signed)
	}
	return out
}

func TestRegisterAcceptsNormalKeys(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 20; i++ {
		if rec := registerKey(e.h, newKey(t).Public().(ed25519.PublicKey), "203.0.113."+strconv.Itoa(i+1)); rec.Code != 201 {
			t.Fatalf("key %d: %d %s", i, rec.Code, errorCode(rec))
		}
	}
}

func TestACMESetLimitsPerPrefixAndGlobal(t *testing.T) {
	e := newEnv(t)
	set := func(c claimer, ip string) int {
		body := []byte(`{"value":"v1"}`)
		path := "/v1/servers/" + c.id + "/acme-challenge"
		return serve(e.h, "PUT", path, ip, body, map[string]string{
			"Authorization": protocol.SignRequest(c.priv, c.id, "PUT", path, e.clock.Now(), body)}).Code
	}
	// Per /48: 60 per hour across servers (each within its 20/h).
	var cs []claimer
	for i := 0; i < 4; i++ {
		cs = append(cs, e.newClaimer(t))
	}
	for i := 0; i < 60; i++ {
		if st := set(cs[i/20], "2001:db8:1:"+strconv.Itoa(i)+"::1"); st != 204 {
			t.Fatalf("set %d: %d", i+1, st)
		}
	}
	if st := set(cs[3], "2001:db8:1:ffff::1"); st != 429 {
		t.Fatalf("61st in the /48: %d", st)
	}
	if st := set(cs[3], "2001:db8:2::1"); st != 204 {
		t.Fatalf("other /48: %d", st)
	}
	// Global: 500 per hour (61 used).
	for i := 0; i < 439; i++ {
		if i%20 == 0 {
			cs = append(cs, e.newClaimer(t))
		}
		if st := set(cs[len(cs)-1], "198.51."+strconv.Itoa(i/50)+"."+strconv.Itoa(i%50+1)); st != 204 {
			t.Fatalf("global set %d: %d", i+62, st)
		}
	}
	if st := set(e.newClaimer(t), "192.0.2.1"); st != 429 {
		t.Fatalf("501st: %d", st)
	}
	// Clearing is not capped globally (only per server).
	c := cs[len(cs)-1]
	body := []byte(`{"value":"v1"}`)
	path := "/v1/servers/" + c.id + "/acme-challenge"
	e.clock.Add(61 * time.Minute)
	if rec := serve(e.h, "DELETE", path, "192.0.2.2", body, map[string]string{
		"Authorization": protocol.SignRequest(c.priv, c.id, "DELETE", path, e.clock.Now(), body)}); rec.Code != 204 {
		t.Fatalf("clear: %d", rec.Code)
	}
}

func TestSignedPreAuthLimit(t *testing.T) {
	e := newEnv(t)
	garbage := map[string]string{"Authorization": "Yomi-Sig garbage"}
	for i := 0; i < 600; i++ {
		if rec := serve(e.h, "GET", "/v1/config", "2001:db8:1:2::"+strconv.Itoa(i%9+1), nil, garbage); rec.Code != 401 {
			t.Fatalf("request %d: %d", i+1, rec.Code)
		}
	}
	// The /64 is out of budget, even for a valid request.
	c := e.newClaimer(t)
	valid := map[string]string{"Authorization": protocol.SignRequest(c.priv, c.id, "GET", "/v1/config", e.clock.Now(), nil)}
	if rec := serve(e.h, "GET", "/v1/config", "2001:db8:1:2::ffff", nil, valid); rec.Code != 429 {
		t.Fatalf("601st from the /64: %d", rec.Code)
	}
	if rec := serve(e.h, "GET", "/v1/config", "2001:db8:1:3::1", nil, valid); rec.Code != 200 {
		t.Fatalf("other /64: %d", rec.Code)
	}
	e.clock.Add(61 * time.Second)
	if rec := serve(e.h, "GET", "/v1/config", "2001:db8:1:2::1", nil, garbage); rec.Code != 401 {
		t.Fatalf("after a minute: %d", rec.Code)
	}
}

// Ids that cannot exist are refused before the database is asked: with the
// store closed they still get 401, not 500.
func TestSignedRejectsMalformedIDWithoutLookup(t *testing.T) {
	e := newEnv(t)
	priv := newKey(t)
	e.st.Close()
	for _, id := range []string{"unknown234", "ABC234DEFG", "abc234def", strings.Repeat("a", 1000)} {
		hdr := map[string]string{"Authorization": protocol.SignRequest(priv, id, "GET", "/v1/config", e.clock.Now(), nil)}
		if rec := serve(e.h, "GET", "/v1/config", "", nil, hdr); rec.Code != 401 || errorCode(rec) != protocol.CodeInvalidSignature {
			t.Errorf("id %q: %d %s", id, rec.Code, errorCode(rec))
		}
	}
	// A well-formed id does reach the (closed) database.
	hdr := map[string]string{"Authorization": protocol.SignRequest(priv, "abc234defg", "GET", "/v1/config", e.clock.Now(), nil)}
	if rec := serve(e.h, "GET", "/v1/config", "", nil, hdr); rec.Code != 500 {
		t.Errorf("well-formed id: %d", rec.Code)
	}
}

func TestReplayRejected(t *testing.T) {
	e := newEnv(t)
	c := e.newClaimer(t)
	body := []byte(`{"lanIP":"192.168.2.9","port":8443}`)
	path := "/v1/servers/" + c.id + "/address"
	hdr := map[string]string{"Authorization": protocol.SignRequest(c.priv, c.id, "PUT", path, e.clock.Now(), body)}
	if rec := serve(e.h, "PUT", path, "", body, hdr); rec.Code != 200 {
		t.Fatalf("first: %d", rec.Code)
	}
	rec := serve(e.h, "PUT", path, "", body, hdr)
	if rec.Code != 401 || errorCode(rec) != protocol.CodeInvalidSignature {
		t.Fatalf("replay: %d %s", rec.Code, errorCode(rec))
	}
	// Still refused later within the skew window ...
	e.clock.Add(290 * time.Second)
	if rec := serve(e.h, "PUT", path, "", body, hdr); rec.Code != 401 {
		t.Fatalf("replay later: %d", rec.Code)
	}
	// ... and a fresh signature of the same request works.
	hdr["Authorization"] = protocol.SignRequest(c.priv, c.id, "PUT", path, e.clock.Now(), body)
	if rec := serve(e.h, "PUT", path, "", body, hdr); rec.Code != 200 {
		t.Fatalf("fresh signature: %d", rec.Code)
	}
}

// Identical requests from the client in the same second are not replays:
// each gets its own nonce.
func TestIdenticalClientRequestsSameSecond(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	for i := 0; i < 5; i++ {
		if err := c.SetChallenge(ctx, "same"); err != nil {
			t.Fatalf("request %d: %v", i+1, err)
		}
	}
}

func TestPollHEADNotAllowed(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	if err := c.SetAddress(ctx, "192.168.2.6", 8443); err != nil {
		t.Fatal(err)
	}
	ps := startPair(t, e)
	if _, err := c.ClaimPairing(ctx, ps.Code); err != nil {
		t.Fatal(err)
	}
	rec := serve(e.h, "HEAD", "/v1/pair/"+ps.PollToken, "", nil, nil)
	if rec.Code != 405 || rec.Header().Get("Allow") == "" {
		t.Fatalf("HEAD: %d, Allow %q", rec.Code, rec.Header().Get("Allow"))
	}
	// The HEAD did not start the one-minute poll window.
	e.clock.Add(2 * time.Minute)
	if st, _ := poll(t, e, ps.PollToken); st != 200 {
		t.Fatalf("GET after HEAD: %d", st)
	}
}

func TestCustomURLNormalizedAndARecordRemoved(t *testing.T) {
	d := &countingDNS{Memory: dns.NewMemory()}
	e := newEnvWith(t, d)
	c := e.register(t)
	if err := c.SetAddress(ctx, "192.168.2.6", 8443); err != nil {
		t.Fatal(err)
	}
	if err := c.SetCustomURL(ctx, "https://Media.MyDomain.Example.:08443/"); err != nil {
		t.Fatal(err)
	}
	srv, _ := e.st.GetServer(ctx, c.ID)
	if srv.CustomURL != "https://media.mydomain.example:8443" || srv.LANIP != "" {
		t.Fatalf("stored: %+v", srv)
	}
	if got := d.A(c.ID + "." + zone); got != "" {
		t.Fatalf("stale A record %q", got)
	}
	// The pairing result uses the normalized URL.
	ps := startPair(t, e)
	if _, err := c.ClaimPairing(ctx, ps.Code); err != nil {
		t.Fatal(err)
	}
	if _, body := poll(t, e, ps.PollToken); !strings.Contains(string(body), `"https://media.mydomain.example:8443"`) {
		t.Fatalf("poll: %s", body)
	}
	// Back to a LAN address: the A record comes back.
	if err := c.SetAddress(ctx, "192.168.2.6", 8443); err != nil {
		t.Fatal(err)
	}
	if got := d.A(c.ID + "." + zone); got != "192.168.2.6" {
		t.Fatalf("A = %q", got)
	}
	for _, u := range []string{"https://abc.yomi．direct", "https://x.nl:", "https://localhost"} {
		wantError(t, c.SetCustomURL(ctx, u), 400, protocol.CodeInvalidCustomURL)
	}
}

// failDeleteA fails DeleteA only.
type failDeleteA struct{ *dns.Memory }

func (failDeleteA) DeleteA(context.Context, string) error { return errors.New("broken") }

func TestCustomURLDNSFailureCanBeRetried(t *testing.T) {
	d := failDeleteA{dns.NewMemory()}
	e := newEnvWith(t, d)
	c := e.register(t)
	if err := c.SetAddress(ctx, "192.168.2.6", 8443); err != nil {
		t.Fatal(err)
	}
	wantError(t, c.SetCustomURL(ctx, "https://media.mydomain.example"), 502, protocol.CodeDNSFailed)
	// The database no longer claims the LAN address, so a later LAN update
	// with the same IP sets the A record again instead of skipping DNS.
	srv, _ := e.st.GetServer(ctx, c.ID)
	if srv.LANIP != "" {
		t.Fatalf("stored: %+v", srv)
	}
}

// slowDNS returns after a random delay once the record is set, which widens
// the window between the DNS change and the database write.
type slowDNS struct{ *dns.Memory }

func (s slowDNS) SetA(ctx context.Context, name, ip string) error {
	err := s.Memory.SetA(ctx, name, ip)
	time.Sleep(time.Duration(mrand.IntN(3000)) * time.Microsecond)
	return err
}

func TestConcurrentAddressUpdatesStayConsistent(t *testing.T) {
	d := slowDNS{dns.NewMemory()}
	e := newEnvWith(t, d)
	c := e.register(t)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Go(func() {
			if err := c.SetAddress(ctx, "192.168.2."+strconv.Itoa(i+1), 8443); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	srv, _ := e.st.GetServer(ctx, c.ID)
	if got := d.A(c.ID + "." + zone); got != srv.LANIP {
		t.Fatalf("DNS %q, database %q", got, srv.LANIP)
	}
}

func TestJanitorRemovesStaleServers(t *testing.T) {
	var logs syncBuffer
	e := newEnvCfg(t, dns.NewMemory(), func(c *api.Config) {
		c.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	})
	old := e.clock.Now().Add(-8 * 24 * time.Hour)
	mk := func(createdAt time.Time) string {
		id := ids.NewServerID()
		if err := e.st.CreateServer(ctx, id, newKey(t).Public().(ed25519.PublicKey), createdAt); err != nil {
			t.Fatal(err)
		}
		return id
	}
	stale, withLAN, withURL, fresh := mk(old), mk(old), mk(old), mk(e.clock.Now().Add(-6*24*time.Hour))
	e.st.SetAddress(ctx, withLAN, store.Address{LANIP: "192.168.2.6", Port: 8443})
	e.st.SetAddress(ctx, withURL, store.Address{CustomURL: "https://media.mydomain.example"})
	// Leftover records of the stale server (e.g. an A record whose database
	// write failed, and ACME challenges).
	e.mem.SetA(ctx, stale+"."+zone, "192.168.2.7")
	e.mem.SetTXT(ctx, "_acme-challenge."+stale+"."+zone, "one")
	e.mem.SetTXT(ctx, "_acme-challenge."+stale+"."+zone, "two")

	removed, failed, err := e.svc.CleanupStale(ctx)
	if err != nil || removed != 1 || failed != 0 {
		t.Fatalf("removed %d, failed %d, err %v", removed, failed, err)
	}
	if _, err := e.st.GetServer(ctx, stale); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("stale server kept: %v", err)
	}
	if e.mem.A(stale+"."+zone) != "" || len(e.mem.TXT("_acme-challenge."+stale+"."+zone)) != 0 {
		t.Fatal("DNS records of the stale server kept")
	}
	for _, id := range []string{withLAN, withURL, fresh} {
		if _, err := e.st.GetServer(ctx, id); err != nil {
			t.Fatalf("%s removed: %v", id, err)
		}
	}
	// A day later the fresh one is stale too; RunJanitor removes it right
	// away, logs the count and stops when cancelled.
	e.clock.Add(25 * time.Hour)
	jctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { e.svc.RunJanitor(jctx, time.Hour); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := e.st.GetServer(ctx, fresh); errors.Is(err, store.ErrNotFound) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("RunJanitor did not remove the server")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	if !strings.Contains(logs.String(), `"msg":"janitor removed stale servers","removed":1`) {
		t.Fatalf("logs: %s", logs.String())
	}
}

func TestJanitorKeepsServerWhenDNSFails(t *testing.T) {
	e := newEnvWith(t, failingDNS{})
	id := ids.NewServerID()
	if err := e.st.CreateServer(ctx, id, newKey(t).Public().(ed25519.PublicKey), e.clock.Now().Add(-8*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	removed, failed, err := e.svc.CleanupStale(ctx)
	if err != nil || removed != 0 || failed != 1 {
		t.Fatalf("removed %d, failed %d, err %v", removed, failed, err)
	}
	if _, err := e.st.GetServer(ctx, id); err != nil {
		t.Fatalf("server removed despite DNS failure: %v", err)
	}
}

func TestJanitorManyStale(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 450; i++ { // more than one batch
		if err := e.st.CreateServer(ctx, ids.NewServerID(), newKey(t).Public().(ed25519.PublicKey), e.clock.Now().Add(-8*24*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if removed, _, err := e.svc.CleanupStale(ctx); err != nil || removed != 450 {
		t.Fatalf("removed %d, err %v", removed, err)
	}
}

// A request signed by a server that the janitor removed meanwhile is
// refused like an unknown id.
func TestRemovedServerIsUnauthorized(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	e.clock.Add(8 * 24 * time.Hour)
	if removed, _, _ := e.svc.CleanupStale(ctx); removed != 1 {
		t.Fatalf("removed %d", removed)
	}
	wantError(t, c.SetAddress(ctx, "192.168.2.6", 8443), 401, protocol.CodeInvalidSignature)
}

// claimErr drops the response of ClaimPairing, for wantError.
func claimErr(_ protocol.ClaimResponse, err error) error { return err }

func secretHash(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func TestPairingSecretHash(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	if err := c.SetAddress(ctx, "192.168.2.6", 8443); err != nil {
		t.Fatal(err)
	}
	hash := secretHash("tv secret")
	body, _ := json.Marshal(protocol.PairStartRequest{SecretHash: hash})
	rec := serve(e.h, "POST", "/v1/pair", "203.0.113.7", body, map[string]string{"Content-Type": "application/json"})
	if rec.Code != 201 {
		t.Fatalf("pair start: %d %s", rec.Code, rec.Body)
	}
	var bound protocol.PairStartResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &bound); err != nil {
		t.Fatal(err)
	}
	res, err := c.ClaimPairing(ctx, bound.Code)
	if err != nil {
		t.Fatal(err)
	}
	if res.SecretHash != hash {
		t.Fatalf("SecretHash = %q, want %q", res.SecretHash, hash)
	}
	// The TV still gets the server URL by polling; the hash is not echoed.
	st, pollBody := poll(t, e, bound.PollToken)
	if st != 200 || strings.Contains(string(pollBody), hash) {
		t.Fatalf("poll: %d %s", st, pollBody)
	}

	// Without a body, with an empty JSON object or with whitespace only: not bound.
	for _, b := range [][]byte{nil, []byte("{}"), []byte(`{"secretHash":""}`), []byte(" \n"), []byte("null")} {
		rec := serve(e.h, "POST", "/v1/pair", "203.0.113.8", b, nil)
		if rec.Code != 201 {
			t.Fatalf("body %q: %d %s", b, rec.Code, rec.Body)
		}
		var ps protocol.PairStartResponse
		json.Unmarshal(rec.Body.Bytes(), &ps)
		res, err := c.ClaimPairing(ctx, ps.Code)
		if err != nil || res.SecretHash != "" {
			t.Fatalf("body %q: claim %+v %v", b, res, err)
		}
	}
}

func TestClaimResponseIsJSON(t *testing.T) {
	e := newEnv(t)
	c := e.newClaimer(t)
	ps := startPair(t, e)
	rec := c.claimRec(ps.Code, "198.51.100.1")
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("claim: %d %q %s", rec.Code, rec.Header().Get("Content-Type"), rec.Body)
	}
	if got := strings.TrimSpace(rec.Body.String()); got != "{}" {
		t.Fatalf("unbound claim body = %s", got)
	}
}

func TestPairStartRejectsInvalidSecretHash(t *testing.T) {
	e := newEnv(t)
	h := secretHash("x")
	for _, v := range []string{"abc", h + "A", h[:42], h[:42] + "+", strings.Repeat("A", 42) + "B", h + "="} {
		body, _ := json.Marshal(protocol.PairStartRequest{SecretHash: v})
		rec := serve(e.h, "POST", "/v1/pair", "203.0.113.7", body, nil)
		if rec.Code != 400 || errorCode(rec) != protocol.CodeInvalidSecretHash {
			t.Fatalf("%q: %d %s", v, rec.Code, rec.Body)
		}
	}
	rec := serve(e.h, "POST", "/v1/pair", "203.0.113.7", []byte(`{"secretHash":`), nil)
	if rec.Code != 400 || errorCode(rec) != protocol.CodeInvalidJSON {
		t.Fatalf("broken JSON: %d %s", rec.Code, rec.Body)
	}
	rec = serve(e.h, "POST", "/v1/pair", "203.0.113.7", []byte(`{"secretHash":42}`), nil)
	if rec.Code != 400 || errorCode(rec) != protocol.CodeInvalidJSON {
		t.Fatalf("wrong type: %d %s", rec.Code, rec.Body)
	}
	big := append([]byte(`{"secretHash":"`), bytes.Repeat([]byte("A"), 70<<10)...)
	big = append(big, `"}`...)
	rec = serve(e.h, "POST", "/v1/pair", "203.0.113.7", big, nil)
	if rec.Code != 413 || errorCode(rec) != protocol.CodeRequestTooLarge {
		t.Fatalf("too large: %d %s", rec.Code, rec.Body)
	}
}

// The TV sends the hash as JSON from the browser: the preflight must allow
// Content-Type, and the POST itself gets the CORS header.
func TestPairStartJSONCORS(t *testing.T) {
	e := newEnv(t)
	const origin = "https://yomiwatch.github.io"
	rec := serve(e.h, "OPTIONS", "/v1/pair", "203.0.113.7", nil, map[string]string{
		"Origin":                         origin,
		"Access-Control-Request-Method":  "POST",
		"Access-Control-Request-Headers": "content-type",
	})
	if rec.Code/100 != 2 || rec.Header().Get("Access-Control-Allow-Origin") != origin ||
		!strings.Contains(strings.ToLower(rec.Header().Get("Access-Control-Allow-Headers")), "content-type") {
		t.Fatalf("preflight: %d %v", rec.Code, rec.Header())
	}
	body, _ := json.Marshal(protocol.PairStartRequest{SecretHash: secretHash("s")})
	rec = serve(e.h, "POST", "/v1/pair", "203.0.113.7", body, map[string]string{"Origin": origin, "Content-Type": "application/json"})
	if rec.Code != 201 || rec.Header().Get("Access-Control-Allow-Origin") != origin {
		t.Fatalf("POST: %d %v", rec.Code, rec.Header())
	}
	// Errors carry the CORS header too, so the TV can read the code.
	rec = serve(e.h, "POST", "/v1/pair", "203.0.113.7", []byte(`{"secretHash":"x"}`), map[string]string{"Origin": origin, "Content-Type": "application/json"})
	if rec.Code != 400 || rec.Header().Get("Access-Control-Allow-Origin") != origin {
		t.Fatalf("invalid hash: %d %v", rec.Code, rec.Header())
	}
}

// addressRec sends a signed address update straight to the handler from
// remote (RemoteAddr), with an optional X-Forwarded-For.
func (e *env) addressRec(priv ed25519.PrivateKey, id, remote, xff, body string) *httptest.ResponseRecorder {
	path := "/v1/servers/" + id + "/address"
	req := httptest.NewRequest("PUT", path, strings.NewReader(body))
	req.RemoteAddr = remote
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	req.Header.Set("Authorization", protocol.SignRequest(priv, id, "PUT", path, e.clock.Now(), []byte(body)))
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func addressResponse(t *testing.T, rec *httptest.ResponseRecorder) protocol.AddressResponse {
	t.Helper()
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var res protocol.AddressResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	return res
}

const publicBody = `{"lanIP":"192.168.2.6","port":8098,"publicPort":8098}`

func TestSetAddressSetsLANName(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	res, err := c.PutAddress(ctx, protocol.AddressRequest{LANIP: "192.168.2.6", Port: 8443})
	if err != nil {
		t.Fatal(err)
	}
	if got := e.mem.A(c.ID + "." + zone); got != "192.168.2.6" {
		t.Fatalf("A = %q", got)
	}
	if got := e.mem.A("lan." + c.ID + "." + zone); got != "192.168.2.6" {
		t.Fatalf("lan A = %q", got)
	}
	want := protocol.AddressResponse{Hostname: c.ID + "." + zone, LANHostname: "lan." + c.ID + "." + zone}
	if res != want {
		t.Fatalf("response %+v, want %+v", res, want)
	}
	srv, _ := e.st.GetServer(ctx, c.ID)
	if got := srv.LANURL(zone); got != "https://lan."+c.ID+"."+zone+":8443" {
		t.Fatalf("LANURL = %q", got)
	}
}

func TestPublicAddressFromSource(t *testing.T) {
	e := newEnv(t)
	c, priv := e.newServerKey(t)
	res := addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", publicBody))
	want := protocol.AddressResponse{Hostname: c.ID + "." + zone, LANHostname: "lan." + c.ID + "." + zone, PublicIP: "203.0.113.7", PublicCheck: protocol.PublicCheckOK}
	if res != want {
		t.Fatalf("response %+v, want %+v", res, want)
	}
	if got := e.mem.A(c.ID + "." + zone); got != "203.0.113.7" {
		t.Fatalf("A = %q", got)
	}
	if got := e.mem.A("lan." + c.ID + "." + zone); got != "192.168.2.6" {
		t.Fatalf("lan A = %q", got)
	}
	srv, _ := e.st.GetServer(ctx, c.ID)
	if srv.PublicIP != "203.0.113.7" || srv.PublicPort != 8098 || srv.LANIP != "192.168.2.6" || srv.Port != 8098 {
		t.Fatalf("stored %+v", srv)
	}
	if got := srv.URL(zone); got != "https://"+c.ID+"."+zone+":8098" {
		t.Fatalf("URL = %q", got)
	}
	addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", `{"lanIP":"192.168.2.6","port":8098,"publicPort":443}`))
	srv, _ = e.st.GetServer(ctx, c.ID)
	if got := srv.URL(zone); got != "https://"+c.ID+"."+zone {
		t.Fatalf("URL = %q", got)
	}
	if got := srv.LANURL(zone); got != "https://lan."+c.ID+"."+zone+":8098" {
		t.Fatalf("LANURL = %q", got)
	}
}

func TestPublicAddressSameIPSkipsDNS(t *testing.T) {
	d := &countingDNS{Memory: dns.NewMemory()}
	e := newEnvWith(t, d)
	c, priv := e.newServerKey(t)
	addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", publicBody))
	addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", `{"lanIP":"192.168.2.6","port":8098,"publicPort":9443}`))
	if d.setA != 2 {
		t.Fatalf("SetA %d times, expected 2", d.setA)
	}
	srv, _ := e.st.GetServer(ctx, c.ID)
	if srv.PublicPort != 9443 {
		t.Fatalf("stored %+v", srv)
	}
}

func TestPublicAddressRefusesNonPublicSource(t *testing.T) {
	e := newEnv(t)
	c, priv := e.newServerKey(t)
	for _, remote := range []string{"192.168.1.1:1", "100.64.0.1:1", "[2001:db8::1]:1"} {
		rec := e.addressRec(priv, c.ID, remote, "", publicBody)
		if rec.Code != 400 || errorCode(rec) != protocol.CodeNoPublicIP {
			t.Errorf("%s: %d %s", remote, rec.Code, rec.Body)
		}
	}
	if got := e.mem.A(c.ID + "." + zone); got != "" {
		t.Fatalf("A = %q", got)
	}
	srv, _ := e.st.GetServer(ctx, c.ID)
	if srv.LANIP != "" || srv.PublicIP != "" {
		t.Fatalf("stored %+v", srv)
	}
}

func TestPublicAddressValidation(t *testing.T) {
	e := newEnv(t)
	c, priv := e.newServerKey(t)
	for body, code := range map[string]string{
		`{"lanIP":"192.168.2.6","port":8098,"publicPort":65536}`:          protocol.CodeInvalidPort,
		`{"lanIP":"192.168.2.6","port":8098,"publicPort":-1}`:             protocol.CodeInvalidPort,
		`{"customURL":"https://media.mydomain.example","publicPort":443}`: protocol.CodeInvalidAddressRequest,
		`{"publicPort":443}`: protocol.CodeInvalidAddressRequest,
	} {
		rec := e.addressRec(priv, c.ID, "203.0.113.7:4000", "", body)
		if rec.Code != 400 || errorCode(rec) != code {
			t.Errorf("%s: %d %s, expected %s", body, rec.Code, rec.Body, code)
		}
	}
}

func TestPublicAddressIgnoresForgedForwardedFor(t *testing.T) {
	e := newEnv(t)
	c, priv := e.newServerKey(t)
	res := addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "198.51.100.1", publicBody))
	if res.PublicIP != "203.0.113.7" {
		t.Fatalf("publicIP %q", res.PublicIP)
	}
	// From the trusted proxy, X-Forwarded-For counts.
	res = addressResponse(t, e.addressRec(priv, c.ID, "127.0.0.1:5000", "198.51.100.1", publicBody))
	if res.PublicIP != "198.51.100.1" || e.mem.A(c.ID+"."+zone) != "198.51.100.1" {
		t.Fatalf("publicIP %q, A %q", res.PublicIP, e.mem.A(c.ID+"."+zone))
	}
}

func TestPublicOffPointsBackToLAN(t *testing.T) {
	e := newEnv(t)
	c, priv := e.newServerKey(t)
	addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", publicBody))
	res := addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", `{"lanIP":"192.168.2.6","port":8098}`))
	if res.PublicIP != "" {
		t.Fatalf("publicIP %q", res.PublicIP)
	}
	if got := e.mem.A(c.ID + "." + zone); got != "192.168.2.6" {
		t.Fatalf("A = %q", got)
	}
	srv, _ := e.st.GetServer(ctx, c.ID)
	if srv.PublicIP != "" || srv.PublicPort != 0 {
		t.Fatalf("stored %+v", srv)
	}
	if got := srv.URL(zone); got != "https://"+c.ID+"."+zone+":8098" {
		t.Fatalf("URL = %q", got)
	}
}

func TestCustomURLDeletesBothRecords(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	if err := c.SetAddress(ctx, "192.168.2.6", 8443); err != nil {
		t.Fatal(err)
	}
	if err := c.SetCustomURL(ctx, "https://media.mydomain.example"); err != nil {
		t.Fatal(err)
	}
	if a, lan := e.mem.A(c.ID+"."+zone), e.mem.A("lan."+c.ID+"."+zone); a != "" || lan != "" {
		t.Fatalf("A = %q, lan A = %q", a, lan)
	}
	srv, _ := e.st.GetServer(ctx, c.ID)
	if got := srv.LANURL(zone); got != "" {
		t.Fatalf("LANURL = %q", got)
	}
}

// A server whose address was stored before the LAN name existed gets
// lan.<id> on its first update, even with the same LAN IP; only once.
func TestLANRecordWrittenForOldServer(t *testing.T) {
	d := &countingDNS{Memory: dns.NewMemory()}
	e := newEnvWith(t, d)
	c := e.newServerClient(t)
	if err := d.Memory.SetA(ctx, c.ID+"."+zone, "192.168.2.6"); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetAddress(ctx, c.ID, store.Address{LANIP: "192.168.2.6", Port: 8443}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := c.SetAddress(ctx, "192.168.2.6", 8443); err != nil {
			t.Fatal(err)
		}
		if d.setA != 1 {
			t.Fatalf("SetA %d times, expected 1", d.setA)
		}
	}
	if got := d.A("lan." + c.ID + "." + zone); got != "192.168.2.6" {
		t.Fatalf("lan A = %q", got)
	}
	srv, _ := e.st.GetServer(ctx, c.ID)
	if !srv.LANRecordSet {
		t.Fatalf("flag not stored: %+v", srv)
	}
}

// pairWith claims a new pairing code with c and returns the poll result.
func pairWith(t *testing.T, e *env, c *client.Client) protocol.PairPollResponse {
	t.Helper()
	ps := startPair(t, e)
	if _, err := c.ClaimPairing(ctx, ps.Code); err != nil {
		t.Fatal(err)
	}
	st, body := poll(t, e, ps.PollToken)
	if st != 200 {
		t.Fatalf("poll: %d %s", st, body)
	}
	var pr protocol.PairPollResponse
	if err := json.Unmarshal(body, &pr); err != nil {
		t.Fatal(err)
	}
	return pr
}

func TestPollGivesLANURL(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	if err := c.SetAddress(ctx, "192.168.2.6", 8443); err != nil {
		t.Fatal(err)
	}
	want := protocol.PairPollResponse{
		ServerURL: "https://" + c.ID + "." + zone + ":8443",
		LANURL:    "https://lan." + c.ID + "." + zone + ":8443",
	}
	if got := pairWith(t, e, c); got != want {
		t.Fatalf("poll %+v, want %+v", got, want)
	}
	if err := c.SetCustomURL(ctx, "https://media.mydomain.example"); err != nil {
		t.Fatal(err)
	}
	want = protocol.PairPollResponse{ServerURL: "https://media.mydomain.example"}
	if got := pairWith(t, e, c); got != want {
		t.Fatalf("poll with custom URL %+v, want %+v", got, want)
	}
}

func TestPollOmitsEmptyLANURL(t *testing.T) {
	b, _ := json.Marshal(protocol.PairPollResponse{ServerURL: "https://x"})
	if string(b) != `{"serverURL":"https://x"}` {
		t.Fatalf("%s", b)
	}
}

// A server that made no signed request for 90 days loses its DNS records
// but keeps its registration; its next signed request (whatever it is)
// writes them again, so it keeps its hostname.
func TestJanitorParksInactiveServers(t *testing.T) {
	e := newEnv(t)
	idle, active := e.register(t), e.register(t)
	for _, c := range []*client.Client{idle, active} {
		if err := c.SetAddress(ctx, "192.168.2.6", 8443); err != nil {
			t.Fatal(err)
		}
	}
	e.mem.SetTXT(ctx, "_acme-challenge."+idle.ID+"."+zone, "left-over")
	e.clock.Add(60 * 24 * time.Hour)
	if err := active.SetChallenge(ctx, "abc"); err != nil { // seen on day 60
		t.Fatal(err)
	}
	e.clock.Add(31 * 24 * time.Hour)

	parked, failed, err := e.svc.ParkInactive(ctx)
	if err != nil || parked != 1 || failed != 0 {
		t.Fatalf("parked %d, failed %d, err %v", parked, failed, err)
	}
	if e.mem.A(idle.ID+"."+zone) != "" || e.mem.A("lan."+idle.ID+"."+zone) != "" ||
		len(e.mem.TXT("_acme-challenge."+idle.ID+"."+zone)) != 0 {
		t.Fatal("records of the inactive server kept")
	}
	if e.mem.A(active.ID+"."+zone) != "192.168.2.6" {
		t.Fatal("records of the active server removed")
	}
	srv, err := e.st.GetServer(ctx, idle.ID)
	if err != nil || !srv.DNSParked || srv.LANIP != "192.168.2.6" {
		t.Fatalf("parked row: %+v, %v", srv, err)
	}
	// Parking again does nothing.
	if parked, _, _ := e.svc.ParkInactive(ctx); parked != 0 {
		t.Fatalf("parked again: %d", parked)
	}

	// The server comes back: any signed request restores both names.
	if err := idle.ClearChallenge(ctx, "nothing"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{idle.ID + "." + zone, "lan." + idle.ID + "." + zone} {
		if got := e.mem.A(name); got != "192.168.2.6" {
			t.Fatalf("%s = %q after return", name, got)
		}
	}
	srv, _ = e.st.GetServer(ctx, idle.ID)
	if srv.DNSParked || !srv.LANRecordSet || !srv.LastSeenAt.Equal(e.clock.Now().Truncate(time.Second)) {
		t.Fatalf("row after return: %+v", srv)
	}
	// Seen again, it is not parked for another 90 days.
	e.clock.Add(89 * 24 * time.Hour)
	e.svc.ParkInactive(ctx) // parks the other one, idle since day 60
	if srv, _ := e.st.GetServer(ctx, idle.ID); srv.DNSParked {
		t.Fatal("parked within 90 days of its return")
	}
	if srv, _ := e.st.GetServer(ctx, active.ID); !srv.DNSParked {
		t.Fatal("server idle for 120 days not parked")
	}
}

// Servers without a LAN address (none yet, or a custom URL) have no A
// records and are never parked.
func TestJanitorParksOnlyLANServers(t *testing.T) {
	e := newEnv(t)
	custom := e.register(t)
	e.st.SetAddress(ctx, custom.ID, store.Address{CustomURL: "https://media.mydomain.example"})
	e.clock.Add(100 * 24 * time.Hour)
	if parked, _, err := e.svc.ParkInactive(ctx); err != nil || parked != 0 {
		t.Fatalf("parked %d, err %v", parked, err)
	}
}

// A server on a VPS has no LAN IP: the request names only the ports, and
// only the public name exists.
const publicOnlyBody = `{"port":8098,"publicPort":8098}`

func TestPublicOnlyAddressAccepted(t *testing.T) {
	e := newEnv(t)
	c, priv := e.newServerKey(t)
	res := addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", publicOnlyBody))
	if res.LANHostname != "" || res.Hostname != c.ID+"."+zone {
		t.Fatalf("response %+v", res)
	}
	if got := e.mem.A("lan." + c.ID + "." + zone); got != "" {
		t.Fatalf("lan A = %q", got)
	}
	srv, _ := e.st.GetServer(ctx, c.ID)
	if srv.LANIP != "" || srv.PublicIP != "203.0.113.7" || srv.LANRecordSet {
		t.Fatalf("stored %+v", srv)
	}
}

func TestPublicOnlyRequiresMatchingPorts(t *testing.T) {
	e := newEnv(t)
	c, priv := e.newServerKey(t)
	for _, body := range []string{`{"port":8098,"publicPort":9000}`, `{"port":8098}`} {
		rec := e.addressRec(priv, c.ID, "203.0.113.7:4000", "", body)
		if rec.Code != 400 || errorCode(rec) != protocol.CodeInvalidAddressRequest {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
}

func TestPublicOnlyRefusesPrivateSource(t *testing.T) {
	e := newEnv(t)
	c, priv := e.newServerKey(t)
	rec := e.addressRec(priv, c.ID, "192.168.1.5:4000", "", publicOnlyBody)
	if rec.Code != 400 || errorCode(rec) != protocol.CodeNoPublicIP {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestLANToPublicOnlyRemovesLANName(t *testing.T) {
	e := newEnv(t)
	c, priv := e.newServerKey(t)
	addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", publicBody))
	if got := e.mem.A("lan." + c.ID + "." + zone); got != "192.168.2.6" {
		t.Fatalf("lan A = %q", got)
	}
	addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", publicOnlyBody))
	if got := e.mem.A("lan." + c.ID + "." + zone); got != "" {
		t.Fatalf("lan A = %q", got)
	}
	srv, _ := e.st.GetServer(ctx, c.ID)
	if srv.LANIP != "" || srv.LANRecordSet {
		t.Fatalf("stored %+v", srv)
	}
}

// A public-only server (a VPS) has an address, so it is not stale however
// old it is.
func TestPublicOnlyNotStale(t *testing.T) {
	e := newStrictEnv(t)
	c, priv := e.newServerKey(t)
	addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", publicOnlyBody))
	e.clock.Add(8 * 24 * time.Hour)
	removed, failed, err := e.svc.CleanupStale(ctx)
	if err != nil || removed != 0 || failed != 0 {
		t.Fatalf("removed %d, failed %d, err %v", removed, failed, err)
	}
	if _, err := e.st.GetServer(ctx, c.ID); err != nil {
		t.Fatalf("server removed: %v", err)
	}
}

func TestPublicOnlyParkAndUnpark(t *testing.T) {
	e := newStrictEnv(t)
	c, priv := e.newServerKey(t)
	addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", publicOnlyBody))
	e.clock.Add(91 * 24 * time.Hour)
	parked, failed, err := e.svc.ParkInactive(ctx)
	if err != nil || parked != 1 || failed != 0 {
		t.Fatalf("parked %d, failed %d, err %v", parked, failed, err)
	}
	if got := e.mem.A(c.ID + "." + zone); got != "" {
		t.Fatalf("A = %q after parking", got)
	}
	// Any signed request unparks; the public check starts over, so the name
	// stays absent (and is never set to "") until the next address update.
	if rec := e.signedRec(priv, c.ID, "GET", "/v1/config", ""); rec.Code != 200 {
		t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
	srv, _ := e.st.GetServer(ctx, c.ID)
	if srv.DNSParked || srv.LANRecordSet {
		t.Fatalf("row after return: %+v", srv)
	}
	if got := e.mem.A(c.ID + "." + zone); got != "" {
		t.Fatalf("A = %q after unpark", got)
	}
	res := addressResponse(t, e.addressRec(priv, c.ID, "203.0.113.7:4000", "", publicOnlyBody))
	if res.PublicIP != "203.0.113.7" || e.mem.A(c.ID+"."+zone) != "203.0.113.7" {
		t.Fatalf("response %+v", res)
	}
}

// strictDNS refuses an A record without an IP, as a real provider would:
// the memory provider would store it and hide the bug.
type strictDNS struct{ *dns.Memory }

func (d strictDNS) SetA(ctx context.Context, name, ip string) error {
	if ip == "" {
		return errors.New("SetA " + name + " without an IP")
	}
	return d.Memory.SetA(ctx, name, ip)
}

func newStrictEnv(t *testing.T) *env {
	t.Helper()
	m := dns.NewMemory()
	e := newEnvWith(t, strictDNS{m})
	e.mem = m
	return e
}
