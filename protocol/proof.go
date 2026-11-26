package protocol

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
)

// ProofPath is the route on the server's TV port that proves to Connect
// that the public endpoint is this Yomi server: GET ProofPath?nonce=<nonce>
// answers ProofResponse, with SignProof over the server id and the nonce.
// Connect asks it before it points <id>.<zone> at a public address.
const ProofPath = "/api/v1/connect-proof"

// proofVersion separates proof signatures from request signatures
// (sigVersion), so the proof route is never a signing oracle for requests.
const proofVersion = "Yomi-Connect-Proof-v1"

// ProofResponse is the answer of the proof route: Signature is base64url
// (unpadded) Ed25519 over ProofMessage, with the key the server registered.
type ProofResponse struct {
	Signature string `json:"signature"`
}

// ProofMessage is the signed string:
//
//	Yomi-Connect-Proof-v1\n<id>\n<nonce>
func ProofMessage(id, nonce string) []byte {
	return []byte(proofVersion + "\n" + id + "\n" + nonce)
}

// ValidNonce accepts MinNonceLen–MaxNonceLen base64url characters (the
// nonces of signed requests and of the proof route).
func ValidNonce(s string) bool { return validNonce(s) }

// SignProof signs the proof for server id and Connect's nonce. It refuses a
// nonce that is not ValidNonce.
func SignProof(priv ed25519.PrivateKey, id, nonce string) (string, error) {
	if !validNonce(nonce) {
		return "", errors.New("invalid nonce")
	}
	return base64.RawURLEncoding.EncodeToString(ed25519.Sign(priv, ProofMessage(id, nonce))), nil
}

// VerifyProof reports whether sig is SignProof's answer for id and nonce
// with the key pub.
func VerifyProof(pub ed25519.PublicKey, id, nonce, sig string) bool {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(sig)
	if err != nil || len(pub) != ed25519.PublicKeySize || !validNonce(nonce) {
		return false
	}
	return ed25519.Verify(pub, ProofMessage(id, nonce), raw)
}
