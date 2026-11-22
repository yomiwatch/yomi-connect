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

// ValidPrivateIPv4 meldt of s een IPv4-adres in 10/8, 172.16/12 of 192.168/16 is.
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

// ValidCustomURL controleert een eigen adres: alleen https, geen userinfo,
// query, fragment of pad, en de host niet binnen de eigen zone.
func ValidCustomURL(raw, zone string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("ongeldig adres")
	}
	if u.Scheme != "https" {
		return errors.New("adres moet met https:// beginnen")
	}
	host := strings.TrimRight(strings.ToLower(u.Hostname()), ".")
	if host == "" {
		return errors.New("adres mist een hostnaam")
	}
	if u.User != nil {
		return errors.New("adres mag geen gebruikersnaam bevatten")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#") {
		return errors.New("adres mag geen query of fragment bevatten")
	}
	if u.Path != "" && u.Path != "/" {
		return errors.New("adres mag geen pad bevatten")
	}
	z := strings.ToLower(strings.Trim(zone, "."))
	if z != "" && (host == z || strings.HasSuffix(host, "."+z)) {
		return errors.New("adres mag niet onder de eigen zone vallen")
	}
	return nil
}

// NormalizeCode maakt van invoer een koppelcode in hoofdletters zonder spaties.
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

// FormatCode toont een code als "K7P 4QX".
func FormatCode(c string) string {
	if len(c) != 6 {
		return c
	}
	return c[:3] + " " + c[3:]
}
