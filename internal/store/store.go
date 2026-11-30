// Package store persists registered servers in SQLite.
package store

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"modernc.org/sqlite"
	_ "modernc.org/sqlite" // registers the "sqlite" driver
	sqlite3 "modernc.org/sqlite/lib"
)

var (
	ErrExists   = errors.New("store: server already exists")
	ErrKeyTaken = errors.New("store: public key already registered")
	ErrNotFound = errors.New("store: server not found")
	// ErrBlocked: the operator blocked the server; its address is frozen.
	ErrBlocked = errors.New("store: server is blocked")
)

// Server is a registered media server.
type Server struct {
	ID        string
	PublicKey ed25519.PublicKey
	LANIP     string
	Port      int
	CustomURL string
	// PublicIP and PublicPort are set while internet access is on: <id>.<zone>
	// then points at PublicIP, and the server listens on PublicPort there.
	PublicIP   string
	PublicPort int
	// LANRecordSet reports whether lan.<id>.<zone> has been written for
	// LANIP. Rows from before the LAN name have false.
	LANRecordSet bool
	// PublicVerifiedAt is when Connect last verified that PublicIP:PublicPort
	// is this server; zero while not verified. Only a verified public
	// address is published: until then <id>.<zone> points at the LAN IP.
	PublicVerifiedAt time.Time
	// PublicCheckedAt and PublicCheck are the time and result
	// (protocol.PublicCheck*) of the last check of PublicIP:PublicPort.
	PublicCheckedAt time.Time
	PublicCheck     string
	// BlockedAt is when the operator blocked the server (zero: not
	// blocked), with the operator's reason.
	BlockedAt     time.Time
	BlockedReason string
	CreatedAt     time.Time
	// CustomVerifiedAt is when Connect last verified, with the proof route,
	// that CustomURL is this server; zero while not verified. Only a
	// verified custom URL counts as the server's web address for the
	// pages (api.KnownOrigin). CustomCheckedAt and CustomCheck are the
	// time and result (protocol.PublicCheck*) of the last check.
	CustomVerifiedAt time.Time
	CustomCheckedAt  time.Time
	CustomCheck      string
	// LastSeenAt is when the server last made a valid signed request (kept
	// to within an hour; see Touch), or registered.
	LastSeenAt time.Time
	// DNSParked: the janitor removed the server's DNS records because it
	// was not seen for a long time (see Park); its next signed request
	// writes them again.
	DNSParked bool
}

// Address returns the stored address of srv.
func (srv Server) Address() Address {
	return Address{
		LANIP: srv.LANIP, Port: srv.Port, CustomURL: srv.CustomURL, PublicIP: srv.PublicIP, PublicPort: srv.PublicPort,
		LANRecordSet: srv.LANRecordSet, PublicVerifiedAt: srv.PublicVerifiedAt, PublicCheckedAt: srv.PublicCheckedAt,
		PublicCheck: srv.PublicCheck, CustomVerifiedAt: srv.CustomVerifiedAt, CustomCheckedAt: srv.CustomCheckedAt,
		CustomCheck: srv.CustomCheck,
	}
}

// CustomVerified reports whether CustomURL is set and verified.
func (srv Server) CustomVerified() bool { return srv.CustomURL != "" && !srv.CustomVerifiedAt.IsZero() }

// PublicVerified reports whether <id>.<zone> points at PublicIP.
func (srv Server) PublicVerified() bool { return srv.PublicIP != "" && !srv.PublicVerifiedAt.IsZero() }

// Blocked reports whether the operator blocked the server.
func (srv Server) Blocked() bool { return !srv.BlockedAt.IsZero() }

// RecordIP is the IP <id>.<zone> points at: the public IP once verified,
// else the LAN IP ("" for a custom URL or no address).
func (srv Server) RecordIP() string {
	if srv.PublicVerified() {
		return srv.PublicIP
	}
	if srv.CustomURL != "" {
		return ""
	}
	return srv.LANIP
}

// Address is what SetAddress stores: a LAN address (optionally with a
// public address), or a custom URL.
type Address struct {
	LANIP      string
	Port       int
	CustomURL  string
	PublicIP   string
	PublicPort int
	// LANRecordSet: lan.<id>.<zone> points at LANIP.
	LANRecordSet bool
	// The verification of PublicIP:PublicPort (see Server).
	PublicVerifiedAt, PublicCheckedAt time.Time
	PublicCheck                       string
	// The verification of CustomURL (see Server).
	CustomVerifiedAt, CustomCheckedAt time.Time
	CustomCheck                       string
}

// URL returns the address of the server: CustomURL if set; else, while
// internet access is on and verified, https://<id>.<zone>[:<public port>]
// (no port for 443); else https://<id>.<zone>:<port> when a LAN IP is set;
// else "".
func (srv Server) URL(zone string) string {
	switch {
	case srv.CustomURL != "":
		return srv.CustomURL
	case srv.PublicVerified() && srv.PublicPort == 443:
		return fmt.Sprintf("https://%s.%s", srv.ID, zone)
	case srv.PublicVerified() && srv.PublicPort > 0:
		return fmt.Sprintf("https://%s.%s:%d", srv.ID, zone, srv.PublicPort)
	case srv.LANIP != "":
		return fmt.Sprintf("https://%s.%s:%d", srv.ID, zone, srv.Port)
	}
	return ""
}

// LANURL returns https://lan.<id>.<zone>:<port>, which always points at the
// LAN IP, when a LAN IP is set and there is no custom URL; else "".
func (srv Server) LANURL(zone string) string {
	if srv.LANIP == "" || srv.CustomURL != "" {
		return ""
	}
	return fmt.Sprintf("https://lan.%s.%s:%d", srv.ID, zone, srv.Port)
}

type Store struct{ db *sql.DB }

const schema = `CREATE TABLE IF NOT EXISTS servers (
	id         TEXT PRIMARY KEY,
	public_key BLOB NOT NULL,
	lan_ip     TEXT NOT NULL DEFAULT '',
	port       INTEGER NOT NULL DEFAULT 0,
	custom_url TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	public_ip   TEXT NOT NULL DEFAULT '',
	public_port INTEGER NOT NULL DEFAULT 0,
	lan_dns_set INTEGER NOT NULL DEFAULT 0,
	public_verified_at TEXT NOT NULL DEFAULT '',
	public_checked_at  TEXT NOT NULL DEFAULT '',
	public_check       TEXT NOT NULL DEFAULT '',
	blocked_at         TEXT NOT NULL DEFAULT '',
	blocked_reason     TEXT NOT NULL DEFAULT '',
	custom_verified_at TEXT NOT NULL DEFAULT '',
	custom_checked_at  TEXT NOT NULL DEFAULT '',
	custom_check       TEXT NOT NULL DEFAULT '',
	last_seen_at       TEXT NOT NULL DEFAULT '',
	dns_parked         INTEGER NOT NULL DEFAULT 0
)`

// addedColumns are columns added after the first release, with their
// definitions. Open adds any that an existing database lacks, and then runs
// the column's then statement (if any) once.
var addedColumns = []struct{ name, def, then string }{
	{"public_ip", "TEXT NOT NULL DEFAULT ''", ""},
	{"public_port", "INTEGER NOT NULL DEFAULT 0", ""},
	{"lan_dns_set", "INTEGER NOT NULL DEFAULT 0", ""},
	// Rows from before verification that publish a public address count
	// as verified long ago: that matches DNS, and the daily re-verification
	// checks them first.
	{"public_verified_at", "TEXT NOT NULL DEFAULT ''",
		`UPDATE servers SET public_verified_at = '1970-01-01T00:00:00Z' WHERE public_ip != ''`},
	{"public_checked_at", "TEXT NOT NULL DEFAULT ''", ""},
	{"public_check", "TEXT NOT NULL DEFAULT ''", ""},
	{"blocked_at", "TEXT NOT NULL DEFAULT ''", ""},
	{"blocked_reason", "TEXT NOT NULL DEFAULT ''", ""},
	// Custom URLs from before their verification start unverified; the
	// hourly check (api.CheckCustomDue) verifies them.
	{"custom_verified_at", "TEXT NOT NULL DEFAULT ''", ""},
	{"custom_checked_at", "TEXT NOT NULL DEFAULT ''", ""},
	{"custom_check", "TEXT NOT NULL DEFAULT ''", ""},
	// Existing servers count as seen at the upgrade, so none is parked
	// before it has had the full inactivity period.
	{"last_seen_at", "TEXT NOT NULL DEFAULT ''",
		`UPDATE servers SET last_seen_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')`},
	{"dns_parked", "INTEGER NOT NULL DEFAULT 0", ""},
}

// indexes are created on every Open (also on existing databases). The
// public_key index is not UNIQUE, so an existing database that already holds
// a duplicate key still opens; CreateServer refuses new duplicates.
const indexes = `CREATE INDEX IF NOT EXISTS servers_public_key ON servers (public_key)`

// timeFormat is how created_at is stored: UTC, second precision, fixed
// width, so string comparison is time comparison.
const timeFormat = "2006-01-02T15:04:05Z"

// Open opens (and migrates) the database at path. ":memory:" is allowed.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	// One connection: each connection to ":memory:" would otherwise be its own
	// empty database, and it avoids write contention in this small service.
	db.SetMaxOpenConns(1)
	stmts := []string{"PRAGMA busy_timeout=5000"}
	if path != ":memory:" {
		stmts = append(stmts, "PRAGMA journal_mode=WAL")
	}
	stmts = append(stmts, schema, indexes)
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			db.Close()
			return nil, fmt.Errorf("store: %w", err)
		}
	}
	if err := addColumns(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: %w", err)
	}
	return &Store{db: db}, nil
}

// addColumns adds the addedColumns that the servers table lacks.
func addColumns(db *sql.DB) error {
	rows, err := db.Query(`SELECT name FROM pragma_table_info('servers')`)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return err
		}
		have[name] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, c := range addedColumns {
		if !have[c.name] {
			if _, err := db.Exec(`ALTER TABLE servers ADD COLUMN ` + c.name + ` ` + c.def); err != nil {
				return err
			}
			if c.then != "" {
				if _, err := db.Exec(c.then); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (s *Store) Close() error { return s.db.Close() }

// Ping checks that the database file can be read (SELECT 1 alone would not
// touch the file).
func (s *Store) Ping(ctx context.Context) error {
	var n int
	return s.db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master`).Scan(&n)
}

// CreateServer stores a new server, registered at createdAt. It returns
// ErrExists if the id is taken and ErrKeyTaken if a server with the same
// public key exists (checked in the same statement, so concurrent
// registrations cannot both succeed).
func (s *Store) CreateServer(ctx context.Context, id string, pub ed25519.PublicKey, createdAt time.Time) error {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO servers (id, public_key, created_at, last_seen_at)
		 SELECT ?, ?, ?, ? WHERE NOT EXISTS (SELECT 1 FROM servers WHERE public_key = ?)`,
		id, []byte(pub), createdAt.UTC().Format(timeFormat), createdAt.UTC().Format(timeFormat), []byte(pub))
	var se *sqlite.Error
	if errors.As(err, &se) && se.Code() == sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY {
		return ErrExists
	}
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrKeyTaken
	}
	return nil
}

func (s *Store) GetServer(ctx context.Context, id string) (Server, error) {
	var (
		srv                                   Server
		pub                                   []byte
		created, verified, checked, blockedAt string
		customVerified, customChecked         string
		lastSeen                              string
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT id, public_key, lan_ip, port, custom_url, public_ip, public_port, lan_dns_set,
		        public_verified_at, public_checked_at, public_check, blocked_at, blocked_reason, created_at,
		        custom_verified_at, custom_checked_at, custom_check, last_seen_at, dns_parked
		 FROM servers WHERE id = ?`, id).
		Scan(&srv.ID, &pub, &srv.LANIP, &srv.Port, &srv.CustomURL, &srv.PublicIP, &srv.PublicPort, &srv.LANRecordSet,
			&verified, &checked, &srv.PublicCheck, &blockedAt, &srv.BlockedReason, &created,
			&customVerified, &customChecked, &srv.CustomCheck, &lastSeen, &srv.DNSParked)
	if errors.Is(err, sql.ErrNoRows) {
		return Server{}, ErrNotFound
	}
	if err != nil {
		return Server{}, err
	}
	srv.PublicKey = ed25519.PublicKey(pub)
	if srv.CreatedAt, err = time.Parse(time.RFC3339, created); err != nil {
		return Server{}, err
	}
	for _, f := range []struct {
		raw string
		t   *time.Time
	}{{verified, &srv.PublicVerifiedAt}, {checked, &srv.PublicCheckedAt}, {blockedAt, &srv.BlockedAt},
		{customVerified, &srv.CustomVerifiedAt}, {customChecked, &srv.CustomCheckedAt}, {lastSeen, &srv.LastSeenAt}} {
		if *f.t, err = parseTime(f.raw); err != nil {
			return Server{}, err
		}
	}
	return srv, nil
}

// ServerByCustomURL returns the server whose custom URL is origin (normalized
// https://host[:port]); ErrNotFound if none. Should several servers share
// the URL, an unblocked one is returned first, and among those a verified
// one.
func (s *Store) ServerByCustomURL(ctx context.Context, origin string) (Server, error) {
	if origin == "" {
		return Server{}, ErrNotFound
	}
	var id string
	err := s.db.QueryRowContext(ctx,
		`SELECT id FROM servers WHERE custom_url = ? ORDER BY blocked_at != '', custom_verified_at = '', created_at LIMIT 1`, origin).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return Server{}, ErrNotFound
	}
	if err != nil {
		return Server{}, err
	}
	return s.GetServer(ctx, id)
}

// formatTime stores t in timeFormat; the zero time is "".
func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(timeFormat)
}

// parseTime reads formatTime's value.
func parseTime(v string) (time.Time, error) {
	if v == "" {
		return time.Time{}, nil
	}
	return time.Parse(time.RFC3339, v)
}

// SetAddress replaces the stored address of server id with a. It returns
// ErrBlocked, and changes nothing, for a blocked server.
func (s *Store) SetAddress(ctx context.Context, id string, a Address) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE servers SET lan_ip = ?, port = ?, custom_url = ?, public_ip = ?, public_port = ?, lan_dns_set = ?,
		        public_verified_at = ?, public_checked_at = ?, public_check = ?,
		        custom_verified_at = ?, custom_checked_at = ?, custom_check = ?
		 WHERE id = ? AND blocked_at = ''`,
		a.LANIP, a.Port, a.CustomURL, a.PublicIP, a.PublicPort, a.LANRecordSet,
		formatTime(a.PublicVerifiedAt), formatTime(a.PublicCheckedAt), a.PublicCheck,
		formatTime(a.CustomVerifiedAt), formatTime(a.CustomCheckedAt), a.CustomCheck, id)
	if err != nil {
		return err
	}
	return s.changed(ctx, res, id)
}

// changed maps an UPDATE of server id (with blocked_at = ” in its WHERE)
// that changed no row to ErrNotFound or ErrBlocked.
func (s *Store) changed(ctx context.Context, res sql.Result, id string) error {
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n > 0 {
		return nil
	}
	srv, err := s.GetServer(ctx, id)
	if err != nil {
		return err
	}
	if srv.Blocked() {
		return ErrBlocked
	}
	return ErrNotFound
}

// Block marks server id as blocked at at, with the operator's reason. The
// address stays (so Unblock can restore its names) but its verifications
// (public address and custom URL) and lan_dns_set are cleared: the caller
// removes the records. Blocking a
// blocked server updates the reason and time.
func (s *Store) Block(ctx context.Context, id, reason string, at time.Time) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE servers SET blocked_at = ?, blocked_reason = ?, public_verified_at = '', public_checked_at = '', public_check = '', lan_dns_set = 0,
		     custom_verified_at = '', custom_checked_at = '', custom_check = ''
		 WHERE id = ?`,
		formatTime(at), reason, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}

// Unblock clears the block of server id (a no-op when it is not blocked).
func (s *Store) Unblock(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE servers SET blocked_at = '', blocked_reason = '' WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ListReverify returns up to limit ids of servers that are not blocked and
// publish a public address verified before before, oldest first.
func (s *Store) ListReverify(ctx context.Context, before time.Time, limit int) ([]string, error) {
	return s.ids(ctx,
		`SELECT id FROM servers WHERE public_ip != '' AND public_verified_at != '' AND public_verified_at < ? AND blocked_at = ''
		 ORDER BY public_verified_at LIMIT ?`, formatTime(before), limit)
}

// ListCustomCheck returns up to limit ids of unblocked servers with a custom
// URL that is verified but not since verifiedBefore, or unverified and not
// checked since checkedBefore (or never), least recently checked first.
func (s *Store) ListCustomCheck(ctx context.Context, verifiedBefore, checkedBefore time.Time, limit int) ([]string, error) {
	return s.ids(ctx,
		`SELECT id FROM servers WHERE custom_url != '' AND blocked_at = '' AND (
		     (custom_verified_at != '' AND custom_verified_at < ?) OR
		     (custom_verified_at = '' AND custom_checked_at < ?))
		 ORDER BY custom_checked_at LIMIT ?`, formatTime(verifiedBefore), formatTime(checkedBefore), limit)
}

func (s *Store) ids(ctx context.Context, q string, args ...any) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ListStale returns up to limit ids of servers that never set an address
// (no LAN IP, no public IP and no custom URL), are not blocked and were registered before
// before.
func (s *Store) ListStale(ctx context.Context, before time.Time, limit int) ([]string, error) {
	return s.ids(ctx,
		`SELECT id FROM servers WHERE lan_ip = '' AND public_ip = '' AND custom_url = '' AND blocked_at = '' AND created_at < ? ORDER BY created_at LIMIT ?`,
		before.UTC().Format(timeFormat), limit)
}

// DeleteStale deletes server id if it is still stale (see ListStale) and
// reports whether it did.
func (s *Store) DeleteStale(ctx context.Context, id string, before time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM servers WHERE id = ? AND lan_ip = '' AND public_ip = '' AND custom_url = '' AND blocked_at = '' AND created_at < ?`,
		id, before.UTC().Format(timeFormat))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// Touch records that server id made a valid signed request at at, and
// reports whether its DNS records are parked (the caller writes them
// again). An unknown id gives ErrNotFound.
func (s *Store) Touch(ctx context.Context, id string, at time.Time) (parked bool, err error) {
	err = s.db.QueryRowContext(ctx,
		`UPDATE servers SET last_seen_at = ? WHERE id = ? RETURNING dns_parked`, formatTime(at), id).Scan(&parked)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNotFound
	}
	return parked, err
}

// ListInactive returns up to limit ids of unblocked servers with a LAN
// or public address (and so A records) whose records are not parked yet and that
// were last seen before before, least recently seen first.
func (s *Store) ListInactive(ctx context.Context, before time.Time, limit int) ([]string, error) {
	return s.ids(ctx,
		`SELECT id FROM servers WHERE (lan_ip != '' OR public_ip != '') AND custom_url = '' AND dns_parked = 0 AND blocked_at = '' AND last_seen_at < ?
		 ORDER BY last_seen_at LIMIT ?`, formatTime(before), limit)
}

// Park marks the DNS records of server id as parked if it is still
// inactive (see ListInactive), and reports whether it did. The public
// address's verification and lan_dns_set are cleared, as with Block: the
// caller removes the records, and Unpark writes them for the LAN IP.
func (s *Store) Park(ctx context.Context, id string, before time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE servers SET dns_parked = 1, lan_dns_set = 0, public_verified_at = '', public_checked_at = '', public_check = ''
		 WHERE id = ? AND (lan_ip != '' OR public_ip != '') AND custom_url = '' AND dns_parked = 0 AND blocked_at = '' AND last_seen_at < ?`,
		id, formatTime(before))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// Unpark clears the parked state of server id, after the caller wrote its
// records again; lanSet says whether lan.<id> was written.
func (s *Store) Unpark(ctx context.Context, id string, lanSet bool) error {
	_, err := s.db.ExecContext(ctx, `UPDATE servers SET dns_parked = 0, lan_dns_set = ? WHERE id = ?`, lanSet, id)
	return err
}
