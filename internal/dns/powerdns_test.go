package dns

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

const (
	pdnsKey    = "secret-key"
	pdnsServer = "localhost"
	pdnsZone   = "s.yomi.watch."
)

type pdnsRecord struct {
	Content  string `json:"content"`
	Disabled bool   `json:"disabled"`
}

type pdnsRRSet struct {
	Name       string       `json:"name"`
	Type       string       `json:"type"`
	TTL        int          `json:"ttl,omitempty"`
	ChangeType string       `json:"changetype,omitempty"`
	Records    []pdnsRecord `json:"records"`
}

// fakePDNS is an in-memory PowerDNS API for one zone. It validates the
// request shape and keeps rrsets keyed by "name type".
type fakePDNS struct {
	t       *testing.T
	mu      sync.Mutex
	rrsets  map[string]pdnsRRSet
	patches [][]pdnsRRSet
	failGet bool
	// notifies counts PUT .../notify; failNotify makes them fail.
	notifies   int
	failNotify bool
}

func newFakePDNS(t *testing.T) (*fakePDNS, *httptest.Server) {
	t.Helper()
	f := &fakePDNS{t: t, rrsets: map[string]pdnsRRSet{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakePDNS) put(name, typ string, contents ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rs := pdnsRRSet{Name: name, Type: typ, TTL: 60}
	for _, c := range contents {
		rs.Records = append(rs.Records, pdnsRecord{Content: c})
	}
	f.rrsets[name+" "+typ] = rs
}

func (f *fakePDNS) contents(name, typ string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.rrsets[name+" "+typ].Records {
		out = append(out, r.Content)
	}
	return out
}

func pdnsError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func (f *fakePDNS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	t := f.t
	// A wrong key is answered like PowerDNS does; every other test then
	// fails, so the header is checked implicitly.
	if r.Header.Get("X-API-Key") != pdnsKey {
		pdnsError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	zonePath := "/api/v1/servers/" + pdnsServer + "/zones/" + pdnsZone
	if r.URL.Path == zonePath+"/notify" {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Method != http.MethodPut {
			t.Errorf("notify method %s", r.Method)
		}
		f.notifies++
		if f.failNotify {
			pdnsError(w, http.StatusUnprocessableEntity, "Domain is not primary")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"result":"Notification queued"}`))
		return
	}
	if r.URL.Path != zonePath {
		t.Errorf("path = %q", r.URL.Path)
		pdnsError(w, http.StatusNotFound, "Not Found")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.Method {
	case http.MethodGet:
		if f.failGet {
			pdnsError(w, http.StatusInternalServerError, "backend exploded")
			return
		}
		q := r.URL.Query()
		var out []pdnsRRSet
		for _, rs := range f.rrsets {
			if n := q.Get("rrset_name"); n != "" && n != rs.Name {
				continue
			}
			if typ := q.Get("rrset_type"); typ != "" && typ != rs.Type {
				continue
			}
			out = append(out, rs)
		}
		// Also return an unrelated rrset, as an older PowerDNS that ignores
		// the filter would.
		out = append(out, pdnsRRSet{Name: pdnsZone, Type: "SOA", TTL: 3600, Records: []pdnsRecord{{Content: "ns1.yomi.watch. hostmaster.yomi.watch. 1 10800 3600 604800 3600"}}})
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"name": pdnsZone, "kind": "Master", "rrsets": out})
	case http.MethodPatch:
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("Content-Type = %q", ct)
		}
		var body struct {
			RRSets []pdnsRRSet `json:"rrsets"`
		}
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil {
			t.Errorf("PATCH body: %v", err)
			pdnsError(w, http.StatusBadRequest, err.Error())
			return
		}
		f.patches = append(f.patches, body.RRSets)
		for _, rs := range body.RRSets {
			if !strings.HasSuffix(rs.Name, "."+pdnsZone) {
				t.Errorf("name %q not fully qualified in zone", rs.Name)
			}
			switch rs.ChangeType {
			case "REPLACE":
				if rs.TTL != 60 {
					t.Errorf("ttl = %d", rs.TTL)
				}
				if len(rs.Records) == 0 {
					t.Errorf("REPLACE with no records for %s", rs.Name)
				}
				for _, rec := range rs.Records {
					if rs.Type == "TXT" && !(strings.HasPrefix(rec.Content, `"`) && strings.HasSuffix(rec.Content, `"`)) {
						pdnsError(w, http.StatusUnprocessableEntity, "Parsing record content: unquoted TXT")
						return
					}
				}
				f.rrsets[rs.Name+" "+rs.Type] = pdnsRRSet{Name: rs.Name, Type: rs.Type, TTL: rs.TTL, Records: rs.Records}
			case "DELETE":
				delete(f.rrsets, rs.Name+" "+rs.Type)
			default:
				t.Errorf("changetype = %q", rs.ChangeType)
			}
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		t.Errorf("unexpected method %s", r.Method)
		pdnsError(w, http.StatusMethodNotAllowed, "Method Not Allowed")
	}
}

func newTestPowerDNS(srvURL string) *PowerDNS {
	return NewPowerDNS(srvURL, pdnsKey, pdnsServer, "s.yomi.watch")
}

func TestPowerDNSNotifiesAfterTXTChange(t *testing.T) {
	f, srv := newFakePDNS(t)
	p := newTestPowerDNS(srv.URL)
	ctx := context.Background()
	steps := []struct {
		do   func() error
		want int
	}{
		{func() error { return p.SetTXT(ctx, txtName, "one") }, 1},
		{func() error { return p.SetTXT(ctx, txtName, "one") }, 1}, // no change, no notify
		{func() error { return p.SetTXT(ctx, txtName, "two") }, 2},
		{func() error { return p.DeleteTXT(ctx, txtName, "one") }, 3},
		{func() error { return p.DeleteTXT(ctx, txtName, "gone") }, 3},
		{func() error { return p.DeleteTXT(ctx, txtName, "two") }, 4},
	}
	for i, s := range steps {
		if err := s.do(); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		if f.notifies != s.want {
			t.Fatalf("step %d: %d notifies, want %d", i, f.notifies, s.want)
		}
	}
}

func TestPowerDNSNotifyFailureIsLoggedNotFatal(t *testing.T) {
	f, srv := newFakePDNS(t)
	f.failNotify = true
	var logs bytes.Buffer
	p := newTestPowerDNS(srv.URL)
	p.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	if err := p.SetTXT(context.Background(), txtName, "one"); err != nil {
		t.Fatalf("notify failure must not fail SetTXT: %v", err)
	}
	if f.notifies != 1 || !strings.Contains(logs.String(), "Domain is not primary") || !strings.Contains(logs.String(), "level=WARN") {
		t.Fatalf("notifies %d, logs %q", f.notifies, logs.String())
	}
	if strings.Contains(logs.String(), pdnsKey) {
		t.Fatal("API key logged")
	}
}

func TestPowerDNSRefusesRedirects(t *testing.T) {
	var leaked atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != "" {
			leaked.Store(true)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(other.Close)
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redir.Close)
	p := newTestPowerDNS(redir.URL)
	err := p.SetA(context.Background(), aName, "10.0.0.1")
	if err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("err = %v", err)
	}
	if leaked.Load() {
		t.Fatal("X-API-Key was sent to the redirect target")
	}
}

const (
	aName   = "abc.s.yomi.watch"
	aFQDN   = "abc.s.yomi.watch."
	txtName = "_acme-challenge.abc.s.yomi.watch"
	txtFQDN = "_acme-challenge.abc.s.yomi.watch."
)

func TestPowerDNSSetACreates(t *testing.T) {
	f, srv := newFakePDNS(t)
	p := newTestPowerDNS(srv.URL)
	if err := p.SetA(context.Background(), aName, "192.168.1.5"); err != nil {
		t.Fatal(err)
	}
	if got := f.contents(aFQDN, "A"); !reflect.DeepEqual(got, []string{"192.168.1.5"}) {
		t.Fatalf("A = %v", got)
	}
	if len(f.patches) != 1 || f.patches[0][0].ChangeType != "REPLACE" || f.patches[0][0].Type != "A" {
		t.Fatalf("patches = %+v", f.patches)
	}
}

func TestPowerDNSSetAReplaces(t *testing.T) {
	f, srv := newFakePDNS(t)
	f.put(aFQDN, "A", "10.0.0.1", "10.0.0.2")
	p := newTestPowerDNS(srv.URL)
	if err := p.SetA(context.Background(), aName, "10.0.0.9"); err != nil {
		t.Fatal(err)
	}
	if got := f.contents(aFQDN, "A"); !reflect.DeepEqual(got, []string{"10.0.0.9"}) {
		t.Fatalf("A = %v", got)
	}
}

func TestPowerDNSAcceptsFQDNInput(t *testing.T) {
	f, srv := newFakePDNS(t)
	p := NewPowerDNS(srv.URL+"/", pdnsKey, pdnsServer, pdnsZone)
	if err := p.SetA(context.Background(), aFQDN, "10.0.0.3"); err != nil {
		t.Fatal(err)
	}
	if got := f.contents(aFQDN, "A"); !reflect.DeepEqual(got, []string{"10.0.0.3"}) {
		t.Fatalf("A = %v", got)
	}
}

func TestPowerDNSTXTAddDedupeDelete(t *testing.T) {
	f, srv := newFakePDNS(t)
	p := newTestPowerDNS(srv.URL)
	ctx := context.Background()
	if err := p.SetTXT(ctx, txtName, "one"); err != nil {
		t.Fatal(err)
	}
	if err := p.SetTXT(ctx, txtName, "two"); err != nil {
		t.Fatal(err)
	}
	if got := f.contents(txtFQDN, "TXT"); !reflect.DeepEqual(got, []string{`"one"`, `"two"`}) {
		t.Fatalf("TXT = %v", got)
	}
	n := len(f.patches)
	if err := p.SetTXT(ctx, txtName, "one"); err != nil {
		t.Fatal(err)
	}
	if len(f.patches) != n {
		t.Fatal("existing value was written again")
	}
	if err := p.DeleteTXT(ctx, txtName, "one"); err != nil {
		t.Fatal(err)
	}
	if got := f.contents(txtFQDN, "TXT"); !reflect.DeepEqual(got, []string{`"two"`}) {
		t.Fatalf("TXT after delete one = %v", got)
	}
	if err := p.DeleteTXT(ctx, txtName, "two"); err != nil {
		t.Fatal(err)
	}
	last := f.patches[len(f.patches)-1]
	if len(last) != 1 || last[0].ChangeType != "DELETE" || last[0].Name != txtFQDN || last[0].Type != "TXT" {
		t.Fatalf("last patch = %+v", last)
	}
	if got := f.contents(txtFQDN, "TXT"); got != nil {
		t.Fatalf("TXT after delete last = %v", got)
	}
}

func TestPowerDNSDeleteTXTAbsentIsNoop(t *testing.T) {
	f, srv := newFakePDNS(t)
	f.put(txtFQDN, "TXT", `"keep"`)
	p := newTestPowerDNS(srv.URL)
	ctx := context.Background()
	if err := p.DeleteTXT(ctx, txtName, "gone"); err != nil {
		t.Fatal(err)
	}
	if err := p.DeleteTXT(ctx, "_acme-challenge.other.s.yomi.watch", "gone"); err != nil {
		t.Fatal(err)
	}
	if len(f.patches) != 0 {
		t.Fatalf("patches = %+v", f.patches)
	}
	if got := f.contents(txtFQDN, "TXT"); !reflect.DeepEqual(got, []string{`"keep"`}) {
		t.Fatalf("TXT = %v", got)
	}
}

func TestPowerDNSSetTXTMax(t *testing.T) {
	f, srv := newFakePDNS(t)
	f.put(txtFQDN, "TXT", `"a"`, `"b"`, `"c"`, `"d"`)
	p := newTestPowerDNS(srv.URL)
	ctx := context.Background()
	if err := p.SetTXT(ctx, txtName, "e"); !errors.Is(err, ErrTooManyTXT) {
		t.Fatalf("fifth value: %v", err)
	}
	if err := p.SetTXT(ctx, txtName, "d"); err != nil {
		t.Fatalf("existing value: %v", err)
	}
	if len(f.patches) != 0 {
		t.Fatalf("patches = %+v", f.patches)
	}
}

func TestPowerDNSTXTQuoting(t *testing.T) {
	f, srv := newFakePDNS(t)
	// Content as PowerDNS may store it: split into character-strings.
	f.put(txtFQDN, "TXT", `"ab" "cd"`, `"say \"hi\" \\o/"`)
	p := newTestPowerDNS(srv.URL)
	ctx := context.Background()
	if err := p.SetTXT(ctx, txtName, "abcd"); err != nil {
		t.Fatal(err)
	}
	if len(f.patches) != 0 {
		t.Fatal("split value not recognised as existing")
	}
	if err := p.SetTXT(ctx, txtName, `x"y\z`); err != nil {
		t.Fatal(err)
	}
	got := f.contents(txtFQDN, "TXT")
	if !slices.Contains(got, `"x\"y\\z"`) || len(got) != 3 {
		t.Fatalf("TXT = %v", got)
	}
	if err := p.DeleteTXT(ctx, txtName, `say "hi" \o/`); err != nil {
		t.Fatal(err)
	}
	if got := f.contents(txtFQDN, "TXT"); len(got) != 2 || slices.Contains(got, `"say \"hi\" \\o/"`) {
		t.Fatalf("TXT = %v", got)
	}
}

func TestPowerDNSErrorSurfaces(t *testing.T) {
	f, srv := newFakePDNS(t)
	f.failGet = true
	p := newTestPowerDNS(srv.URL)
	err := p.SetTXT(context.Background(), txtName, "v")
	if err == nil || !strings.Contains(err.Error(), "backend exploded") || !strings.Contains(err.Error(), "500") {
		t.Fatalf("err = %v", err)
	}
	// Errors on the write path carry the status and message too.
	bad := NewPowerDNS(srv.URL, "wrong", pdnsServer, "s.yomi.watch")
	err = bad.SetA(context.Background(), aName, "10.0.0.1")
	if err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "Unauthorized") {
		t.Fatalf("err = %v", err)
	}
}

func TestPowerDNSConcurrentSetTXT(t *testing.T) {
	f, srv := newFakePDNS(t)
	p := newTestPowerDNS(srv.URL)
	var wg sync.WaitGroup
	for _, v := range []string{"a", "b", "c", "d"} {
		wg.Go(func() {
			if err := p.SetTXT(context.Background(), txtName, v); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got := f.contents(txtFQDN, "TXT"); len(got) != 4 {
		t.Fatalf("TXT = %v (lost update)", got)
	}
}

func TestPowerDNSDeleteA(t *testing.T) {
	f, srv := newFakePDNS(t)
	f.put(aFQDN, "A", "10.0.0.1")
	p := newTestPowerDNS(srv.URL)
	if err := p.DeleteA(context.Background(), aName); err != nil {
		t.Fatal(err)
	}
	if got := f.contents(aFQDN, "A"); got != nil {
		t.Fatalf("A = %v", got)
	}
	last := f.patches[len(f.patches)-1]
	if len(last) != 1 || last[0].ChangeType != "DELETE" || last[0].Name != aFQDN || last[0].Type != "A" {
		t.Fatalf("last patch = %+v", last)
	}
	// Absent: no change.
	if err := p.DeleteA(context.Background(), aName); err != nil {
		t.Fatal(err)
	}
	if len(f.patches) != 1 {
		t.Fatalf("patches = %d", len(f.patches))
	}
}

func TestPowerDNSClearTXT(t *testing.T) {
	f, srv := newFakePDNS(t)
	f.put(txtFQDN, "TXT", `"a"`, `"b"`)
	p := newTestPowerDNS(srv.URL)
	ctx := context.Background()
	if err := p.ClearTXT(ctx, txtName); err != nil {
		t.Fatal(err)
	}
	if got := f.contents(txtFQDN, "TXT"); got != nil {
		t.Fatalf("TXT = %v", got)
	}
	if f.notifies != 1 {
		t.Fatalf("notifies = %d", f.notifies)
	}
	// Absent: no change, no notify.
	if err := p.ClearTXT(ctx, txtName); err != nil {
		t.Fatal(err)
	}
	if len(f.patches) != 1 || f.notifies != 1 {
		t.Fatalf("patches %d, notifies %d", len(f.patches), f.notifies)
	}
}

func TestUnquoteTXTDecimalEscapes(t *testing.T) {
	for in, want := range map[string]string{
		`"a\065b"`:  "aAb",
		`"\255"`:    "\xff",
		`"\256"`:    "256", // out of range: not an escape
		`"\1x9"`:    "1x9", // not three digits
		`"\12"`:     "12",  // too short before the quote
		`"\12x"`:    "12x",
		`"ab\"cd"`:  `ab"cd`,
		`"x" "\0"`:  "x0",
		`unquoted`:  "unquoted",
		`"\000end"`: "\x00end",
	} {
		if got := unquoteTXT(in); got != want {
			t.Errorf("unquoteTXT(%s) = %q, want %q", in, got, want)
		}
	}
}
