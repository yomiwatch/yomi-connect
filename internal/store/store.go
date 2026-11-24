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
	stmts = append(stmts, schema)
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

func (s *Store) CreateServer(ctx context.Context, id string, pub ed25519.PublicKey) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO servers (id, public_key, created_at) VALUES (?, ?, ?)`,
		id, []byte(pub), time.Now().UTC().Format(time.RFC3339))
	var se *sqlite.Error
	if errors.As(err, &se) && se.Code() == sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY {
		return ErrExists
	}
	return err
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
