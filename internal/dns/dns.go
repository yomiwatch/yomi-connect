// Package dns creates DNS records for home servers.
package dns

import (
	"context"
	"errors"
)

// MaxTXT is the maximum number of distinct TXT values per name.
const MaxTXT = 4

// ErrTooManyTXT means the name already has MaxTXT other values.
var ErrTooManyTXT = errors.New("dns: too many TXT values")

// Provider manages the DNS records.
type Provider interface {
	// SetA creates or replaces the A record (exactly one remains).
	SetA(ctx context.Context, name, ip string) error
	// SetTXT adds a TXT value (multiple values are possible). If the value
	// is already present nothing happens; if MaxTXT other values are already
	// present it returns ErrTooManyTXT.
	SetTXT(ctx context.Context, name, value string) error
	// DeleteTXT removes only the given TXT value.
	DeleteTXT(ctx context.Context, name, value string) error
	// DeleteA removes the A record of name; absent is not an error.
	DeleteA(ctx context.Context, name string) error
	// ClearTXT removes all TXT values of name; absent is not an error.
	ClearTXT(ctx context.Context, name string) error
}
