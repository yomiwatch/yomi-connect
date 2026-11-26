package api

import (
	"context"
	"fmt"
	"net/url"
	"strings"
)

// KnownOrigin reports whether origin is the web address of a registered,
// unblocked server: srv.URL(zone), or https://<id>.<zone>:<Port> (internet
// off, or the LAN port while internet is on), or its custom URL. Never
// lan.<id>.<zone>, which always points at a private address. origin is
// https://host[:port]; :443 and no port are the same.
func (s *Service) KnownOrigin(ctx context.Context, origin string) bool {
	want, u, ok := canonicalOrigin(origin)
	if !ok {
		return false
	}
	host := strings.ToLower(u.Hostname())
	zone := strings.ToLower(strings.Trim(s.cfg.Zone, "."))
	if id, inZone := strings.CutSuffix(host, "."+zone); inZone {
		if id == "" || strings.Contains(id, ".") { // lan.<id> and deeper names
			return false
		}
		srv, err := s.st.GetServer(ctx, id)
		if err != nil || srv.Blocked() || srv.CustomURL != "" || srv.LANIP == "" {
			return false
		}
		for _, c := range []string{srv.URL(s.cfg.Zone), fmt.Sprintf("https://%s:%d", s.hostname(id), srv.Port)} {
			if got, _, ok := canonicalOrigin(c); ok && got == want {
				return true
			}
		}
		return false
	}
	// Custom URLs are stored as the server gave them (normalized), so
	// https://host may be stored as https://host:443.
	tries := []string{want}
	if u.Port() == "" || u.Port() == "443" {
		tries = append(tries, want+":443")
	}
	for _, c := range tries {
		if srv, err := s.st.ServerByCustomURL(ctx, c); err == nil && !srv.Blocked() {
			return true
		}
	}
	return false
}

// canonicalOrigin returns origin as https://host[:port] in lower case
// without :443, and the parsed URL; false unless origin is an https origin
// (no userinfo, path, query or fragment).
func canonicalOrigin(origin string) (string, *url.URL, bool) {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Host == "" ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", nil, false
	}
	return strings.TrimSuffix("https://"+strings.ToLower(u.Host), ":443"), u, true
}
