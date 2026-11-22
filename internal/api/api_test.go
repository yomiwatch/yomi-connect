package api_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/flowan/yomi-connect/client"
	"github.com/flowan/yomi-connect/internal/api"
	"github.com/flowan/yomi-connect/internal/dns"
	"github.com/flowan/yomi-connect/internal/ids"
	"github.com/flowan/yomi-connect/internal/pairing"
	"github.com/flowan/yomi-connect/internal/store"
	"github.com/flowan/yomi-connect/protocol"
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
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	clk := &clock{t: time.Now()}
	cfg := api.Config{
		Zone:           zone,
		TMDBKey:        "tmdb-geheim",
		AllowedOrigins: []string{"https://flowan.github.io"},
		Now:            clk.Now,
	}
	if mod != nil {
		mod(&cfg)
	}
	h := api.New(cfg, st, d, pairing.New(clk.Now))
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

// register geeft een geregistreerde client die de nepklok gebruikt.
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

func wantStatus(t *testing.T, err error, status int) {
	t.Helper()
	var ce *client.Error
	if !errors.As(err, &ce) {
		t.Fatalf("verwachtte *client.Error met status %d, kreeg %v", status, err)
	}
	if ce.Status != status {
		t.Fatalf("status %d (%q), verwachtte %d", ce.Status, ce.Fout, status)
	}
	if ce.Fout == "" {
		t.Fatalf("lege foutmelding bij status %d", status)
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
		t.Fatalf("A-record = %q", got)
	}
	srv, err := e.st.GetServer(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if srv.LANIP != "192.168.2.6" || srv.Port != 8443 {
		t.Fatalf("opgeslagen: %+v", srv)
	}
}

func TestSetCustomURL(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	if err := c.SetCustomURL(ctx, "https://media.mijndomein.nl"); err != nil {
		t.Fatal(err)
	}
	srv, _ := e.st.GetServer(ctx, c.ID)
	if srv.CustomURL != "https://media.mijndomein.nl" {
		t.Fatalf("opgeslagen: %+v", srv)
	}
	wantStatus(t, c.SetCustomURL(ctx, "https://abc.s.yomi.watch"), 400)
	wantStatus(t, c.SetCustomURL(ctx, "http://media.mijndomein.nl"), 400)
}

func TestRegisterRejectsBadKey(t *testing.T) {
	e := newEnv(t)
	for _, body := range []string{
		`{"publicKey":"abc"}`,
		`{"publicKey":"` + base64.StdEncoding.EncodeToString(make([]byte, 32)) + `="}`,
		`{"publicKey":"` + base64.RawURLEncoding.EncodeToString(make([]byte, 31)) + `"}`,
		`{}`, `nope`,
	} {
		resp, err := http.Post(e.srv.URL+"/v1/servers", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		var er protocol.ErrorResponse
		json.NewDecoder(resp.Body).Decode(&er)
		resp.Body.Close()
		if resp.StatusCode != 400 || er.Fout == "" {
			t.Errorf("%s: status %d, fout %q", body, resp.StatusCode, er.Fout)
		}
	}
}

func TestSetAddressRejectsPublicIP(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	wantStatus(t, c.SetAddress(ctx, "8.8.8.8", 8443), 400)
	if got := e.mem.A(c.ID + "." + zone); got != "" {
		t.Fatalf("A-record gezet: %q", got)
	}
	wantStatus(t, c.SetAddress(ctx, "192.168.2.6", 0), 400)
	wantStatus(t, c.SetAddress(ctx, "192.168.2.6", 65536), 400)
}

type failingDNS struct{}

func (failingDNS) SetA(context.Context, string, string) error      { return errors.New("kapot") }
func (failingDNS) SetTXT(context.Context, string, string) error    { return errors.New("kapot") }
func (failingDNS) DeleteTXT(context.Context, string, string) error { return errors.New("kapot") }

func TestSetAddressDNSFailure(t *testing.T) {
	e := newEnvWith(t, failingDNS{})
	c := e.register(t)
	wantStatus(t, c.SetAddress(ctx, "192.168.2.6", 8443), 502)
	srv, err := e.st.GetServer(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if srv.LANIP != "" || srv.Port != 0 {
		t.Fatalf("toch opgeslagen: %+v", srv)
	}
	wantStatus(t, c.SetChallenge(ctx, "abc"), 502)
	wantStatus(t, c.ClearChallenge(ctx, "abc"), 502)
}

func signedRequest(t *testing.T, e *env, priv ed25519.PrivateKey, id, method, path string, body []byte, ts time.Time) *http.Response {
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
	resp.Body.Close()
	return resp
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

	// A tekent (correct, met eigen sleutel en id) een verzoek voor het pad van B.
	body := []byte(`{"lanIP":"192.168.2.7","port":8443}`)
	resp := signedRequest(t, e, privA, a.ID, "PUT", "/v1/servers/"+b.ID+"/address", body, e.clock.Now())
	if resp.StatusCode != 403 {
		t.Fatalf("pad van B: status %d, verwachtte 403", resp.StatusCode)
	}
	// A beweert B te zijn, maar tekent met de eigen sleutel.
	resp = signedRequest(t, e, privA, b.ID, "PUT", "/v1/servers/"+b.ID+"/address", body, e.clock.Now())
	if resp.StatusCode != 401 {
		t.Fatalf("id van B met sleutel A: status %d, verwachtte 401", resp.StatusCode)
	}
	if got := e.mem.A(b.ID + "." + zone); got != "" {
		t.Fatalf("A-record van B gewijzigd: %q", got)
	}
	// Handtekening voor ander pad dan aangevraagd.
	req, _ := http.NewRequest("PUT", e.srv.URL+"/v1/servers/"+a.ID+"/address", bytes.NewReader(body))
	req.Header.Set("Authorization", protocol.SignRequest(privA, a.ID, "PUT", "/v1/servers/"+a.ID+"/acme-challenge", e.clock.Now(), body))
	r2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	r2.Body.Close()
	if r2.StatusCode != 401 {
		t.Fatalf("ander pad getekend: status %d", r2.StatusCode)
	}
	// Rommelhandtekening met bestaand id en pad van een ander: 401, niet 403,
	// zodat het bestaan van een id niet te peilen is.
	req, _ = http.NewRequest("PUT", e.srv.URL+"/v1/servers/"+b.ID+"/address", bytes.NewReader(body))
	req.Header.Set("Authorization", "Yomi-Sig id="+a.ID+",ts="+strconv.FormatInt(e.clock.Now().Unix(), 10)+",sig=AAAA")
	r4, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	r4.Body.Close()
	if r4.StatusCode != 401 {
		t.Fatalf("rommelhandtekening met ander pad: status %d, verwachtte 401", r4.StatusCode)
	}
	// Onbekend id, ontbrekende header.
	if resp := signedRequest(t, e, privA, "onbekend22", "GET", "/v1/config", nil, e.clock.Now()); resp.StatusCode != 401 {
		t.Fatalf("onbekend id: %d", resp.StatusCode)
	}
	r3, err := http.Get(e.srv.URL + "/v1/config")
	if err != nil {
		t.Fatal(err)
	}
	r3.Body.Close()
	if r3.StatusCode != 401 {
		t.Fatalf("zonder header: %d", r3.StatusCode)
	}

	// Verkeerde sleutel via de client.
	wrong := client.New(e.srv.URL, newKey(t), a.ID)
	wrong.Now = e.clock.Now
	wantStatus(t, wrong.SetAddress(ctx, "192.168.2.6", 8443), 401)

	// Klok van de dienst 301 s verder dan die van de client.
	stale := client.New(e.srv.URL, privA, a.ID)
	signTime := e.clock.Now()
	stale.Now = func() time.Time { return signTime }
	if _, err := stale.Config(ctx); err != nil {
		t.Fatal(err)
	}
	e.clock.Add(301 * time.Second)
	_, err = stale.Config(ctx)
	wantStatus(t, err, 401)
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
	wantStatus(t, c.ClaimPairing(ctx, ps.Code), 409)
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
	wantStatus(t, c.ClaimPairing(ctx, ps.Code), 409)
}

func TestClaimExpired(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	if err := c.SetAddress(ctx, "192.168.2.6", 8443); err != nil {
		t.Fatal(err)
	}
	ps := startPair(t, e)
	e.clock.Add(11 * time.Minute)
	wantStatus(t, c.ClaimPairing(ctx, ps.Code), 410)
	if st, _ := poll(t, e, ps.PollToken); st != 410 {
		t.Fatalf("poll na verlopen: %d", st)
	}
}

func TestClaimUnknownOrInvalidCode(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	if err := c.SetAddress(ctx, "192.168.2.6", 8443); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, c.ClaimPairing(ctx, "AAAAAA"), 404)
	wantStatus(t, c.ClaimPairing(ctx, "0OI1L!"), 404)
}

func TestPollUnknown(t *testing.T) {
	e := newEnv(t)
	if st, body := poll(t, e, "bestaatniet"); st != 404 || !strings.Contains(string(body), `"fout"`) {
		t.Fatalf("poll onbekend: %d %s", st, body)
	}
}

func TestPairCORS(t *testing.T) {
	e := newEnv(t)
	for _, path := range []string{"/v1/pair", "/v1/pair/sometoken"} {
		req, _ := http.NewRequest("OPTIONS", e.srv.URL+path, nil)
		req.Header.Set("Origin", "https://flowan.github.io")
		req.Header.Set("Access-Control-Request-Method", "POST")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			t.Fatalf("%s preflight: %d", path, resp.StatusCode)
		}
		if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "https://flowan.github.io" {
			t.Fatalf("%s: Access-Control-Allow-Origin = %q", path, got)
		}
		if !strings.Contains(resp.Header.Get("Access-Control-Allow-Methods"), "POST") {
			t.Fatalf("%s: Allow-Methods = %q", path, resp.Header.Get("Access-Control-Allow-Methods"))
		}
	}
	// Echte POST krijgt ook de header.
	req, _ := http.NewRequest("POST", e.srv.URL+"/v1/pair", nil)
	req.Header.Set("Origin", "https://flowan.github.io")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Header.Get("Access-Control-Allow-Origin") != "https://flowan.github.io" {
		t.Fatal("POST /v1/pair zonder CORS-header")
	}
	// Onbekende herkomst: geen header.
	req, _ = http.NewRequest("OPTIONS", e.srv.URL+"/v1/pair", nil)
	req.Header.Set("Origin", "https://kwaad.example")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("onbekende herkomst kreeg %q", got)
	}
	// Andere eindpunten: geen CORS.
	req, _ = http.NewRequest("POST", e.srv.URL+"/v1/servers", strings.NewReader("{}"))
	req.Header.Set("Origin", "https://flowan.github.io")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("/v1/servers kreeg CORS %q", got)
	}
}

func TestPairCORSWildcard(t *testing.T) {
	st, _ := store.Open(":memory:")
	defer st.Close()
	h := api.New(api.Config{Zone: zone, AllowedOrigins: []string{"*"}, Now: time.Now}, st, dns.NewMemory(), pairing.New(time.Now))
	req := httptest.NewRequest("OPTIONS", "/v1/pair", nil)
	req.Header.Set("Origin", "https://wat.dan.ook")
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
	wantStatus(t, err, 429)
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
	// Via de vertrouwde proxy (loopback) telt de laatste X-Forwarded-For-waarde.
	for i := 0; i < 5; i++ {
		if st := registerFrom(e.h, "127.0.0.1:5000", "10.9.9.9, 203.0.113.9"); st != 201 {
			t.Fatalf("registratie %d: %d", i, st)
		}
	}
	if st := registerFrom(e.h, "127.0.0.1:5001", "203.0.113.9"); st != 429 {
		t.Fatalf("6e registratie voor 203.0.113.9: %d", st)
	}
	// Een ander klant-IP achter dezelfde proxy heeft een eigen budget.
	if st := registerFrom(e.h, "127.0.0.1:5002", "203.0.113.10"); st != 201 {
		t.Fatalf("ander IP achter proxy: %d", st)
	}
	// Van een niet-vertrouwd adres telt de header niet: vervalsen helpt niet.
	for i := 0; i < 5; i++ {
		if st := registerFrom(e.h, "198.51.100.7:4000", "192.0.2."+string(rune('1'+i))); st != 201 {
			t.Fatalf("onvertrouwd %d: %d", i, st)
		}
	}
	if st := registerFrom(e.h, "198.51.100.7:4000", "192.0.2.99"); st != 429 {
		t.Fatalf("6e onvertrouwd: %d", st)
	}
	// En de header van een onvertrouwd adres verbruikt niet het budget van dat IP.
	if st := registerFrom(e.h, "198.51.100.8:4000", "203.0.113.10"); st != 201 {
		t.Fatalf("onvertrouwd met header van ander IP: %d", st)
	}
}

func TestClaimRateLimit(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	if err := c.SetAddress(ctx, "192.168.2.6", 8443); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		wantStatus(t, c.ClaimPairing(ctx, "AAAAAA"), 404)
	}
	wantStatus(t, c.ClaimPairing(ctx, "AAAAAA"), 429)
}

func TestACMEChallenge(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	name := "_acme-challenge." + c.ID + "." + zone
	if err := c.SetChallenge(ctx, "waarde-1"); err != nil {
		t.Fatal(err)
	}
	if got := e.mem.TXT(name); len(got) != 1 || got[0] != "waarde-1" {
		t.Fatalf("TXT = %v", got)
	}
	if err := c.ClearChallenge(ctx, "waarde-1"); err != nil {
		t.Fatal(err)
	}
	if got := e.mem.TXT(name); len(got) != 0 {
		t.Fatalf("TXT na wissen = %v", got)
	}
	wantStatus(t, c.SetChallenge(ctx, ""), 400)
}

func TestConfigReturnsTMDBKey(t *testing.T) {
	e := newEnv(t)
	c := e.register(t)
	cfg, err := c.Config(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TMDBKey != "tmdb-geheim" {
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
	resp.Body.Close()
	if resp.StatusCode != 413 {
		t.Fatalf("status %d, verwachtte 413", resp.StatusCode)
	}
}

func TestUnsignedClientMethodsNeedID(t *testing.T) {
	c := client.New("http://127.0.0.1:1", newKey(t), "")
	if err := c.SetAddress(ctx, "192.168.2.6", 8443); err == nil {
		t.Fatal("verwachtte fout zonder id")
	}
}

// newServerClient maakt een server rechtstreeks in de store (buiten de
// registratielimiet om) en geeft een client die de nepklok gebruikt.
func (e *env) newServerClient(t *testing.T) *client.Client {
	t.Helper()
	priv := newKey(t)
	id := ids.NewServerID()
	if err := e.st.CreateServer(ctx, id, priv.Public().(ed25519.PublicKey)); err != nil {
		t.Fatal(err)
	}
	c := client.New(e.srv.URL, priv, id)
	c.Now = e.clock.Now
	return c
}

func TestClaimRateLimitPerIP(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 10; i++ {
		c := e.newServerClient(t)
		wantStatus(t, c.ClaimPairing(ctx, "AAAAAA"), 409) // geen adres; telt wel mee
	}
	c := e.newServerClient(t)
	wantStatus(t, c.ClaimPairing(ctx, "AAAAAA"), 429)
	e.clock.Add(61 * time.Second)
	wantStatus(t, c.ClaimPairing(ctx, "AAAAAA"), 409)
}

func TestIPv6SameSlash64SharesLimit(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 5; i++ {
		xff := "2001:db8:1:2::" + strconv.Itoa(i+1)
		if st := registerFrom(e.h, "127.0.0.1:5000", xff); st != 201 {
			t.Fatalf("registratie %d: %d", i, st)
		}
	}
	if st := registerFrom(e.h, "127.0.0.1:5000", "2001:db8:1:2:ffff:ffff:ffff:ffff"); st != 429 {
		t.Fatalf("zelfde /64: %d, verwachtte 429", st)
	}
	if st := registerFrom(e.h, "127.0.0.1:5000", "2001:db8:1:3::1"); st != 201 {
		t.Fatalf("andere /64: %d, verwachtte 201", st)
	}
	// Ook rechtstreeks (zonder proxy) geldt de /64.
	for i := 0; i < 5; i++ {
		if st := registerFrom(e.h, "[2001:db8:9:9::"+strconv.Itoa(i+1)+"]:4000", ""); st != 201 {
			t.Fatalf("rechtstreeks %d: %d", i, st)
		}
	}
	if st := registerFrom(e.h, "[2001:db8:9:9::abcd]:4000", ""); st != 429 {
		t.Fatalf("rechtstreeks zelfde /64: %d", st)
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
	wantStatus(t, a.ClaimPairing(ctx, "AAAAAA"), 404)
	wantStatus(t, a.ClaimPairing(ctx, "0OI1L!"), 404) // ongeldig telt ook
	wantStatus(t, b.ClaimPairing(ctx, "AAAAAA"), 404) // over servers heen
	wantStatus(t, b.ClaimPairing(ctx, "AAAAAA"), 429)

	// Ook een geldige code wordt geweigerd zolang het venster loopt.
	ps := startPair(t, e)
	wantStatus(t, a.ClaimPairing(ctx, ps.Code), 429)
	if st, _ := poll(t, e, ps.PollToken); st != 202 {
		t.Fatalf("koppeling aangeraakt: poll %d", st)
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
	wantStatus(t, a.ClaimPairing(ctx, "AAAAAA"), 404)
	wantStatus(t, a.ClaimPairing(ctx, "AAAAAA"), 429)
}
