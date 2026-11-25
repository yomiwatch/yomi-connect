// Package ids generates server ids, pairing codes and tokens with crypto/rand.
package ids

import (
	"crypto/rand"
	"encoding/base64"
	"strings"
)

const (
	serverAlphabet = "abcdefghijkmnpqrstuvwxyz23456789"
	codeAlphabet   = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"
)

// pick picks n characters from alphabet without modulo bias (rejection sampling).
func pick(alphabet string, n int) string {
	limit := 256 - 256%len(alphabet)
	out := make([]byte, 0, n)
	buf := make([]byte, n*2)
	for len(out) < n {
		if _, err := rand.Read(buf); err != nil {
			panic(err)
		}
		for _, b := range buf {
			if int(b) < limit && len(out) < n {
				out = append(out, alphabet[int(b)%len(alphabet)])
			}
		}
	}
	return string(out)
}

// serverIDLen is the length of a server id.
const serverIDLen = 10

// NewServerID returns a 10-character id.
func NewServerID() string { return pick(serverAlphabet, serverIDLen) }

// ValidServerID reports whether s has the shape of a server id made by
// NewServerID (10 characters from the server alphabet).
func ValidServerID(s string) bool {
	if len(s) != serverIDLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		if strings.IndexByte(serverAlphabet, s[i]) < 0 {
			return false
		}
	}
	return true
}

// NewCode returns a 6-character pairing code.
func NewCode() string { return pick(codeAlphabet, 6) }

// NewToken returns 32 random bytes as base64url without padding.
func NewToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}
