package api

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/yomiwatch/yomi-connect-sdk-go/protocol"
)

// KnownOrigin reports whether origin is the web address of a registered,
// unblocked server:
//   - https://<id>.<zone>[:<port>] as srv.URL(zone) gives it (the public
//     port while internet access is on and verified), or
//     https://<id>.<zone>:<LAN port>, with internet access off and also
//     while it is on (the same registered server); a server without a LAN
//     (on a VPS) only by its verified public address, the only time its
//     name exists;
//   - its custom URL, once verified (see verifyCustom).
//
// Never lan.<id>.<zone>, which always points at a private address. origin
// is normalized with protocol.NormalizeOrigin first, so :443 and no port
// are the same.
func (s *Service) KnownOrigin(ctx context.Context, origin string) bool {
	want, err := protocol.NormalizeOrigin(origin)
	if err != nil {
		return false
	}
	u, err := url.Parse(want)
	if err != nil {
		return false
	}
	zone := strings.ToLower(strings.Trim(s.cfg.Zone, "."))
	if id, inZone := strings.CutSuffix(u.Hostname(), "."+zone); inZone {
		if id == "" || strings.Contains(id, ".") { // lan.<id> and deeper names
			return false
		}
		srv, err := s.st.GetServer(ctx, id)
		if err != nil || srv.Blocked() || srv.CustomURL != "" {
			return false
		}
		tries := []string{srv.URL(s.cfg.Zone)} // "" without an address
		if srv.LANIP != "" {
			tries = append(tries, fmt.Sprintf("https://%s:%d", s.hostname(id), srv.Port))
		}
		for _, c := range tries {
			if got, err := protocol.NormalizeOrigin(c); c != "" && err == nil && got == want {
				return true
			}
		}
		return false
	}
	// Custom URLs are stored as the server gave them (normalized), so
	// https://host may be stored as https://host:443.
	tries := []string{want}
	if u.Port() == "" {
		tries = append(tries, want+":443")
	}
	for _, c := range tries {
		if srv, err := s.st.ServerByCustomURL(ctx, c); err == nil && !srv.Blocked() && srv.CustomVerified() {
			return true
		}
	}
	return false
}
