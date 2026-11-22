package api

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"

	"github.com/yomiwatch/yomi-connect/internal/store"
	"github.com/yomiwatch/yomi-connect/protocol"
)

const maxBody = 64 << 10

// readBody reads the body once, with a limit of 64 KB. On error the response
// has already been written and ok is false.
func readBody(w http.ResponseWriter, r *http.Request) (body []byte, ok bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeError(w, http.StatusRequestEntityTooLarge, protocol.CodeRequestTooLarge, "request too large")
		} else {
			writeError(w, http.StatusBadRequest, protocol.CodeUnreadableRequest, "request could not be read")
		}
		return nil, false
	}
	return body, true
}

// signedHandler receives the verified server and the (already read) body.
type signedHandler func(w http.ResponseWriter, r *http.Request, srv store.Server, body []byte)

// signed verifies the signature. With pathID, the {id} in the path must
// equal the id in the header. The signature is checked over r.Method,
// r.URL.Path and exactly the body that is passed to next.
func (a *api) signed(pathID bool, next signedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, ok := readBody(w, r)
		if !ok {
			return
		}
		id, ts, sig, err := protocol.ParseAuth(r.Header.Get("Authorization"))
		if err != nil {
			writeError(w, http.StatusUnauthorized, protocol.CodeInvalidSignature, "unauthorized")
			return
		}
		srv, err := a.st.GetServer(r.Context(), id)
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusUnauthorized, protocol.CodeInvalidSignature, "unauthorized")
			return
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, protocol.CodeInternal, "internal error")
			return
		}
		// Signature first, path second: otherwise 403 vs 401 would reveal
		// whether an id exists.
		if err := protocol.VerifyRequest(srv.PublicKey, r.Method, r.URL.Path, ts, body, sig, a.cfg.Now()); err != nil {
			writeError(w, http.StatusUnauthorized, protocol.CodeInvalidSignature, "unauthorized")
			return
		}
		if pathID && r.PathValue("id") != srv.ID {
			writeError(w, http.StatusForbidden, protocol.CodeForbidden, "no access to this server")
			return
		}
		next(w, r, srv, body)
	}
}

var defaultTrustedProxies = []netip.Prefix{
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("::1/128"),
}

// clientIP returns the client's IP (without zone, IPv4-in-IPv6 unmapped).
// X-Forwarded-For (the last value, which the trusted proxy appends itself)
// only counts if the request comes from a trusted proxy. An unparsable
// RemoteAddr yields an invalid address.
func (a *api) clientIP(r *http.Request) netip.Addr {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	remote, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}
	}
	remote = remote.Unmap().WithZone("")
	if !a.trusted(remote) {
		return remote
	}
	vals := r.Header.Values("X-Forwarded-For")
	if len(vals) == 0 {
		return remote
	}
	last := vals[len(vals)-1]
	if i := strings.LastIndexByte(last, ','); i >= 0 {
		last = last[i+1:]
	}
	fwd, err := netip.ParseAddr(strings.TrimSpace(last))
	if err != nil {
		return remote
	}
	return fwd.Unmap().WithZone("")
}

// limitKey is the key for per-IP limits: the address for IPv4, the /64 for
// IPv6 (a connection usually gets a whole /64).
func limitKey(addr netip.Addr) string {
	if !addr.IsValid() {
		return "invalid"
	}
	if addr.Is6() {
		return netip.PrefixFrom(addr, 64).Masked().String()
	}
	return addr.String()
}

// failedKey is the key for the per-IP budget of failed claims: the address
// for IPv4, the /48 for IPv6 (what a single customer can usually get).
func failedKey(addr netip.Addr) string {
	if !addr.IsValid() {
		return "invalid"
	}
	if addr.Is6() {
		return netip.PrefixFrom(addr, 48).Masked().String()
	}
	return addr.String()
}

func (a *api) trusted(ip netip.Addr) bool {
	for _, p := range a.proxies {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}
