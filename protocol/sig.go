package protocol

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// MaxClockSkew is het maximaal toegestane klokverschil.
const MaxClockSkew = 300 * time.Second

const authScheme = "Yomi-Sig "

func message(method, path string, ts int64, body []byte) []byte {
	sum := sha256.Sum256(body)
	return []byte(method + "\n" + path + "\n" + strconv.FormatInt(ts, 10) + "\n" + hex.EncodeToString(sum[:]))
}

// SignRequest geeft de waarde voor de Authorization-header.
func SignRequest(priv ed25519.PrivateKey, id, method, path string, ts time.Time, body []byte) string {
	sig := ed25519.Sign(priv, message(method, path, ts.Unix(), body))
	return fmt.Sprintf("%sid=%s,ts=%d,sig=%s", authScheme, id, ts.Unix(), base64.RawURLEncoding.EncodeToString(sig))
}

// ParseAuth leest een Authorization-headerwaarde.
func ParseAuth(header string) (id string, ts int64, sig []byte, err error) {
	rest, ok := strings.CutPrefix(header, authScheme)
	if !ok {
		return "", 0, nil, errors.New("onbekend autorisatieschema")
	}
	var gotID, gotTS, gotSig bool
	var tsStr, sigStr string
	for _, part := range strings.Split(rest, ",") {
		k, v, found := strings.Cut(strings.TrimSpace(part), "=")
		if !found {
			return "", 0, nil, errors.New("ongeldige autorisatieheader")
		}
		switch k {
		case "id":
			id, gotID = v, true
		case "ts":
			tsStr, gotTS = v, true
		case "sig":
			sigStr, gotSig = v, true
		}
	}
	if !gotID || !gotTS || !gotSig || id == "" {
		return "", 0, nil, errors.New("autorisatieheader onvolledig")
	}
	if ts, err = strconv.ParseInt(tsStr, 10, 64); err != nil {
		return "", 0, nil, errors.New("ongeldige tijdstempel")
	}
	if sig, err = base64.RawURLEncoding.DecodeString(sigStr); err != nil {
		return "", 0, nil, errors.New("ongeldige handtekening")
	}
	return id, ts, sig, nil
}

// VerifyRequest controleert klokverschil en handtekening.
func VerifyRequest(pub ed25519.PublicKey, method, path string, ts int64, body, sig []byte, now time.Time) error {
	diff := now.Unix() - ts
	if diff < 0 {
		diff = -diff
	}
	if diff > int64(MaxClockSkew/time.Second) {
		return errors.New("klokverschil te groot")
	}
	if len(pub) != ed25519.PublicKeySize || !ed25519.Verify(pub, message(method, path, ts, body), sig) {
		return errors.New("ongeldige handtekening")
	}
	return nil
}
