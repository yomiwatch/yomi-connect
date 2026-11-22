package protocol

import "testing"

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
	ok := []string{"https://media.mydomain.example", "https://media.mydomain.example:8443", "https://media.mydomain.example/"}
	bad := []string{"http://media.mydomain.example", "https://x.nl/path", "https://abc.s.yomi.watch", "https://s.yomi.watch",
		"https://abc.s.yomi.watch.", "https://s.yomi.watch.", "https://ABC.S.YOMI.WATCH", "https://.", "https://user@x.nl", "https://x.nl?a=1", "https://x.nl#f", "", "https://"}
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

func TestNormalizeCode(t *testing.T) {
	if c, ok := NormalizeCode(" k7p 4qx "); !ok || c != "K7P4QX" {
		t.Errorf("got %q, %v", c, ok)
	}
	for _, in := range []string{"K7P4Q0", "K7P4Q", "K7P4QXX", "", "K7P4Q!"} {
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
