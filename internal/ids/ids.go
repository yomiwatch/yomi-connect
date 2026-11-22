// Package ids genereert server-id's, koppelcodes en tokens met crypto/rand.
package ids

import (
	"crypto/rand"
	"encoding/base64"
)

const (
	serverAlphabet = "abcdefghijkmnpqrstuvwxyz23456789"
	codeAlphabet   = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"
)

// pick kiest n tekens uit alphabet, zonder modulo-bias (rejection sampling).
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

// NewServerID geeft een id van 10 tekens.
func NewServerID() string { return pick(serverAlphabet, 10) }

// NewCode geeft een koppelcode van 6 tekens.
func NewCode() string { return pick(codeAlphabet, 6) }

// NewToken geeft 32 willekeurige bytes als base64url zonder padding.
func NewToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}
