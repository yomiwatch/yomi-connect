// Package api is de HTTP-API van Yomi Connect.
package api

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"slices"
	"time"

	"github.com/flowan/yomi-connect/internal/dns"
	"github.com/flowan/yomi-connect/internal/ids"
	"github.com/flowan/yomi-connect/internal/pairing"
	"github.com/flowan/yomi-connect/internal/ratelimit"
	"github.com/flowan/yomi-connect/internal/store"
	"github.com/flowan/yomi-connect/protocol"
)

// Config configureert de API.
type Config struct {
	Zone    string // bijv. "s.yomi.watch"
	TMDBKey string
	// AllowedOrigins zijn de CORS-herkomsten voor de koppel-eindpunten van de
	// tv; "*" staat alles toe. Leeg: geen CORS-headers.
	AllowedOrigins []string
	// TrustedProxies mogen X-Forwarded-For zetten; nil betekent loopback.
	TrustedProxies []netip.Prefix
	// Now levert de tijd (voor tests); nil betekent time.Now.
	Now func() time.Time
	// MaxFailedClaims is het aantal mislukte claims (onbekende of ongeldige
	// code) per uur over alle servers samen; 0 betekent 3000. Daarnaast
	// heeft elke server en elk IP (IPv6 per /48) een eigen budget van 20
	// mislukte claims per uur, zodat één partij de globale rem niet opmaakt.
	MaxFailedClaims int
}

type api struct {
	cfg     Config
	st      *store.Store
	dns     dns.Provider
	pair    *pairing.Manager
	proxies []netip.Prefix

	register, pairStart, poll, claim, claimIP, acme, address *ratelimit.Limiter
	failedServer, failedIP                                   *ratelimit.Limiter
	failedClaims                                             *ratelimit.Limiter // sleutel "global"
}

// New geeft de HTTP-handler voor de API.
func New(cfg Config, st *store.Store, d dns.Provider, p *pairing.Manager) http.Handler {
	if cfg.Now == nil {
		cfg.Now = time.Now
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
	mux.HandleFunc("POST /v1/servers", a.handleRegister)
	mux.HandleFunc("PUT /v1/servers/{id}/address", a.signed(true, a.handleAddress))
	mux.HandleFunc("PUT /v1/servers/{id}/acme-challenge", a.signed(true, a.handleSetChallenge))
	mux.HandleFunc("DELETE /v1/servers/{id}/acme-challenge", a.signed(true, a.handleClearChallenge))
	mux.HandleFunc("POST /v1/pair", a.cors(a.handlePairStart))
	mux.HandleFunc("GET /v1/pair/{token}", a.cors(a.handlePoll))
	mux.HandleFunc("OPTIONS /v1/pair", a.cors(preflight))
	mux.HandleFunc("OPTIONS /v1/pair/{token}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("token") == "claim" { // server-naar-dienst, geen CORS
			writeError(w, http.StatusNotFound, "niet gevonden")
			return
		}
		a.cors(preflight)(w, r)
	})
	mux.HandleFunc("POST /v1/pair/claim", a.signed(false, a.handleClaim))
	mux.HandleFunc("GET /v1/config", a.signed(false, a.handleConfig))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "niet gevonden")
	})
	return mux
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, fout string) {
	writeJSON(w, status, protocol.ErrorResponse{Fout: fout})
}

func tooMany(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "60")
	writeError(w, http.StatusTooManyRequests, "te veel verzoeken, probeer het later opnieuw")
}

func decode(w http.ResponseWriter, body []byte, v any) bool {
	if err := json.Unmarshal(body, v); err != nil {
		writeError(w, http.StatusBadRequest, "ongeldige JSON")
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
		writeError(w, http.StatusBadRequest, "ongeldige publieke sleutel")
		return
	}
	for range 3 {
		id := ids.NewServerID()
		err := a.st.CreateServer(r.Context(), id, ed25519.PublicKey(key))
		if errors.Is(err, store.ErrExists) {
			continue
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, "interne fout")
			return
		}
		writeJSON(w, http.StatusCreated, protocol.RegisterResponse{ID: id, Hostname: id + "." + a.cfg.Zone})
		return
	}
	writeError(w, http.StatusInternalServerError, "kon geen id toekennen")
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
		writeError(w, http.StatusBadRequest, "geef óf een LAN-adres met poort óf een eigen adres")
	case req.CustomURL != "":
		if err := protocol.ValidCustomURL(req.CustomURL, a.cfg.Zone); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := a.st.SetAddress(r.Context(), srv.ID, "", 0, req.CustomURL); err != nil {
			writeError(w, http.StatusInternalServerError, "interne fout")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case req.LANIP != "":
		if !protocol.ValidPrivateIPv4(req.LANIP) {
			writeError(w, http.StatusBadRequest, "LAN-adres moet een privé-IPv4-adres zijn")
			return
		}
		if req.Port < 1 || req.Port > 65535 {
			writeError(w, http.StatusBadRequest, "poort moet tussen 1 en 65535 liggen")
			return
		}
		// Zelfde IP (alleen de poort wijzigt): DNS klopt al. De opgeslagen
		// staat loopt nooit voor op DNS, dus dit is veilig.
		if req.LANIP != srv.LANIP {
			if err := a.dns.SetA(r.Context(), a.hostname(srv.ID), req.LANIP); err != nil {
				writeError(w, http.StatusBadGateway, "DNS-record kon niet gezet worden")
				return
			}
		}
		if err := a.st.SetAddress(r.Context(), srv.ID, req.LANIP, req.Port, ""); err != nil {
			writeError(w, http.StatusInternalServerError, "interne fout")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		writeError(w, http.StatusBadRequest, "geef óf een LAN-adres met poort óf een eigen adres")
	}
}

// validChallenge accepteert een ACME DNS-01-waarde: 1–255 tekens base64url.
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
		writeError(w, http.StatusBadRequest, "ongeldige challengewaarde")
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
		writeError(w, http.StatusConflict, "te veel openstaande ACME-uitdagingen; ruim eerst oude op")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadGateway, "DNS-record kon niet gezet worden")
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
		writeError(w, http.StatusBadGateway, "DNS-record kon niet verwijderd worden")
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
		writeError(w, http.StatusServiceUnavailable, "te veel openstaande koppelcodes, probeer het later opnieuw")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "interne fout")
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
		writeError(w, http.StatusGone, "koppelcode verlopen")
	case errors.Is(err, pairing.ErrUnknown):
		writeError(w, http.StatusNotFound, "onbekende koppeling")
	default:
		writeError(w, http.StatusInternalServerError, "interne fout")
	}
}

const globalKey = "global"

func (a *api) handleClaim(w http.ResponseWriter, r *http.Request, srv store.Server, body []byte) {
	// Beide limieten tellen elk verzoek mee (geen kortsluiting), zodat
	// wisselen van server of IP geen extra pogingen oplevert.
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
		writeError(w, http.StatusPreconditionFailed, "Stel eerst een adres in")
		return
	}
	// Eigen budget aan mislukte claims per server en per IP (IPv6 per /48):
	// wie dat op heeft, raakt de koppeling en de globale rem niet meer.
	ipKey := failedKey(ip)
	if a.failedServer.Exhausted(srv.ID) || a.failedIP.Exhausted(ipKey) {
		tooMany(w)
		return
	}
	// Globale rem op raden: zijn er dit uur al te veel mislukte claims, dan
	// wordt de koppeling niet eens geraadpleegd.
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
		writeError(w, http.StatusNotFound, "onbekende koppelcode")
		return
	}
	err := a.pair.Claim(code, serverURL)
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, pairing.ErrUnknown):
		failed()
		writeError(w, http.StatusNotFound, "onbekende koppelcode")
	case errors.Is(err, pairing.ErrExpired):
		writeError(w, http.StatusGone, "koppelcode verlopen")
	case errors.Is(err, pairing.ErrClaimed):
		writeError(w, http.StatusConflict, "koppelcode is al gebruikt")
	default:
		writeError(w, http.StatusInternalServerError, "interne fout")
	}
}

func (a *api) handleConfig(w http.ResponseWriter, r *http.Request, srv store.Server, body []byte) {
	writeJSON(w, http.StatusOK, protocol.ConfigResponse{TMDBKey: a.cfg.TMDBKey})
}
