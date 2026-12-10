package api

import (
	"bufio"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"syscall"
	"time"

	"github.com/yomiwatch/yomi-connect-sdk-go/protocol"
	"github.com/yomiwatch/yomi-connect/internal/store"
)

// Verifying the public address. A name under the zone with a valid
// certificate on any public IP would be free dynamic DNS for anyone, so
// <id>.<zone> only points at a public address once Connect has seen that
// this Yomi server answers there: it connects to the request's own source
// (never an address from the body) on the public port, requires a
// certificate valid for <id>.<zone>, and has the proof route sign a fresh
// nonce with the key the server registered.
const (
	verifyPerServer, verifyGlobal = 10, 1000 // checks per hour, like reachability checks
	// verifyPerIP bounds the checks per hour asked for from one source
	// (prefixKey), so one address with many registered servers cannot use
	// up verifyGlobal for everyone.
	verifyPerIP = 20
	// verifyRetry is how long an update for the same public address waits
	// after a failed check before Connect checks again.
	verifyRetry = 10 * time.Minute
	// reverifyAge is how old a verification may get before Connect checks
	// the published address again by itself.
	reverifyAge = 24 * time.Hour
	// reverifyBatch bounds the servers checked again per ReverifyDue.
	reverifyBatch = 500
	// maxProofBody bounds the body of the proof route's answer, and
	// maxProofAnswer the whole answer (status line and headers included).
	maxProofBody   = 4 << 10
	maxProofAnswer = 16 << 10
)

// verifyAddress decides whether a's public address is published, based on
// cur (the stored state, which matches DNS): a verification of the same
// address is kept; after a failed check of the same address the result
// stands for verifyRetry; otherwise Connect checks now, within the
// per-server, per-source (sourceKey, the requester's prefixKey) and global
// limits.
func (s *Service) verifyAddress(ctx context.Context, cur store.Server, a store.Address, sourceKey string) store.Address {
	now := s.cfg.Now()
	if cur.PublicIP == a.PublicIP && cur.PublicPort == a.PublicPort {
		switch {
		case cur.PublicVerified():
			a.PublicVerifiedAt, a.PublicCheckedAt, a.PublicCheck = cur.PublicVerifiedAt, cur.PublicCheckedAt, cur.PublicCheck
			return a
		case cur.PublicCheck != "" && !cur.PublicCheckedAt.IsZero() && now.Sub(cur.PublicCheckedAt) < verifyRetry:
			a.PublicCheckedAt, a.PublicCheck = cur.PublicCheckedAt, cur.PublicCheck
			return a
		}
	}
	if !s.allowCheck(cur.ID, sourceKey) {
		a.PublicCheck = protocol.PublicCheckRateLimited
		return a
	}
	a.PublicCheckedAt = now
	a.PublicCheck = s.checkPublic(ctx, cur, a.PublicIP, a.PublicPort)
	if a.PublicCheck == protocol.PublicCheckOK {
		a.PublicVerifiedAt = now
	}
	return a
}

// allowCheck counts a check of a public address or custom URL for server id
// asked for from sourceKey. The global cap is counted last, so only checks
// within the server's and the source's own budgets can use it up.
func (s *Service) allowCheck(id, sourceKey string) bool {
	return s.verify.Allow(id) && s.verifyIP.Allow(sourceKey) && s.verifyAll.Allow(globalKey)
}

// addressRecordIP is the IP <id>.<zone> points at for a: the public IP once
// verified, else the LAN IP.
func addressRecordIP(a store.Address) string {
	if a.PublicIP != "" && !a.PublicVerifiedAt.IsZero() {
		return a.PublicIP
	}
	return a.LANIP
}

// dialResult maps a failed dial to a check result: refused, or else
// timeout (EHOSTUNREACH, ENETUNREACH, ECONNRESET and the like included:
// nothing usable answered).
func dialResult(err error) string {
	if errors.Is(err, syscall.ECONNREFUSED) {
		return protocol.ReachRefused
	}
	return protocol.ReachTimeout
}

// checkPublic checks that ip:port is srv over IPv4, within ReachTimeout, and
// returns a protocol.PublicCheck* result. It sends one GET to the proof
// route over a TLS connection whose certificate must be valid for
// <id>.<zone>, and reads at most maxProofAnswer of the answer.
func (s *Service) checkPublic(ctx context.Context, srv store.Server, ip string, port int) string {
	addr, err := netip.ParseAddr(ip)
	if err != nil || port < 1 || port > 65535 {
		return protocol.PublicCheckTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, s.cfg.ReachTimeout)
	defer cancel()
	return s.checkProof(ctx, srv, netip.AddrPortFrom(addr, uint16(port)), s.hostname(srv.ID))
}

// checkProof connects to addr over IPv4, requires a certificate valid for
// host, and has the proof route (Host: host, with the port unless 443) sign
// a fresh nonce with srv's key. It returns a protocol.PublicCheck* result.
// ctx bounds the whole check.
func (s *Service) checkProof(ctx context.Context, srv store.Server, addr netip.AddrPort, host string) string {
	port := int(addr.Port())
	conn, err := s.cfg.DialReach(ctx, "tcp4", addr.String())
	if err != nil {
		return dialResult(err)
	}
	if dl, ok := ctx.Deadline(); ok {
		conn.SetDeadline(dl)
	}
	tc := tls.Client(conn, &tls.Config{ServerName: host, RootCAs: s.cfg.VerifyRoots, MinVersion: tls.VersionTLS12})
	defer tc.Close()
	if err := tc.HandshakeContext(ctx); err != nil {
		var cv *tls.CertificateVerificationError
		if errors.As(err, &cv) {
			return protocol.PublicCheckWrongCertificate
		}
		return protocol.PublicCheckNoTLS
	}
	nonce := protocol.NewNonce()
	hostport := host
	if port != 443 {
		hostport = net.JoinHostPort(host, strconv.Itoa(port))
	}
	u := url.URL{Scheme: "https", Host: hostport, Path: protocol.ProofPath, RawQuery: url.Values{"nonce": {nonce}}.Encode()}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return protocol.PublicCheckNoProof
	}
	req.Header.Set("User-Agent", "yomi-connect")
	req.Header.Set("Accept", "application/json")
	req.Close = true
	if err := req.Write(tc); err != nil {
		return protocol.PublicCheckNoProof
	}
	// Bound the whole answer: http.ReadResponse puts no limit on the status
	// line and headers.
	resp, err := http.ReadResponse(bufio.NewReader(io.LimitReader(tc, maxProofAnswer)), req)
	if err != nil {
		return protocol.PublicCheckNoProof
	}
	defer resp.Body.Close()
	var pr protocol.ProofResponse
	if resp.StatusCode != http.StatusOK ||
		json.NewDecoder(io.LimitReader(resp.Body, maxProofBody)).Decode(&pr) != nil ||
		!protocol.VerifyProof(srv.PublicKey, srv.ID, nonce, pr.Signature) {
		return protocol.PublicCheckNoProof
	}
	return protocol.PublicCheckOK
}

// RunReverify checks published public addresses again (see ReverifyDue),
// and custom URLs (see CheckCustomDue), right away and then every interval,
// until ctx is done.
func (s *Service) RunReverify(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		checked, unpublished, err := s.ReverifyDue(ctx)
		if err != nil && ctx.Err() == nil {
			s.cfg.Logger.Error("re-verification failed", "checked", checked, "unpublished", unpublished, "error", err.Error())
		} else if unpublished > 0 {
			s.cfg.Logger.Info("re-verification unpublished public addresses", "checked", checked, "unpublished", unpublished)
		}
		if n, err := s.CheckCustomDue(ctx); err != nil && ctx.Err() == nil {
			s.cfg.Logger.Error("check of custom URLs failed", "checked", n, "error", err.Error())
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// errReverifyBudget stops a ReverifyDue run when the global cap of checks
// is used up; the rest waits for the next run.
var errReverifyBudget = errors.New("check budget used up")

// ReverifyDue checks again, oldest first, up to reverifyBatch public
// addresses verified more than reverifyAge ago (by the configured clock),
// also for servers that no longer send updates. A failed check points
// <id>.<zone> back at the LAN IP. It returns the number checked and the
// number unpublished.
func (s *Service) ReverifyDue(ctx context.Context) (checked, unpublished int, err error) {
	before := s.cfg.Now().Add(-reverifyAge)
	ids, err := s.st.ListReverify(ctx, before, reverifyBatch)
	if err != nil {
		return 0, 0, err
	}
	for _, id := range ids {
		done, gone, err := s.reverify(ctx, id, before)
		if errors.Is(err, errReverifyBudget) {
			return checked, unpublished, nil
		}
		if err != nil {
			if ctx.Err() != nil {
				return checked, unpublished, ctx.Err()
			}
			s.cfg.Logger.Warn("re-verification of a server failed", "server", id, "error", err.Error())
			continue
		}
		if done {
			checked++
		}
		if gone {
			unpublished++
		}
	}
	return checked, unpublished, nil
}

// reverify checks one server under its lock, after re-reading it.
func (s *Service) reverify(ctx context.Context, id string, before time.Time) (checked, unpublished bool, err error) {
	unlock := s.locks.lock(id)
	defer unlock()
	srv, err := s.st.GetServer(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if !srv.PublicVerified() || srv.Blocked() || !srv.PublicVerifiedAt.Before(before) {
		return false, false, nil // changed since it was listed
	}
	if !s.verifyAll.Allow(globalKey) {
		return false, false, errReverifyBudget
	}
	result := s.checkPublic(ctx, srv, srv.PublicIP, srv.PublicPort)
	if ctx.Err() != nil {
		return false, false, ctx.Err() // shutting down: not the server's fault
	}
	now := s.cfg.Now()
	a := srv.Address()
	a.PublicCheckedAt, a.PublicCheck = now, result
	if result == protocol.PublicCheckOK {
		a.PublicVerifiedAt = now
		return true, false, s.storeAddress(ctx, id, a)
	}
	a.PublicVerifiedAt = time.Time{}
	// Without a LAN IP (a server on a VPS) there is nothing to fall back to:
	// the name goes.
	var dnsErr error
	if a.LANIP == "" {
		dnsErr = s.dns.DeleteA(ctx, s.hostname(id))
	} else {
		dnsErr = s.dns.SetA(ctx, s.hostname(id), a.LANIP)
	}
	if dnsErr != nil {
		s.dnsFailed("set-a", id, dnsErr)
		return true, false, dnsErr
	}
	if err := s.storeAddress(ctx, id, a); err != nil {
		return true, false, err
	}
	s.cfg.Logger.Info("public address no longer verified; the name points at the LAN IP again (or is removed without one)",
		"server", id, "publicIP", srv.PublicIP, "publicPort", srv.PublicPort, "result", result)
	return true, true, nil
}

// storeAddress stores a for server id. When the operator blocked the server
// in the meantime (from another process), it removes the A records just
// written and returns store.ErrBlocked.
func (s *Service) storeAddress(ctx context.Context, id string, a store.Address) error {
	err := s.st.SetAddress(ctx, id, a)
	if errors.Is(err, store.ErrBlocked) {
		s.removeNames(ctx, id)
	}
	return err
}

// removeNames deletes both A records and all ACME TXT values of server id.
// It tries all three and returns the first error.
func (s *Service) removeNames(ctx context.Context, id string) error {
	var first error
	for _, name := range []string{s.hostname(id), s.lanHostname(id)} {
		if err := s.dns.DeleteA(ctx, name); err != nil {
			s.dnsFailed("delete-a", id, err)
			first = cmp.Or(first, err)
		}
	}
	if err := s.dns.ClearTXT(ctx, s.challengeName(id)); err != nil {
		s.dnsFailed("clear-txt", id, err)
		first = cmp.Or(first, err)
	}
	return first
}
