package store

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"database/sql"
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
	if err := s.CreateServer(ctx, "abcdefghij", key(7), time.Now()); err != nil {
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
	if err := s.CreateServer(ctx, "a", key(1), time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateServer(ctx, "a", key(2), time.Now()); !errors.Is(err, ErrExists) {
		t.Fatalf("want ErrExists, got %v", err)
	}
}

func TestNotFound(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	if _, err := s.GetServer(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	if err := s.SetAddress(ctx, "nope", Address{LANIP: "10.0.0.1", Port: 1}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestSetAddressAndURL(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	if err := s.CreateServer(ctx, "abc", key(3), time.Now()); err != nil {
		t.Fatal(err)
	}
	srv, _ := s.GetServer(ctx, "abc")
	if u := srv.URL("s.yomi.watch"); u != "" {
		t.Fatalf("want empty, got %q", u)
	}
	if err := s.SetAddress(ctx, "abc", Address{LANIP: "192.168.1.5", Port: 8920}); err != nil {
		t.Fatal(err)
	}
	srv, _ = s.GetServer(ctx, "abc")
	if srv.LANIP != "192.168.1.5" || srv.Port != 8920 {
		t.Fatalf("got %+v", srv)
	}
	if u := srv.URL("s.yomi.watch"); u != "https://abc.s.yomi.watch:8920" {
		t.Fatalf("got %q", u)
	}
	if err := s.SetAddress(ctx, "abc", Address{LANIP: "192.168.1.5", Port: 8920, CustomURL: "https://media.example.com"}); err != nil {
		t.Fatal(err)
	}
	srv, _ = s.GetServer(ctx, "abc")
	if u := srv.URL("s.yomi.watch"); u != "https://media.example.com" {
		t.Fatalf("got %q", u)
	}
	if u := srv.LANURL("s.yomi.watch"); u != "" {
		t.Fatalf("LANURL with custom URL: %q", u)
	}
}

func TestPublicAddressAndURLs(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	if err := s.CreateServer(ctx, "abc", key(3), time.Now()); err != nil {
		t.Fatal(err)
	}
	srv, _ := s.GetServer(ctx, "abc")
	if u := srv.LANURL("s.yomi.watch"); u != "" {
		t.Fatalf("LANURL without address: %q", u)
	}
	if err := s.SetAddress(ctx, "abc", Address{LANIP: "192.168.1.5", Port: 8098, PublicIP: "203.0.113.7", PublicPort: 9443}); err != nil {
		t.Fatal(err)
	}
	srv, _ = s.GetServer(ctx, "abc")
	if srv.PublicIP != "203.0.113.7" || srv.PublicPort != 9443 || srv.LANRecordSet {
		t.Fatalf("got %+v", srv)
	}
	if u := srv.URL("s.yomi.watch"); u != "https://abc.s.yomi.watch:9443" {
		t.Fatalf("URL %q", u)
	}
	if u := srv.LANURL("s.yomi.watch"); u != "https://lan.abc.s.yomi.watch:8098" {
		t.Fatalf("LANURL %q", u)
	}
	srv.PublicPort = 443
	if u := srv.URL("s.yomi.watch"); u != "https://abc.s.yomi.watch" {
		t.Fatalf("URL %q", u)
	}
}

// A database created before the public_* columns opens, and its rows read
// as having no public address.
func TestStoreMigratesPublicColumns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`CREATE TABLE servers (
	id         TEXT PRIMARY KEY,
	public_key BLOB NOT NULL,
	lan_ip     TEXT NOT NULL DEFAULT '',
	port       INTEGER NOT NULL DEFAULT 0,
	custom_url TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
)`,
		`INSERT INTO servers (id, public_key, lan_ip, port, created_at) VALUES ('a', x'0101', '192.168.1.5', 8098, '2026-01-01T00:00:00Z')`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	for range 2 { // the migration runs on every Open
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		srv, err := s.GetServer(context.Background(), "a")
		if err != nil || srv.LANIP != "192.168.1.5" || srv.PublicIP != "" || srv.PublicPort != 0 || srv.LANRecordSet {
			t.Fatalf("got %+v, %v", srv, err)
		}
		s.Close()
	}
}

func TestPersistsOnDisk(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	ctx := context.Background()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateServer(ctx, "abc", key(9), time.Now()); err != nil {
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

func TestCreateServerRefusesTakenKey(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	if err := s.CreateServer(ctx, "a", key(1), time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateServer(ctx, "b", key(1), time.Now()); !errors.Is(err, ErrKeyTaken) {
		t.Fatalf("want ErrKeyTaken, got %v", err)
	}
	if _, err := s.GetServer(ctx, "b"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("b was stored: %v", err)
	}
}

func TestCreatedAtStored(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	if err := s.CreateServer(ctx, "a", key(1), at.In(time.FixedZone("x", 3600))); err != nil {
		t.Fatal(err)
	}
	srv, _ := s.GetServer(ctx, "a")
	if !srv.CreatedAt.Equal(at) {
		t.Fatalf("CreatedAt = %v", srv.CreatedAt)
	}
}

func TestStaleServers(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	old := now.Add(-8 * 24 * time.Hour)
	for i, id := range []string{"old1", "old2", "oldaddr", "oldurl", "new"} {
		at := old
		if id == "new" {
			at = now.Add(-time.Hour)
		}
		if err := s.CreateServer(ctx, id, key(byte(i+1)), at); err != nil {
			t.Fatal(err)
		}
	}
	s.SetAddress(ctx, "oldaddr", Address{LANIP: "192.168.1.5", Port: 8443})
	s.SetAddress(ctx, "oldurl", Address{CustomURL: "https://media.example.com"})
	before := now.Add(-7 * 24 * time.Hour)
	ids, err := s.ListStale(ctx, before, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 2 || ids[0] != "old1" && ids[0] != "old2" {
		t.Fatalf("stale = %v", ids)
	}
	if ids, _ := s.ListStale(ctx, before, 1); len(ids) != 1 {
		t.Fatalf("limit ignored: %v", ids)
	}
	for id, want := range map[string]bool{"old1": true, "oldaddr": false, "new": false, "nope": false} {
		if ok, err := s.DeleteStale(ctx, id, before); err != nil || ok != want {
			t.Errorf("DeleteStale(%s) = %v, %v; want %v", id, ok, err, want)
		}
	}
	if _, err := s.GetServer(ctx, "old1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old1 still there: %v", err)
	}
	for _, id := range []string{"old2", "oldaddr", "oldurl", "new"} {
		if _, err := s.GetServer(ctx, id); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
	}
}

// An existing database (created before the public_key index) keeps
// working, including rows that already share a key.
func TestOpenMigratesExistingDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{schema,
		`INSERT INTO servers (id, public_key, created_at) VALUES ('a', x'0101', '2026-01-01T00:00:00Z'), ('b', x'0101', '2026-01-01T00:00:00Z')`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	srv, err := s.GetServer(context.Background(), "b")
	if err != nil || srv.CreatedAt.Year() != 2026 {
		t.Fatalf("got %+v, %v", srv, err)
	}
}
