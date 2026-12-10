// Package api is the HTTP API of Yomi Connect.
package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"time"

	"github.com/yomiwatch/yomi-connect-sdk-go/protocol"
	"github.com/yomiwatch/yomi-connect/internal/dns"
	"github.com/yomiwatch/yomi-connect/internal/ids"
	"github.com/yomiwatch/yomi-connect/internal/pairing"
	"github.com/yomiwatch/yomi-connect/internal/ratelimit"
	"github.com/yomiwatch/yomi-connect/internal/store"
	"github.com/yomiwatch/yomi-connect/internal/web"
)

// Config configures the API.
type Config struct {
	Zone    string // e.g. "yomi.direct"
	TMDBKey string
	// AllowedOrigins are the CORS origins for the TV's pairing endpoints;
	// "*" allows any origin. Empty: no CORS headers.
	AllowedOrigins []string
	// TrustedProxies may set X-Forwarded-For; nil means loopback.
	TrustedProxies []netip.Prefix
	// Now provides the time (for tests); nil means time.Now.
	Now func() time.Time
	// MaxFailedClaims is the number of failed claims (unknown or malformed
	// code) per hour by new servers (registered less than 24 hours ago)
	// combined; 0 means 3000. Established servers share a second pool of
	// MaxEstablishedFailedClaims. Exhausting one pool only blocks claims by
	// its own class, so a flood of guesses from fresh registrations cannot
	// lock out established servers, and the guess bound stays at the sum of
	// both pools per hour. In addition, every server and every IP (IPv6 per
	// /48) has its own budget of 20 failed claims per hour, so a single
	// party cannot use up a pool.
	MaxFailedClaims int
	// MaxEstablishedFailedClaims is the pool for established servers; 0
	// means the same as MaxFailedClaims.
	MaxEstablishedFailedClaims int
	// Version is reported by GET /healthz; empty means "dev".
	Version string
	// Logger receives operational errors (e.g. DNS provider failures); nil
	// means slog.Default().
	Logger *slog.Logger
	// DialReach dials the server for a reachability check (network is
	// always "tcp4"); nil means a net.Dialer with a 5 s timeout.
	DialReach func(ctx context.Context, network, addr string) (net.Conn, error)
	// ReachTimeout bounds a whole reachability check (dial and TLS
	// handshake), and a whole check of a public address (also the proof
	// request); 0 means protocol.ReachabilityTimeout. Tests shorten it.
	ReachTimeout time.Duration
	// VerifyRoots are the CAs a server's certificate must chain to before
	// its public address is published or its custom URL verified; nil
	// means the system roots.
	VerifyRoots *x509.CertPool
	// LookupIP resolves a custom URL's host to IPv4 addresses for its
	// check; nil means the system resolver.
	LookupIP func(ctx context.Context, host string) ([]netip.Addr, error)
}

// Limits. Per-IP limits use limitKey (IPv4 address, IPv6 /64) unless they
// say /48 (prefixKey: IPv4 address, IPv6 /48).
const (
	registerPer64, registerPer48, registerGlobal = 5, 20, 500 // per hour
	pairStartPer64, pairStartPer48               = 30, 300    // per hour
	pollPer64                                    = 120        // per minute
	claimPerServer, claimPer64                   = 10, 10     // per minute
	failedPerServer, failedPer48                 = 20, 20     // per hour
	defaultMaxFailedClaims                       = 3000       // per hour, per pool (new / established)
	acmePerServer                                = 20         // set + clear, per hour
	acmeSetPer48, acmeSetGlobal                  = 60, 500    // set only, per hour
	addressPerServer                             = 40         // per hour
	configPerServer, configPer64                 = 30, 60     // per hour
	signedPer64                                  = 600        // signed requests, per minute
	reachPerServer, reachGlobal                  = 10, 1000   // reachability checks, per hour
	reachPerIP                                   = 20         // reachability checks, per hour per source (prefixKey)
	rememberPer64                                = 60         // GET /remember, per minute

	// newServerAge is how long a server counts as new for the global pools
	// of failed claims.
	newServerAge = 24 * time.Hour
	// replayPerServer and replayEntries bound the replay cache per server
	// and in total.
	replayPerServer, replayEntries = 128, 1_000_000
)

// Service is the HTTP API of Yomi Connect. It is an http.Handler; call
// RunJanitor to remove stale registrations in the background.
type Service struct {
	cfg     Config
	st      *store.Store
	dns     dns.Provider
	pair    *pairing.Manager
	proxies []netip.Prefix
	mux     *http.ServeMux
	locks   *serverLocks
	replay  *replayCache

	register, register48, registerAll *ratelimit.Limiter
	pairStart, pairStart48, poll      *ratelimit.Limiter
	claim, claimIP                    *ratelimit.Limiter
	failedServer, failedIP            *ratelimit.Limiter
	failedNew, failedOld              *ratelimit.Limiter // global pools, key "global"
	acme, acmeSetIP, acmeSetAll       *ratelimit.Limiter
	address, configServer, configIP   *ratelimit.Limiter
	signedIP                          *ratelimit.Limiter
	reach, reachIP, reachAll          *ratelimit.Limiter
	verify, verifyIP, verifyAll       *ratelimit.Limiter // checks of public addresses and custom URLs
	remember                          *ratelimit.Limiter // GET /remember
}

// New returns the API.
func New(cfg Config, st *store.Store, d dns.Provider, p *pairing.Manager) *Service {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Version == "" {
		cfg.Version = "dev"
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.DialReach == nil {
		cfg.DialReach = (&net.Dialer{Timeout: 5 * time.Second}).DialContext
	}
	if cfg.LookupIP == nil {
		cfg.LookupIP = defaultLookupIP
	}
	if cfg.ReachTimeout <= 0 {
		cfg.ReachTimeout = protocol.ReachabilityTimeout
	}
	s := &Service{cfg: cfg, st: st, dns: d, pair: p, proxies: cfg.TrustedProxies,
		locks: newServerLocks(), replay: newReplayCache(replayPerServer, replayEntries)}
	if s.proxies == nil {
		s.proxies = defaultTrustedProxies
	}
	lim := func(n int, per time.Duration) *ratelimit.Limiter { return ratelimit.New(n, per, cfg.Now) }
	s.register = lim(registerPer64, time.Hour)
	s.register48 = lim(registerPer48, time.Hour)
	s.registerAll = lim(registerGlobal, time.Hour)
	s.pairStart = lim(pairStartPer64, time.Hour)
	s.pairStart48 = lim(pairStartPer48, time.Hour)
	s.poll = lim(pollPer64, time.Minute)
	s.claim = lim(claimPerServer, time.Minute)
	s.claimIP = lim(claimPer64, time.Minute)
	maxFailed := cfg.MaxFailedClaims
	if maxFailed <= 0 {
		maxFailed = defaultMaxFailedClaims
	}
	maxOld := cfg.MaxEstablishedFailedClaims
	if maxOld <= 0 {
		maxOld = maxFailed
	}
	s.failedNew = lim(maxFailed, time.Hour)
	s.failedOld = lim(maxOld, time.Hour)
	s.failedServer = lim(failedPerServer, time.Hour)
	s.failedIP = lim(failedPer48, time.Hour)
	s.acme = lim(acmePerServer, time.Hour)
	s.acmeSetIP = lim(acmeSetPer48, time.Hour)
	s.acmeSetAll = lim(acmeSetGlobal, time.Hour)
	s.address = lim(addressPerServer, time.Hour)
	s.configServer = lim(configPerServer, time.Hour)
	s.configIP = lim(configPer64, time.Hour)
	s.signedIP = lim(signedPer64, time.Minute)
	s.reach = lim(reachPerServer, time.Hour)
	s.reachIP = lim(reachPerIP, time.Hour)
	s.reachAll = lim(reachGlobal, time.Hour)
	s.verify = lim(verifyPerServer, time.Hour)
	s.verifyIP = lim(verifyPerIP, time.Hour)
	s.verifyAll = lim(verifyGlobal, time.Hour)
	s.remember = lim(rememberPer64, time.Minute)
	s.routes()
	return s
}

func (s *Service) routes() {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("POST /v1/servers", s.handleRegister)
	mux.HandleFunc("PUT /v1/servers/{id}/address", s.signed(true, s.handleAddress))
	mux.HandleFunc("PUT /v1/servers/{id}/acme-challenge", s.signed(true, s.handleSetChallenge))
	mux.HandleFunc("DELETE /v1/servers/{id}/acme-challenge", s.signed(true, s.handleClearChallenge))
	mux.HandleFunc("POST /v1/servers/{id}/reachability", s.signed(true, s.handleReachability))
	mux.HandleFunc("POST /v1/pair", s.cors(s.handlePairStart))
	mux.HandleFunc("GET /v1/pair/{token}", s.cors(s.handlePoll))
	// GET patterns also match HEAD. A HEAD poll would start the poll window
	// without anyone reading the result, so refuse it.
	mux.HandleFunc("HEAD /v1/pair/{token}", s.cors(methodNotAllowed("GET, OPTIONS")))
	mux.HandleFunc("OPTIONS /v1/pair", s.cors(preflight))
	mux.HandleFunc("OPTIONS /v1/pair/{token}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("token") == "claim" { // server-to-service, no CORS
			writeError(w, http.StatusNotFound, protocol.CodeNotFound, "not found")
			return
		}
		s.cors(preflight)(w, r)
	})
	mux.HandleFunc("POST /v1/pair/claim", s.signed(false, s.handleClaim))
	mux.HandleFunc("GET /v1/config", s.signed(false, s.handleConfig))
	// The pages (see package web). /remember is limited per IP (IPv6 per /64)
	// because every request may look up the database.
	pages := web.Handler(web.Config{
		Known: s.KnownOrigin,
		Limit: func(r *http.Request) bool { return s.remember.Allow(limitKey(s.clientIP(r))) },
	})
	for _, p := range web.Patterns {
		mux.Handle(p, pages)
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, protocol.CodeNotFound, "not found")
	})
	s.mux = mux
}

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.mux.ServeHTTP(w, r) }

func methodNotAllowed(allow string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", allow)
		writeError(w, http.StatusMethodNotAllowed, protocol.CodeMethodNotAllowed, "method not allowed")
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// writeError writes {"error": message, "code": code}. code is one of the
// protocol.Code* constants.
func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, protocol.ErrorResponse{Message: message, Code: code})
}

func tooMany(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "60")
	writeError(w, http.StatusTooManyRequests, protocol.CodeRateLimited, "too many requests, try again later")
}

func decode(w http.ResponseWriter, body []byte, v any) bool {
	if err := json.Unmarshal(body, v); err != nil {
		writeError(w, http.StatusBadRequest, protocol.CodeInvalidJSON, "invalid JSON")
		return false
	}
	return true
}

func (s *Service) cors(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Add("Vary", "Origin")
		if origin := r.Header.Get("Origin"); origin != "" {
			if slices.Contains(s.cfg.AllowedOrigins, "*") {
				h.Set("Access-Control-Allow-Origin", "*")
			} else if slices.Contains(s.cfg.AllowedOrigins, origin) {
				h.Set("Access-Control-Allow-Origin", origin)
			}
		}
		next(w, r)
	}
}

func preflight(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	h.Set("Access-Control-Allow-Headers", "content-type")
	h.Set("Access-Control-Max-Age", "600")
	w.WriteHeader(http.StatusNoContent)
}

// handleHealthz reports whether the database answers. It is meant for the
// deploy check and the watchdog: no rate limit, no CORS, no auth.
func (s *Service) handleHealthz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.st.Ping(ctx); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, struct {
			Status string `json:"status"`
		}{"unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Status  string `json:"status"`
		Version string `json:"version"`
	}{"ok", s.cfg.Version})
}

func (s *Service) handleRegister(w http.ResponseWriter, r *http.Request) {
	ip := s.clientIP(r)
	if !allowNested(s.register, limitKey(ip), s.register48, prefixKey(ip)) {
		tooMany(w)
		return
	}
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	var req protocol.RegisterRequest
	if !decode(w, body, &req) {
		return
	}
	key, err := base64.RawURLEncoding.Strict().DecodeString(req.PublicKey)
	if err != nil || len(key) != ed25519.PublicKeySize || smallOrderKey(key) {
		writeError(w, http.StatusBadRequest, protocol.CodeInvalidPublicKey, "invalid public key")
		return
	}
	// The global cap is counted last, so only valid requests from callers
	// within their own budget can use it up.
	if !s.registerAll.Allow(globalKey) {
		tooMany(w)
		return
	}
	for range 3 {
		id := ids.NewServerID()
		err := s.st.CreateServer(r.Context(), id, ed25519.PublicKey(key), s.cfg.Now())
		if errors.Is(err, store.ErrExists) {
			continue
		}
		if errors.Is(err, store.ErrKeyTaken) {
			writeError(w, http.StatusConflict, protocol.CodePublicKeyTaken, "this public key is already registered")
			return
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, protocol.CodeInternal, "internal error")
			return
		}
		writeJSON(w, http.StatusCreated, protocol.RegisterResponse{ID: id, Hostname: s.hostname(id)})
		return
	}
	writeError(w, http.StatusInternalServerError, protocol.CodeIDAllocationFailed, "could not assign an id")
}

func (s *Service) hostname(id string) string { return id + "." + s.cfg.Zone }

func (s *Service) challengeName(id string) string { return "_acme-challenge." + s.hostname(id) }

// lockServer takes the per-server lock and re-reads the server, so DNS and
// database changes for one server never interleave and decisions use the
// current state. A server blocked in the meantime gets 403
// server_blocked. On failure the response has been written and ok is
// false; otherwise the caller must call unlock.
func (s *Service) lockServer(w http.ResponseWriter, r *http.Request, id string) (cur store.Server, unlock func(), ok bool) {
	unlock = s.locks.lock(id)
	cur, err := s.st.GetServer(r.Context(), id)
	if err == nil && cur.Blocked() { // blocked in the meantime
		unlock()
		serverBlocked(w)
		return store.Server{}, nil, false
	}
	if err == nil {
		return cur, unlock, true
	}
	unlock()
	if errors.Is(err, store.ErrNotFound) { // removed in the meantime
		unauthorized(w)
	} else {
		writeError(w, http.StatusInternalServerError, protocol.CodeInternal, "internal error")
	}
	return store.Server{}, nil, false
}

func (s *Service) handleAddress(w http.ResponseWriter, r *http.Request, srv store.Server, body []byte) {
	if !s.address.Allow(srv.ID) {
		tooMany(w)
		return
	}
	var req protocol.AddressRequest
	if !decode(w, body, &req) {
		return
	}
	switch {
	case req.CustomURL != "" && (req.LANIP != "" || req.Port != 0 || req.PublicPort != 0):
		writeError(w, http.StatusBadRequest, protocol.CodeInvalidAddressRequest, "provide either a LAN address with a port or a custom URL")
	case req.CustomURL != "":
		u, err := protocol.NormalizeCustomURL(req.CustomURL, s.cfg.Zone)
		if err != nil {
			writeError(w, http.StatusBadRequest, protocol.CodeInvalidCustomURL, err.Error())
			return
		}
		s.setCustomURL(w, r, srv.ID, u)
	case req.LANIP != "":
		if !protocol.ValidPrivateIPv4(req.LANIP) {
			writeError(w, http.StatusBadRequest, protocol.CodeInvalidLANIP, "LAN address must be a private IPv4 address")
			return
		}
		if req.Port < 1 || req.Port > 65535 {
			writeError(w, http.StatusBadRequest, protocol.CodeInvalidPort, "port must be between 1 and 65535")
			return
		}
		if req.PublicPort < 0 || req.PublicPort > 65535 {
			writeError(w, http.StatusBadRequest, protocol.CodeInvalidPort, "public port must be between 1 and 65535")
			return
		}
		a := store.Address{LANIP: req.LANIP, Port: req.Port}
		if req.PublicPort > 0 {
			// The public address is where this request comes from; the
			// server never names it, so it cannot point the name elsewhere.
			ip := s.clientIP(r)
			if !protocol.PublicIPv4(ip) {
				writeError(w, http.StatusBadRequest, protocol.CodeNoPublicIP, "the request did not come from a public IPv4 address")
				return
			}
			a.PublicIP, a.PublicPort = ip.String(), req.PublicPort
		}
		s.setLANAddress(w, r, srv.ID, a)
	case req.PublicPort > 0:
		// No LAN IP: a server on a VPS, reachable on its public address only.
		if req.Port != req.PublicPort || req.Port < 1 || req.Port > 65535 {
			writeError(w, http.StatusBadRequest, protocol.CodeInvalidAddressRequest, "a server without a LAN address needs the same port and public port")
			return
		}
		ip := s.clientIP(r)
		if !protocol.PublicIPv4(ip) {
			writeError(w, http.StatusBadRequest, protocol.CodeNoPublicIP, "the request did not come from a public IPv4 address")
			return
		}
		s.setLANAddress(w, r, srv.ID, store.Address{Port: req.Port, PublicIP: ip.String(), PublicPort: req.PublicPort})
	default:
		writeError(w, http.StatusBadRequest, protocol.CodeInvalidAddressRequest, "provide either a LAN address with a port or a custom URL")
	}
}

func (s *Service) lanHostname(id string) string { return "lan." + s.hostname(id) }

// setCustomURL checks the (normalized) custom URL (verifyCustom; the answer
// does not depend on the result), stores it and then removes both A
// records, which would otherwise keep pointing at the old address. The
// database goes first so the stored LAN IP never claims a record that is
// gone; the deletes run every time, so a retry after a DNS failure still
// removes a leftover record.
func (s *Service) setCustomURL(w http.ResponseWriter, r *http.Request, id, u string) {
	cur, unlock, ok := s.lockServer(w, r, id)
	if !ok {
		return
	}
	defer unlock()
	if err := s.st.SetAddress(r.Context(), id, s.verifyCustom(r.Context(), cur, u, prefixKey(s.clientIP(r)))); errors.Is(err, store.ErrBlocked) {
		serverBlocked(w)
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, protocol.CodeInternal, "internal error")
		return
	}
	for _, name := range []string{s.hostname(id), s.lanHostname(id)} {
		if err := s.dns.DeleteA(r.Context(), name); err != nil {
			s.dnsFailed("delete-a", id, err)
			writeError(w, http.StatusBadGateway, protocol.CodeDNSFailed, "DNS record could not be deleted")
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// setLANAddress points lan.<id> at the LAN IP and <id> at the public IP
// once verified (see verifyAddress), or else the LAN IP, then stores the
// address. DNS is only called for a record whose IP changes, or for a
// lan.<id> record never written (a new port alone is only stored): the
// stored state never runs ahead of DNS, and the per-server lock keeps it
// that way.
func (s *Service) setLANAddress(w http.ResponseWriter, r *http.Request, id string, a store.Address) {
	cur, unlock, ok := s.lockServer(w, r, id)
	if !ok {
		return
	}
	defer unlock()
	if a.PublicIP != "" {
		a = s.verifyAddress(r.Context(), cur, a, prefixKey(s.clientIP(r)))
	}
	// Servers registered before the LAN name have no lan.<id> record yet:
	// write it on their first update, even with an unchanged LAN IP.
	if a.LANIP == "" {
		// No LAN (a VPS): there is no lan.<id> name, and a former one goes.
		if cur.LANRecordSet {
			if err := s.dns.DeleteA(r.Context(), s.lanHostname(id)); err != nil {
				s.dnsFailed("delete-a", id, err)
				writeError(w, http.StatusBadGateway, protocol.CodeDNSFailed, "DNS record could not be deleted")
				return
			}
		}
	} else {
		if a.LANIP != cur.LANIP || !cur.LANRecordSet {
			if err := s.dns.SetA(r.Context(), s.lanHostname(id), a.LANIP); err != nil {
				s.dnsFailed("set-a", id, err)
				writeError(w, http.StatusBadGateway, protocol.CodeDNSFailed, "DNS record could not be set")
				return
			}
		}
		a.LANRecordSet = true
	}
	if target := addressRecordIP(a); target != cur.RecordIP() {
		var err error
		if target == "" {
			err = s.dns.DeleteA(r.Context(), s.hostname(id))
		} else {
			err = s.dns.SetA(r.Context(), s.hostname(id), target)
		}
		if err != nil {
			s.dnsFailed("set-a", id, err)
			writeError(w, http.StatusBadGateway, protocol.CodeDNSFailed, "DNS record could not be set")
			return
		}
	}
	if err := s.storeAddress(r.Context(), id, a); errors.Is(err, store.ErrBlocked) {
		serverBlocked(w)
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, protocol.CodeInternal, "internal error")
		return
	}
	res := protocol.AddressResponse{Hostname: s.hostname(id)}
	if a.LANIP != "" {
		res.LANHostname = s.lanHostname(id)
	}
	if a.PublicPort > 0 {
		res.PublicCheck = a.PublicCheck
		if !a.PublicVerifiedAt.IsZero() {
			res.PublicIP = a.PublicIP
		}
	}
	writeJSON(w, http.StatusOK, res)
}

// dnsFailed logs a DNS provider error, so a wrong API key or a missing zone
// shows up in the service log. Provider errors never contain credentials.
func (s *Service) dnsFailed(op, serverID string, err error) {
	s.cfg.Logger.Error("dns provider failed", "op", op, "server", serverID, "error", err.Error())
}

// validChallenge accepts an ACME DNS-01 value: 1–255 base64url characters.
func validChallenge(v string) bool {
	if v == "" || len(v) > 255 {
		return false
	}
	for _, c := range v {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func (s *Service) challenge(w http.ResponseWriter, srv store.Server, body []byte) (string, bool) {
	if !s.acme.Allow(srv.ID) {
		tooMany(w)
		return "", false
	}
	var req protocol.ChallengeRequest
	if !decode(w, body, &req) {
		return "", false
	}
	if !validChallenge(req.Value) {
		writeError(w, http.StatusBadRequest, protocol.CodeInvalidChallenge, "invalid challenge value")
		return "", false
	}
	return req.Value, true
}

func (s *Service) handleSetChallenge(w http.ResponseWriter, r *http.Request, srv store.Server, body []byte) {
	v, ok := s.challenge(w, srv, body)
	if !ok {
		return
	}
	// Setting a challenge leads to a Let's Encrypt validation, and Let's
	// Encrypt limits the whole zone: cap it per IP prefix and overall too.
	if !s.acmeSetIP.Allow(prefixKey(s.clientIP(r))) || !s.acmeSetAll.Allow(globalKey) {
		tooMany(w)
		return
	}
	_, unlock, ok := s.lockServer(w, r, srv.ID)
	if !ok {
		return
	}
	defer unlock()
	err := s.dns.SetTXT(r.Context(), s.challengeName(srv.ID), v)
	if errors.Is(err, dns.ErrTooManyTXT) {
		writeError(w, http.StatusConflict, protocol.CodeTooManyChallenges, "too many pending ACME challenges; clear old ones first")
		return
	}
	if err != nil {
		s.dnsFailed("set-txt", srv.ID, err)
		writeError(w, http.StatusBadGateway, protocol.CodeDNSFailed, "DNS record could not be set")
		return
	}
	// Blocked from another process meanwhile: take the value away again.
	if now, err := s.st.GetServer(r.Context(), srv.ID); err == nil && now.Blocked() {
		s.removeNames(r.Context(), srv.ID)
		serverBlocked(w)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) handleClearChallenge(w http.ResponseWriter, r *http.Request, srv store.Server, body []byte) {
	v, ok := s.challenge(w, srv, body)
	if !ok {
		return
	}
	_, unlock, ok := s.lockServer(w, r, srv.ID)
	if !ok {
		return
	}
	defer unlock()
	if err := s.dns.DeleteTXT(r.Context(), s.challengeName(srv.ID), v); err != nil {
		s.dnsFailed("delete-txt", srv.ID, err)
		writeError(w, http.StatusBadGateway, protocol.CodeDNSFailed, "DNS record could not be deleted")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) handlePairStart(w http.ResponseWriter, r *http.Request) {
	ip := s.clientIP(r)
	prefix := prefixKey(ip)
	if !allowNested(s.pairStart, limitKey(ip), s.pairStart48, prefix) {
		tooMany(w)
		return
	}
	// The body is optional: older TVs send none. A TV that binds the code
	// sends the hash of its secret, which the claiming server gets back.
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	var req protocol.PairStartRequest
	if len(bytes.TrimSpace(body)) > 0 && !decode(w, body, &req) {
		return
	}
	if req.SecretHash != "" && !protocol.ValidSecretHash(req.SecretHash) {
		writeError(w, http.StatusBadRequest, protocol.CodeInvalidSecretHash, "secretHash must be base64url (no padding) of a SHA-256 hash")
		return
	}
	code, token, expires, err := s.pair.Start(prefix, req.SecretHash)
	switch {
	case errors.Is(err, pairing.ErrPrefixFull):
		tooMany(w)
		return
	case errors.Is(err, pairing.ErrFull):
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusServiceUnavailable, protocol.CodeTooManyPendingCodes, "too many pending pairing codes, try again later")
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, protocol.CodeInternal, "internal error")
		return
	}
	writeJSON(w, http.StatusCreated, protocol.PairStartResponse{Code: code, PollToken: token, ExpiresAt: expires})
}

func (s *Service) handlePoll(w http.ResponseWriter, r *http.Request) {
	if !s.poll.Allow(limitKey(s.clientIP(r))) {
		tooMany(w)
		return
	}
	got, err := s.pair.Poll(r.PathValue("token"))
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, protocol.PairPollResponse{ServerURL: got.ServerURL, LANURL: got.LANURL})
	case errors.Is(err, pairing.ErrPending):
		writeJSON(w, http.StatusAccepted, struct{}{})
	case errors.Is(err, pairing.ErrExpired):
		writeError(w, http.StatusGone, protocol.CodePairingCodeExpired, "pairing code expired")
	case errors.Is(err, pairing.ErrUnknown):
		writeError(w, http.StatusNotFound, protocol.CodePairingUnknown, "unknown pairing")
	default:
		writeError(w, http.StatusInternalServerError, protocol.CodeInternal, "internal error")
	}
}

const globalKey = "global"

// isNew reports whether srv registered less than newServerAge ago.
func (s *Service) isNew(srv store.Server) bool {
	return s.cfg.Now().Sub(srv.CreatedAt) < newServerAge
}

func (s *Service) handleClaim(w http.ResponseWriter, r *http.Request, srv store.Server, body []byte) {
	// Both limits count every request (no short-circuiting), so switching
	// server or IP does not yield extra attempts.
	ip := s.clientIP(r)
	okServer := s.claim.Allow(srv.ID)
	okIP := s.claimIP.Allow(limitKey(ip))
	if !okServer || !okIP {
		tooMany(w)
		return
	}
	var req protocol.ClaimRequest
	if !decode(w, body, &req) {
		return
	}
	serverURL := srv.URL(s.cfg.Zone)
	if serverURL == "" {
		writeError(w, http.StatusPreconditionFailed, protocol.CodeNoAddress, "set an address first")
		return
	}
	// Separate budget of failed claims per server and per IP (IPv6 per /48):
	// once that is used up, the caller no longer reaches the pairing or the
	// global cap.
	ipKey := prefixKey(ip)
	if s.failedServer.Exhausted(srv.ID) || s.failedIP.Exhausted(ipKey) {
		tooMany(w)
		return
	}
	// Global cap on guessing, in two pools: new servers share one,
	// established servers the other. If a server's pool already had too
	// many failed claims this hour, the pairing is not even consulted.
	pool := s.failedOld
	if s.isNew(srv) {
		pool = s.failedNew
	}
	if pool.Exhausted(globalKey) {
		tooMany(w)
		return
	}
	failed := func() {
		s.failedServer.Allow(srv.ID)
		s.failedIP.Allow(ipKey)
		pool.Allow(globalKey)
	}
	code, ok := protocol.NormalizeCode(req.Code)
	if !ok {
		failed()
		writeError(w, http.StatusNotFound, protocol.CodePairingCodeUnknown, "unknown pairing code")
		return
	}
	secretHash, err := s.pair.Claim(code, pairing.Claimed{ServerURL: serverURL, LANURL: srv.LANURL(s.cfg.Zone)})
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, protocol.ClaimResponse{SecretHash: secretHash})
	case errors.Is(err, pairing.ErrUnknown):
		failed()
		writeError(w, http.StatusNotFound, protocol.CodePairingCodeUnknown, "unknown pairing code")
	case errors.Is(err, pairing.ErrExpired):
		writeError(w, http.StatusGone, protocol.CodePairingCodeExpired, "pairing code expired")
	case errors.Is(err, pairing.ErrClaimed):
		writeError(w, http.StatusConflict, protocol.CodePairingCodeClaimed, "pairing code has already been used")
	default:
		writeError(w, http.StatusInternalServerError, protocol.CodeInternal, "internal error")
	}
}

func (s *Service) handleConfig(w http.ResponseWriter, r *http.Request, srv store.Server, body []byte) {
	// Both limits count every request, like claims.
	okServer := s.configServer.Allow(srv.ID)
	okIP := s.configIP.Allow(limitKey(s.clientIP(r)))
	if !okServer || !okIP {
		tooMany(w)
		return
	}
	writeJSON(w, http.StatusOK, protocol.ConfigResponse{TMDBKey: s.cfg.TMDBKey})
}
