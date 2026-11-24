package store

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func key(b byte) ed25519.PublicKey { return bytes.Repeat([]byte{b}, ed25519.PublicKeySize) }

func TestCreateAndGet(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	if err := s.CreateServer(ctx, "abcdefghij", key(7)); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetServer(ctx, "abcdefghij")
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "abcdefghij" || !bytes.Equal(got.PublicKey, key(7)) {
		t.Fatalf("unexpected server: %+v", got)
	}
	if d := time.Since(got.CreatedAt); d < -time.Second || d > time.Minute {
		t.Fatalf("CreatedAt off: %v", got.CreatedAt)
	}
	if got.LANIP != "" || got.Port != 0 || got.CustomURL != "" {
		t.Fatalf("address should be empty: %+v", got)
	}
}

func TestDuplicate(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	if err := s.CreateServer(ctx, "a", key(1)); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateServer(ctx, "a", key(2)); !errors.Is(err, ErrExists) {
		t.Fatalf("want ErrExists, got %v", err)
	}
}

func TestNotFound(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	if _, err := s.GetServer(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	if err := s.SetAddress(ctx, "nope", "10.0.0.1", 1, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestSetAddressAndURL(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	if err := s.CreateServer(ctx, "abc", key(3)); err != nil {
		t.Fatal(err)
	}
	srv, _ := s.GetServer(ctx, "abc")
	if u := srv.URL("s.yomi.watch"); u != "" {
		t.Fatalf("want empty, got %q", u)
	}
	if err := s.SetAddress(ctx, "abc", "192.168.1.5", 8920, ""); err != nil {
		t.Fatal(err)
	}
	srv, _ = s.GetServer(ctx, "abc")
	if srv.LANIP != "192.168.1.5" || srv.Port != 8920 {
		t.Fatalf("got %+v", srv)
	}
	if u := srv.URL("s.yomi.watch"); u != "https://abc.s.yomi.watch:8920" {
		t.Fatalf("got %q", u)
	}
	if err := s.SetAddress(ctx, "abc", "192.168.1.5", 8920, "https://media.example.com"); err != nil {
		t.Fatal(err)
	}
	srv, _ = s.GetServer(ctx, "abc")
	if u := srv.URL("s.yomi.watch"); u != "https://media.example.com" {
		t.Fatalf("got %q", u)
	}
}

func TestPersistsOnDisk(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	ctx := context.Background()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateServer(ctx, "abc", key(9)); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.GetServer(ctx, "abc"); err != nil {
		t.Fatal(err)
	}
}

func TestPing(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if err := st.Ping(context.Background()); err == nil {
		t.Fatal("ping on a closed store succeeded")
	}
}
