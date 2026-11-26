package protocol

import (
	"strings"
	"testing"
)

func TestProofRoundtrip(t *testing.T) {
	pub, priv := setup(t)
	nonce := NewNonce()
	sig, err := SignProof(priv, "abc234defg", nonce)
	if err != nil {
		t.Fatal(err)
	}
	if !VerifyProof(pub, "abc234defg", nonce, sig) {
		t.Fatal("valid proof rejected")
	}
	if VerifyProof(pub, "abc234defh", nonce, sig) {
		t.Fatal("proof accepted for another id")
	}
	if VerifyProof(pub, "abc234defg", NewNonce(), sig) {
		t.Fatal("proof accepted for another nonce")
	}
	otherPub, _ := setup(t)
	if VerifyProof(otherPub, "abc234defg", nonce, sig) {
		t.Fatal("proof accepted with another key")
	}
	if VerifyProof(pub, "abc234defg", nonce, sig+"A") || VerifyProof(pub, "abc234defg", nonce, "!!") {
		t.Fatal("malformed signature accepted")
	}
}

func TestSignProofRejectsBadNonce(t *testing.T) {
	_, priv := setup(t)
	for _, n := range []string{"", "short", strings.Repeat("a", MaxNonceLen+1), "aaaaaaaaaaaaaaaa\nx", "aaaaaaaaaaaaaaa=", "aaaaaaaaaaaaaaa/"} {
		if _, err := SignProof(priv, "abc234defg", n); err == nil {
			t.Errorf("nonce %q accepted", n)
		}
	}
}

// A proof is domain-separated from request signatures: its message has its
// own prefix, so a signature from the proof route is never a valid request
// signature.
func TestProofIsNotARequestSignature(t *testing.T) {
	nonce := NewNonce()
	if !strings.HasPrefix(string(ProofMessage("abc234defg", nonce)), "Yomi-Connect-Proof-v1\n") {
		t.Fatalf("message %q", ProofMessage("abc234defg", nonce))
	}
	if strings.HasPrefix(string(ProofMessage("abc234defg", nonce)), sigVersion) {
		t.Fatal("proof message shares the request prefix")
	}
}
