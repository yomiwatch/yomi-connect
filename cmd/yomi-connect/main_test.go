package main

import (
	"bytes"
	"io"
	"log/slog"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/yomiwatch/yomi-connect/internal/dns"
)

func TestVersionFlag(t *testing.T) {
	var out bytes.Buffer
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	// The environment would fail config validation: -version must not load it.
	err := run([]string{"-version"}, &out, env(map[string]string{"YOMI_DNS": "bogus"}), log)
	if err != nil {
		t.Fatal(err)
	}
	if out.String() != "dev\n" {
		t.Fatalf("output %q", out.String())
	}
}

func TestUnknownFlag(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := run([]string{"-bogus"}, io.Discard, env(nil), log); err == nil {
		t.Fatal("expected error")
	}
}

func TestNewProvider(t *testing.T) {
	cases := map[string]config{
		"memory":     {DNS: "memory"},
		"cloudflare": {DNS: "cloudflare", CloudflareToken: "t", CloudflareZoneID: "z"},
		"powerdns":   {DNS: "powerdns", PowerDNSURL: "http://127.0.0.1:8081", PowerDNSAPIKey: "k", PowerDNSServerID: "localhost", Zone: "s.yomi.watch"},
	}
	for name, cfg := range cases {
		p := newProvider(cfg, slog.Default())
		var ok bool
		switch name {
		case "memory":
			_, ok = p.(*dns.Memory)
		case "cloudflare":
			_, ok = p.(*dns.Cloudflare)
		case "powerdns":
			_, ok = p.(*dns.PowerDNS)
		}
		if !ok {
			t.Fatalf("%s: got %T", name, p)
		}
	}
}

// TestVersionLdflags checks the build contract used by the release workflow
// and deploy scripts: -ldflags "-X main.version=<v>" and -version prints it.
func TestVersionLdflags(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	bin := filepath.Join(t.TempDir(), "yomi-connect")
	build := exec.Command("go", "build", "-ldflags", "-X main.version=v9.8.7-rc.1", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	out, err := exec.Command(bin, "-version").Output()
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "v9.8.7-rc.1\n" {
		t.Fatalf("output %q", out)
	}
}

func TestRedactURL(t *testing.T) {
	for in, want := range map[string]string{
		"http://admin:s3cret@127.0.0.1:8081/api": "http://127.0.0.1:8081/api",
		"http://token@127.0.0.1:8081":            "http://127.0.0.1:8081",
		"http://127.0.0.1:8081":                  "http://127.0.0.1:8081",
		"://bad":                                 "(invalid URL)",
	} {
		if got := redactURL(in); got != want {
			t.Errorf("redactURL(%q) = %q, want %q", in, got, want)
		}
	}
}
