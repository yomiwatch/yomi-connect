package api_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yomiwatch/yomi-connect/client"
	"github.com/yomiwatch/yomi-connect/internal/api"
	"github.com/yomiwatch/yomi-connect/internal/dns"
	"github.com/yomiwatch/yomi-connect/internal/ids"
	"github.com/yomiwatch/yomi-connect/internal/pairing"
	"github.com/yomiwatch/yomi-connect/internal/store"
	"github.com/yomiwatch/yomi-connect/protocol"
)

const zone = "s.yomi.watch"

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
	st    *store.Store
	mem   *dns.Memory
	clock *clock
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
	cfg := api.Config{
		Zone:           zone,
		TMDBKey:        "tmdb-secret",
		AllowedOrigins: []string{"https://yomiwatch.github.io"},
		Now:            clk.Now,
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
	e := &env{srv: srv, h: h, st: st, clock: clk}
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
	c := client.New(e.srv.URL, newKey(t), "")
	c.Now = e.clock.Now
	res, err := c.Register(context.Background())
	if err != nil {
		t.Fatal(err)
	}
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
	wantError(t, c.SetCustomURL(ctx, "https://abc.s.yomi.watch"), 400, protocol.CodeInvalidCustomURL)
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
	if err := c.ClaimPairing(ctx, typed); err != nil {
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
	wantError(t, c.ClaimPairing(ctx, ps.Code), 412, protocol.CodeNoAddress)
}

func TestClaimTwice(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	if err := c.SetAddress(ctx, "192.168.2.6", 8443); err != nil {
		t.Fatal(err)
	}
	ps := startPair(t, e)
	if err := c.ClaimPairing(ctx, ps.Code); err != nil {
		t.Fatal(err)
	}
	wantError(t, c.ClaimPairing(ctx, ps.Code), 409, protocol.CodePairingCodeClaimed)
}

func TestClaimExpired(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	if err := c.SetAddress(ctx, "192.168.2.6", 8443); err != nil {
		t.Fatal(err)
	}
	ps := startPair(t, e)
	e.clock.Add(11 * time.Minute)
	wantError(t, c.ClaimPairing(ctx, ps.Code), 410, protocol.CodePairingCodeExpired)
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
	wantError(t, c.ClaimPairing(ctx, "AAAAAA"), 404, protocol.CodePairingCodeUnknown)
	wantError(t, c.ClaimPairing(ctx, "0OI1L!"), 404, protocol.CodePairingCodeUnknown)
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
		wantError(t, c.ClaimPairing(ctx, "AAAAAA"), 404, protocol.CodePairingCodeUnknown)
	}
	wantError(t, c.ClaimPairing(ctx, "AAAAAA"), 429, protocol.CodeRateLimited)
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
	if err := e.st.CreateServer(ctx, id, priv.Public().(ed25519.PublicKey)); err != nil {
		t.Fatal(err)
	}
	c := client.New(e.srv.URL, priv, id)
	c.Now = e.clock.Now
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
	if err := e.st.SetAddress(ctx, c.ID, "192.168.2.6", 8443, ""); err != nil {
		t.Fatal(err)
	}
	return claimer{e: e, id: c.ID, priv: priv}
}

func (c claimer) claim(code, ip string) int {
	body := []byte(`{"code":"` + code + `"}`)
	req := httptest.NewRequest("POST", "/v1/pair/claim", bytes.NewReader(body))
	req.RemoteAddr = "127.0.0.1:5000"
	req.Header.Set("X-Forwarded-For", ip)
	req.Header.Set("Authorization", protocol.SignRequest(c.priv, c.id, "POST", "/v1/pair/claim", c.e.clock.Now(), body))
	rec := httptest.NewRecorder()
	c.e.h.ServeHTTP(rec, req)
	return rec.Code
}

func TestClaimRateLimitPerIP(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 10; i++ {
		c := e.newServerClient(t)
		wantError(t, c.ClaimPairing(ctx, "AAAAAA"), 412, protocol.CodeNoAddress) // no address; still counts
	}
	c := e.newServerClient(t)
	wantError(t, c.ClaimPairing(ctx, "AAAAAA"), 429, protocol.CodeRateLimited)
	e.clock.Add(61 * time.Second)
	wantError(t, c.ClaimPairing(ctx, "AAAAAA"), 412, protocol.CodeNoAddress)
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
	wantError(t, a.ClaimPairing(ctx, "AAAAAA"), 404, protocol.CodePairingCodeUnknown)
	wantError(t, a.ClaimPairing(ctx, "0OI1L!"), 404, protocol.CodePairingCodeUnknown) // malformed counts too
	wantError(t, b.ClaimPairing(ctx, "AAAAAA"), 404, protocol.CodePairingCodeUnknown) // across servers
	wantError(t, b.ClaimPairing(ctx, "AAAAAA"), 429, protocol.CodeRateLimited)

	// Even a valid code is refused while the window lasts.
	ps := startPair(t, e)
	wantError(t, a.ClaimPairing(ctx, ps.Code), 429, protocol.CodeRateLimited)
	if st, _ := poll(t, e, ps.PollToken); st != 202 {
		t.Fatalf("pairing touched: poll %d", st)
	}

	e.clock.Add(61 * time.Minute)
	ps = startPair(t, e)
	if err := a.ClaimPairing(ctx, ps.Code); err != nil {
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
		if err := a.ClaimPairing(ctx, ps.Code); err != nil {
			t.Fatalf("claim %d: %v", i, err)
		}
	}
	wantError(t, a.ClaimPairing(ctx, "AAAAAA"), 404, protocol.CodePairingCodeUnknown)
	wantError(t, a.ClaimPairing(ctx, "AAAAAA"), 429, protocol.CodeRateLimited)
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
	if st := e.newClaimer(t).claim(ps.Code, "198.51.100.5"); st != 204 {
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
	if d.setA != 1 {
		t.Fatalf("SetA %d times, expected 1", d.setA)
	}
	srv, _ := e.st.GetServer(ctx, c.ID)
	if srv.Port != 9443 {
		t.Fatalf("port not stored: %+v", srv)
	}
	if err := c.SetAddress(ctx, "192.168.2.7", 9443); err != nil {
		t.Fatal(err)
	}
	if d.setA != 2 || d.A(c.ID+"."+zone) != "192.168.2.7" {
		t.Fatalf("SetA %d times, A = %q", d.setA, d.A(c.ID+"."+zone))
	}
}

func TestSetAddressRateLimit(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	for i := 0; i < 20; i++ {
		if err := c.SetAddress(ctx, "192.168.2."+strconv.Itoa(i+1), 8443); err != nil {
			t.Fatalf("change %d: %v", i+1, err)
		}
	}
	wantError(t, c.SetAddress(ctx, "192.168.3.1", 8443), 429, protocol.CodeRateLimited)
	wantError(t, c.SetCustomURL(ctx, "https://media.mydomain.example"), 429, protocol.CodeRateLimited)
	if got := e.mem.A(c.ID + "." + zone); got != "192.168.2.20" {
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
	if err := c.ClaimPairing(ctx, ps.Code); err != nil {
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
