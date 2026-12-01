package api_test

import (
	"crypto/ed25519"
	"net/http"
	"testing"
	"time"

	"github.com/yomiwatch/yomi-connect/internal/ids"
	"github.com/yomiwatch/yomi-connect/internal/store"
)

var noRedirect = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (e *env) storedServer(t *testing.T, a store.Address) string {
	t.Helper()
	id := ids.NewServerID()
	if err := e.st.CreateServer(ctx, id, newKey(t).Public().(ed25519.PublicKey), e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetAddress(ctx, id, a); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestKnownOrigin(t *testing.T) {
	e := newEnv(t)
	lan := e.storedServer(t, store.Address{LANIP: "192.168.2.6", Port: 8098, LANRecordSet: true})
	public := e.storedServer(t, store.Address{LANIP: "192.168.2.7", Port: 8098, PublicIP: "203.0.113.7", PublicPort: 443, PublicVerifiedAt: time.Now()})
	pending := e.storedServer(t, store.Address{LANIP: "192.168.2.8", Port: 8098, PublicIP: "203.0.113.8", PublicPort: 9443})
	// Servers without a LAN (on a VPS): only the verified public address.
	vps := e.storedServer(t, store.Address{Port: 8443, PublicIP: "203.0.113.10", PublicPort: 8443, PublicVerifiedAt: time.Now()})
	vps443 := e.storedServer(t, store.Address{Port: 443, PublicIP: "203.0.113.11", PublicPort: 443, PublicVerifiedAt: time.Now()})
	vpsPending := e.storedServer(t, store.Address{Port: 8443, PublicIP: "203.0.113.12", PublicPort: 8443})
	verified := store.Address{CustomVerifiedAt: time.Now(), CustomCheckedAt: time.Now(), CustomCheck: "ok"}
	withURL := func(u string) store.Address { a := verified; a.CustomURL = u; return a }
	custom := e.storedServer(t, withURL("https://media.example"))
	e.storedServer(t, withURL("https://port.example:443"))
	e.storedServer(t, store.Address{CustomURL: "https://unverified.example"})
	blocked := e.storedServer(t, store.Address{LANIP: "192.168.2.9", Port: 8098})
	if err := e.svc.Block(ctx, blocked, "abuse"); err != nil {
		t.Fatal(err)
	}
	blockedURL := e.storedServer(t, withURL("https://blocked.example"))
	if err := e.svc.Block(ctx, blockedURL, "abuse"); err != nil {
		t.Fatal(err)
	}
	for origin, want := range map[string]bool{
		"https://" + lan + "." + zone + ":8098":        true,
		"https://lan." + lan + "." + zone + ":8098":    false,
		"https://" + lan + "." + zone + ":8099":        false,
		"https://" + lan + "." + zone:                  false,
		"http://" + lan + "." + zone + ":8098":         false,
		"https://" + public + "." + zone:               true, // internet on, verified, port 443
		"https://" + public + "." + zone + ":8098":     true, // its LAN port
		"https://" + pending + "." + zone + ":8098":    true, // not verified: still on the LAN
		"https://" + pending + "." + zone + ":9443":    false,
		"https://" + vps + "." + zone + ":8443":        true,
		"https://lan." + vps + "." + zone + ":8443":    false,
		"https://" + vps443 + "." + zone:               true,
		"https://" + vpsPending + "." + zone + ":8443": false, // not verified: the name does not exist
		"https://media.example":                        true,
		"https://media.example:8443":                   false,
		"https://" + custom + "." + zone:               false, // custom URL servers have no name of their own
		"https://port.example":                         true,
		"https://port.example:443":                     true,
		"https://unverified.example":                   false, // no proof from the URL yet
		"https://" + blocked + "." + zone + ":8098":    false,
		"https://blocked.example":                      false,
		"https://zzzzzzzzzz." + zone + ":8098":         false, // unknown id
		"https://other.example":                        false,
		"https://" + zone:                              false,
		"":                                             false,
	} {
		if got := e.svc.KnownOrigin(ctx, origin); got != want {
			t.Errorf("KnownOrigin(%q) = %v, want %v", origin, got, want)
		}
	}
}

// The API mounts the pages; unknown routes still get the JSON 404.
func TestPagesMounted(t *testing.T) {
	e := newEnv(t)
	for path, want := range map[string]int{
		"/":                302,
		"/go":              200,
		"/p/K7MQ2F":        200,
		"/remember":        400,
		"/static/yomi.css": 200,
		"/p/":              404,
		"/go/":             301,
		"/nope":            404,
	} {
		resp, err := noRedirect.Get(e.srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("GET %s = %d, want %d", path, resp.StatusCode, want)
		}
		if ct := resp.Header.Get("Content-Type"); path != "/nope" && path != "/" && path != "/go/" && path != "/static/yomi.css" && ct != "text/html; charset=utf-8" {
			t.Errorf("GET %s Content-Type %q", path, ct)
		}
		if path == "/nope" && resp.Header.Get("Content-Type") != "application/json" {
			t.Errorf("GET /nope Content-Type %q", resp.Header.Get("Content-Type"))
		}
	}
}

// /remember allows 60 requests per minute per IP.
func TestRememberRateLimit(t *testing.T) {
	e := newEnv(t)
	id := e.storedServer(t, store.Address{LANIP: "192.168.2.6", Port: 8098})
	origin := "https://" + id + "." + zone + ":8098"
	path := "/remember?server=" + origin + "&back=" + origin + "/profiles"
	for i := range 61 {
		resp, err := noRedirect.Get(e.srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		want := 200
		if i == 60 {
			want = 429
		}
		if resp.StatusCode != want {
			t.Fatalf("request %d: %d, want %d", i+1, resp.StatusCode, want)
		}
	}
}
