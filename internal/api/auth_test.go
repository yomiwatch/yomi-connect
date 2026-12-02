package api_test

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yomiwatch/yomi-connect-sdk-go/protocol"
	"github.com/yomiwatch/yomi-connect/internal/api"
)

func (e *env) signedLevel(t *testing.T, level string) *httptest.ResponseRecorder {
	t.Helper()
	c, priv := e.newServerKey(t)
	req := httptest.NewRequest("GET", "/v1/config", strings.NewReader(""))
	req.RemoteAddr = "203.0.113.7:4000"
	req.Header.Set("Authorization", protocol.SignRequest(priv, c.ID, "GET", "/v1/config", e.clock.Now(), nil))
	if level != "" {
		req.Header.Set("X-Yomi-Api-Level", level)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func TestSignedRejectsTooOld(t *testing.T) {
	defer api.SetMinServerAPILevel(3)()
	e := newEnv(t)
	for _, lvl := range []string{"2", "", "junk", "0", "-5"} {
		rec := e.signedLevel(t, lvl)
		if rec.Code != 426 || errorCode(rec) != protocol.CodeServerTooOld {
			t.Fatalf("level %q: %d %s", lvl, rec.Code, rec.Body)
		}
	}
	if rec := e.signedLevel(t, "3"); rec.Code != 200 {
		t.Fatalf("level 3: %d %s", rec.Code, rec.Body)
	}
	if rec := e.signedLevel(t, "4"); rec.Code != 200 {
		t.Fatalf("level 4: %d %s", rec.Code, rec.Body)
	}
}

func TestSignedMissingLevelIsOne(t *testing.T) {
	e := newEnv(t)
	for _, lvl := range []string{"", "junk", "1"} {
		if rec := e.signedLevel(t, lvl); rec.Code != 200 {
			t.Fatalf("level %q: %d %s", lvl, rec.Code, rec.Body)
		}
	}
}
