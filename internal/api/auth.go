package api

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"

	"github.com/flowan/yomi-connect/internal/store"
	"github.com/flowan/yomi-connect/protocol"
)

const maxBody = 64 << 10

// readBody leest de body één keer, met een limiet van 64 KB. Bij een fout is
// het antwoord al geschreven en is ok false.
func readBody(w http.ResponseWriter, r *http.Request) (body []byte, ok bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeError(w, http.StatusRequestEntityTooLarge, "verzoek te groot")
		} else {
			writeError(w, http.StatusBadRequest, "verzoek kon niet gelezen worden")
		}
		return nil, false
	}
	return body, true
}

// signedHandler krijgt de geverifieerde server en de (al gelezen) body.
type signedHandler func(w http.ResponseWriter, r *http.Request, srv store.Server, body []byte)

// signed controleert de handtekening. Met pathID moet het {id} in het pad
// gelijk zijn aan het id in de header. De handtekening wordt gecontroleerd
// over r.Method, r.URL.Path en precies de body die aan next wordt gegeven.
func (a *api) signed(pathID bool, next signedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, ok := readBody(w, r)
		if !ok {
			return
		}
		id, ts, sig, err := protocol.ParseAuth(r.Header.Get("Authorization"))
		if err != nil {
			writeError(w, http.StatusUnauthorized, "niet geautoriseerd")
			return
		}
		srv, err := a.st.GetServer(r.Context(), id)
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusUnauthorized, "niet geautoriseerd")
			return
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, "interne fout")
			return
		}
		if pathID && r.PathValue("id") != srv.ID {
			writeError(w, http.StatusForbidden, "geen toegang tot deze server")
			return
		}
		if err := protocol.VerifyRequest(srv.PublicKey, r.Method, r.URL.Path, ts, body, sig, a.cfg.Now()); err != nil {
			writeError(w, http.StatusUnauthorized, "niet geautoriseerd")
			return
		}
		next(w, r, srv, body)
	}
}

var defaultTrustedProxies = []netip.Prefix{
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("::1/128"),
}

// clientIP geeft het IP van de klant. X-Forwarded-For (de laatste waarde, die
// de vertrouwde proxy zelf toevoegt) telt alleen als het verzoek van een
// vertrouwde proxy komt.
func (a *api) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	remote, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	remote = remote.Unmap()
	if !a.trusted(remote) {
		return remote.String()
	}
	vals := r.Header.Values("X-Forwarded-For")
	if len(vals) == 0 {
		return remote.String()
	}
	last := vals[len(vals)-1]
	if i := strings.LastIndexByte(last, ','); i >= 0 {
		last = last[i+1:]
	}
	fwd, err := netip.ParseAddr(strings.TrimSpace(last))
	if err != nil {
		return remote.String()
	}
	return fwd.Unmap().String()
}

func (a *api) trusted(ip netip.Addr) bool {
	for _, p := range a.proxies {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}
