package api

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"net/http"
	"net/netip"
	"syscall"

	"github.com/yomiwatch/yomi-connect-sdk-go/protocol"
	"github.com/yomiwatch/yomi-connect/internal/store"
)

// handleReachability connects back to the server, so the owner learns
// whether the router forwards the port. This makes Connect dial out, so it
// is narrow on purpose: the address is always the request's own public IPv4
// source (never a value from the body), the port is the only input, the
// connection does nothing but a TLS handshake, and the answer is a fixed
// result plus the certificate's fingerprint. Nothing is stored.
func (s *Service) handleReachability(w http.ResponseWriter, r *http.Request, srv store.Server, body []byte) {
	if !s.reach.Allow(srv.ID) {
		tooMany(w)
		return
	}
	var req protocol.ReachabilityRequest
	if !decode(w, body, &req) {
		return
	}
	if req.Port < 1 || req.Port > 65535 {
		writeError(w, http.StatusBadRequest, protocol.CodeInvalidPort, "port must be between 1 and 65535")
		return
	}
	ip := s.clientIP(r)
	if !protocol.PublicIPv4(ip) {
		writeError(w, http.StatusBadRequest, protocol.CodeNoPublicIP, "the request did not come from a public IPv4 address")
		return
	}
	// The global cap is counted last, so only valid checks within the
	// source's own budget can use it up.
	if !s.reachIP.Allow(prefixKey(ip)) || !s.reachAll.Allow(globalKey) {
		tooMany(w)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.cfg.ReachTimeout)
	defer cancel()
	addr := netip.AddrPortFrom(ip, uint16(req.Port)).String()
	result, fingerprint := s.probe(ctx, addr, s.hostname(srv.ID))
	writeJSON(w, http.StatusOK, protocol.ReachabilityResponse{IP: ip.String(), Result: result, Fingerprint: fingerprint})
}

// probe dials addr over IPv4 and does a TLS handshake with SNI serverName.
// The certificate is not verified here: the server compares the fingerprint
// with its own certificate, which also tells it apart from another device
// with a valid certificate.
func (s *Service) probe(ctx context.Context, addr, serverName string) (result, fingerprint string) {
	conn, err := s.cfg.DialReach(ctx, "tcp4", addr)
	if err != nil {
		if errors.Is(err, syscall.ECONNREFUSED) {
			return protocol.ReachRefused, ""
		}
		// A timeout, or EHOSTUNREACH, ENETUNREACH, ECONNRESET and the like:
		// nothing usable answered. The result set is fixed by the protocol,
		// so these deliberately map to timeout rather than a new value.
		return protocol.ReachTimeout, ""
	}
	tc := tls.Client(conn, &tls.Config{ServerName: serverName, InsecureSkipVerify: true})
	defer tc.Close()
	if err := tc.HandshakeContext(ctx); err != nil {
		return protocol.ReachNoTLS, ""
	}
	certs := tc.ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return protocol.ReachNoTLS, ""
	}
	sum := sha256.Sum256(certs[0].Raw)
	return protocol.ReachOK, hex.EncodeToString(sum[:])
}
