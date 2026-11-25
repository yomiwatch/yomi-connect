package ids

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestNewServerID(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 1000; i++ {
		id := NewServerID()
		if len(id) != 10 {
			t.Fatalf("len %d", len(id))
		}
		for _, r := range id {
			if !strings.ContainsRune(serverAlphabet, r) {
				t.Fatalf("bad char %q in %q", r, id)
			}
		}
		if seen[id] {
			t.Fatalf("duplicate %q", id)
		}
		seen[id] = true
	}
}

func TestNewCode(t *testing.T) {
	for i := 0; i < 1000; i++ {
		c := NewCode()
		if len(c) != 6 {
			t.Fatalf("len %d", len(c))
		}
		for _, r := range c {
			if !strings.ContainsRune(codeAlphabet, r) {
				t.Fatalf("bad char %q in %q", r, c)
			}
		}
	}
}

func TestNewToken(t *testing.T) {
	a, b := NewToken(), NewToken()
	if a == b {
		t.Fatal("equal tokens")
	}
	raw, err := base64.RawURLEncoding.DecodeString(a)
	if err != nil || len(raw) != 32 {
		t.Fatalf("bad token %q: %v", a, err)
	}
}

func TestValidServerID(t *testing.T) {
	for range 100 {
		if id := NewServerID(); !ValidServerID(id) {
			t.Fatalf("ValidServerID(%q) = false", id)
		}
	}
	for _, s := range []string{"", "abc234def", "abc234defgh", "ABC234DEFG", "abc234defl", "abc234def0", "abc234def\n", "abc234défg"} {
		if ValidServerID(s) {
			t.Errorf("ValidServerID(%q) = true", s)
		}
	}
}
