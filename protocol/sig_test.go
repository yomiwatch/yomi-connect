package protocol

import (
	"crypto/ed25519"
	"crypto/rand"
	"math"
	"strings"
	"testing"
	"time"
)

func setup(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

func TestSignVerifyRoundtrip(t *testing.T) {
	pub, priv := setup(t)
	now := time.Unix(1700000000, 0)
	h := SignRequest(priv, "abc234defg", "POST", "/v1/address", now, []byte(`{"a":1}`))
	a, err := ParseAuth(h)
	if err != nil {
		t.Fatal(err)
	}
	if a.ID != "abc234defg" || a.TS != now.Unix() || len(a.Nonce) < MinNonceLen {
		t.Fatalf("auth = %+v", a)
	}
	if err := VerifyRequest(pub, a, "POST", "/v1/address", []byte(`{"a":1}`), now); err != nil {
		t.Fatal(err)
	}
}

func TestSignRequestUsesFreshNonce(t *testing.T) {
	_, priv := setup(t)
	now := time.Unix(1700000000, 0)
	a, _ := ParseAuth(SignRequest(priv, "x", "GET", "/p", now, nil))
	b, _ := ParseAuth(SignRequest(priv, "x", "GET", "/p", now, nil))
	if a.Nonce == b.Nonce || string(a.Sig) == string(b.Sig) {
		t.Fatal("two identical requests got the same nonce or signature")
	}
}

func signed(t *testing.T) (ed25519.PublicKey, Auth, time.Time) {
	pub, priv := setup(t)
	now := time.Unix(1700000000, 0)
	a, err := ParseAuth(SignRequest(priv, "x", "POST", "/p", now, []byte("body")))
	if err != nil {
		t.Fatal(err)
	}
	return pub, a, now
}

func TestVerifyRejectsTamperedBody(t *testing.T) {
	pub, a, now := signed(t)
	if VerifyRequest(pub, a, "POST", "/p", []byte("bodY"), now) == nil {
		t.Fatal("expected error")
	}
}

func TestVerifyRejectsOtherPath(t *testing.T) {
	pub, a, now := signed(t)
	if VerifyRequest(pub, a, "POST", "/q", []byte("body"), now) == nil {
		t.Fatal("expected error")
	}
}

func TestVerifyRejectsOtherKey(t *testing.T) {
	_, a, now := signed(t)
	other, _ := setup(t)
	if VerifyRequest(other, a, "POST", "/p", []byte("body"), now) == nil {
		t.Fatal("expected error")
	}
}

// The id is part of the signed message: a signature made for one id does
// not verify for another, even with the same key.
func TestVerifyRejectsOtherID(t *testing.T) {
	pub, a, now := signed(t)
	a.ID = "y"
	if VerifyRequest(pub, a, "POST", "/p", []byte("body"), now) == nil {
		t.Fatal("expected error")
	}
}

func TestVerifyRejectsOtherNonce(t *testing.T) {
	pub, a, now := signed(t)
	a.Nonce = strings.Repeat("A", MinNonceLen)
	if VerifyRequest(pub, a, "POST", "/p", []byte("body"), now) == nil {
		t.Fatal("expected error")
	}
}

func TestVerifyRejectsClockSkew(t *testing.T) {
	pub, priv := setup(t)
	now := time.Unix(1700000000, 0)
	for _, c := range []struct {
		d  time.Duration
		ok bool
	}{{-301 * time.Second, false}, {-299 * time.Second, true}, {300 * time.Second, true}, {301 * time.Second, false}} {
		a, err := ParseAuth(SignRequest(priv, "x", "GET", "/p", now.Add(c.d), nil))
		if err != nil {
			t.Fatal(err)
		}
		err = VerifyRequest(pub, a, "GET", "/p", nil, now)
		if (err == nil) != c.ok {
			t.Fatalf("d=%v err=%v", c.d, err)
		}
	}
}

// |now-ts| overflows for ts = now+MinInt64; such timestamps must still be
// rejected.
func TestSkewOverflow(t *testing.T) {
	now := time.Unix(1700000000, 0)
	for _, ts := range []int64{now.Unix() + math.MinInt64, math.MinInt64, math.MaxInt64, now.Unix() - 301} {
		if withinSkew(ts, now) {
			t.Errorf("ts %d accepted", ts)
		}
	}
	if !withinSkew(now.Unix(), now) {
		t.Error("now rejected")
	}
}

func TestParseAuthRejectsGarbage(t *testing.T) {
	nonce := strings.Repeat("A", MinNonceLen)
	for _, h := range []string{
		"Bearer x", "Yomi-Sig id=a", "",
		"Yomi-Sig id=a,ts=zz,nonce=" + nonce + ",sig=AAAA",
		"Yomi-Sig id=a,ts=1,sig=AAAA", // no nonce (v1 header)
		"Yomi-Sig id=a,ts=1,nonce=short,sig=AAAA",
		"Yomi-Sig id=a,ts=1,nonce=" + strings.Repeat("A", MaxNonceLen+1) + ",sig=AAAA",
		"Yomi-Sig id=a,ts=1,nonce=" + strings.Repeat("!", MinNonceLen) + ",sig=AAAA",
		"Yomi-Sig id=a,id=b,ts=1,nonce=" + nonce + ",sig=AAAA",
		"Yomi-Sig id=a,ts=1,nonce=" + nonce + ",sig=!!",
	} {
		if _, err := ParseAuth(h); err == nil {
			t.Errorf("%q: expected error", h)
		}
	}
}
