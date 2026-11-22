package protocol

import (
	"crypto/ed25519"
	"crypto/rand"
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
	id, ts, sig, err := ParseAuth(h)
	if err != nil {
		t.Fatal(err)
	}
	if id != "abc234defg" || ts != now.Unix() {
		t.Fatalf("id=%q ts=%d", id, ts)
	}
	if err := VerifyRequest(pub, "POST", "/v1/address", ts, []byte(`{"a":1}`), sig, now); err != nil {
		t.Fatal(err)
	}
}

func signed(t *testing.T) (ed25519.PublicKey, int64, []byte, time.Time) {
	pub, priv := setup(t)
	now := time.Unix(1700000000, 0)
	_, ts, sig, err := ParseAuth(SignRequest(priv, "x", "POST", "/p", now, []byte("body")))
	if err != nil {
		t.Fatal(err)
	}
	return pub, ts, sig, now
}

func TestVerifyRejectsTamperedBody(t *testing.T) {
	pub, ts, sig, now := signed(t)
	if VerifyRequest(pub, "POST", "/p", ts, []byte("bodY"), sig, now) == nil {
		t.Fatal("verwachtte fout")
	}
}

func TestVerifyRejectsOtherPath(t *testing.T) {
	pub, ts, sig, now := signed(t)
	if VerifyRequest(pub, "POST", "/q", ts, []byte("body"), sig, now) == nil {
		t.Fatal("verwachtte fout")
	}
}

func TestVerifyRejectsOtherKey(t *testing.T) {
	_, ts, sig, now := signed(t)
	other, _ := setup(t)
	if VerifyRequest(other, "POST", "/p", ts, []byte("body"), sig, now) == nil {
		t.Fatal("verwachtte fout")
	}
}

func TestVerifyRejectsClockSkew(t *testing.T) {
	pub, priv := setup(t)
	now := time.Unix(1700000000, 0)
	for _, c := range []struct {
		d  time.Duration
		ok bool
	}{{-301 * time.Second, false}, {-299 * time.Second, true}, {301 * time.Second, false}} {
		ts := now.Add(c.d)
		_, tsv, sig, err := ParseAuth(SignRequest(priv, "x", "GET", "/p", ts, nil))
		if err != nil {
			t.Fatal(err)
		}
		err = VerifyRequest(pub, "GET", "/p", tsv, nil, sig, now)
		if (err == nil) != c.ok {
			t.Fatalf("d=%v err=%v", c.d, err)
		}
	}
}

func TestParseAuthRejectsGarbage(t *testing.T) {
	for _, h := range []string{"Bearer x", "Yomi-Sig id=a", "", "Yomi-Sig id=a,ts=zz,sig=AAAA"} {
		if _, _, _, err := ParseAuth(h); err == nil {
			t.Errorf("%q: verwachtte fout", h)
		}
	}
}
