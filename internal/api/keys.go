package api

import (
	"crypto/ecdh"
	"crypto/rand"
	"math/big"
)

var (
	p25519 = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 255), big.NewInt(19))
	// probe is a fixed X25519 key; its clamped scalar is a multiple of 8,
	// so it maps every point of order 1, 2, 4 or 8 to the identity.
	probe = mustX25519Key()
)

func mustX25519Key() *ecdh.PrivateKey {
	k, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	return k
}

// smallOrderKey reports whether an Ed25519 public key encodes a point of
// small order (1, 2, 4 or 8), in any encoding (sign bit or non-canonical
// y). Such a "weak" key lets anyone forge signatures for some messages
// under lax verifiers. The point is mapped to its Montgomery u-coordinate,
// u = (1+y)/(1-y); X25519 with a clamped scalar returns all zeros exactly
// for small-order u, which crypto/ecdh reports as an error.
func smallOrderKey(pub []byte) bool {
	if len(pub) != 32 {
		return true
	}
	be := make([]byte, 32)
	for i := range pub {
		be[31-i] = pub[i]
	}
	be[0] &= 0x7f // drop the sign bit of x
	y := new(big.Int).SetBytes(be)
	y.Mod(y, p25519)
	one := big.NewInt(1)
	den := new(big.Int).Sub(one, y)
	den.Mod(den, p25519)
	if den.Sign() == 0 {
		return true // y = 1: the identity
	}
	u := new(big.Int).Add(one, y)
	u.Mul(u, den.ModInverse(den, p25519))
	u.Mod(u, p25519)
	ube := u.FillBytes(make([]byte, 32))
	ule := make([]byte, 32)
	for i := range ube {
		ule[31-i] = ube[i]
	}
	pk, err := ecdh.X25519().NewPublicKey(ule)
	if err != nil {
		return true
	}
	_, err = probe.ECDH(pk)
	return err != nil
}
