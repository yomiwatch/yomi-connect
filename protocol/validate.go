package protocol

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

const codeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

var privateRanges = []netip.Prefix{
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"),
}

// nonPublicRanges are IPv4 ranges that are not reachable from the internet
// (besides privateRanges): "this network", loopback, CGNAT, link-local,
// multicast and the reserved 240/4 (which includes the broadcast address).
var nonPublicRanges = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"),
}

// PublicIPv4 reports whether a is an IPv4 address that can be reached from
// the internet: not private, loopback, link-local, CGNAT (100.64/10),
// unspecified, multicast, reserved or broadcast. IPv6 (also IPv4-mapped)
// is not accepted.
func PublicIPv4(a netip.Addr) bool {
	if !a.Is4() {
		return false
	}
	for _, p := range privateRanges {
		if p.Contains(a) {
			return false
		}
	}
	for _, p := range nonPublicRanges {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

// ValidSecretHash reports whether s is a pairing secret hash: base64url
// without padding of a SHA-256 digest, i.e. exactly 43 characters of the
// base64url alphabet that decode (strictly) to 32 bytes.
func ValidSecretHash(s string) bool {
	if len(s) != base64.RawURLEncoding.EncodedLen(sha256.Size) {
		return false
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(s)
	return err == nil && len(b) == sha256.Size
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

// ValidCustomURL checks a custom URL; see NormalizeCustomURL.
func ValidCustomURL(raw, zone string) error {
	_, err := NormalizeCustomURL(raw, zone)
	return err
}

// NormalizeCustomURL checks a custom URL and returns its normalized form
// https://host[:port] (lower-case host, no trailing dot, no trailing slash).
// It accepts https only, without userinfo, path, query or fragment. The host
// must be an ASCII DNS name (letters, digits, hyphens; anything else, such as
// U+3002 or U+FF0E, could slip past the zone check after IDNA mapping), or an
// IPv4 or [IPv6] literal that is not loopback or unspecified; "localhost" is
// refused, and the host must not be inside the Yomi zone. A port, if
// present, must be 1–65535.
func NormalizeCustomURL(raw, zone string) (string, error) {
	for i := 0; i < len(raw); i++ {
		if raw[i] >= 0x80 || raw[i] < 0x21 {
			return "", errors.New("URL must be plain ASCII without spaces")
		}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("invalid URL")
	}
	if u.Scheme != "https" {
		return "", errors.New("URL must start with https://")
	}
	if u.User != nil {
		return "", errors.New("URL must not contain a username")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#") {
		return "", errors.New("URL must not contain a query or fragment")
	}
	if u.Opaque != "" || (u.Path != "" && u.Path != "/") || u.RawPath != "" {
		return "", errors.New("URL must not contain a path")
	}
	host, err := normalizeHost(u.Hostname(), zone)
	if err != nil {
		return "", err
	}
	port, err := normalizePort(u.Host)
	if err != nil {
		return "", err
	}
	if port != "" {
		return "https://" + host + ":" + port, nil
	}
	return "https://" + host, nil
}

// NormalizeOrigin returns raw as a web origin, https://host[:port]: like
// NormalizeCustomURL without a zone (lower-case host, no trailing dot, no
// userinfo, path, query or fragment), and without :443.
func NormalizeOrigin(raw string) (string, error) {
	o, err := NormalizeCustomURL(raw, "")
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(o, ":443"), nil
}

// normalizePort returns the port of hostport (u.Host), "" if absent.
func normalizePort(hostport string) (string, error) {
	rest := hostport
	if strings.HasPrefix(rest, "[") {
		i := strings.IndexByte(rest, ']')
		if i < 0 {
			return "", errors.New("invalid URL")
		}
		rest = rest[i+1:]
	} else if i := strings.LastIndexByte(rest, ':'); i >= 0 {
		rest = rest[i:]
	} else {
		rest = ""
	}
	if rest == "" {
		return "", nil
	}
	p, ok := strings.CutPrefix(rest, ":")
	n, err := strconv.Atoi(p)
	if !ok || p == "" || len(p) > 5 || strings.Trim(p, "0123456789") != "" || err != nil || n < 1 || n > 65535 {
		return "", errors.New("URL port must be between 1 and 65535")
	}
	return strconv.Itoa(n), nil
}

// normalizeHost lower-cases host, drops one trailing dot and checks it.
func normalizeHost(host, zone string) (string, error) {
	if host == "" {
		return "", errors.New("URL has no hostname")
	}
	if a, err := netip.ParseAddr(host); err == nil {
		if a.Zone() != "" {
			return "", errors.New("URL must not contain an IPv6 zone")
		}
		if u := a.Unmap(); u.IsLoopback() || u.IsUnspecified() {
			return "", errors.New("URL must not point to this machine")
		}
		if a.Is6() {
			return "[" + a.String() + "]", nil
		}
		return a.String(), nil
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if !validDNSName(host) {
		return "", errors.New("URL hostname is not a valid DNS name")
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return "", errors.New("URL must not point to this machine")
	}
	z := strings.ToLower(strings.Trim(zone, "."))
	if z != "" && (host == z || strings.HasSuffix(host, "."+z)) {
		return "", errors.New("URL must not be inside the Yomi zone")
	}
	return host, nil
}

// validDNSName checks a lower-case name: labels of 1–63 letters, digits and
// hyphens (not at either end), at most 253 characters. The last label must
// not look numeric: browsers would parse e.g. "127.1" or "0x7f.1" as an IPv4
// address, bypassing the IP literal checks.
func validDNSName(name string) bool {
	if name == "" || len(name) > 253 {
		return false
	}
	labels := strings.Split(name, ".")
	for _, l := range labels {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return !numericLabel(labels[len(labels)-1])
}

// numericLabel reports whether l is a decimal or 0x-hex number.
func numericLabel(l string) bool {
	digits := l
	hex := false
	if strings.HasPrefix(l, "0x") {
		digits, hex = l[2:], true
		if digits == "" {
			return true
		}
	}
	for i := 0; i < len(digits); i++ {
		c := digits[i]
		if !(c >= '0' && c <= '9' || hex && c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// NormalizeCode turns input into an upper-case pairing code without spaces
// and without one dash ("k7m-q2f" is "K7MQ2F").
func NormalizeCode(s string) (string, bool) {
	c := strings.ToUpper(strings.Join(strings.Fields(s), ""))
	c = strings.Replace(c, "-", "", 1)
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
