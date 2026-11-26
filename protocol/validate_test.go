package protocol

import (
	"crypto/sha256"
	"encoding/base64"
	"net/netip"
	"strings"
	"testing"
)

func TestValidSecretHash(t *testing.T) {
	sum := sha256.Sum256([]byte("tv secret"))
	good := base64.RawURLEncoding.EncodeToString(sum[:])
	if !ValidSecretHash(good) {
		t.Fatalf("ValidSecretHash(%q) = false", good)
	}
	bad := []string{
		"",
		good[:42],  // too short
		good + "A", // too long
		base64.URLEncoding.EncodeToString(sum[:]),      // padded
		base64.StdEncoding.EncodeToString(sum[:])[:43], // may contain + or /
		strings.Repeat("A", 42) + "B",                  // non-zero trailing bits
		strings.Repeat("A", 42) + "+",                  // standard alphabet
		strings.Repeat("A", 41) + "\nA",                // newline (decoder would skip it)
		strings.Repeat("A", 42) + "=",
		strings.Repeat("A", 42) + "\u00e9",
	}
	for _, s := range bad {
		if s == good {
			continue
		}
		if ValidSecretHash(s) {
			t.Errorf("ValidSecretHash(%q) = true", s)
		}
	}
}

func TestPublicIPv4(t *testing.T) {
	for in, want := range map[string]bool{
		"203.0.113.7": true, "8.8.8.8": true, "198.51.100.1": true,
		"10.0.0.1": false, "172.16.0.1": false, "192.168.1.1": false, "127.0.0.1": false,
		"100.64.0.1": false, "100.127.255.254": false, "169.254.1.1": false, "0.0.0.0": false,
		"224.0.0.1": false, "255.255.255.255": false, "2001:db8::1": false, "::ffff:8.8.8.8": false,
	} {
		if got := PublicIPv4(netip.MustParseAddr(in)); got != want {
			t.Errorf("PublicIPv4(%s) = %v, want %v", in, got, want)
		}
	}
	if PublicIPv4(netip.Addr{}) {
		t.Error("PublicIPv4(invalid) = true")
	}
}

func TestValidPrivateIPv4(t *testing.T) {
	tests := map[string]bool{
		"10.1.2.3": true, "172.16.0.1": true, "172.31.255.255": true, "192.168.2.6": true,
		"172.32.0.1": false, "127.0.0.1": false, "169.254.1.1": false, "8.8.8.8": false,
		"::1": false, "::ffff:192.168.1.1": false, "192.168.01.1": false, "192.168.1.300": false, "": false,
	}
	for in, want := range tests {
		if got := ValidPrivateIPv4(in); got != want {
			t.Errorf("ValidPrivateIPv4(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestValidCustomURL(t *testing.T) {
	const zone = "s.yomi.watch"
	ok := []string{"https://media.mydomain.example", "https://media.mydomain.example:8443", "https://media.mydomain.example/",
		"https://192.168.1.5:8443", "https://[2001:db8::1]:8443", "https://xn--bcher-kva.example"}
	bad := []string{"http://media.mydomain.example", "https://x.nl/path", "https://abc.s.yomi.watch", "https://s.yomi.watch",
		"https://abc.s.yomi.watch.", "https://s.yomi.watch.", "https://ABC.S.YOMI.WATCH", "https://.", "https://user@x.nl", "https://x.nl?a=1", "https://x.nl#f", "", "https://",
		// Non-ASCII dots and letters that IDNA would map onto the zone
		// (U+FF0E fullwidth full stop, U+3002 ideographic full stop, U+FF41
		// fullwidth a).
		"https://abc.s.yomi\uff0ewatch", "https://abc.s.yomi\u3002watch", "https://abc\uff0es\uff0eyomi\uff0ewatch", "https://\uff41bc.s.yomi.watch",
		"https://b\u00fccher.example", "https://abc.s.yomi%2Ewatch", "https://x.nl%2F",
		// Ports.
		"https://x.nl:", "https://x.nl:99999", "https://x.nl:0", "https://x.nl:65536", "https://x.nl:+1", "https://x.nl:8a", "https://[2001:db8::1]:",
		// This machine.
		"https://localhost", "https://LOCALHOST.", "https://a.localhost:8443", "https://127.0.0.1", "https://127.1.2.3:8443", "https://[::1]",
		"https://0.0.0.0", "https://[::]", "https://[::ffff:127.0.0.1]",
		// Numeric last labels that browsers treat as IPv4.
		"https://127.1", "https://2130706433", "https://0x7f.1", "https://0x7f000001",
		// Malformed names.
		"https://-x.nl", "https://x-.nl", "https://x..nl", "https://x_y.nl", "https://" + strings.Repeat("a", 64) + ".nl", "https://[fe80::1%25eth0]",
		"https:x.nl", "https://x.nl/%2e",
	}
	for _, u := range ok {
		if err := ValidCustomURL(u, zone); err != nil {
			t.Errorf("ValidCustomURL(%q) = %v, want nil", u, err)
		}
	}
	for _, u := range bad {
		if err := ValidCustomURL(u, zone); err == nil {
			t.Errorf("ValidCustomURL(%q) = nil, want error", u)
		}
	}
}

func TestNormalizeCustomURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://Media.MyDomain.Example":       "https://media.mydomain.example",
		"https://media.mydomain.example./":     "https://media.mydomain.example",
		"https://media.mydomain.example:08443": "https://media.mydomain.example:8443",
		"https://192.168.1.5:8443/":            "https://192.168.1.5:8443",
		"https://[2001:DB8::1]:8443":           "https://[2001:db8::1]:8443",
		"https://[2001:db8::1]":                "https://[2001:db8::1]",
	} {
		got, err := NormalizeCustomURL(in, "s.yomi.watch")
		if err != nil || got != want {
			t.Errorf("NormalizeCustomURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

func TestNormalizeCode(t *testing.T) {
	if c, ok := NormalizeCode(" k7p 4qx "); !ok || c != "K7P4QX" {
		t.Errorf("got %q, %v", c, ok)
	}
	for _, in := range []string{"k7m-q2f", " K7M - Q2F ", "K7MQ2F-"} {
		if c, ok := NormalizeCode(in); !ok || c != "K7MQ2F" {
			t.Errorf("NormalizeCode(%q) = %q, %v", in, c, ok)
		}
	}
	for _, in := range []string{"K7P4Q0", "K7P4Q", "K7P4QXX", "", "K7P4Q!", "K7--MQ2F", "K7-M-Q2F", "-"} {
		if _, ok := NormalizeCode(in); ok {
			t.Errorf("NormalizeCode(%q) ok, want false", in)
		}
	}
}

func TestFormatCode(t *testing.T) {
	if got := FormatCode("K7P4QX"); got != "K7P 4QX" {
		t.Errorf("got %q", got)
	}
}

func TestNormalizeOrigin(t *testing.T) {
	for in, want := range map[string]string{
		"https://ABC.s.yomi.watch:8098": "https://abc.s.yomi.watch:8098",
		"https://media.example:443":     "https://media.example",
		"https://Media.Example.:0443/":  "https://media.example",
		"https://media.example:8443":    "https://media.example:8443",
		"https://203.0.113.7:443":       "https://203.0.113.7",
	} {
		if got, err := NormalizeOrigin(in); err != nil || got != want {
			t.Errorf("NormalizeOrigin(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "http://media.example", "https://media.example/x", "https://media.example?x", "https://media.example#x",
		"https://u@media.example", "//media.example", "javascript:alert(1)", "https://localhost"} {
		if got, err := NormalizeOrigin(in); err == nil {
			t.Errorf("NormalizeOrigin(%q) = %q, want an error", in, got)
		}
	}
}
