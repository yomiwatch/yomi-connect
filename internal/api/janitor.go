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
)

// RunJanitor removes stale registrations (see CleanupStale) right away and
// then every interval, until ctx is done.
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
		return
	}
	if removed > 0 || failed > 0 {
		s.cfg.Logger.Info("janitor removed stale servers", "removed", removed, "failed", failed)
	}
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
	if srv.LANIP != "" || srv.CustomURL != "" || !srv.CreatedAt.Before(before) {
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
