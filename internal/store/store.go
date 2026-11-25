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
)

// Server is a registered media server.
type Server struct {
	ID        string
	PublicKey ed25519.PublicKey
	LANIP     string
	Port      int
	CustomURL string
	CreatedAt time.Time
}

// URL returns the address of the server: CustomURL if set, else
// https://<id>.<zone>:<port> when a LAN IP is set, else "".
func (srv Server) URL(zone string) string {
	if srv.CustomURL != "" {
		return srv.CustomURL
	}
	if srv.LANIP != "" {
		return fmt.Sprintf("https://%s.%s:%d", srv.ID, zone, srv.Port)
	}
	return ""
}

type Store struct{ db *sql.DB }

const schema = `CREATE TABLE IF NOT EXISTS servers (
	id         TEXT PRIMARY KEY,
	public_key BLOB NOT NULL,
	lan_ip     TEXT NOT NULL DEFAULT '',
	port       INTEGER NOT NULL DEFAULT 0,
	custom_url TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
)`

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
	return &Store{db: db}, nil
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
		`INSERT INTO servers (id, public_key, created_at)
		 SELECT ?, ?, ? WHERE NOT EXISTS (SELECT 1 FROM servers WHERE public_key = ?)`,
		id, []byte(pub), createdAt.UTC().Format(timeFormat), []byte(pub))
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
		srv     Server
		pub     []byte
		created string
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT id, public_key, lan_ip, port, custom_url, created_at FROM servers WHERE id = ?`, id).
		Scan(&srv.ID, &pub, &srv.LANIP, &srv.Port, &srv.CustomURL, &created)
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
	return srv, nil
}

func (s *Store) SetAddress(ctx context.Context, id, lanIP string, port int, customURL string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE servers SET lan_ip = ?, port = ?, custom_url = ? WHERE id = ?`,
		lanIP, port, customURL, id)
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

// ListStale returns up to limit ids of servers that never set an address
// (no LAN IP and no custom URL) and were registered before before.
func (s *Store) ListStale(ctx context.Context, before time.Time, limit int) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id FROM servers WHERE lan_ip = '' AND custom_url = '' AND created_at < ? ORDER BY created_at LIMIT ?`,
		before.UTC().Format(timeFormat), limit)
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

// DeleteStale deletes server id if it is still stale (see ListStale) and
// reports whether it did.
func (s *Store) DeleteStale(ctx context.Context, id string, before time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM servers WHERE id = ? AND lan_ip = '' AND custom_url = '' AND created_at < ?`,
		id, before.UTC().Format(timeFormat))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
