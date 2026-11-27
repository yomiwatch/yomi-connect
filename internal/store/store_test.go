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
	if err := s.SetAddress(ctx, "abc", Address{LANIP: "192.168.1.5", Port: 8098, PublicIP: "203.0.113.7", PublicPort: 9443, PublicVerifiedAt: time.Now()}); err != nil {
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

// The public URL is only given once the public endpoint is verified: until
// then <id>.<zone> points at the LAN IP, so the URL uses the LAN port.
func TestPublicURLNeedsVerification(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	if err := s.CreateServer(ctx, "abc", key(3), time.Now()); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	a := Address{LANIP: "192.168.1.5", Port: 8098, PublicIP: "203.0.113.7", PublicPort: 9443,
		PublicCheck: "no_proof", PublicCheckedAt: at}
	if err := s.SetAddress(ctx, "abc", a); err != nil {
		t.Fatal(err)
	}
	srv, _ := s.GetServer(ctx, "abc")
	if srv.PublicVerified() || srv.PublicCheck != "no_proof" || !srv.PublicCheckedAt.Equal(at) || !srv.PublicVerifiedAt.IsZero() {
		t.Fatalf("got %+v", srv)
	}
	if u := srv.URL("s.yomi.watch"); u != "https://abc.s.yomi.watch:8098" {
		t.Fatalf("URL %q", u)
	}
	if ip := srv.RecordIP(); ip != "192.168.1.5" {
		t.Fatalf("RecordIP %q", ip)
	}
	a.PublicCheck, a.PublicVerifiedAt = "ok", at
	if err := s.SetAddress(ctx, "abc", a); err != nil {
		t.Fatal(err)
	}
	srv, _ = s.GetServer(ctx, "abc")
	if !srv.PublicVerified() || !srv.PublicVerifiedAt.Equal(at) {
		t.Fatalf("got %+v", srv)
	}
	if u := srv.URL("s.yomi.watch"); u != "https://abc.s.yomi.watch:9443" {
		t.Fatalf("URL %q", u)
	}
	if ip := srv.RecordIP(); ip != "203.0.113.7" {
		t.Fatalf("RecordIP %q", ip)
	}
}

func TestBlockAndUnblock(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	if err := s.CreateServer(ctx, "abc", key(3), now); err != nil {
		t.Fatal(err)
	}
	verified := Address{LANIP: "192.168.1.5", Port: 8098, PublicIP: "203.0.113.7", PublicPort: 9443,
		PublicCheck: "ok", PublicCheckedAt: now, PublicVerifiedAt: now, LANRecordSet: true}
	if err := s.SetAddress(ctx, "abc", verified); err != nil {
		t.Fatal(err)
	}
	if err := s.Block(ctx, "abc", "phishing report #12", now); err != nil {
		t.Fatal(err)
	}
	srv, _ := s.GetServer(ctx, "abc")
	if !srv.Blocked() || srv.BlockedReason != "phishing report #12" || !srv.BlockedAt.Equal(now) {
		t.Fatalf("got %+v", srv)
	}
	// Blocking forgets the verification and the records, keeps the address.
	if srv.PublicVerified() || srv.PublicCheck != "" || !srv.PublicCheckedAt.IsZero() || srv.LANRecordSet ||
		srv.LANIP != "192.168.1.5" || srv.PublicIP != "203.0.113.7" {
		t.Fatalf("got %+v", srv)
	}
	if err := s.SetAddress(ctx, "abc", verified); !errors.Is(err, ErrBlocked) {
		t.Fatalf("SetAddress on a blocked server: %v", err)
	}
	if err := s.Block(ctx, "nope", "", now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Block unknown: %v", err)
	}
	if err := s.Unblock(ctx, "abc"); err != nil {
		t.Fatal(err)
	}
	srv, _ = s.GetServer(ctx, "abc")
	if srv.Blocked() || srv.BlockedReason != "" || !srv.BlockedAt.IsZero() {
		t.Fatalf("got %+v", srv)
	}
	if got := srv.Address(); got.LANIP != "192.168.1.5" || got.Port != 8098 || got.PublicIP != "203.0.113.7" || got.PublicPort != 9443 {
		t.Fatalf("got %+v", srv)
	}
	if err := s.SetAddress(ctx, "abc", verified); err != nil {
		t.Fatal(err)
	}
	if err := s.Unblock(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Unblock unknown: %v", err)
	}
}

// A blocked server is never removed as stale: removing it would let its key
// register again.
func TestStaleSkipsBlocked(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	old := now.Add(-8 * 24 * time.Hour)
	if err := s.CreateServer(ctx, "blk", key(1), old); err != nil {
		t.Fatal(err)
	}
	if err := s.Block(ctx, "blk", "", now); err != nil {
		t.Fatal(err)
	}
	before := now.Add(-7 * 24 * time.Hour)
	if ids, _ := s.ListStale(ctx, before, 10); len(ids) != 0 {
		t.Fatalf("stale = %v", ids)
	}
	if ok, err := s.DeleteStale(ctx, "blk", before); ok || err != nil {
		t.Fatalf("DeleteStale = %v, %v", ok, err)
	}
}

func TestListReverify(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	day := now.Add(-24 * time.Hour)
	for i, c := range []struct {
		id string
		a  Address
	}{
		{"due", Address{LANIP: "192.168.1.5", Port: 1, PublicIP: "203.0.113.7", PublicPort: 1, PublicVerifiedAt: day.Add(-time.Minute)}},
		{"fresh", Address{LANIP: "192.168.1.5", Port: 1, PublicIP: "203.0.113.7", PublicPort: 1, PublicVerifiedAt: day.Add(time.Minute)}},
		{"unverified", Address{LANIP: "192.168.1.5", Port: 1, PublicIP: "203.0.113.7", PublicPort: 1}},
		{"lanonly", Address{LANIP: "192.168.1.5", Port: 1}},
		{"blocked", Address{LANIP: "192.168.1.5", Port: 1, PublicIP: "203.0.113.7", PublicPort: 1, PublicVerifiedAt: day.Add(-time.Hour)}},
	} {
		if err := s.CreateServer(ctx, c.id, key(byte(i+1)), now); err != nil {
			t.Fatal(err)
		}
		if err := s.SetAddress(ctx, c.id, c.a); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Block(ctx, "blocked", "", now); err != nil {
		t.Fatal(err)
	}
	ids, err := s.ListReverify(ctx, day, 10)
	if err != nil || len(ids) != 1 || ids[0] != "due" {
		t.Fatalf("ListReverify = %v, %v", ids, err)
	}
}

// Rows from before verification existed that point <id>.<zone> at a public
// address read as verified long ago: consistent with DNS, and the daily
// re-verification checks them first.
func TestMigrationMarksPublicRowsForReverify(t *testing.T) {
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
	created_at TEXT NOT NULL,
	public_ip   TEXT NOT NULL DEFAULT '',
	public_port INTEGER NOT NULL DEFAULT 0,
	lan_dns_set INTEGER NOT NULL DEFAULT 0
)`,
		`INSERT INTO servers (id, public_key, lan_ip, port, public_ip, public_port, created_at) VALUES
		 ('pub', x'0101', '192.168.1.5', 8098, '203.0.113.7', 8098, '2026-01-01T00:00:00Z'),
		 ('lan', x'0202', '192.168.1.5', 8098, '', 0, '2026-01-01T00:00:00Z')`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	for range 2 {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		pub, _ := s.GetServer(context.Background(), "pub")
		lan, _ := s.GetServer(context.Background(), "lan")
		if !pub.PublicVerified() || pub.RecordIP() != "203.0.113.7" || lan.PublicVerified() || lan.Blocked() {
			t.Fatalf("pub %+v, lan %+v", pub, lan)
		}
		if ids, _ := s.ListReverify(context.Background(), time.Now().Add(-24*time.Hour), 10); len(ids) != 1 || ids[0] != "pub" {
			t.Fatalf("ListReverify = %v", ids)
		}
		// Old rows count as seen at the upgrade: not inactive, not parked.
		if time.Since(lan.LastSeenAt) > time.Hour || lan.DNSParked {
			t.Fatalf("lan after migration: %+v", lan)
		}
		if ids, _ := s.ListInactive(context.Background(), time.Now().Add(-time.Minute), 10); len(ids) != 0 {
			t.Fatalf("ListInactive right after migration = %v", ids)
		}
		s.Close()
	}
}

func TestServerByCustomURL(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	if err := s.CreateServer(ctx, "abc", key(7), time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAddress(ctx, "abc", Address{CustomURL: "https://media.example"}); err != nil {
		t.Fatal(err)
	}
	srv, err := s.ServerByCustomURL(ctx, "https://media.example")
	if err != nil || srv.ID != "abc" {
		t.Fatalf("got %+v, %v", srv, err)
	}
	if _, err := s.ServerByCustomURL(ctx, "https://other.example"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other: %v", err)
	}
	if _, err := s.ServerByCustomURL(ctx, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty origin matches servers without a custom URL: %v", err)
	}
}

// Two servers may share a custom URL; the unblocked one wins.
func TestServerByCustomURLPrefersUnblocked(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	for i, id := range []string{"old", "new"} {
		if err := s.CreateServer(ctx, id, key(byte(10+i)), time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := s.SetAddress(ctx, id, Address{CustomURL: "https://media.example"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Block(ctx, "old", "abuse", time.Now()); err != nil {
		t.Fatal(err)
	}
	if srv, err := s.ServerByCustomURL(ctx, "https://media.example"); err != nil || srv.ID != "new" {
		t.Fatalf("got %+v, %v", srv, err)
	}
}

func TestCustomURLVerification(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	if err := s.CreateServer(ctx, "abc", key(20), time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAddress(ctx, "abc", Address{CustomURL: "https://media.example"}); err != nil {
		t.Fatal(err)
	}
	srv, _ := s.GetServer(ctx, "abc")
	if srv.CustomVerified() {
		t.Fatalf("a new custom URL counts as verified: %+v", srv)
	}
	at := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	a := Address{CustomURL: "https://media.example", CustomVerifiedAt: at, CustomCheckedAt: at, CustomCheck: "ok"}
	if err := s.SetAddress(ctx, "abc", a); err != nil {
		t.Fatal(err)
	}
	srv, _ = s.GetServer(ctx, "abc")
	if !srv.CustomVerified() || !srv.CustomVerifiedAt.Equal(at) || !srv.CustomCheckedAt.Equal(at) || srv.CustomCheck != "ok" {
		t.Fatalf("stored %+v", srv)
	}
	if srv.Address() != a {
		t.Fatalf("Address() %+v, want %+v", srv.Address(), a)
	}
	// Blocking clears it, like the public address's.
	if err := s.Block(ctx, "abc", "abuse", at); err != nil {
		t.Fatal(err)
	}
	srv, _ = s.GetServer(ctx, "abc")
	if srv.CustomVerified() || srv.CustomCheck != "" || !srv.CustomCheckedAt.IsZero() {
		t.Fatalf("after block %+v", srv)
	}
}

// ListCustomCheck lists unblocked custom URL servers whose verification is
// older than verifiedBefore, or that are unverified and were last checked
// before checkedBefore (or never), least recently checked first.
func TestListCustomCheck(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	old, recent := now.Add(-25*time.Hour), now.Add(-time.Minute)
	for i, c := range []struct {
		id string
		a  Address
	}{
		{"fresh", Address{CustomURL: "https://a.example", CustomVerifiedAt: recent, CustomCheckedAt: recent, CustomCheck: "ok"}},
		{"stale", Address{CustomURL: "https://b.example", CustomVerifiedAt: old, CustomCheckedAt: old, CustomCheck: "ok"}},
		{"never", Address{CustomURL: "https://c.example"}},
		{"failedrecently", Address{CustomURL: "https://d.example", CustomCheckedAt: recent, CustomCheck: "timeout"}},
		{"failedlong", Address{CustomURL: "https://e.example", CustomCheckedAt: now.Add(-2 * time.Hour), CustomCheck: "timeout"}},
		{"lan", Address{LANIP: "192.168.1.5", Port: 8098}},
		{"blocked", Address{CustomURL: "https://f.example"}},
	} {
		if err := s.CreateServer(ctx, c.id, key(byte(30+i)), now); err != nil {
			t.Fatal(err)
		}
		if err := s.SetAddress(ctx, c.id, c.a); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Block(ctx, "blocked", "abuse", now); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListCustomCheck(ctx, now.Add(-24*time.Hour), now.Add(-time.Hour), 10)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"never", "stale", "failedlong"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	if got, _ := s.ListCustomCheck(ctx, now.Add(-24*time.Hour), now.Add(-time.Hour), 1); len(got) != 1 {
		t.Fatalf("limit: %v", got)
	}
}

// With several servers on one custom URL, a verified unblocked one wins.
func TestServerByCustomURLPrefersVerified(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	for i, id := range []string{"first", "second"} {
		if err := s.CreateServer(ctx, id, key(byte(50+i)), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	s.SetAddress(ctx, "first", Address{CustomURL: "https://media.example"})
	s.SetAddress(ctx, "second", Address{CustomURL: "https://media.example", CustomVerifiedAt: time.Now(), CustomCheck: "ok"})
	if srv, err := s.ServerByCustomURL(ctx, "https://media.example"); err != nil || srv.ID != "second" {
		t.Fatalf("got %+v, %v", srv, err)
	}
}
