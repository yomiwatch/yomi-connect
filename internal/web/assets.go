package web

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"strings"

	"github.com/tdewolff/minify/v2"
	"github.com/tdewolff/minify/v2/css"
	"github.com/tdewolff/minify/v2/js"
	"github.com/tdewolff/minify/v2/svg"
)

// asset is a file served under /static/: minified (CSS, JS, SVG), with a
// name that carries a hash of its content ("yomi.3f9a1c2b7d.css"), so the
// pages can let browsers cache it for a year and still get a new file after
// every change.
type asset struct {
	name   string // the source name, e.g. "yomi.css"
	hashed string // the name with the hash, e.g. "yomi.3f9a1c2b7d.css"
	ctype  string
	body   []byte
}

// staticFiles are the files in static/ that are served, in build order: a
// script comes after the scripts it imports (it imports their hashed
// names). Other files in static/ (tests) are not served.
var staticFiles = []struct{ name, ctype string }{
	{"yomi.css", "text/css; charset=utf-8"},
	// mark.svg, logo.svg and favicon.svg are copies of yomi-tv/assets/brand
	// (yomi-mark.svg, yomi-logo.svg, favicon.svg).
	{"mark.svg", "image/svg+xml"},
	{"logo.svg", "image/svg+xml"},
	{"favicon.svg", "image/svg+xml"},
	// icon.png: the app icon (512×512, from yomi-tv/assets/brand/web-icon-512.png),
	// for the Unraid template, which needs a public image URL.
	{"icon.png", "image/png"},
	{"servers.js", "text/javascript; charset=utf-8"},
	{"pages.js", "text/javascript; charset=utf-8"}, // imports ./servers.js
}

// hashLen is the number of hex digits of the content hash in a name.
const hashLen = 10

// assets by source name and by hashed name, built once at start-up.
var assetsByName, assetsByHashed = buildAssets()

func buildAssets() (map[string]*asset, map[string]*asset) {
	m := minify.New()
	m.AddFunc("text/css", css.Minify)
	m.AddFunc("text/javascript", js.Minify)
	m.AddFunc("image/svg+xml", svg.Minify)
	byName, byHashed := map[string]*asset{}, map[string]*asset{}
	for _, f := range staticFiles {
		src, err := files.ReadFile("static/" + f.name)
		if err != nil {
			panic(fmt.Sprintf("web: static/%s: %v", f.name, err))
		}
		mediatype, _, _ := strings.Cut(f.ctype, ";")
		if mediatype == "text/javascript" {
			src = rewriteImports(f.name, src, byName)
		}
		body := src
		if mediatype != "image/png" {
			if body, err = m.Bytes(mediatype, src); err != nil {
				panic(fmt.Sprintf("web: minifying static/%s: %v", f.name, err))
			}
		}
		sum := sha256.Sum256(body)
		ext := path.Ext(f.name)
		a := &asset{
			name:   f.name,
			hashed: strings.TrimSuffix(f.name, ext) + "." + hex.EncodeToString(sum[:])[:hashLen] + ext,
			ctype:  f.ctype,
			body:   body,
		}
		byName[a.name], byHashed[a.hashed] = a, a
	}
	return byName, byHashed
}

// rewriteImports points a script's imports of other scripts ("./servers.js")
// at their hashed names, so a cached old script never mixes with a new one.
// A script that imports a .js file not built before it is a programming
// error (staticFiles is in the wrong order) and stops the start.
func rewriteImports(name string, src []byte, built map[string]*asset) []byte {
	for _, f := range staticFiles {
		if f.name == name || !strings.HasSuffix(f.name, ".js") {
			continue
		}
		for _, q := range []string{`"`, `'`} {
			spec := []byte(q + "./" + f.name + q)
			if !bytes.Contains(src, spec) {
				continue
			}
			dep, ok := built[f.name]
			if !ok {
				panic(fmt.Sprintf("web: static/%s imports %s, which staticFiles lists after it", name, f.name))
			}
			src = bytes.ReplaceAll(src, spec, []byte(q+"./"+dep.hashed+q))
		}
	}
	return src
}

// assetURL is the URL of a static file by its source name, for the
// templates ({{asset "yomi.css"}}). An unknown name is a programming error:
// the template fails and the page answers 500 (the tests render every page).
func assetURL(name string) (string, error) {
	a, ok := assetsByName[name]
	if !ok {
		return "", fmt.Errorf("web: no static file %q", name)
	}
	return "/static/" + a.hashed, nil
}
