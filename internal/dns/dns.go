// Package dns maakt DNS-records aan voor thuisservers.
package dns

import "context"

// Provider beheert de DNS-records.
type Provider interface {
	// SetA maakt of vervangt het A-record.
	SetA(ctx context.Context, name, ip string) error
	// SetTXT voegt een TXT-waarde toe (meerdere waarden mogelijk).
	SetTXT(ctx context.Context, name, value string) error
	// DeleteTXT verwijdert alleen de opgegeven TXT-waarde.
	DeleteTXT(ctx context.Context, name, value string) error
}
