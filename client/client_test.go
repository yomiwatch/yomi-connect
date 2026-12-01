package client_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/yomiwatch/yomi-connect/client"
	"github.com/yomiwatch/yomi-connect/protocol"
)

func newClient(t *testing.T, h http.HandlerFunc) *client.Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return client.New(srv.URL, priv, "abc234defg")
}

func TestErrorFromJSON(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusGone)
		w.Write([]byte(`{"error":"pairing code expired","code":"pairing_code_expired"}`))
	})
	_, err := c.ClaimPairing(context.Background(), "K7P4QX")
	var ce *client.Error
	if !errors.As(err, &ce) {
		t.Fatalf("expected *client.Error, got %v", err)
	}
	if ce.Status != 410 || ce.Code != protocol.CodePairingCodeExpired || ce.Message != "pairing code expired" {
		t.Fatalf("got %+v", ce)
	}
	if got, want := err.Error(), "yomi connect: 410 pairing_code_expired: pairing code expired"; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
}

func TestErrorWithoutJSONBody(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream down", http.StatusBadGateway)
	})
	_, err := c.Config(context.Background())
	var ce *client.Error
	if !errors.As(err, &ce) {
		t.Fatalf("expected *client.Error, got %v", err)
	}
	if ce.Status != 502 || ce.Code != "" || ce.Message != "Bad Gateway" {
		t.Fatalf("got %+v", ce)
	}
	if !strings.Contains(err.Error(), "502") {
		t.Fatalf("Error() = %q", err.Error())
	}
}

func TestNotRegistered(t *testing.T) {
	c := client.New("http://127.0.0.1:1", nil, "")
	if err := c.SetChallenge(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "not registered") {
		t.Fatalf("err = %v", err)
	}
}

func TestBaseURLMustBeHTTPS(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	for _, u := range []string{"http://connect.yomi.watch", "http://192.168.1.5:8080", "ftp://x", "connect.yomi.watch", "", "https://user:pw@connect.yomi.watch", "http://localhost.evil.example"} {
		c := client.New(u, priv, "")
		if _, err := c.Register(context.Background()); err == nil || !strings.Contains(err.Error(), "base URL") {
			t.Errorf("%q: err = %v", u, err)
		}
	}
}

func TestBaseURLLoopbackHTTPAllowed(t *testing.T) {
	var got int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got++
		w.Write([]byte(`{"tmdbKey":"k"}`))
	}))
	defer srv.Close()
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	port := srv.URL[strings.LastIndexByte(srv.URL, ':'):]
	for _, base := range []string{srv.URL, "http://localhost" + port, "https://connect.yomi.watch"} {
		if err := client.New(base, priv, "x").Err(); err != nil {
			t.Errorf("%q: %v", base, err)
		}
	}
	if _, err := client.New("http://localhost"+port, priv, "abc234defg").Config(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got != 1 {
		t.Fatalf("requests = %d", got)
	}
}

func TestSignsWithNonceAndID(t *testing.T) {
	var auth string
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		w.Write([]byte(`{"tmdbKey":"k"}`))
	})
	if _, err := c.Config(context.Background()); err != nil {
		t.Fatal(err)
	}
	a, err := protocol.ParseAuth(auth)
	if err != nil || a.ID != "abc234defg" || a.Nonce == "" {
		t.Fatalf("auth %q: %+v, %v", auth, a, err)
	}
}

func TestClaimPairingDecodesSecretHash(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/pair/claim" {
			t.Errorf("got %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"secretHash":"n4bQgYhMfWWaL-qgxVrQFaO_TxsrC4Is0V1sFbDwCgg"}`))
	})
	res, err := c.ClaimPairing(context.Background(), "K7P4QX")
	if err != nil {
		t.Fatal(err)
	}
	if res.SecretHash != "n4bQgYhMfWWaL-qgxVrQFaO_TxsrC4Is0V1sFbDwCgg" {
		t.Fatalf("SecretHash = %q", res.SecretHash)
	}
}

func TestClaimPairingUnboundCode(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("{}\n"))
	})
	res, err := c.ClaimPairing(context.Background(), "K7P4QX")
	if err != nil || res.SecretHash != "" {
		t.Fatalf("got %+v %v", res, err)
	}
}

// An older service answers a successful claim with 204 and no body.
func TestClaimPairingOldServiceNoBody(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	res, err := c.ClaimPairing(context.Background(), "K7P4QX")
	if err != nil || res != (protocol.ClaimResponse{}) {
		t.Fatalf("got %+v %v", res, err)
	}
}

func TestClaimPairingInvalidResponse(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("<html>"))
	})
	if _, err := c.ClaimPairing(context.Background(), "K7P4QX"); err == nil || !strings.Contains(err.Error(), "invalid response") {
		t.Fatalf("err = %v", err)
	}
}

// An older service answers an address update with 204 and no body.
func TestPutAddressOldService204(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	res, err := c.PutAddress(context.Background(), protocol.AddressRequest{LANIP: "192.168.2.6", Port: 8098})
	if err != nil || res != (protocol.AddressResponse{}) {
		t.Fatalf("got %+v %v", res, err)
	}
}

func TestPutAddressDecodesResponse(t *testing.T) {
	var got protocol.AddressRequest
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PUT" || r.URL.Path != "/v1/servers/abc234defg/address" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		json.NewDecoder(r.Body).Decode(&got)
		w.Write([]byte(`{"hostname":"abc234defg.yomi.direct","lanHostname":"lan.abc234defg.yomi.direct","publicIP":"203.0.113.7"}`))
	})
	req := protocol.AddressRequest{LANIP: "192.168.2.6", Port: 8098, PublicPort: 9443}
	res, err := c.PutAddress(context.Background(), req)
	want := protocol.AddressResponse{Hostname: "abc234defg.yomi.direct", LANHostname: "lan.abc234defg.yomi.direct", PublicIP: "203.0.113.7"}
	if err != nil || res != want || got != req {
		t.Fatalf("got %+v %v, sent %+v", res, err, got)
	}
}

// With a public port the update goes over IPv4, so Connect sees the public
// IPv4 address: a service reachable only over IPv6 cannot be dialed.
func TestPutAddressPublicUsesIPv4(t *testing.T) {
	ln, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skip("no IPv6 loopback:", err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"hostname":"x"}`))
	}))
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	c := client.New(srv.URL, priv, "abc234defg")
	if _, err := c.PutAddress(context.Background(), protocol.AddressRequest{LANIP: "192.168.2.6", Port: 8098}); err != nil {
		t.Fatalf("LAN-only update over IPv6: %v", err)
	}
	if _, err := c.PutAddress(context.Background(), protocol.AddressRequest{LANIP: "192.168.2.6", Port: 8098, PublicPort: 8098}); err == nil {
		t.Fatal("public update reached an IPv6-only service")
	}
}

func TestErrorReportsClockOffset(t *testing.T) {
	connectNow := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Date", connectNow.Format(http.TimeFormat))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"error":"unauthorized","code":"invalid_signature"}`))
	})
	c.Now = func() time.Time { return connectNow.Add(7 * time.Minute) }
	_, err := c.Config(context.Background())
	var ce *client.Error
	if !errors.As(err, &ce) {
		t.Fatalf("expected *client.Error, got %v", err)
	}
	if !ce.ClockKnown || ce.ClockOffset != 7*time.Minute {
		t.Fatalf("clock: known %v, offset %v; want 7m0s", ce.ClockKnown, ce.ClockOffset)
	}

	c.Now = func() time.Time { return connectNow.Add(-90 * time.Second) }
	_, err = c.Config(context.Background())
	if !errors.As(err, &ce) || !ce.ClockKnown || ce.ClockOffset != -90*time.Second {
		t.Fatalf("behind: got %+v", ce)
	}
}

func TestErrorWithoutDateHeader(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header()["Date"] = nil // net/http adds one otherwise
		http.Error(w, "nope", http.StatusUnauthorized)
	})
	_, err := c.Config(context.Background())
	var ce *client.Error
	if !errors.As(err, &ce) || ce.ClockKnown || ce.ClockOffset != 0 {
		t.Fatalf("got %+v", ce)
	}
}

func TestClientSendsAPILevel(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	var level string
	var verr error
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		level = r.Header.Get("X-Yomi-Api-Level")
		a, err := protocol.ParseAuth(r.Header.Get("Authorization"))
		if err != nil {
			verr = err
		} else {
			verr = protocol.VerifyRequest(pub, a, r.Method, r.URL.Path, nil, time.Now())
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	c := client.New(srv.URL, priv, "abc234defg")
	c.APILevel = 7
	if _, err := c.Config(context.Background()); err != nil {
		t.Fatal(err)
	}
	if level != "7" || verr != nil {
		t.Fatalf("level %q, signature error %v", level, verr)
	}
	// Level 0 (unset): no header.
	c.APILevel = 0
	level = "x"
	if _, err := c.Config(context.Background()); err != nil {
		t.Fatal(err)
	}
	if level != "" {
		t.Fatalf("header %q with APILevel 0", level)
	}
}

func TestIsServerTooOld(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUpgradeRequired)
		w.Write([]byte(`{"error":"update","code":"server_too_old"}`))
	})
	_, err := c.Config(context.Background())
	if !client.IsServerTooOld(err) || !client.IsServerTooOld(fmt.Errorf("wrapped: %w", err)) {
		t.Fatalf("not recognised: %v", err)
	}
	if client.IsServerTooOld(nil) || client.IsServerTooOld(errors.New("x")) ||
		client.IsServerTooOld(&client.Error{Status: 403, Code: protocol.CodeServerBlocked}) {
		t.Fatal("false positive")
	}
}
