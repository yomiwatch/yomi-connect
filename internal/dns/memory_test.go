package dns

import (
	"context"
	"reflect"
	"testing"
)

func TestMemorySetAReplaces(t *testing.T) {
	m := NewMemory()
	ctx := context.Background()
	m.SetA(ctx, "a.s.yomi.watch", "192.168.1.2")
	m.SetA(ctx, "a.s.yomi.watch", "10.0.0.5")
	if got := m.A("a.s.yomi.watch"); got != "10.0.0.5" {
		t.Fatalf("A = %q", got)
	}
}

func TestMemoryTXTTwoValues(t *testing.T) {
	m := NewMemory()
	ctx := context.Background()
	m.SetTXT(ctx, "_acme-challenge.a", "one")
	m.SetTXT(ctx, "_acme-challenge.a", "two")
	if got := m.TXT("_acme-challenge.a"); !reflect.DeepEqual(got, []string{"one", "two"}) {
		t.Fatalf("TXT = %v", got)
	}
}

func TestMemoryDeleteTXTOnlyGiven(t *testing.T) {
	m := NewMemory()
	ctx := context.Background()
	m.SetTXT(ctx, "n", "one")
	m.SetTXT(ctx, "n", "two")
	if err := m.DeleteTXT(ctx, "n", "one"); err != nil {
		t.Fatal(err)
	}
	if got := m.TXT("n"); !reflect.DeepEqual(got, []string{"two"}) {
		t.Fatalf("TXT = %v", got)
	}
}
