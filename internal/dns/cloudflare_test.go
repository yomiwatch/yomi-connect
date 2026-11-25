package dns

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCloudflareSetACreates(t *testing.T) {
	var gotBody map[string]any
	var gotMethod string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("auth header = %q", r.Header.Get("Authorization"))
		}
		if r.Method == http.MethodGet {
			if r.URL.Path != "/zones/z1/dns_records" || r.URL.Query().Get("type") != "A" || r.URL.Query().Get("name") != "a.s.yomi.watch" {
				t.Errorf("bad GET %s", r.URL.String())
			}
			w.Write([]byte(`{"success":true,"result":[]}`))
			return
		}
		gotMethod = r.Method
		if r.URL.Path != "/zones/z1/dns_records" {
			t.Errorf("path = %s", r.URL.Path)
		}
		json.NewDecoder(r.Body).Decode(&gotBody)
		w.Write([]byte(`{"success":true,"result":{"id":"n1"}}`))
	}))
	defer srv.Close()
	c := NewCloudflare("tok", "z1", srv.URL)
	if err := c.SetA(context.Background(), "a.s.yomi.watch", "192.168.1.5"); err != nil {
		t.Fatal(err)
	}
	if gotMethod != "POST" {
		t.Fatalf("method = %s", gotMethod)
	}
	if gotBody["type"] != "A" || gotBody["name"] != "a.s.yomi.watch" || gotBody["content"] != "192.168.1.5" || gotBody["ttl"] != float64(60) || gotBody["proxied"] != false {
		t.Fatalf("body = %v", gotBody)
	}
}

func TestCloudflareSetAUpdates(t *testing.T) {
	var gotMethod, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Write([]byte(`{"success":true,"result":[{"id":"rec9","type":"A","name":"a.s.yomi.watch","content":"10.0.0.1"}]}`))
			return
		}
		gotMethod, gotPath = r.Method, r.URL.Path
		w.Write([]byte(`{"success":true,"result":{"id":"rec9"}}`))
	}))
	defer srv.Close()
	c := NewCloudflare("tok", "z1", srv.URL)
	if err := c.SetA(context.Background(), "a.s.yomi.watch", "10.0.0.2"); err != nil {
		t.Fatal(err)
	}
	if gotMethod != "PUT" || gotPath != "/zones/z1/dns_records/rec9" {
		t.Fatalf("%s %s", gotMethod, gotPath)
	}
}

func TestCloudflareTXTAddDelete(t *testing.T) {
	var posted map[string]any
	var deleted string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			json.NewDecoder(r.Body).Decode(&posted)
			w.Write([]byte(`{"success":true,"result":{"id":"t1"}}`))
		case http.MethodGet:
			q := r.URL.Query()
			if q.Get("type") != "TXT" || q.Get("name") != "_acme-challenge.a.s.yomi.watch" {
				t.Errorf("bad GET %s", r.URL.String())
			}
			if posted == nil { // SetTXT first checks what is already there
				w.Write([]byte(`{"success":true,"result":[]}`))
				return
			}
			if q.Get("content") != "val ue" {
				t.Errorf("bad GET %s", r.URL.String())
			}
			w.Write([]byte(`{"success":true,"result":[{"id":"t1","type":"TXT","name":"x","content":"val ue"}]}`))
		case http.MethodDelete:
			deleted = r.URL.Path
			w.Write([]byte(`{"success":true,"result":{"id":"t1"}}`))
		}
	}))
	defer srv.Close()
	c := NewCloudflare("tok", "z1", srv.URL)
	ctx := context.Background()
	if err := c.SetTXT(ctx, "_acme-challenge.a.s.yomi.watch", "val ue"); err != nil {
		t.Fatal(err)
	}
	if posted["type"] != "TXT" || posted["content"] != "val ue" || posted["ttl"] != float64(60) {
		t.Fatalf("posted = %v", posted)
	}
	if err := c.DeleteTXT(ctx, "_acme-challenge.a.s.yomi.watch", "val ue"); err != nil {
		t.Fatal(err)
	}
	if deleted != "/zones/z1/dns_records/t1" {
		t.Fatalf("deleted = %q", deleted)
	}
}

func TestCloudflareErrorSurfaces(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		w.Write([]byte(`{"success":false,"errors":[{"message":"broken"}]}`))
	}))
	defer srv.Close()
	c := NewCloudflare("tok", "z1", srv.URL)
	err := c.SetA(context.Background(), "a", "10.0.0.1")
	if err == nil || !strings.Contains(err.Error(), "broken") {
		t.Fatalf("err = %v", err)
	}
}

// fakeTXT is a fake API with fixed existing TXT records; it counts POSTs.
func fakeTXT(t *testing.T, existing string, posts *int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			if q := r.URL.Query(); q.Get("type") != "TXT" || q.Get("name") != "n.s.yomi.watch" {
				t.Errorf("bad GET %s", r.URL.String())
			}
			w.Write([]byte(`{"success":true,"result":[` + existing + `]}`))
		case http.MethodPost:
			*posts++
			w.Write([]byte(`{"success":true,"result":{"id":"new"}}`))
		default:
			t.Errorf("unexpected %s", r.Method)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestCloudflareSetTXTIdempotent(t *testing.T) {
	posts := 0
	srv := fakeTXT(t, `{"id":"t1","type":"TXT","name":"n.s.yomi.watch","content":"one"}`, &posts)
	c := NewCloudflare("tok", "z1", srv.URL)
	if err := c.SetTXT(context.Background(), "n.s.yomi.watch", "one"); err != nil {
		t.Fatal(err)
	}
	if posts != 0 {
		t.Fatalf("created twice: %d POSTs", posts)
	}
	// Cloudflare may return TXT content wrapped in quotes.
	srv = fakeTXT(t, `{"id":"t1","type":"TXT","name":"n.s.yomi.watch","content":"\"two\""}`, &posts)
	c = NewCloudflare("tok", "z1", srv.URL)
	if err := c.SetTXT(context.Background(), "n.s.yomi.watch", "two"); err != nil || posts != 0 {
		t.Fatalf("err %v, posts %d", err, posts)
	}
}

func TestCloudflareSetTXTMax(t *testing.T) {
	posts := 0
	var recs []string
	for _, v := range []string{"a", "b", "c", "d"} {
		recs = append(recs, `{"id":"`+v+`","type":"TXT","name":"n.s.yomi.watch","content":"`+v+`"}`)
	}
	srv := fakeTXT(t, strings.Join(recs, ","), &posts)
	c := NewCloudflare("tok", "z1", srv.URL)
	if err := c.SetTXT(context.Background(), "n.s.yomi.watch", "e"); !errors.Is(err, ErrTooManyTXT) {
		t.Fatalf("fifth value: %v", err)
	}
	if err := c.SetTXT(context.Background(), "n.s.yomi.watch", "d"); err != nil {
		t.Fatalf("existing value: %v", err)
	}
	if posts != 0 {
		t.Fatalf("%d POSTs", posts)
	}
}

func TestCloudflareSetARemovesExtras(t *testing.T) {
	var put string
	var deleted []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.Write([]byte(`{"success":true,"result":[` +
				`{"id":"r1","type":"A","name":"a.s.yomi.watch","content":"10.0.0.1"},` +
				`{"id":"r2","type":"A","name":"a.s.yomi.watch","content":"10.0.0.2"},` +
				`{"id":"r3","type":"A","name":"a.s.yomi.watch","content":"10.0.0.3"}]}`))
		case http.MethodPut:
			put = r.URL.Path
			w.Write([]byte(`{"success":true,"result":{"id":"r1"}}`))
		case http.MethodDelete:
			deleted = append(deleted, r.URL.Path)
			w.Write([]byte(`{"success":true,"result":{"id":"x"}}`))
		default:
			t.Errorf("unexpected %s", r.Method)
		}
	}))
	defer srv.Close()
	c := NewCloudflare("tok", "z1", srv.URL)
	if err := c.SetA(context.Background(), "a.s.yomi.watch", "10.0.0.9"); err != nil {
		t.Fatal(err)
	}
	if put != "/zones/z1/dns_records/r1" {
		t.Fatalf("PUT %q", put)
	}
	if !reflect.DeepEqual(deleted, []string{"/zones/z1/dns_records/r2", "/zones/z1/dns_records/r3"}) {
		t.Fatalf("DELETE %v", deleted)
	}
}

// cfState is a stateful fake Cloudflare API. GETs are slow, which widens the
// window for lost updates if the provider did not serialise its calls.
type cfState struct {
	mu   sync.Mutex
	recs []cfRecord
	next int
}

func (s *cfState) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		time.Sleep(5 * time.Millisecond)
		s.mu.Lock()
		defer s.mu.Unlock()
		q := r.URL.Query()
		out := []cfRecord{}
		for _, rec := range s.recs {
			if rec.Type == q.Get("type") && rec.Name == q.Get("name") && (q.Get("content") == "" || rec.Content == q.Get("content")) {
				out = append(out, rec)
			}
		}
		b, _ := json.Marshal(out)
		w.Write([]byte(`{"success":true,"result":` + string(b) + `}`))
	case http.MethodPost:
		s.mu.Lock()
		defer s.mu.Unlock()
		var rec cfRecord
		json.NewDecoder(r.Body).Decode(&rec)
		s.next++
		rec.ID = "r" + strconv.Itoa(s.next)
		s.recs = append(s.recs, rec)
		w.Write([]byte(`{"success":true,"result":{"id":"` + rec.ID + `"}}`))
	case http.MethodPut:
		s.mu.Lock()
		defer s.mu.Unlock()
		id := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
		var rec cfRecord
		json.NewDecoder(r.Body).Decode(&rec)
		rec.ID = id
		for i := range s.recs {
			if s.recs[i].ID == id {
				s.recs[i] = rec
			}
		}
		w.Write([]byte(`{"success":true,"result":{"id":"` + id + `"}}`))
	case http.MethodDelete:
		s.mu.Lock()
		defer s.mu.Unlock()
		id := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
		s.recs = slices.DeleteFunc(s.recs, func(rec cfRecord) bool { return rec.ID == id })
		w.Write([]byte(`{"success":true,"result":{"id":"` + id + `"}}`))
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *cfState) count(typ, name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.recs {
		if r.Type == typ && r.Name == name {
			n++
		}
	}
	return n
}

func TestCloudflareConcurrentSetTXTRespectsMax(t *testing.T) {
	state := &cfState{}
	srv := httptest.NewServer(state)
	defer srv.Close()
	c := NewCloudflare("tok", "z1", srv.URL)
	var wg sync.WaitGroup
	var mu sync.Mutex
	tooMany := 0
	for i := 0; i < 8; i++ {
		wg.Go(func() {
			err := c.SetTXT(context.Background(), "n.s.yomi.watch", "v"+strconv.Itoa(i))
			if errors.Is(err, ErrTooManyTXT) {
				mu.Lock()
				tooMany++
				mu.Unlock()
			} else if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := state.count("TXT", "n.s.yomi.watch"); n != MaxTXT || tooMany != 8-MaxTXT {
		t.Fatalf("%d TXT records, %d refused", n, tooMany)
	}
}

func TestCloudflareConcurrentSetAKeepsOne(t *testing.T) {
	state := &cfState{}
	srv := httptest.NewServer(state)
	defer srv.Close()
	c := NewCloudflare("tok", "z1", srv.URL)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Go(func() {
			if err := c.SetA(context.Background(), "a.s.yomi.watch", "10.0.0."+strconv.Itoa(i+1)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := state.count("A", "a.s.yomi.watch"); n != 1 {
		t.Fatalf("%d A records", n)
	}
}

func TestCloudflareDeleteAAndClearTXT(t *testing.T) {
	state := &cfState{}
	srv := httptest.NewServer(state)
	defer srv.Close()
	c := NewCloudflare("tok", "z1", srv.URL)
	ctx := context.Background()
	c.SetA(ctx, "a.s.yomi.watch", "10.0.0.1")
	c.SetTXT(ctx, "_acme-challenge.a.s.yomi.watch", "one")
	c.SetTXT(ctx, "_acme-challenge.a.s.yomi.watch", "two")
	if err := c.DeleteA(ctx, "a.s.yomi.watch"); err != nil {
		t.Fatal(err)
	}
	if err := c.ClearTXT(ctx, "_acme-challenge.a.s.yomi.watch"); err != nil {
		t.Fatal(err)
	}
	if n := len(state.recs); n != 0 {
		t.Fatalf("%d records left", n)
	}
	if err := c.DeleteA(ctx, "a.s.yomi.watch"); err != nil {
		t.Fatalf("absent: %v", err)
	}
}
