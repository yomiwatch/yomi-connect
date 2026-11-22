package client_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
	err := c.ClaimPairing(context.Background(), "K7P4QX")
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
