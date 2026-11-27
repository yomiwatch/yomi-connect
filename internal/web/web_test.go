package web_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/yomiwatch/yomi-connect/internal/web"
)

const csp = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

type known map[string]bool

func newHandler(k known, limit bool) (http.Handler, *[]string) {
	var asked []string
	h := web.Handler(web.Config{
		Known: func(_ context.Context, origin string) bool {
			asked = append(asked, origin)
			return k[origin]
		},
		Limit: func(*http.Request) bool { return limit },
	})
	return h, &asked
}

func get(t *testing.T, h http.Handler, target, lang string) (*http.Response, string) {
	t.Helper()
	req := httptest.NewRequest("GET", target, nil)
	if lang != "" {
		req.Header.Set("Accept-Language", lang)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	resp := rec.Result()
	body, _ := io.ReadAll(resp.Body)
	return resp, string(body)
}

func pageHeaders(t *testing.T, resp *http.Response) {
	t.Helper()
	h := resp.Header
	for k, want := range map[string]string{
		"Content-Security-Policy": csp,
		"Referrer-Policy":         "no-referrer",
		"X-Content-Type-Options":  "nosniff",
		"Cache-Control":           "no-store",
		"Content-Type":            "text/html; charset=utf-8",
	} {
		if got := h.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if !strings.Contains(h.Get("Vary"), "Accept-Language") {
		t.Errorf("Vary = %q", h.Get("Vary"))
	}
	if l := h.Get("Content-Language"); l != "nl" && l != "en" {
		t.Errorf("Content-Language = %q", l)
	}
}

// No inline scripts or styles: the CSP allows neither.
func noInline(t *testing.T, body string) {
	t.Helper()
	for _, bad := range []string{"style=", "<style", "onclick", "onload", "onsubmit"} {
		if strings.Contains(body, bad) {
			t.Errorf("body contains %q", bad)
		}
	}
	for _, m := range regexp.MustCompile(`<script[^>]*>`).FindAllString(body, -1) {
		if !strings.Contains(m, `src="/static/`) {
			t.Errorf("inline script %s", m)
		}
	}
}

func meta(body, name string) (string, bool) {
	m := regexp.MustCompile(`<meta name="` + name + `" content="([^"]*)">`).FindStringSubmatch(body)
	if m == nil {
		return "", false
	}
	return m[1], true
}

func TestRootRedirectsToEntry(t *testing.T) {
	h, _ := newHandler(nil, true)
	resp, _ := get(t, h, "/", "")
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/go" {
		t.Fatalf("got %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestEntryPage(t *testing.T) {
	h, _ := newHandler(nil, true)
	resp, body := get(t, h, "/go", "nl")
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	pageHeaders(t, resp)
	noInline(t, body)
	for _, want := range []string{
		"Naar je server",
		"Yomi draait op een eigen server, thuis of bij iemand die je heeft uitgenodigd. Kies waar je wilt inloggen.",
		"Eerder gebruikt op dit apparaat",
		"Adres van een server",
		"Staat in je uitnodiging, of vraag het aan de beheerder.",
		`<p id="address-empty" class="error" role="alert" hidden>Vul het adres van je server in.</p>`,
		`<p id="address-error" class="error" role="alert" hidden>Dit is geen geldig adres.</p>`,
		"Verder",
		"Yomi onthoudt alleen in deze browser welke servers je gebruikt. Je wachtwoord vul je in op je eigen server, niet hier.",
		`type="module"`, `<span class="brand-name">Connect</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q", want)
		}
	}
	// The static files by their hashed names.
	for _, want := range []string{
		`href="/static/yomi\.[0-9a-f]{10}\.css"`, `src="/static/pages\.[0-9a-f]{10}\.js"`,
		`<img class="brand-logo" src="/static/logo\.[0-9a-f]{10}\.svg" alt="Yomi"`,
		`<link rel="icon" href="/static/favicon\.[0-9a-f]{10}\.svg" type="image/svg\+xml">`,
	} {
		if !regexp.MustCompile(want).MatchString(body) {
			t.Errorf("body lacks %s", want)
		}
	}
}

func TestPairPageShowsCode(t *testing.T) {
	h, _ := newHandler(nil, true)
	for _, path := range []string{"/p/k7mq2f", "/p/K7M-Q2F"} {
		resp, body := get(t, h, path, "nl")
		if resp.StatusCode != 200 {
			t.Fatalf("%s: status %d", path, resp.StatusCode)
		}
		pageHeaders(t, resp)
		noInline(t, body)
		for _, want := range []string{"K7M", "Q2F", "Tv koppelen", "Je tv vraagt om te koppelen met code",
			"Kies de Yomi-server waar je tv bij hoort. Je logt daar in en bevestigt de koppeling.",
			"<h2>Kies je server</h2>",
			// Without script (and so without a list) the field is the only choice.
			`<label id="address-label" for="address" data-with-servers="Andere server">Adres van je server</label>`,
			`aria-describedby="address-hint"`,
			`<p id="address-hint" class="field-hint">Plak de link uit je uitnodiging, of typ het adres, bijvoorbeeld abc123.yomi.direct:8098.</p>`,
			`<p id="address-empty" class="error" role="alert" hidden>Vul het adres van je server in.</p>`,
			`<p id="address-error" class="error" role="alert" hidden>Dit is geen geldig adres.</p>`,
			"Verder", "Yomi Connect", "connect.yomi.watch",
			"<footer><p>Yomi Connect onthoudt alleen in deze browser welke servers je gebruikt.</p></footer>",
			"Al ingelogd in de Yomi-app op je beginscherm? Open de app en kies daar <strong>Apparaten › QR-code scannen</strong>."} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: body lacks %q", path, want)
			}
		}
		if c, ok := meta(body, "yomi-code"); !ok || c != "K7MQ2F" {
			t.Errorf("%s: meta yomi-code %q", path, c)
		}
		// The iPhone hint is there but hidden until the script shows it.
		if !regexp.MustCompile(`<p id="iphone-hint"[^>]* hidden>`).MatchString(body) {
			t.Errorf("%s: iPhone hint not hidden by default", path)
		}
	}
}

func TestPairPageEnglish(t *testing.T) {
	h, _ := newHandler(nil, true)
	_, body := get(t, h, "/p/K7MQ2F", "en")
	for _, want := range []string{"Pair a TV", "Your TV asks to pair with code",
		"Choose the Yomi server your TV belongs to. You sign in there and confirm the pairing.",
		"<h2>Choose your server</h2>",
		`data-with-servers="Another server">Your server&#39;s address</label>`,
		"Paste the link from your invitation, or type the address, for example abc123.yomi.direct:8098.",
		"Enter your server&#39;s address.", "That is not a valid address.", "Continue",
		"<footer><p>Yomi Connect only remembers, in this browser, which servers you use.</p></footer>",
		"Already signed in to the Yomi app on your home screen? Open the app and choose <strong>Devices › Scan QR code</strong> there."} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q", want)
		}
	}
}

func TestPairPageBadCode(t *testing.T) {
	h, _ := newHandler(nil, true)
	for _, path := range []string{"/p/K7MQ2", "/p/K7MQ2I", "/p/K7--MQ2F", "/p/K7MQ2FX"} {
		resp, body := get(t, h, path, "nl")
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%s: status %d", path, resp.StatusCode)
		}
		pageHeaders(t, resp)
		if !strings.Contains(body, "Deze code klopt niet. Scan de QR-code op je tv opnieuw.") {
			t.Errorf("%s: body %s", path, body)
		}
	}
}

func TestLanguageFromHeader(t *testing.T) {
	h, _ := newHandler(nil, true)
	for lang, want := range map[string]string{
		"en-GB":                      "Pair a TV",
		"nl-NL,nl;q=0.9":             "Tv koppelen",
		"NL":                         "Tv koppelen",
		"en;q=0.5,nl;q=0.8":          "Tv koppelen",
		"nl;q=0,en":                  "Pair a TV",
		"fr-FR,de;q=0.9":             "Pair a TV",
		"":                           "Pair a TV",
		"fr-FR,nl-BE;q=0.7,en;q=0.5": "Tv koppelen",
	} {
		resp, body := get(t, h, "/p/K7MQ2F", lang)
		if !strings.Contains(body, want) {
			t.Errorf("Accept-Language %q: want %q", lang, want)
		}
		wantLang := "en"
		if want == "Tv koppelen" {
			wantLang = "nl"
		}
		if resp.Header.Get("Content-Language") != wantLang || !strings.Contains(body, `<html lang="`+wantLang+`">`) {
			t.Errorf("Accept-Language %q: Content-Language %q", lang, resp.Header.Get("Content-Language"))
		}
		if !strings.Contains(resp.Header.Get("Vary"), "Accept-Language") {
			t.Errorf("Vary = %q", resp.Header.Get("Vary"))
		}
	}
	_, body := get(t, h, "/p/K7MQ2", "en")
	if !strings.Contains(body, "This code is not right. Scan the QR code on your TV again.") {
		t.Errorf("English bad code page: %s", body)
	}
}

func remember(server, back string) string {
	q := url.Values{}
	if server != "" {
		q.Set("server", server)
	}
	if back != "" {
		q.Set("back", back)
	}
	return "/remember?" + q.Encode()
}

func TestRememberAccepts(t *testing.T) {
	h, asked := newHandler(known{"https://abc.yomi.direct:8098": true, "https://media.example": true}, true)
	resp, body := get(t, h, remember("https://ABC.yomi.direct:8098", "https://abc.yomi.direct:8098/profiles"), "nl")
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	pageHeaders(t, resp)
	noInline(t, body)
	if s, _ := meta(body, "yomi-server"); s != "https://abc.yomi.direct:8098" {
		t.Errorf("yomi-server %q", s)
	}
	if b, _ := meta(body, "yomi-back"); b != "https://abc.yomi.direct:8098/profiles" {
		t.Errorf("yomi-back %q", b)
	}
	if !strings.Contains(body, "Even geduld…") || !strings.Contains(body, "<noscript>") ||
		!strings.Contains(body, `href="https://abc.yomi.direct:8098/profiles"`) {
		t.Errorf("body %s", body)
	}
	// The question for a new server is in the page, hidden until pages.js
	// finds the server is not in this browser's list yet.
	for _, want := range []string{`<section id="remember-ask" hidden>`, "Deze server onthouden?",
		`<button type="button" id="remember-yes">Onthouden</button>`,
		`<a id="remember-no" class="button secondary" href="https://abc.yomi.direct:8098/profiles">Niet onthouden</a>`} {
		if !strings.Contains(body, want) {
			t.Errorf("remember page lacks %q", want)
		}
	}
	if (*asked)[0] != "https://abc.yomi.direct:8098" {
		t.Errorf("Known asked %q", *asked)
	}

	for server, back := range map[string]string{
		"https://media.example:443":  "https://media.example/",
		"https://media.example":      "https://Media.Example:443/x?y=1&z=2",
		"https://media.example/":     "https://media.example/a/b",
		"https://Media.Example.:443": "https://media.example/",
	} {
		resp, body := get(t, h, remember(server, back), "en")
		if resp.StatusCode != 200 {
			t.Fatalf("%s %s: status %d", server, back, resp.StatusCode)
		}
		if s, _ := meta(body, "yomi-server"); s != "https://media.example" {
			t.Errorf("%s: yomi-server %q", server, s)
		}
		if b, _ := meta(body, "yomi-back"); !strings.HasPrefix(b, "https://media.example/") {
			t.Errorf("%s: yomi-back %q", back, b)
		}
		if !strings.Contains(body, "One moment…") {
			t.Errorf("English remember page: %s", body)
		}
	}
	// The query of back survives, escaped for HTML.
	_, body = get(t, h, remember("https://media.example", "https://media.example/x?y=1&z=2"), "en")
	if b, _ := meta(body, "yomi-back"); b != "https://media.example/x?y=1&amp;z=2" {
		t.Errorf("yomi-back with query %q", b)
	}
}

func TestRememberRefuses(t *testing.T) {
	h, _ := newHandler(known{"https://abc.yomi.direct:8098": true, "https://media.example": true}, true)
	good := "https://abc.yomi.direct:8098"
	cases := []struct{ server, back string }{
		{"https://unknown.example", "https://unknown.example/x"},
		{"http://abc.yomi.direct:8098", "https://abc.yomi.direct:8098/profiles"},
		{"http://abc.yomi.direct:8098", "http://abc.yomi.direct:8098/profiles"},
		{good + "/profiles", good + "/profiles"},
		{good + "?x=1", good + "/profiles"},
		{good + "#x", good + "/profiles"},
		{"https://user@abc.yomi.direct:8098", good + "/profiles"},
		{good, "https://evil.example/x"},
		{good, "//evil.example"},
		{good, "//abc.yomi.direct:8098/x"},
		{good, "/profiles"},
		{good, "javascript:alert(1)"},
		{good, "http://abc.yomi.direct:8098/profiles"},
		{good, "https://abc.yomi.direct:8099/profiles"},
		{good, "https://abc.yomi.direct/profiles"},
		{good, "https://user@abc.yomi.direct:8098/profiles"},
		{good, "https://abc.yomi.direct:8098"},
		{good, "https://abc.yomi.direct:8098\\@evil.example/"},
		{good, "https://abc.yomi.direct:8098/a\nb"},
		{good, ""},
		{"", good + "/profiles"},
		{"", ""},
		{"https://media.example", "https://media.example.evil.example/"},
	}
	for _, c := range cases {
		resp, body := get(t, h, remember(c.server, c.back), "nl")
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%q %q: status %d", c.server, c.back, resp.StatusCode)
			continue
		}
		pageHeaders(t, resp)
		if resp.Header.Get("Location") != "" {
			t.Errorf("%q %q: Location %q", c.server, c.back, resp.Header.Get("Location"))
		}
		if !strings.Contains(body, "Dit adres kent Yomi Connect niet.") {
			t.Errorf("%q %q: body %s", c.server, c.back, body)
		}
		if c.back != "" && strings.Contains(body, c.back) {
			t.Errorf("%q %q: back in the body", c.server, c.back)
		}
		if strings.Contains(body, "evil") || strings.Contains(body, "yomi-back") || strings.Contains(body, "abc.yomi.direct") {
			t.Errorf("%q %q: body echoes the request: %s", c.server, c.back, body)
		}
	}
	// A repeated parameter is refused rather than guessed at.
	resp, _ := get(t, h, "/remember?server="+good+"&server=https://evil.example&back="+good+"/x", "nl")
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("repeated server: %d", resp.StatusCode)
	}
}

func TestRememberLimited(t *testing.T) {
	h, asked := newHandler(known{"https://abc.yomi.direct:8098": true}, false)
	resp, body := get(t, h, remember("https://abc.yomi.direct:8098", "https://abc.yomi.direct:8098/x"), "nl")
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status %d", resp.StatusCode)
	}
	pageHeaders(t, resp)
	if resp.Header.Get("Retry-After") != "60" || strings.Contains(body, "abc.yomi.direct") {
		t.Errorf("Retry-After %q, body %s", resp.Header.Get("Retry-After"), body)
	}
	if len(*asked) != 0 {
		t.Errorf("Known consulted while limited: %q", *asked)
	}
	// Only /remember is limited.
	if resp, _ := get(t, h, "/p/K7MQ2F", "nl"); resp.StatusCode != 200 {
		t.Errorf("pair page limited: %d", resp.StatusCode)
	}
}

func TestNoViewerDataInRemember(t *testing.T) {
	h, asked := newHandler(known{"https://abc.yomi.direct:8098": true}, true)
	resp, body := get(t, h, remember("https://abc.yomi.direct:8098", "https://abc.yomi.direct:8098/x")+"&naam=Familie+Jansen&email=a%40b.example", "nl")
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	for _, bad := range []string{"Jansen", "naam", "a@b.example", "email"} {
		if strings.Contains(body, bad) {
			t.Errorf("body echoes %q", bad)
		}
	}
	if len(*asked) != 1 || (*asked)[0] != "https://abc.yomi.direct:8098" {
		t.Errorf("Known asked %q", *asked)
	}
}

func TestStaticFiles(t *testing.T) {
	h, _ := newHandler(nil, true)
	for file, ctype := range map[string]string{
		"yomi.css":    "text/css; charset=utf-8",
		"pages.js":    "text/javascript; charset=utf-8",
		"servers.js":  "text/javascript; charset=utf-8",
		"mark.svg":    "image/svg+xml",
		"icon.png":    "image/png",
		"logo.svg":    "image/svg+xml",
		"favicon.svg": "image/svg+xml",
	} {
		resp, _ := get(t, h, "/static/"+file, "")
		if resp.StatusCode != 200 {
			t.Errorf("%s: status %d", file, resp.StatusCode)
			continue
		}
		if resp.Header.Get("Content-Type") != ctype || resp.Header.Get("Cache-Control") != "public, max-age=3600" ||
			resp.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: headers %v", file, resp.Header)
		}
	}
	for _, file := range []string{"nope.js", "servers.test.mjs", "..%2Fweb.go", "web.go", "yomi.0000000000.css", "pages.js.map"} {
		if resp, _ := get(t, h, "/static/"+file, ""); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: status %d", file, resp.StatusCode)
		}
	}
}

// Near-miss paths get the HTML pages, not the API's JSON 404.
func TestTrailingSlashPaths(t *testing.T) {
	h, _ := newHandler(nil, true)
	resp, body := get(t, h, "/p/", "nl")
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(body, "Deze code klopt niet.") {
		t.Errorf("/p/: %d %s", resp.StatusCode, body)
	}
	pageHeaders(t, resp)
	resp, _ = get(t, h, "/go/", "nl")
	if resp.StatusCode != http.StatusMovedPermanently || resp.Header.Get("Location") != "/go" {
		t.Errorf("/go/: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	// Every route the handler answers is in Patterns, for mounting.
	for _, p := range []string{"GET /{$}", "GET /go", "GET /go/{$}", "GET /p/{$}", "GET /p/{code}", "GET /remember", "GET /static/{file}"} {
		found := false
		for _, q := range web.Patterns {
			found = found || q == p
		}
		if !found {
			t.Errorf("Patterns lacks %q", p)
		}
	}
}

// The refusal of /remember offers a way back: a button the script shows
// (hidden without script, which cannot go back without one).
func TestRememberRefusalHasBackButton(t *testing.T) {
	h, _ := newHandler(nil, true)
	for lang, label := range map[string]string{"nl": "Terug", "en": "Back"} {
		_, body := get(t, h, remember("https://unknown.example", "https://unknown.example/x"), lang)
		if !strings.Contains(body, `<button type="button" id="go-back" class="button" hidden>`+label+`</button>`) {
			t.Errorf("%s: no back button: %s", lang, body)
		}
	}
	// Not on the other error pages.
	if _, body := get(t, h, "/p/K7MQ2", "nl"); strings.Contains(body, "go-back") {
		t.Error("bad code page has the back button")
	}
}

// The placeholder script already carries the back button's behaviour, which
// Task 7's rewrite must keep.
func TestPagesScriptWiresBackButton(t *testing.T) {
	h, _ := newHandler(nil, true)
	_, body := get(t, h, "/static/pages.js", "")
	for _, want := range []string{`getElementById("go-back")`, "history.back()"} {
		if !strings.Contains(body, want) {
			t.Errorf("pages.js lacks %q", want)
		}
	}
}

// hashedURL matches a static file's URL with the content hash in its name.
var hashedURL = regexp.MustCompile(`/static/([a-z]+)\.([0-9a-f]{10})\.([a-z]+)`)

// The pages link the static files by hashed names: cached for a year, the
// same bytes as the plain name, the hash taken from those bytes.
func TestStaticFilesHashed(t *testing.T) {
	h, _ := newHandler(nil, true)
	_, page := get(t, h, "/go", "nl")
	urls := hashedURL.FindAllStringSubmatch(page, -1)
	if len(urls) != 4 { // favicon, stylesheet, script, logo
		t.Fatalf("hashed URLs in the page: %q", urls)
	}
	for _, m := range urls {
		resp, body := get(t, h, m[0], "")
		if resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "public, max-age=31536000, immutable" {
			t.Errorf("%s: %d %v", m[0], resp.StatusCode, resp.Header)
			continue
		}
		plainResp, plain := get(t, h, "/static/"+m[1]+"."+m[3], "")
		if body != plain || resp.Header.Get("Content-Type") != plainResp.Header.Get("Content-Type") {
			t.Errorf("%s differs from /static/%s.%s", m[0], m[1], m[3])
		}
		if sum := sha256.Sum256([]byte(body)); hex.EncodeToString(sum[:])[:10] != m[2] {
			t.Errorf("%s: the hash is not of the content", m[0])
		}
	}
}

// CSS, JS and SVG are served minified; pages.js imports servers.js by its
// hashed name, so an old cached script never runs with a new one.
func TestStaticFilesMinified(t *testing.T) {
	h, _ := newHandler(nil, true)
	for _, file := range []string{"yomi.css", "servers.js", "pages.js", "logo.svg", "mark.svg", "favicon.svg"} {
		src, err := os.ReadFile("static/" + file)
		if err != nil {
			t.Fatal(err)
		}
		_, body := get(t, h, "/static/"+file, "")
		if len(body) == 0 || len(body) >= len(src) {
			t.Errorf("%s: %d bytes served, %d in the source", file, len(body), len(src))
		}
	}
	_, css := get(t, h, "/static/yomi.css", "")
	if strings.Contains(css, "/*") || strings.Contains(css, "\n") {
		t.Errorf("yomi.css keeps comments or line breaks")
	}
	_, pages := get(t, h, "/static/pages.js", "")
	m := regexp.MustCompile(`"\./(servers\.[0-9a-f]{10}\.js)"`).FindStringSubmatch(pages)
	if m == nil || strings.Contains(pages, "./servers.js") {
		t.Fatalf("pages.js does not import the hashed servers.js: %s", pages)
	}
	resp, servers := get(t, h, "/static/"+m[1], "")
	_, plain := get(t, h, "/static/servers.js", "")
	if resp.StatusCode != 200 || servers != plain {
		t.Errorf("the imported /static/%s: %d", m[1], resp.StatusCode)
	}
	// The PNG is served as it is.
	src, _ := os.ReadFile("static/icon.png")
	if _, png := get(t, h, "/static/icon.png", ""); png != string(src) {
		t.Error("icon.png changed")
	}
}
