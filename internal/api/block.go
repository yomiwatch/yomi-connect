package api

import (
	"context"
	"net/http"
	"time"

	"github.com/yomiwatch/yomi-connect-sdk-go/protocol"
)

// Block is the operator's kill switch for abuse (yomi-connect block): it
// marks server id as blocked with reason, then deletes both A records and
// the ACME TXT values. From then on every signed request of the server,
// pairing claims included, gets 403 server_blocked. The block is stored
// first, so a request that is already under way (also in another process)
// notices it when it stores its result and removes what it wrote. Blocking
// again is harmless and retries the DNS deletes. Unknown ids give
// store.ErrNotFound.
func (s *Service) Block(ctx context.Context, id, reason string) error {
	unlock := s.locks.lock(id)
	defer unlock()
	if err := s.st.Block(ctx, id, reason, s.cfg.Now()); err != nil {
		return err
	}
	if err := s.removeNames(ctx, id); err != nil {
		return err
	}
	s.cfg.Logger.Warn("server blocked", "server", id, "reason", reason)
	return nil
}

// Unblock lifts a block (yomi-connect unblock): both names point at the
// stored LAN IP again (a custom URL has none). A public address needs a new
// check, which the server's next update brings. The records are written
// before the block is cleared, so a DNS failure leaves the server blocked
// and Unblock can simply be run again.
func (s *Service) Unblock(ctx context.Context, id string) error {
	unlock := s.locks.lock(id)
	defer unlock()
	srv, err := s.st.GetServer(ctx, id)
	if err != nil {
		return err
	}
	a := srv.Address()
	a.PublicVerifiedAt, a.PublicCheckedAt, a.PublicCheck = time.Time{}, time.Time{}, ""
	if srv.LANIP != "" && srv.CustomURL == "" {
		for _, name := range []string{s.lanHostname(id), s.hostname(id)} {
			if err := s.dns.SetA(ctx, name, srv.LANIP); err != nil {
				s.dnsFailed("set-a", id, err)
				return err
			}
		}
		a.LANRecordSet = true
	}
	if err := s.st.Unblock(ctx, id); err != nil {
		return err
	}
	if err := s.st.SetAddress(ctx, id, a); err != nil {
		return err
	}
	s.cfg.Logger.Warn("server unblocked", "server", id, "previousReason", srv.BlockedReason)
	return nil
}

func serverBlocked(w http.ResponseWriter) {
	writeError(w, http.StatusForbidden, protocol.CodeServerBlocked, "this server has been blocked by the operator of Yomi Connect; contact "+AbuseContact)
}

// AbuseContact is where abuse of a name under the zone is reported.
const AbuseContact = "abuse@yomi.watch"
