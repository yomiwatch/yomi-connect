package api_test

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/yomiwatch/yomi-connect-sdk-go/client"
	"github.com/yomiwatch/yomi-connect-sdk-go/protocol"
	"github.com/yomiwatch/yomi-connect/internal/api"
	"github.com/yomiwatch/yomi-connect/internal/dns"
)

// dialRecorder is a DialReach that records its calls and hands them to dial.
type dialRecorder struct {
	mu    sync.Mutex
	calls [][2]string // network, addr
	dial  func(ctx context.Context) (net.Conn, error)
}

func (d *dialRecorder) DialReach(ctx context.Context, network, addr string) (net.Conn, error) {
	d.mu.Lock()
	d.calls = append(d.calls, [2]string{network, addr})
	d.mu.Unlock()
	return d.dial(ctx)
}

func (d *dialRecorder) n() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.calls)
}

func newReachEnv(t *testing.T, d *dialRecorder) *env {
	t.Helper()
	return newEnvCfg(t, dns.NewMemory(), func(c *api.Config) { c.DialReach = d.DialReach })
}

// dialTo dials addr on loopback, whatever address the handler asked for.
func dialTo(addr string) func(ctx context.Context) (net.Conn, error) {
	return func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	}
}

func refused(context.Context) (net.Conn, error) {
	return nil, &net.OpError{Op: "dial", Net: "tcp4", Err: syscall.ECONNREFUSED}
}

// reachRec sends a signed reachability request straight to the handler from
// remote (RemoteAddr).
func (e *env) reachRec(priv ed25519.PrivateKey, id, remote, body string) *httptest.ResponseRecorder {
	path := "/v1/servers/" + id + "/reachability"
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	req.RemoteAddr = remote
	req.Header.Set("Authorization", protocol.SignRequest(priv, id, "POST", path, e.clock.Now(), []byte(body)))
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func reachResponse(t *testing.T, rec *httptest.ResponseRecorder) protocol.ReachabilityResponse {
	t.Helper()
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var res protocol.ReachabilityResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	return res
}

func TestReachabilityOK(t *testing.T) {
	var (
		mu  sync.Mutex
		sni string
	)
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	ts.TLS = &tls.Config{GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
		mu.Lock()
		sni = h.ServerName
		mu.Unlock()
		return nil, nil
	}}
	ts.StartTLS()
	defer ts.Close()

	d := &dialRecorder{dial: dialTo(ts.Listener.Addr().String())}
	e := newReachEnv(t, d)
	c, priv := e.newServerKey(t)
	res := reachResponse(t, e.reachRec(priv, c.ID, "203.0.113.7:4000", `{"port":9443}`))
	sum := sha256.Sum256(ts.Certificate().Raw)
	want := protocol.ReachabilityResponse{IP: "203.0.113.7", Result: protocol.ReachOK, Fingerprint: hex.EncodeToString(sum[:])}
	if res != want {
		t.Fatalf("response %+v, want %+v", res, want)
	}
	if len(d.calls) != 1 || d.calls[0] != [2]string{"tcp4", "203.0.113.7:9443"} {
		t.Fatalf("dials %v", d.calls)
	}
	mu.Lock()
	defer mu.Unlock()
	if sni != c.ID+"."+zone {
		t.Fatalf("SNI %q, want %q", sni, c.ID+"."+zone)
	}
}

func TestReachabilityResults(t *testing.T) {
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
			conn.Close()
		}
	}()
	for _, tc := range []struct {
		name string
		dial func(ctx context.Context) (net.Conn, error)
		want string
	}{
		{"refused", refused, protocol.ReachRefused},
		{"timeout", func(context.Context) (net.Conn, error) { return nil, context.DeadlineExceeded }, protocol.ReachTimeout},
		{"no_tls", dialTo(plain.Addr().String()), protocol.ReachNoTLS},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newReachEnv(t, &dialRecorder{dial: tc.dial})
			c, priv := e.newServerKey(t)
			res := reachResponse(t, e.reachRec(priv, c.ID, "203.0.113.7:4000", `{"port":8098}`))
			want := protocol.ReachabilityResponse{IP: "203.0.113.7", Result: tc.want}
			if res != want {
				t.Fatalf("response %+v, want %+v", res, want)
			}
		})
	}
}

func TestReachabilityRefusesNonPublicSource(t *testing.T) {
	d := &dialRecorder{dial: refused}
	e := newReachEnv(t, d)
	c, priv := e.newServerKey(t)
	for _, remote := range []string{"192.168.1.5:4000", "100.64.0.1:4000", "[2001:db8::1]:4000"} {
		rec := e.reachRec(priv, c.ID, remote, `{"port":8098}`)
		if rec.Code != 400 || errorCode(rec) != protocol.CodeNoPublicIP {
			t.Errorf("%s: %d %s", remote, rec.Code, rec.Body)
		}
	}
	// Through the client: the test service sees loopback.
	_, err := c.CheckReachability(ctx, 8098)
	wantError(t, err, 400, protocol.CodeNoPublicIP)
	if d.n() != 0 {
		t.Fatalf("dialed %v", d.calls)
	}
}

func TestReachabilityInvalidPort(t *testing.T) {
	d := &dialRecorder{dial: refused}
	e := newReachEnv(t, d)
	c, priv := e.newServerKey(t)
	for _, body := range []string{`{"port":0}`, `{"port":65536}`, `{}`, `{"port":-1}`} {
		rec := e.reachRec(priv, c.ID, "203.0.113.7:4000", body)
		if rec.Code != 400 || errorCode(rec) != protocol.CodeInvalidPort {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	if rec := e.reachRec(priv, c.ID, "203.0.113.7:4000", `{"port":`); rec.Code != 400 || errorCode(rec) != protocol.CodeInvalidJSON {
		t.Errorf("bad JSON: %d %s", rec.Code, rec.Body)
	}
	if d.n() != 0 {
		t.Fatalf("dialed %v", d.calls)
	}
}

func TestReachabilityOtherServerPath(t *testing.T) {
	d := &dialRecorder{dial: refused}
	e := newReachEnv(t, d)
	a, privA := e.newServerKey(t)
	b, _ := e.newServerKey(t)
	path := "/v1/servers/" + b.ID + "/reachability"
	body := `{"port":8098}`
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	req.RemoteAddr = "203.0.113.7:4000"
	req.Header.Set("Authorization", protocol.SignRequest(privA, a.ID, "POST", path, e.clock.Now(), []byte(body)))
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != 403 || errorCode(rec) != protocol.CodeForbidden {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if d.n() != 0 {
		t.Fatalf("dialed %v", d.calls)
	}
}

func TestReachabilityLimit(t *testing.T) {
	d := &dialRecorder{dial: refused}
	e := newReachEnv(t, d)
	c, priv := e.newServerKey(t)
	for i := range 10 {
		if rec := e.reachRec(priv, c.ID, "203.0.113.7:4000", `{"port":8098}`); rec.Code != 200 {
			t.Fatalf("request %d: %d %s", i+1, rec.Code, rec.Body)
		}
	}
	rec := e.reachRec(priv, c.ID, "203.0.113.7:4000", `{"port":8098}`)
	if rec.Code != 429 || errorCode(rec) != protocol.CodeRateLimited {
		t.Fatalf("11th: %d %s", rec.Code, rec.Body)
	}
	if d.n() != 10 {
		t.Fatalf("dialed %d times", d.n())
	}
	// Another server has its own budget.
	o, privO := e.newServerKey(t)
	if rec := e.reachRec(privO, o.ID, "203.0.113.8:4000", `{"port":8098}`); rec.Code != 200 {
		t.Fatalf("other server: %d %s", rec.Code, rec.Body)
	}
}

// A port that accepts but never speaks TLS runs the check to its deadline;
// the client must still get the no_tls result, not a timeout of its own.
func TestReachabilitySilentTargetGivesNoTLS(t *testing.T) {
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	var (
		mu    sync.Mutex
		conns []net.Conn
	)
	defer func() {
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			c.Close()
		}
	}()
	go func() {
		for {
			conn, err := silent.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, conn) // keep it open, say nothing
			mu.Unlock()
		}
	}()
	d := &dialRecorder{dial: dialTo(silent.Addr().String())}
	e := newEnvCfg(t, dns.NewMemory(), func(c *api.Config) {
		c.DialReach = d.DialReach
		c.ReachTimeout = 300 * time.Millisecond
	})
	// The client talks to Connect as if from a public IPv4 address.
	public := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = "203.0.113.7:4000"
		e.h.ServeHTTP(w, r)
	}))
	defer public.Close()
	c, priv := e.newServerKey(t)
	pc := client.New(public.URL, priv, c.ID)
	pc.Now = e.clock.Now
	start := time.Now()
	res, err := pc.CheckReachability(ctx, 8098)
	if err != nil {
		t.Fatal(err)
	}
	if want := (protocol.ReachabilityResponse{IP: "203.0.113.7", Result: protocol.ReachNoTLS}); res != want {
		t.Fatalf("response %+v, want %+v", res, want)
	}
	if el := time.Since(start); el < 300*time.Millisecond || el > 5*time.Second {
		t.Fatalf("took %v; the handshake deadline should end the check", el)
	}
}

// Reachability checks are also limited per source address (20 per hour), so
// one address with many registered servers cannot use up the global budget.
func TestReachabilityLimitPerIP(t *testing.T) {
	d := &dialRecorder{dial: refused}
	e := newReachEnv(t, d)
	for range 2 {
		c, priv := e.newServerKey(t)
		for i := range 10 {
			if rec := e.reachRec(priv, c.ID, "203.0.113.7:4000", `{"port":8098}`); rec.Code != 200 {
				t.Fatalf("request %d: %d %s", i+1, rec.Code, rec.Body)
			}
		}
	}
	c, priv := e.newServerKey(t)
	rec := e.reachRec(priv, c.ID, "203.0.113.7:4000", `{"port":8098}`)
	if rec.Code != 429 || errorCode(rec) != protocol.CodeRateLimited || d.n() != 20 {
		t.Fatalf("21st: %d %s, dialed %d times", rec.Code, rec.Body, d.n())
	}
	// Another address has its own budget.
	if rec := e.reachRec(priv, c.ID, "203.0.113.8:4000", `{"port":8098}`); rec.Code != 200 {
		t.Fatalf("other address: %d %s", rec.Code, rec.Body)
	}
}
