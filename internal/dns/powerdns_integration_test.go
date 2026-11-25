package dns

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestPowerDNSIntegration runs against a real PowerDNS Authoritative API.
// It is skipped unless YOMI_TEST_PDNS_URL and YOMI_TEST_PDNS_KEY are set,
// e.g.:
//
//	docker run -d --rm -p 8081:8081 -e PDNS_AUTH_API_KEY=test powerdns/pdns-auth-49
//	YOMI_TEST_PDNS_URL=http://127.0.0.1:8081 YOMI_TEST_PDNS_KEY=test go test ./internal/dns -run Integration
//
// It creates a throwaway zone (server id "localhost") and deletes it again.
func TestPowerDNSIntegration(t *testing.T) {
	base, key := os.Getenv("YOMI_TEST_PDNS_URL"), os.Getenv("YOMI_TEST_PDNS_KEY")
	if base == "" || key == "" {
		t.Skip("set YOMI_TEST_PDNS_URL and YOMI_TEST_PDNS_KEY to run against a real PowerDNS")
	}
	ctx := context.Background()
	zone := fmt.Sprintf("it%d.s.yomi.test.", time.Now().UnixNano())
	admin := NewPowerDNS(base, key, "localhost", zone)
	_, err := admin.do(ctx, http.MethodPost, "/api/v1/servers/localhost/zones", map[string]any{
		"name": zone, "kind": "Master", "soa_edit_api": "DEFAULT",
		"nameservers": []string{"ns1.yomi.test."},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.do(context.Background(), http.MethodDelete, admin.zonePath(), nil) })

	serial := func() int {
		t.Helper()
		recs, err := admin.records(ctx, zone, "SOA")
		if err != nil || len(recs) != 1 {
			t.Fatalf("SOA: %v %v", recs, err)
		}
		f := strings.Fields(recs[0])
		n, err := strconv.Atoi(f[2])
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	p := NewPowerDNS(base, key, "localhost", strings.TrimSuffix(zone, "."))
	var logs bytes.Buffer
	p.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	a := "abc." + strings.TrimSuffix(zone, ".")
	txt := "_acme-challenge." + a

	s0 := serial()
	if err := p.SetA(ctx, a, "192.168.1.5"); err != nil {
		t.Fatal(err)
	}
	if err := p.SetA(ctx, a, "192.168.1.6"); err != nil {
		t.Fatal(err)
	}
	if got, _ := p.records(ctx, fqdn(a), "A"); !reflect.DeepEqual(got, []string{"192.168.1.6"}) {
		t.Fatalf("A = %v", got)
	}
	if s1 := serial(); s1 <= s0 {
		t.Fatalf("serial not bumped: %d -> %d", s0, s1)
	}

	for _, v := range []string{"a-1", "b_2", "c3", "d4"} {
		if err := p.SetTXT(ctx, txt, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.SetTXT(ctx, txt, "a-1"); err != nil {
		t.Fatal(err)
	}
	if err := p.SetTXT(ctx, txt, "e5"); !errors.Is(err, ErrTooManyTXT) {
		t.Fatalf("fifth: %v", err)
	}
	for _, v := range []string{"a-1", "b_2", "c3"} {
		if err := p.DeleteTXT(ctx, txt, v); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := p.records(ctx, fqdn(txt), "TXT"); !reflect.DeepEqual(got, []string{`"d4"`}) {
		t.Fatalf("TXT = %v", got)
	}
	if err := p.DeleteTXT(ctx, txt, "d4"); err != nil {
		t.Fatal(err)
	}
	if got, _ := p.records(ctx, fqdn(txt), "TXT"); got != nil {
		t.Fatalf("TXT after delete = %v", got)
	}

	// Clearing removes every value; deleting absent rrsets is not an error.
	for _, v := range []string{"x1", "x2"} {
		if err := p.SetTXT(ctx, txt, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.ClearTXT(ctx, txt); err != nil {
		t.Fatal(err)
	}
	if got, _ := p.records(ctx, fqdn(txt), "TXT"); got != nil {
		t.Fatalf("TXT after clear = %v", got)
	}
	if err := p.DeleteA(ctx, a); err != nil {
		t.Fatal(err)
	}
	if got, _ := p.records(ctx, fqdn(a), "A"); got != nil {
		t.Fatalf("A after delete = %v", got)
	}
	if err := p.DeleteA(ctx, a); err != nil {
		t.Fatalf("delete absent A: %v", err)
	}
	if err := p.ClearTXT(ctx, txt); err != nil {
		t.Fatalf("clear absent TXT: %v", err)
	}

	if logs.Len() != 0 {
		t.Fatalf("unexpected warnings (notify): %s", logs.String())
	}

	// Errors carry PowerDNS's message.
	bad := NewPowerDNS(base, key, "localhost", "missing.s.yomi.test")
	err = bad.SetA(ctx, "x.missing.s.yomi.test", "10.0.0.1")
	if err == nil || !strings.Contains(err.Error(), "status 404") {
		t.Fatalf("missing zone: %v", err)
	}
}
