// Package dns maakt DNS-records aan voor thuisservers.
package dns

import (
	"context"
	"errors"
)

// MaxTXT is het maximum aan verschillende TXT-waarden per naam.
const MaxTXT = 4

// ErrTooManyTXT: er staan al MaxTXT andere waarden op de naam.
var ErrTooManyTXT = errors.New("dns: te veel TXT-waarden")

// Provider beheert de DNS-records.
type Provider interface {
	// SetA maakt of vervangt het A-record (er blijft er één over).
	SetA(ctx context.Context, name, ip string) error
	// SetTXT voegt een TXT-waarde toe (meerdere waarden mogelijk). Staat de
	// waarde er al, dan gebeurt er niets; staan er al MaxTXT andere waarden,
	// dan ErrTooManyTXT.
	SetTXT(ctx context.Context, name, value string) error
	// DeleteTXT verwijdert alleen de opgegeven TXT-waarde.
	DeleteTXT(ctx context.Context, name, value string) error
}
