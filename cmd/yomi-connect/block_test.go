package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yomiwatch/yomi-connect/internal/store"
)

func TestBlockAndUnblockCommands(t *testing.T) {
	db := filepath.Join(t.TempDir(), "connect.db")
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	if err := st.CreateServer(context.Background(), "abcdefghjk", pub, time.Now()); err != nil {
		t.Fatal(err)
	}
	st.Close()
	getenv := env(map[string]string{"YOMI_CONNECT_DB": db, "YOMI_DNS": "memory"})
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))

	var out bytes.Buffer
	if err := run([]string{"block", "abcdefghjk", "phishing", "report", "#12"}, &out, getenv, log); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "abcdefghjk blocked") {
		t.Fatalf("output %q", out.String())
	}
	if !strings.Contains(logs.String(), `"msg":"server blocked"`) || !strings.Contains(logs.String(), `"reason":"phishing report #12"`) {
		t.Fatalf("logs %s", logs.String())
	}
	srv := readServer(t, db, "abcdefghjk")
	if !srv.Blocked() || srv.BlockedReason != "phishing report #12" {
		t.Fatalf("stored %+v", srv)
	}

	out.Reset()
	if err := run([]string{"unblock", "abcdefghjk"}, &out, getenv, log); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "abcdefghjk unblocked") {
		t.Fatalf("output %q", out.String())
	}
	if srv := readServer(t, db, "abcdefghjk"); srv.Blocked() {
		t.Fatalf("stored %+v", srv)
	}
}

func TestBlockCommandErrors(t *testing.T) {
	db := filepath.Join(t.TempDir(), "connect.db")
	getenv := env(map[string]string{"YOMI_CONNECT_DB": db, "YOMI_DNS": "memory"})
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, args := range [][]string{
		{"block"},
		{"unblock"},
		{"unblock", "abcdefghjk", "extra"},
		{"block", "not-an-id"},
		{"block", "abcdefghjk"}, // unknown
		{"unblock", "abcdefghjk"},
		{"bogus"},
	} {
		if err := run(args, io.Discard, getenv, log); err == nil {
			t.Errorf("%v: expected an error", args)
		}
	}
}

func readServer(t *testing.T, db, id string) store.Server {
	t.Helper()
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv, err := st.GetServer(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return srv
}
