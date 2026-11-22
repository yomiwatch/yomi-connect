package dns

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
			if q.Get("type") != "TXT" || q.Get("name") != "_acme-challenge.a.s.yomi.watch" || q.Get("content") != "val ue" {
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
		w.Write([]byte(`{"success":false,"errors":[{"message":"kapot"}]}`))
	}))
	defer srv.Close()
	c := NewCloudflare("tok", "z1", srv.URL)
	err := c.SetA(context.Background(), "a", "10.0.0.1")
	if err == nil || !strings.Contains(err.Error(), "kapot") {
		t.Fatalf("err = %v", err)
	}
}
