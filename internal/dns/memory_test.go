package dns

import (
	"context"
	"errors"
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

func TestMemorySetTXTIdempotent(t *testing.T) {
	m := NewMemory()
	ctx := context.Background()
	m.SetTXT(ctx, "n", "one")
	if err := m.SetTXT(ctx, "n", "one"); err != nil {
		t.Fatal(err)
	}
	if got := m.TXT("n"); !reflect.DeepEqual(got, []string{"one"}) {
		t.Fatalf("TXT = %v", got)
	}
}

func TestMemorySetTXTMax(t *testing.T) {
	m := NewMemory()
	ctx := context.Background()
	for _, v := range []string{"a", "b", "c", "d"} {
		if err := m.SetTXT(ctx, "n", v); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.SetTXT(ctx, "n", "e"); !errors.Is(err, ErrTooManyTXT) {
		t.Fatalf("fifth value: %v", err)
	}
	if err := m.SetTXT(ctx, "n", "d"); err != nil {
		t.Fatalf("existing value again: %v", err)
	}
	if got := m.TXT("n"); len(got) != 4 {
		t.Fatalf("TXT = %v", got)
	}
	m.DeleteTXT(ctx, "n", "a")
	if err := m.SetTXT(ctx, "n", "e"); err != nil {
		t.Fatalf("after cleanup: %v", err)
	}
}

func TestMemoryDeleteAAndClearTXT(t *testing.T) {
	m := NewMemory()
	ctx := context.Background()
	m.SetA(ctx, "a", "10.0.0.1")
	m.SetTXT(ctx, "t", "one")
	m.SetTXT(ctx, "t", "two")
	if err := m.DeleteA(ctx, "a"); err != nil || m.A("a") != "" {
		t.Fatalf("DeleteA: %v, A = %q", err, m.A("a"))
	}
	if err := m.ClearTXT(ctx, "t"); err != nil || len(m.TXT("t")) != 0 {
		t.Fatalf("ClearTXT: %v, TXT = %v", err, m.TXT("t"))
	}
	// Absent records are not an error.
	if m.DeleteA(ctx, "a") != nil || m.ClearTXT(ctx, "t") != nil {
		t.Fatal("deleting absent records failed")
	}
}
