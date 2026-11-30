package api

import (
	"context"
	"errors"
	"time"

	"github.com/yomiwatch/yomi-connect/internal/store"
)

const (
	// staleAge is how long a registration may go without ever setting an
	// address before the janitor removes it.
	staleAge = 7 * 24 * time.Hour
	// staleBatch is how many stale servers are fetched at a time.
	staleBatch = 200
	// inactiveAge is how long a server with an address may go without a
	// signed request before the janitor parks its DNS records. A running
	// yomi-server fetches its configuration at least daily.
	inactiveAge = 90 * 24 * time.Hour
	// touchEvery is how stale last_seen_at may get before a signed request
	// writes it again (one write per server per hour at most).
	touchEvery = time.Hour
)

// RunJanitor removes stale registrations (see CleanupStale) and parks the
// DNS records of inactive servers (see ParkInactive) right away and then
// every interval, until ctx is done.
func (s *Service) RunJanitor(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		s.cleanupAndLog(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *Service) cleanupAndLog(ctx context.Context) {
	removed, failed, err := s.CleanupStale(ctx)
	if err != nil && ctx.Err() == nil {
		s.cfg.Logger.Error("janitor failed", "removed", removed, "failed", failed, "error", err.Error())
	} else if removed > 0 || failed > 0 {
		s.cfg.Logger.Info("janitor removed stale servers", "removed", removed, "failed", failed)
	}
	parked, failed, err := s.ParkInactive(ctx)
	if err != nil && ctx.Err() == nil {
		s.cfg.Logger.Error("janitor failed to park", "parked", parked, "failed", failed, "error", err.Error())
	} else if parked > 0 || failed > 0 {
		s.cfg.Logger.Info("janitor parked inactive servers", "parked", parked, "failed", failed)
	}
}

// ParkInactive removes the DNS records (both A records and the ACME TXT
// values) of servers with a LAN address that made no signed request for
// 90 days (by the configured clock), so registrations that are never used
// again do not keep records in the zone forever. The row stays, with its
// id, key and address: the server's next signed request writes the records
// again (see seen), so a server that was switched off for a long time keeps
// its hostname. It returns the number parked and the number whose records
// could not all be removed (they stay parked; the leftovers are harmless
// and are overwritten when the server returns).
func (s *Service) ParkInactive(ctx context.Context) (parked, failed int, err error) {
	before := s.cfg.Now().Add(-inactiveAge)
	for {
		ids, err := s.st.ListInactive(ctx, before, staleBatch)
		if err != nil {
			return parked, failed, err
		}
		n := 0
		for _, id := range ids {
			ok, err := s.parkOne(ctx, id, before)
			if err != nil {
				if ctx.Err() != nil {
					return parked, failed, ctx.Err()
				}
				failed++
				s.cfg.Logger.Warn("janitor could not remove records of inactive server", "server", id, "error", err.Error())
			}
			if ok {
				n++
			}
		}
		parked += n
		if len(ids) < staleBatch || n == 0 {
			return parked, failed, nil
		}
	}
}

// parkOne parks one server under its lock. The database goes first, on the
// condition that the server is still inactive: a signed request that
// touched it in the meantime wins, and a request after this point sees the
// parked state and writes the records again.
func (s *Service) parkOne(ctx context.Context, id string, before time.Time) (bool, error) {
	unlock := s.locks.lock(id)
	defer unlock()
	ok, err := s.st.Park(ctx, id, before)
	if err != nil || !ok {
		return false, err
	}
	return true, s.removeNames(ctx, id)
}

// seen records a valid signed request of srv (at most once per touchEvery)
// and, if its records were parked, writes them again. Failures are logged
// and retried on the next request; they never fail this one.
func (s *Service) seen(ctx context.Context, srv store.Server, now time.Time) {
	if !srv.DNSParked && now.Sub(srv.LastSeenAt) < touchEvery {
		return
	}
	parked, err := s.st.Touch(ctx, srv.ID, now)
	if err != nil {
		s.cfg.Logger.Error("could not record server activity", "server", srv.ID, "error", err.Error())
		return
	}
	if parked {
		s.unpark(ctx, srv.ID)
	}
}

// unpark writes the records of a parked server again: lan.<id> and <id>
// both point at its LAN IP (a public address needs a new check, which the
// server's next update brings), as Unblock does.
func (s *Service) unpark(ctx context.Context, id string) {
	unlock := s.locks.lock(id)
	defer unlock()
	srv, err := s.st.GetServer(ctx, id)
	if err != nil || !srv.DNSParked || srv.Blocked() {
		return
	}
	lanSet := false
	if srv.LANIP != "" && srv.CustomURL == "" {
		for _, name := range []string{s.lanHostname(id), s.hostname(id)} {
			ip := srv.LANIP
			if name == s.hostname(id) {
				ip = srv.RecordIP()
			}
			if err := s.dns.SetA(ctx, name, ip); err != nil {
				s.dnsFailed("set-a", id, err)
				return
			}
		}
		lanSet = true
	}
	if err := s.st.Unpark(ctx, id, lanSet); err != nil {
		s.cfg.Logger.Error("could not unpark server", "server", id, "error", err.Error())
		return
	}
	s.cfg.Logger.Info("server active again; DNS records restored", "server", id)
}

// CleanupStale removes servers that never set an address and registered
// more than 7 days ago (by the configured clock): first their DNS records
// (the A record and all TXT values), then the row. A server whose DNS
// records cannot be removed is kept for the next run. It returns the
// number removed and the number that failed.
func (s *Service) CleanupStale(ctx context.Context) (removed, failed int, err error) {
	before := s.cfg.Now().Add(-staleAge)
	for {
		ids, err := s.st.ListStale(ctx, before, staleBatch)
		if err != nil {
			return removed, failed, err
		}
		n := 0
		for _, id := range ids {
			ok, err := s.removeStale(ctx, id, before)
			if err != nil {
				if ctx.Err() != nil {
					return removed, failed, ctx.Err()
				}
				failed++
				s.cfg.Logger.Warn("janitor could not remove server", "server", id, "error", err.Error())
				continue
			}
			if ok {
				n++
			}
		}
		removed += n
		// Stop on a short batch, or when nothing in a full batch could be
		// removed (it would only be listed again).
		if len(ids) < staleBatch || n == 0 {
			return removed, failed, nil
		}
	}
}

// removeStale removes one server under its lock, after checking it is
// still stale (it may have set an address since it was listed).
func (s *Service) removeStale(ctx context.Context, id string, before time.Time) (bool, error) {
	unlock := s.locks.lock(id)
	defer unlock()
	srv, err := s.st.GetServer(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if srv.LANIP != "" || srv.PublicIP != "" || srv.CustomURL != "" || !srv.CreatedAt.Before(before) {
		return false, nil
	}
	if err := s.dns.DeleteA(ctx, s.hostname(id)); err != nil {
		s.dnsFailed("delete-a", id, err)
		return false, err
	}
	if err := s.dns.ClearTXT(ctx, s.challengeName(id)); err != nil {
		s.dnsFailed("clear-txt", id, err)
		return false, err
	}
	return s.st.DeleteStale(ctx, id, before)
}
