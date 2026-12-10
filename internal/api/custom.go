package api

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"time"

	"github.com/yomiwatch/yomi-connect-sdk-go/protocol"
	"github.com/yomiwatch/yomi-connect/internal/store"
)

// Verifying a custom URL. Any registered server can name any https URL as
// its custom URL, so the URL only counts as the server's web address for
// the pages (KnownOrigin, the /remember remember pass) once Connect has seen
// this Yomi server answer there: it resolves the host to a public IPv4
// address, connects on the URL's port, requires a certificate valid for the
// host, and has the proof route on the URL sign a fresh nonce with the key
// the server registered (the same check as for a public address). Pairing
// does not depend on it: a TV is only ever sent to the URL of the server
// that claimed its code.
const (
	// customRetry is how long an unverified custom URL waits before the
	// hourly run checks it again (a reverse proxy that was not up yet, a
	// server that set its URL before it listened).
	customRetry = time.Hour
	// customBatch bounds the custom URLs checked per CheckCustomDue.
	customBatch = 500
)

// verifyCustom returns the address to store for custom URL u, based on cur
// (the stored state): the verification of the same URL is kept; after a
// failed check of the same URL the result stands for verifyRetry;
// otherwise Connect checks now, within the per-server, per-source
// (sourceKey) and global limits. A new URL starts unverified.
func (s *Service) verifyCustom(ctx context.Context, cur store.Server, u, sourceKey string) store.Address {
	a := store.Address{CustomURL: u}
	now := s.cfg.Now()
	if cur.CustomURL == u {
		switch {
		case cur.CustomVerified():
			a.CustomVerifiedAt, a.CustomCheckedAt, a.CustomCheck = cur.CustomVerifiedAt, cur.CustomCheckedAt, cur.CustomCheck
			return a
		case cur.CustomCheck != "" && !cur.CustomCheckedAt.IsZero() && now.Sub(cur.CustomCheckedAt) < verifyRetry:
			a.CustomCheckedAt, a.CustomCheck = cur.CustomCheckedAt, cur.CustomCheck
			return a
		}
	}
	if !s.allowCheck(cur.ID, sourceKey) {
		a.CustomCheck = protocol.PublicCheckRateLimited
		return a
	}
	a.CustomCheckedAt = now
	a.CustomCheck = s.checkCustom(ctx, cur, u)
	if a.CustomCheck == protocol.PublicCheckOK {
		a.CustomVerifiedAt = now
	}
	return a
}

// checkCustom checks that custom URL u (normalized) is srv, within
// ReachTimeout (lookup included), and returns a protocol.PublicCheck*
// result. It only dials a public IPv4 address (protocol.PublicIPv4): the
// first one the host resolves to. A host without one is "timeout".
func (s *Service) checkCustom(ctx context.Context, srv store.Server, u string) string {
	pu, err := url.Parse(u)
	if err != nil || pu.Scheme != "https" || pu.Hostname() == "" {
		return protocol.PublicCheckTimeout
	}
	port := 443
	if p := pu.Port(); p != "" {
		if port, err = strconv.Atoi(p); err != nil || port < 1 || port > 65535 {
			return protocol.PublicCheckTimeout
		}
	}
	ctx, cancel := context.WithTimeout(ctx, s.cfg.ReachTimeout)
	defer cancel()
	host := pu.Hostname()
	var addrs []netip.Addr
	if a, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{a}
	} else if addrs, err = s.cfg.LookupIP(ctx, host); err != nil {
		return protocol.PublicCheckTimeout
	}
	for _, a := range addrs {
		if a = a.Unmap(); protocol.PublicIPv4(a) {
			return s.checkProof(ctx, srv, netip.AddrPortFrom(a, uint16(port)), host)
		}
	}
	return protocol.PublicCheckTimeout
}

// defaultLookupIP resolves host to IPv4 addresses.
func defaultLookupIP(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
}

// CheckCustomDue checks custom URLs again, least recently checked first, up
// to customBatch: verified ones verified more than reverifyAge ago, and
// unverified ones not checked for customRetry (by the configured clock). A
// failed check makes the URL unverified. It returns the number checked.
func (s *Service) CheckCustomDue(ctx context.Context) (checked int, err error) {
	now := s.cfg.Now()
	ids, err := s.st.ListCustomCheck(ctx, now.Add(-reverifyAge), now.Add(-customRetry), customBatch)
	if err != nil {
		return 0, err
	}
	for _, id := range ids {
		done, err := s.recheckCustom(ctx, id)
		if errors.Is(err, errReverifyBudget) {
			return checked, nil
		}
		if err != nil {
			if ctx.Err() != nil {
				return checked, ctx.Err()
			}
			s.cfg.Logger.Warn("check of a custom URL failed", "server", id, "error", err.Error())
			continue
		}
		if done {
			checked++
		}
	}
	return checked, nil
}

// recheckCustom checks one server's custom URL under its lock, after
// re-reading it.
func (s *Service) recheckCustom(ctx context.Context, id string) (bool, error) {
	unlock := s.locks.lock(id)
	defer unlock()
	srv, err := s.st.GetServer(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	now := s.cfg.Now()
	due := srv.CustomVerified() && srv.CustomVerifiedAt.Before(now.Add(-reverifyAge)) ||
		!srv.CustomVerified() && srv.CustomCheckedAt.Before(now.Add(-customRetry))
	if srv.CustomURL == "" || srv.Blocked() || !due {
		return false, nil // changed since it was listed
	}
	if !s.verifyAll.Allow(globalKey) {
		return false, errReverifyBudget
	}
	result := s.checkCustom(ctx, srv, srv.CustomURL)
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	a := srv.Address()
	a.CustomCheckedAt, a.CustomCheck = now, result
	if result == protocol.PublicCheckOK {
		a.CustomVerifiedAt = now
	} else {
		a.CustomVerifiedAt = time.Time{}
	}
	return true, s.storeAddress(ctx, id, a)
}
