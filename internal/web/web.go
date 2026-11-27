// Package web serves Yomi Connect's pages: /p/<code> (the page a TV's QR
// code opens), /go (the entry page that leads to your own
// server) and /remember (the pass that remembers a server in this browser).
//
// The pages store nothing on the server: the list of servers lives in the
// browser (see static/servers.js). Connect only ever sees a server's address;
// its name travels in the URL fragment of /remember, which browsers never
// send.
package web

import (
	"bytes"
	"context"
	"embed"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/yomiwatch/yomi-connect/protocol"
)

//go:embed templates static
var files embed.FS

// Config configures the pages.
type Config struct {
	// Known reports whether origin (normalized https://host[:port], no :443)
	// is the web address of a registered, unblocked server.
	Known func(ctx context.Context, origin string) bool
	// Limit reports whether a /remember request may proceed; false answers
	// with the 429 page.
	Limit func(r *http.Request) bool
}

// csp is the Content-Security-Policy of every page: only this origin's
// scripts, styles and images, no inline code, no framing.
const csp = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// staticTypes are the files served under /static/, with their types. Other
// files in static/ (tests) are not served.
var staticTypes = map[string]string{
	"yomi.css":   "text/css; charset=utf-8",
	"servers.js": "text/javascript; charset=utf-8",
	"pages.js":   "text/javascript; charset=utf-8",
	// mark.svg, logo.svg and favicon.svg are copies of yomi-tv/assets/brand
	// (yomi-mark.svg, yomi-logo.svg, favicon.svg).
	"mark.svg":    "image/svg+xml",
	"logo.svg":    "image/svg+xml",
	"favicon.svg": "image/svg+xml",
	// icon.png: the app icon (512×512, from yomi-tv/assets/brand/web-icon-512.png),
	// for the Unraid template, which needs a public image URL.
	"icon.png": "image/png",
}

var pages = func() map[string]*template.Template {
	m := map[string]*template.Template{}
	for _, name := range []string{"pair", "entry", "remember", "error"} {
		m[name] = template.Must(template.New(name).ParseFS(files, "templates/layout.html", "templates/"+name+".html"))
	}
	return m
}()

// data is what the templates get.
type data struct {
	T            messages
	Page, Title  string
	Message      string
	Code         string // pair page: the normalized code
	Code1, Code2 string // the code in two groups of three
	Server, Back string // remember pass
	GoBack       bool   // error page: offer the "Back" button
}

// Patterns are the routes Handler answers, for mounting it in a larger mux.
var Patterns = []string{
	"GET /{$}", "GET /go", "GET /go/{$}", "GET /p/{$}", "GET /p/{code}",
	"GET /remember", "GET /static/{file}",
}

// Handler returns the pages.
func Handler(cfg Config) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/go", http.StatusFound)
	})
	mux.HandleFunc("GET /go", func(w http.ResponseWriter, r *http.Request) {
		t := lang(r)
		render(w, http.StatusOK, "entry", data{T: t, Page: "entry", Title: t.EntryTitle})
	})
	mux.HandleFunc("GET /go/{$}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/go", http.StatusMovedPermanently)
	})
	badCode := func(w http.ResponseWriter, r *http.Request) {
		t := lang(r)
		render(w, http.StatusNotFound, "error", data{T: t, Page: "error", Title: t.BadCodeTitle, Message: t.BadCode})
	}
	mux.HandleFunc("GET /p/{$}", badCode)
	mux.HandleFunc("GET /p/{code}", func(w http.ResponseWriter, r *http.Request) {
		t := lang(r)
		code, ok := protocol.NormalizeCode(r.PathValue("code"))
		if !ok {
			badCode(w, r)
			return
		}
		render(w, http.StatusOK, "pair", data{T: t, Page: "pair", Title: t.PairTitle,
			Code: code, Code1: code[:3], Code2: code[3:]})
	})
	mux.HandleFunc("GET /remember", func(w http.ResponseWriter, r *http.Request) {
		t := lang(r)
		if cfg.Limit != nil && !cfg.Limit(r) {
			w.Header().Set("Retry-After", "60")
			render(w, http.StatusTooManyRequests, "error", data{T: t, Page: "error", Title: t.LimitedTitle, Message: t.Limited})
			return
		}
		server, back, ok := rememberParams(r.URL.Query())
		if !ok || cfg.Known == nil || !cfg.Known(r.Context(), server) {
			// No link and no echo: this page must not become a way to send
			// people to an arbitrary address.
			render(w, http.StatusBadRequest, "error", data{T: t, Page: "error", Title: t.UnknownTitle, Message: t.Unknown, GoBack: true})
			return
		}
		render(w, http.StatusOK, "remember", data{T: t, Page: "remember", Title: t.RememberTitle, Server: server, Back: back})
	})
	mux.HandleFunc("GET /static/{file}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("file")
		ctype, ok := staticTypes[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		b, err := files.ReadFile("static/" + name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		h := w.Header()
		h.Set("Content-Type", ctype)
		h.Set("Cache-Control", "public, max-age=3600")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Content-Length", strconv.Itoa(len(b)))
		w.Write(b)
	})
	return mux
}

// render writes page name with the page headers.
func render(w http.ResponseWriter, status int, name string, d data) {
	var buf bytes.Buffer
	if err := pages[name].ExecuteTemplate(&buf, "layout", d); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", csp)
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Language", d.T.Lang)
	h.Add("Vary", "Accept-Language")
	w.WriteHeader(status)
	w.Write(buf.Bytes())
}

// lang picks Dutch when the Accept-Language entry with the highest weight
// among nl* and en* is nl*, else English.
func lang(r *http.Request) messages {
	best, bestQ := en, 0.0
	for _, v := range r.Header.Values("Accept-Language") {
		for _, part := range strings.Split(v, ",") {
			tag, params, _ := strings.Cut(strings.TrimSpace(part), ";")
			q := 1.0
			if p, ok := strings.CutPrefix(strings.TrimSpace(params), "q="); ok {
				f, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
				if err != nil {
					continue
				}
				q = f
			}
			primary, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(tag)), "-")
			if q <= bestQ {
				continue
			}
			switch primary {
			case "nl":
				best, bestQ = nl, q
			case "en":
				best, bestQ = en, q
			}
		}
	}
	return best
}

// rememberParams reads exactly one server and one back parameter (nothing
// else) and checks them: server must be an https origin, back an absolute
// https URL on that same origin with a path. It returns the normalized
// origin and the rebuilt back URL.
func rememberParams(q url.Values) (server, back string, ok bool) {
	if len(q["server"]) != 1 || len(q["back"]) != 1 {
		return "", "", false
	}
	server, ok = normalizeOrigin(q.Get("server"))
	if !ok {
		return "", "", false
	}
	back, ok = sameOriginURL(q.Get("back"), server)
	if !ok {
		return "", "", false
	}
	return server, back, true
}

// normalizeOrigin is protocol.NormalizeOrigin, the normalizer KnownOrigin
// uses too.
func normalizeOrigin(raw string) (string, bool) {
	o, err := protocol.NormalizeOrigin(raw)
	return o, err == nil
}

// sameOriginURL checks that raw is an absolute https URL on origin whose path
// starts with "/", and returns it rebuilt from the normalized origin.
func sameOriginURL(raw, origin string) (string, bool) {
	for i := 0; i < len(raw); i++ {
		// Controls, spaces, non-ASCII and backslashes (which browsers read
		// as "/") make URLs that browsers and Go may read differently.
		if c := raw[i]; c < 0x21 || c >= 0x7f || c == '\\' {
			return "", false
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Host == "" {
		return "", false
	}
	o, ok := normalizeOrigin("https://" + u.Host)
	if !ok || o != origin {
		return "", false
	}
	path := u.EscapedPath()
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return "", false
	}
	out := origin + path
	if u.RawQuery != "" || u.ForceQuery {
		out += "?" + u.RawQuery
	}
	if u.Fragment != "" {
		out += "#" + u.EscapedFragment()
	}
	return out, true
}
