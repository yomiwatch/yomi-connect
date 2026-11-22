package protocol

import (
	"errors"
	"net/netip"
	"net/url"
	"strings"
)

const codeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

var privateRanges = []netip.Prefix{
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"),
}

// ValidPrivateIPv4 reports whether s is an IPv4 address in 10/8, 172.16/12 or 192.168/16.
func ValidPrivateIPv4(s string) bool {
	a, err := netip.ParseAddr(s)
	if err != nil || !a.Is4() {
		return false
	}
	for _, p := range privateRanges {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// ValidCustomURL checks a custom URL: https only, no userinfo, query,
// fragment or path, and the host must not be inside our own zone.
func ValidCustomURL(raw, zone string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("invalid URL")
	}
	if u.Scheme != "https" {
		return errors.New("URL must start with https://")
	}
	host := strings.TrimRight(strings.ToLower(u.Hostname()), ".")
	if host == "" {
		return errors.New("URL has no hostname")
	}
	if u.User != nil {
		return errors.New("URL must not contain a username")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#") {
		return errors.New("URL must not contain a query or fragment")
	}
	if u.Path != "" && u.Path != "/" {
		return errors.New("URL must not contain a path")
	}
	z := strings.ToLower(strings.Trim(zone, "."))
	if z != "" && (host == z || strings.HasSuffix(host, "."+z)) {
		return errors.New("URL must not be inside the Yomi zone")
	}
	return nil
}

// NormalizeCode turns input into an upper-case pairing code without spaces.
func NormalizeCode(s string) (string, bool) {
	c := strings.ToUpper(strings.Join(strings.Fields(s), ""))
	if len(c) != 6 {
		return "", false
	}
	for _, r := range c {
		if !strings.ContainsRune(codeAlphabet, r) {
			return "", false
		}
	}
	return c, true
}

// FormatCode displays a code as "K7P 4QX".
func FormatCode(c string) string {
	if len(c) != 6 {
		return c
	}
	return c[:3] + " " + c[3:]
}
