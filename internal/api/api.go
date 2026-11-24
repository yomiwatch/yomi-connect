// Package api is the HTTP API of Yomi Connect.
package api

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"time"

	"github.com/yomiwatch/yomi-connect/internal/dns"
	"github.com/yomiwatch/yomi-connect/internal/ids"
	"github.com/yomiwatch/yomi-connect/internal/pairing"
	"github.com/yomiwatch/yomi-connect/internal/ratelimit"
	"github.com/yomiwatch/yomi-connect/internal/store"
	"github.com/yomiwatch/yomi-connect/protocol"
)

// Config configures the API.
type Config struct {
	Zone    string // e.g. "s.yomi.watch"
	TMDBKey string
	// AllowedOrigins are the CORS origins for the TV's pairing endpoints;
	// "*" allows any origin. Empty: no CORS headers.
	AllowedOrigins []string
	// TrustedProxies may set X-Forwarded-For; nil means loopback.
	TrustedProxies []netip.Prefix
	// Now provides the time (for tests); nil means time.Now.
	Now func() time.Time
	// MaxFailedClaims is the number of failed claims (unknown or malformed
	// code) per hour across all servers combined; 0 means 3000. In addition,
	// every server and every IP (IPv6 per /48) has its own budget of 20
	// failed claims per hour, so a single party cannot use up the global cap.
	MaxFailedClaims int
	// Version is reported by GET /healthz; empty means "dev".
	Version string
	// Logger receives operational errors (e.g. DNS provider failures); nil
	// means slog.Default().
	Logger *slog.Logger
}

type api struct {
	cfg     Config
	st      *store.Store
	dns     dns.Provider
	pair    *pairing.Manager
	proxies []netip.Prefix

	register, pairStart, poll, claim, claimIP, acme, address *ratelimit.Limiter
	failedServer, failedIP                                   *ratelimit.Limiter
	failedClaims                                             *ratelimit.Limiter // key "global"
}

// New returns the HTTP handler for the API.
func New(cfg Config, st *store.Store, d dns.Provider, p *pairing.Manager) http.Handler {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Version == "" {
		cfg.Version = "dev"
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	a := &api{cfg: cfg, st: st, dns: d, pair: p, proxies: cfg.TrustedProxies}
	if a.proxies == nil {
		a.proxies = defaultTrustedProxies
	}
	a.register = ratelimit.New(5, time.Hour, cfg.Now)
	a.pairStart = ratelimit.New(30, time.Hour, cfg.Now)
	a.poll = ratelimit.New(120, time.Minute, cfg.Now)
	a.claim = ratelimit.New(10, time.Minute, cfg.Now)
	a.claimIP = ratelimit.New(10, time.Minute, cfg.Now)
	maxFailed := cfg.MaxFailedClaims
	if maxFailed <= 0 {
		maxFailed = 3000
	}
	a.failedClaims = ratelimit.New(maxFailed, time.Hour, cfg.Now)
	a.failedServer = ratelimit.New(20, time.Hour, cfg.Now)
	a.failedIP = ratelimit.New(20, time.Hour, cfg.Now)
	a.acme = ratelimit.New(20, time.Hour, cfg.Now)
	a.address = ratelimit.New(20, time.Hour, cfg.Now)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", a.handleHealthz)
	mux.HandleFunc("POST /v1/servers", a.handleRegister)
	mux.HandleFunc("PUT /v1/servers/{id}/address", a.signed(true, a.handleAddress))
	mux.HandleFunc("PUT /v1/servers/{id}/acme-challenge", a.signed(true, a.handleSetChallenge))
	mux.HandleFunc("DELETE /v1/servers/{id}/acme-challenge", a.signed(true, a.handleClearChallenge))
	mux.HandleFunc("POST /v1/pair", a.cors(a.handlePairStart))
	mux.HandleFunc("GET /v1/pair/{token}", a.cors(a.handlePoll))
	mux.HandleFunc("OPTIONS /v1/pair", a.cors(preflight))
	mux.HandleFunc("OPTIONS /v1/pair/{token}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("token") == "claim" { // server-to-service, no CORS
			writeError(w, http.StatusNotFound, protocol.CodeNotFound, "not found")
			return
		}
		a.cors(preflight)(w, r)
	})
	mux.HandleFunc("POST /v1/pair/claim", a.signed(false, a.handleClaim))
	mux.HandleFunc("GET /v1/config", a.signed(false, a.handleConfig))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, protocol.CodeNotFound, "not found")
	})
	return mux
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

func (a *api) cors(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Add("Vary", "Origin")
		if origin := r.Header.Get("Origin"); origin != "" {
			if slices.Contains(a.cfg.AllowedOrigins, "*") {
				h.Set("Access-Control-Allow-Origin", "*")
			} else if slices.Contains(a.cfg.AllowedOrigins, origin) {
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
func (a *api) handleHealthz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := a.st.Ping(ctx); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, struct {
			Status string `json:"status"`
		}{"unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Status  string `json:"status"`
		Version string `json:"version"`
	}{"ok", a.cfg.Version})
}

func (a *api) handleRegister(w http.ResponseWriter, r *http.Request) {
	if !a.register.Allow(limitKey(a.clientIP(r))) {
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
	if err != nil || len(key) != ed25519.PublicKeySize {
		writeError(w, http.StatusBadRequest, protocol.CodeInvalidPublicKey, "invalid public key")
		return
	}
	for range 3 {
		id := ids.NewServerID()
		err := a.st.CreateServer(r.Context(), id, ed25519.PublicKey(key))
		if errors.Is(err, store.ErrExists) {
			continue
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, protocol.CodeInternal, "internal error")
			return
		}
		writeJSON(w, http.StatusCreated, protocol.RegisterResponse{ID: id, Hostname: id + "." + a.cfg.Zone})
		return
	}
	writeError(w, http.StatusInternalServerError, protocol.CodeIDAllocationFailed, "could not assign an id")
}

func (a *api) hostname(id string) string { return id + "." + a.cfg.Zone }

func (a *api) handleAddress(w http.ResponseWriter, r *http.Request, srv store.Server, body []byte) {
	if !a.address.Allow(srv.ID) {
		tooMany(w)
		return
	}
	var req protocol.AddressRequest
	if !decode(w, body, &req) {
		return
	}
	switch {
	case req.CustomURL != "" && (req.LANIP != "" || req.Port != 0):
		writeError(w, http.StatusBadRequest, protocol.CodeInvalidAddressRequest, "provide either a LAN address with a port or a custom URL")
	case req.CustomURL != "":
		if err := protocol.ValidCustomURL(req.CustomURL, a.cfg.Zone); err != nil {
			writeError(w, http.StatusBadRequest, protocol.CodeInvalidCustomURL, err.Error())
			return
		}
		if err := a.st.SetAddress(r.Context(), srv.ID, "", 0, req.CustomURL); err != nil {
			writeError(w, http.StatusInternalServerError, protocol.CodeInternal, "internal error")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case req.LANIP != "":
		if !protocol.ValidPrivateIPv4(req.LANIP) {
			writeError(w, http.StatusBadRequest, protocol.CodeInvalidLANIP, "LAN address must be a private IPv4 address")
			return
		}
		if req.Port < 1 || req.Port > 65535 {
			writeError(w, http.StatusBadRequest, protocol.CodeInvalidPort, "port must be between 1 and 65535")
			return
		}
		// Same IP (only the port changes): DNS is already correct. The stored
		// state never runs ahead of DNS, so this is safe.
		if req.LANIP != srv.LANIP {
			if err := a.dns.SetA(r.Context(), a.hostname(srv.ID), req.LANIP); err != nil {
				a.dnsFailed("set-a", srv.ID, err)
				writeError(w, http.StatusBadGateway, protocol.CodeDNSFailed, "DNS record could not be set")
				return
			}
		}
		if err := a.st.SetAddress(r.Context(), srv.ID, req.LANIP, req.Port, ""); err != nil {
			writeError(w, http.StatusInternalServerError, protocol.CodeInternal, "internal error")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		writeError(w, http.StatusBadRequest, protocol.CodeInvalidAddressRequest, "provide either a LAN address with a port or a custom URL")
	}
}

// dnsFailed logs a DNS provider error, so a wrong API key or a missing zone
// shows up in the service log. Provider errors never contain credentials.
func (a *api) dnsFailed(op, serverID string, err error) {
	a.cfg.Logger.Error("dns provider failed", "op", op, "server", serverID, "error", err.Error())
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

func (a *api) challenge(w http.ResponseWriter, srv store.Server, body []byte) (string, bool) {
	if !a.acme.Allow(srv.ID) {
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

func (a *api) handleSetChallenge(w http.ResponseWriter, r *http.Request, srv store.Server, body []byte) {
	v, ok := a.challenge(w, srv, body)
	if !ok {
		return
	}
	err := a.dns.SetTXT(r.Context(), "_acme-challenge."+a.hostname(srv.ID), v)
	if errors.Is(err, dns.ErrTooManyTXT) {
		writeError(w, http.StatusConflict, protocol.CodeTooManyChallenges, "too many pending ACME challenges; clear old ones first")
		return
	}
	if err != nil {
		a.dnsFailed("set-txt", srv.ID, err)
		writeError(w, http.StatusBadGateway, protocol.CodeDNSFailed, "DNS record could not be set")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *api) handleClearChallenge(w http.ResponseWriter, r *http.Request, srv store.Server, body []byte) {
	v, ok := a.challenge(w, srv, body)
	if !ok {
		return
	}
	if err := a.dns.DeleteTXT(r.Context(), "_acme-challenge."+a.hostname(srv.ID), v); err != nil {
		a.dnsFailed("delete-txt", srv.ID, err)
		writeError(w, http.StatusBadGateway, protocol.CodeDNSFailed, "DNS record could not be deleted")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *api) handlePairStart(w http.ResponseWriter, r *http.Request) {
	if !a.pairStart.Allow(limitKey(a.clientIP(r))) {
		tooMany(w)
		return
	}
	code, token, expires, err := a.pair.Start()
	if errors.Is(err, pairing.ErrFull) {
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusServiceUnavailable, protocol.CodeTooManyPendingCodes, "too many pending pairing codes, try again later")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, protocol.CodeInternal, "internal error")
		return
	}
	writeJSON(w, http.StatusCreated, protocol.PairStartResponse{Code: code, PollToken: token, ExpiresAt: expires})
}

func (a *api) handlePoll(w http.ResponseWriter, r *http.Request) {
	if !a.poll.Allow(limitKey(a.clientIP(r))) {
		tooMany(w)
		return
	}
	url, err := a.pair.Poll(r.PathValue("token"))
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, protocol.PairPollResponse{ServerURL: url})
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

func (a *api) handleClaim(w http.ResponseWriter, r *http.Request, srv store.Server, body []byte) {
	// Both limits count every request (no short-circuiting), so switching
	// server or IP does not yield extra attempts.
	ip := a.clientIP(r)
	okServer := a.claim.Allow(srv.ID)
	okIP := a.claimIP.Allow(limitKey(ip))
	if !okServer || !okIP {
		tooMany(w)
		return
	}
	var req protocol.ClaimRequest
	if !decode(w, body, &req) {
		return
	}
	serverURL := srv.URL(a.cfg.Zone)
	if serverURL == "" {
		writeError(w, http.StatusPreconditionFailed, protocol.CodeNoAddress, "set an address first")
		return
	}
	// Separate budget of failed claims per server and per IP (IPv6 per /48):
	// once that is used up, the caller no longer reaches the pairing or the
	// global cap.
	ipKey := failedKey(ip)
	if a.failedServer.Exhausted(srv.ID) || a.failedIP.Exhausted(ipKey) {
		tooMany(w)
		return
	}
	// Global cap on guessing: if there have already been too many failed
	// claims this hour, the pairing is not even consulted.
	if a.failedClaims.Exhausted(globalKey) {
		tooMany(w)
		return
	}
	failed := func() {
		a.failedServer.Allow(srv.ID)
		a.failedIP.Allow(ipKey)
		a.failedClaims.Allow(globalKey)
	}
	code, ok := protocol.NormalizeCode(req.Code)
	if !ok {
		failed()
		writeError(w, http.StatusNotFound, protocol.CodePairingCodeUnknown, "unknown pairing code")
		return
	}
	err := a.pair.Claim(code, serverURL)
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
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

func (a *api) handleConfig(w http.ResponseWriter, r *http.Request, srv store.Server, body []byte) {
	writeJSON(w, http.StatusOK, protocol.ConfigResponse{TMDBKey: a.cfg.TMDBKey})
}
