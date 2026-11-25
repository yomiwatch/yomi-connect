package protocol

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// MaxClockSkew is the maximum allowed clock skew.
const MaxClockSkew = 300 * time.Second

const (
	authScheme = "Yomi-Sig "
	sigVersion = "Yomi-Sig-v2"
	// nonceBytes is the number of random bytes in a nonce made by SignRequest.
	nonceBytes = 16
	// MinNonceLen and MaxNonceLen bound the nonce (base64url characters).
	MinNonceLen = 16
	MaxNonceLen = 64
)

// Auth is a parsed Authorization header.
type Auth struct {
	ID    string // server id
	TS    int64  // Unix time in seconds
	Nonce string // random, unique per request (base64url)
	Sig   []byte // Ed25519 signature over the message
}

// message is the signed string:
//
//	Yomi-Sig-v2\n<id>\n<method>\n<path>\n<ts>\n<nonce>\n<hex sha256(body)>
//
// The id binds the signature to one server, the nonce makes every request
// unique so the service can reject replays.
func message(id, method, path string, ts int64, nonce string, body []byte) []byte {
	sum := sha256.Sum256(body)
	return []byte(sigVersion + "\n" + id + "\n" + method + "\n" + path + "\n" +
		strconv.FormatInt(ts, 10) + "\n" + nonce + "\n" + hex.EncodeToString(sum[:]))
}

// NewNonce returns a random nonce for SignRequest.
func NewNonce() string {
	b := make([]byte, nonceBytes)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// SignRequest returns the value for the Authorization header, with a fresh
// random nonce.
func SignRequest(priv ed25519.PrivateKey, id, method, path string, ts time.Time, body []byte) string {
	nonce := NewNonce()
	sig := ed25519.Sign(priv, message(id, method, path, ts.Unix(), nonce, body))
	return fmt.Sprintf("%sid=%s,ts=%d,nonce=%s,sig=%s", authScheme, id, ts.Unix(), nonce, base64.RawURLEncoding.EncodeToString(sig))
}

// validNonce accepts MinNonceLen–MaxNonceLen base64url characters.
func validNonce(s string) bool {
	if len(s) < MinNonceLen || len(s) > MaxNonceLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// ParseAuth parses an Authorization header value.
func ParseAuth(header string) (Auth, error) {
	rest, ok := strings.CutPrefix(header, authScheme)
	if !ok {
		return Auth{}, errors.New("unknown authorization scheme")
	}
	vals := map[string]string{}
	for _, part := range strings.Split(rest, ",") {
		k, v, found := strings.Cut(strings.TrimSpace(part), "=")
		if !found {
			return Auth{}, errors.New("malformed authorization header")
		}
		if _, dup := vals[k]; dup {
			return Auth{}, errors.New("duplicate authorization parameter")
		}
		vals[k] = v
	}
	id, tsStr, nonce, sigStr := vals["id"], vals["ts"], vals["nonce"], vals["sig"]
	if id == "" || tsStr == "" || nonce == "" || sigStr == "" {
		return Auth{}, errors.New("incomplete authorization header")
	}
	if strings.ContainsAny(id, "\n\r") {
		return Auth{}, errors.New("invalid id")
	}
	ts, err := strconv.ParseInt(tsStr, 10, 64)
	if err != nil {
		return Auth{}, errors.New("invalid timestamp")
	}
	if !validNonce(nonce) {
		return Auth{}, errors.New("invalid nonce")
	}
	sig, err := base64.RawURLEncoding.DecodeString(sigStr)
	if err != nil {
		return Auth{}, errors.New("invalid signature")
	}
	return Auth{ID: id, TS: ts, Nonce: nonce, Sig: sig}, nil
}

// withinSkew reports whether ts lies within MaxClockSkew of now. It compares
// against the bounds instead of taking |now-ts|, which overflows for
// extreme timestamps.
func withinSkew(ts int64, now time.Time) bool {
	n, skew := now.Unix(), int64(MaxClockSkew/time.Second)
	return ts >= n-skew && ts <= n+skew
}

// VerifyRequest checks the clock skew and the signature of a over method,
// path and body for the server with public key pub.
func VerifyRequest(pub ed25519.PublicKey, a Auth, method, path string, body []byte, now time.Time) error {
	if !withinSkew(a.TS, now) {
		return errors.New("clock skew too large")
	}
	if len(pub) != ed25519.PublicKeySize || !ed25519.Verify(pub, message(a.ID, method, path, a.TS, a.Nonce, body), a.Sig) {
		return errors.New("invalid signature")
	}
	return nil
}
