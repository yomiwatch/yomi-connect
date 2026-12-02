package api

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"

	"github.com/yomiwatch/yomi-connect-sdk-go/protocol"
	"github.com/yomiwatch/yomi-connect/internal/ids"
	"github.com/yomiwatch/yomi-connect/internal/ratelimit"
	"github.com/yomiwatch/yomi-connect/internal/store"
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
// equal the id in the header. The signature is checked over the id,
// r.Method, r.URL.Path and exactly the body that is passed to next.
//
// The cheap checks come first: a per-IP limit and the shape of the header
// and id, before the body is read or the database is queried. A request
// that was already accepted once (same id, timestamp and nonce) is
// rejected as a replay. A server the operator blocked gets 403
// server_blocked.
func (s *Service) signed(pathID bool, next signedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.signedIP.Allow(limitKey(s.clientIP(r))) {
			tooMany(w)
			return
		}
		auth, err := protocol.ParseAuth(r.Header.Get("Authorization"))
		if err != nil || !ids.ValidServerID(auth.ID) {
			unauthorized(w)
			return
		}
		body, ok := readBody(w, r)
		if !ok {
			return
		}
		srv, err := s.st.GetServer(r.Context(), auth.ID)
		if errors.Is(err, store.ErrNotFound) {
			unauthorized(w)
			return
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, protocol.CodeInternal, "internal error")
			return
		}
		// Signature first, path second: otherwise 403 vs 401 would reveal
		// whether an id exists.
		now := s.cfg.Now()
		if err := protocol.VerifyRequest(srv.PublicKey, auth, r.Method, r.URL.Path, body, now); err != nil {
			unauthorized(w)
			return
		}
		if !s.replay.add(auth.ID, strconv.FormatInt(auth.TS, 10)+"\x00"+auth.Nonce, auth.TS, now.Unix()) {
			unauthorized(w)
			return
		}
		// Only a valid signature learns of the minimum API level.
		if apiLevel(r) < minServerAPILevel {
			writeError(w, http.StatusUpgradeRequired, protocol.CodeServerTooOld, "this Yomi server is too old for Yomi Connect; update it")
			return
		}
		// Only a valid signature learns of the block.
		if srv.Blocked() {
			serverBlocked(w)
			return
		}
		s.seen(r.Context(), srv, now)
		if pathID && r.PathValue("id") != srv.ID {
			writeError(w, http.StatusForbidden, protocol.CodeForbidden, "no access to this server")
			return
		}
		next(w, r, srv, body)
	}
}

// apiLevel is the level in X-Yomi-Api-Level; missing, unparsable or below 1
// counts as 1 (servers from before the header existed).
func apiLevel(r *http.Request) int {
	n, err := strconv.Atoi(strings.TrimSpace(r.Header.Get(protocol.HeaderAPILevel)))
	if err != nil || n < 1 {
		return 1
	}
	return n
}

func unauthorized(w http.ResponseWriter) {
	writeError(w, http.StatusUnauthorized, protocol.CodeInvalidSignature, "unauthorized")
}

var defaultTrustedProxies = []netip.Prefix{
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("::1/128"),
}

// clientIP returns the client's IP (without zone, IPv4-in-IPv6 unmapped).
// X-Forwarded-For (the last value, which the trusted proxy appends itself)
// only counts if the request comes from a trusted proxy. An unparsable
// RemoteAddr yields an invalid address.
func (s *Service) clientIP(r *http.Request) netip.Addr {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	remote, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}
	}
	remote = remote.Unmap().WithZone("")
	if !s.trusted(remote) {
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

// prefixKey is the key for the wider per-IP limits (failed claims, pairing,
// registration, ACME): the address for IPv4, the /48 for IPv6 (what a
// single customer can usually get).
func prefixKey(addr netip.Addr) string {
	if !addr.IsValid() {
		return "invalid"
	}
	if addr.Is6() {
		return netip.PrefixFrom(addr, 48).Masked().String()
	}
	return addr.String()
}

// allowNested counts a request against a narrow key (limitKey) and the
// wider key it falls in (prefixKey). The wide limit is checked before the
// narrow key is stored, so a request the /48 refuses adds no /64 key (a
// flood from many /64s of one /48 cannot fill the narrow limiter), and a
// /64 that used up its own budget does not use up its /48's.
func allowNested(narrow *ratelimit.Limiter, narrowKey string, wide *ratelimit.Limiter, wideKey string) bool {
	if narrow.Exhausted(narrowKey) || !wide.Allow(wideKey) {
		return false
	}
	return narrow.Allow(narrowKey)
}

func (s *Service) trusted(ip netip.Addr) bool {
	for _, p := range s.proxies {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}
