// Package serveassets ships the static-asset serving primitives every
// Hexago HTMX / HTML-template project ends up writing by hand: an on-
// the-fly tdewolff/minify pipeline for CSS / JS, a tiered Cache-Control
// middleware that lets fonts + vendored libs cache for a year while
// authored CSS / JS caches for a shorter window, a cache-bust
// query-param helper that appends a build hash to stylesheet hrefs so
// browsers refetch on every deploy without the dev needing to rename
// files, and two <head>-composition helpers — AsyncStylesheet and
// FontPreload — that eliminate the most common render-blocking and
// font-FOIT patterns without per-project boilerplate. The package
// replaces the ~70 LOC of `serveMinified` + `assetMinifier` +
// `staticCacheControl` boilerplate that otherwise duplicates verbatim
// across every project that serves static assets alongside its HTMX views.
//
// Typical wiring in `cmd/app/main.go`:
//
//	m := serveassets.DefaultMinifier()
//	mux.Handle("GET /assets/css/app.css",
//	    serveassets.ServeMinified(m, "text/css", "./assets/css/app.css"))
//	mux.Handle("GET /assets/js/site.js",
//	    serveassets.ServeMinified(m, "application/javascript", "./assets/js/site.js"))
//	mux.Handle("GET /assets/", serveassets.CacheControl(
//	    http.StripPrefix("/assets/", http.FileServer(serveassets.NoListing(http.Dir("./assets")))),
//	    map[string]string{
//	        "/assets/fonts/":       "public, max-age=31536000, immutable",
//	        "":                     "public, max-age=2592000",
//	    }))
//
// In templates, link stylesheets through WithBuildHash so the browser
// busts its cache on every deploy:
//
//	<link rel="stylesheet" href="{{ buildHashedHref "/assets/css/app.css" }}">
//
// where `buildHashedHref` is a template func that calls
// serveassets.WithBuildHash. Set the build hash once at startup via
// SetBuildHash(cfg.GitSHA) (or any string identifying the build); when
// unset, WithBuildHash uses the file's modtime as a per-file fallback
// so dev iteration still busts the cache without setup.
//
// In view-layer head builders, compose async stylesheets and font preloads
// via:
//
//	head = append(head, serveassets.AsyncStylesheet("/assets/css/app.css"))
//	head = append(head, serveassets.FontPreload("/assets/fonts/MyFont.woff2", "font/woff2"))
package serveassets

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"html"
	"mime"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/urlsafe"
	"github.com/tdewolff/minify/v2"
	"github.com/tdewolff/minify/v2/css"
	"github.com/tdewolff/minify/v2/js"
)

// noListingFS wraps an http.FileSystem so that Open calls for directories
// return os.ErrPermission instead of a browseable directory listing.
// Used internally by NoListing.
type noListingFS struct{ inner http.FileSystem }

// Open implements http.FileSystem. Directory opens are rejected with
// os.ErrPermission; all other opens are delegated to the inner filesystem.
func (fs noListingFS) Open(name string) (http.File, error) {
	f, err := fs.inner.Open(name)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if fi.IsDir() {
		_ = f.Close()
		return nil, os.ErrPermission
	}
	return f, nil
}

// NoListing wraps fsys so that http.FileServer returns 403 Forbidden
// for any URL that resolves to a directory rather than serving a browseable
// HTML listing. Individual files within the directory are still served
// normally.
//
// This is the idiomatic Go way to disable directory listings from
// http.FileServer when you cannot guarantee that every served directory
// contains an index.html file. Wrap the http.FileSystem before passing it to
// http.FileServer:
//
//	http.FileServer(serveassets.NoListing(http.Dir("./assets")))
//
// Without this wrapper, http.FileServer returns a browseable HTML listing for
// any directory that lacks an index.html — leaking the asset tree layout to
// visitors and potentially exposing file names that should not be publicly
// enumerable.
func NoListing(fsys http.FileSystem) http.FileSystem {
	return noListingFS{inner: fsys}
}

// DefaultMinifier returns a fresh *minify.M pre-registered for
// "text/css" (css.Minify) and "application/javascript" (js.Minify). The
// caller may add further media-type registrations before passing the
// instance to ServeMinified. Returning a new instance each call (rather
// than exposing a package-level singleton) keeps tests hermetic and
// lets a project register a custom media type without leaking that
// registration into adjacent calls.
func DefaultMinifier() *minify.M {
	m := minify.New()
	m.AddFunc("text/css", css.Minify)
	m.AddFunc("application/javascript", js.Minify)
	return m
}

// ServeMinified returns a handler that reads `path` from disk on each
// request, runs it through the minifier registered for `mediaType`,
// and writes the minified bytes to the response. The Content-Type is
// set to `mediaType; charset=utf-8`, Cache-Control to
// `public, max-age=2592000` (30 days), and X-Content-Type-Options to
// `nosniff` so browsers do not sniff the response body type.
//
// The response also carries cache validators so a returning browser
// whose 30-day copy has gone stale can revalidate cheaply instead of
// re-downloading the whole asset:
//
//   - An ETag (a strong validator: the hex SHA-256 of the *served,
//     minified* bytes, quoted) so If-None-Match yields a 304 whenever
//     the produced output is byte-identical — even if the source file's
//     mtime changed but its content did not.
//   - A Last-Modified header from the source file's mtime so
//     If-Modified-Since is honoured too.
//
// Delivery goes through http.ServeContent, which evaluates the
// conditional-request preconditions (If-None-Match / If-Modified-Since /
// If-Match / If-Range) against those validators — answering a matching
// revalidation with a bodyless 304 — and also honours Range requests,
// emitting 206 Partial Content with a Content-Range header (or 416 for an
// unsatisfiable range) per RFC 9110 §14. The validator hashes the
// minified output rather than the raw file so it stays correct across a
// minifier-output change for unchanged source.
//
// On read error the handler responds with 404. On minify error the
// raw source bytes are sent instead — degraded but functional, so a
// new CSS feature the minifier doesn't recognise yet doesn't take the
// page offline.
//
// The minified body and ETag are cached per handler, keyed on the source
// file's (modtime, size): each request costs one os.Stat, and the
// read + minify + hash re-runs only when the file changes — so a client
// looping If-None-Match revalidations cannot amplify CPU (#5448). The
// source file stays editable in place (no .min sibling to commit) and
// served bytes stay in sync with it.
func ServeMinified(m *minify.M, mediaType, path string) http.HandlerFunc {
	contentType := mediaType + "; charset=utf-8"
	var (
		mu    sync.Mutex
		cache minifiedEntry
	)
	// load returns the minified body + ETag for the file's current
	// (modtime, size), recomputing only when either changed (#5448): a 304
	// revalidation loop costs one stat, not a read + minify + hash.
	load := func() (body []byte, etag string, modtime time.Time, err error) {
		fi, statErr := os.Stat(path)
		mu.Lock()
		defer mu.Unlock()
		if statErr == nil && cache.valid && cache.modtime.Equal(fi.ModTime()) && cache.size == fi.Size() {
			return cache.body, cache.etag, cache.modtime, nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, "", time.Time{}, err
		}
		var buf bytes.Buffer
		if err := m.Minify(mediaType, &buf, bytes.NewReader(raw)); err != nil {
			buf.Reset()
			buf.Write(raw)
		}
		body = buf.Bytes()
		// Strong validator over the SERVED (minified) bytes: hashing the
		// output keeps the ETag correct even when the source mtime moves
		// without a content change.
		sum := sha256.Sum256(body)
		etag = `"` + hex.EncodeToString(sum[:16]) + `"`
		if statErr != nil {
			// Last-Modified is best-effort: a stat failure yields the zero
			// time (no Last-Modified; ETag still drives revalidation) and
			// nothing is cached, since there is no key to validate it by.
			return body, etag, time.Time{}, nil
		}
		cache = minifiedEntry{valid: true, modtime: fi.ModTime(), size: fi.Size(), body: body, etag: etag}
		return body, etag, fi.ModTime(), nil
	}
	return func(w http.ResponseWriter, r *http.Request) {
		body, etag, modtime, err := load()
		if err != nil {
			http.NotFound(w, r)
			return
		}

		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "public, max-age=2592000")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		// http.ServeContent reads this header (canonicalised to "Etag") to
		// answer If-None-Match / If-Range.
		w.Header().Set("ETag", etag)

		// ServeContent evaluates conditional-request preconditions and
		// Range against the headers above and the seekable body reader —
		// emitting 304 / 206 / 416 as appropriate, or a full 200 body.
		http.ServeContent(w, r, path, modtime, bytes.NewReader(body))
	}
}

// minifiedEntry is ServeMinified's single-slot cache, keyed on the source
// file's (modtime, size).
type minifiedEntry struct {
	valid   bool
	modtime time.Time
	size    int64
	body    []byte
	etag    string
}

// CacheControl wraps `handler` with a tiered Cache-Control middleware.
// Each request's URL path is matched against the keys of `tiers`; the
// most specific match wins (longest matching prefix), and the matched
// value is written verbatim into the Cache-Control response header
// before the inner handler runs. The empty-string key (`""`) acts as
// the default for paths that match no other entry; if no default is
// supplied and nothing matches, no Cache-Control header is written
// (the caller's handler may set one of its own).
//
// CacheControl also unconditionally sets X-Content-Type-Options: nosniff on
// every response so browsers honour the declared Content-Type rather than
// sniffing the response body — a defence-in-depth measure for static-asset
// servers where the Content-Type should always be correct.
//
// Two match shapes are recognised in keys:
//
//   - Exact match: a key with no trailing slash (e.g.
//     `/assets/js/htmx.min.js`) matches only that exact path.
//   - Prefix match: a key ending in `/` (e.g. `/assets/fonts/`)
//     matches any path with that prefix.
//
// When both kinds match, the longer key wins; among prefix matches
// the longest prefix wins. Example wiring:
//
//	serveassets.CacheControl(fileServer, map[string]string{
//	    "/assets/fonts/":         "public, max-age=31536000, immutable",
//	    "/assets/js/htmx.min.js": "public, max-age=31536000, immutable",
//	    "":                       "public, max-age=2592000",
//	})
//
// fonts + the vendored htmx core get a one-year immutable cache, every
// other authored asset gets 30 days.
func CacheControl(handler http.Handler, tiers map[string]string) http.Handler {
	// Capture once so iteration cost is per-request, not per-tier-map-
	// mutation. Map is small (typically 2-4 entries) so a linear scan
	// per request is cheaper than building a trie.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if v, ok := pickCacheControl(tiers, r.URL.Path); ok {
			w.Header().Set("Cache-Control", v)
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		handler.ServeHTTP(w, r)
	})
}

// pickCacheControl returns the Cache-Control value for path under the
// tier map, plus an `ok` flag. Match order: longest exact match → longest
// prefix match (key ending in /) → empty-string default. The split into
// a separate function keeps CacheControl testable in isolation without
// httptest plumbing.
func pickCacheControl(tiers map[string]string, path string) (string, bool) {
	var bestKey string
	var bestVal string
	var bestLen = -1
	for k, v := range tiers {
		if k == "" {
			continue
		}
		// Exact match: key has no trailing slash AND equals the path.
		if !strings.HasSuffix(k, "/") && k == path {
			if len(k) > bestLen {
				bestKey, bestVal, bestLen = k, v, len(k)
			}
			continue
		}
		// Prefix match: key ends in "/" AND path starts with key.
		if strings.HasSuffix(k, "/") && strings.HasPrefix(path, k) {
			if len(k) > bestLen {
				bestKey, bestVal, bestLen = k, v, len(k)
			}
		}
	}
	if bestKey != "" {
		return bestVal, true
	}
	if def, ok := tiers[""]; ok {
		return def, true
	}
	return "", false
}

// buildHash holds the global build-hash string used by WithBuildHash
// when present. Stored in an atomic.Value so SetBuildHash is safe from
// any goroutine (concurrent first-request handlers, lazy main()).
// Initialised to an empty string so reads before SetBuildHash see "".
var buildHash atomic.Value

func init() {
	buildHash.Store("")
	// Override the OS MIME database for .otf. On Debian/Ubuntu the
	// globs2 database maps .otf to
	// application/vnd.oasis.opendocument.formula-template at priority 50,
	// which wins the first-match scan and causes http.FileServer to serve
	// .otf files with the wrong Content-Type when X-Content-Type-Options:
	// nosniff is set — the browser's preload type then mismatches and it
	// discards the hint, double-fetching the font (issue #2687).
	// mime.AddExtensionType overwrites the Go MIME lookup table for the
	// extension, taking precedence over the host OS database at runtime.
	_ = mime.AddExtensionType(".otf", "font/otf")
}

// SetBuildHash records `h` as the global build-hash string used by
// WithBuildHash. Call once from main() at process start; `h` should
// be a short string that changes on every deploy — a git SHA, a
// build timestamp, a content hash, anything that lets the browser
// recognise "this is a new build, refetch."
//
// SetBuildHash is safe to call from any goroutine, but typical usage
// is a single call in main() before any HTTP handler is registered.
func SetBuildHash(h string) {
	buildHash.Store(h)
}

// BuildHash returns the build-hash previously set by SetBuildHash, or
// the empty string if never set. Exported so projects writing custom
// asset helpers can read the global without re-wiring the cache-bust
// logic from scratch.
func BuildHash() string {
	v, _ := buildHash.Load().(string)
	return v
}

// WithBuildHash returns `href` annotated with a `?v=<hash>` query
// parameter so the browser refetches the asset whenever the hash
// changes. The hash source is:
//
//  1. The global hash set via SetBuildHash, if non-empty.
//  2. The file's mtime (as a base-10 Unix-seconds string) for the
//     local file path derived from href ("/assets/css/app.css" →
//     "./assets/css/app.css"), if readable.
//  3. No suffix — the original href is returned unchanged.
//
// Order (1) gives prod the long-cache-bust-on-deploy behaviour; order
// (2) gives dev a free hot-reload-style refresh on every save without
// needing to call SetBuildHash at boot.
//
// If `href` already contains a `?`, the cache-bust parameter is
// appended with `&` instead, preserving the existing query string.
//
// If `href` contains a `#` fragment, the cache-bust parameter is
// inserted BEFORE the fragment so it lands in the query string where
// browsers and servers honour it. Appending after `#` would place the
// parameter inside the fragment, where it is silently ignored (issue #2033).
func WithBuildHash(href string) string {
	h := BuildHash()
	if h == "" {
		// Dev-mode fallback: file mtime as the hash. Map href back to
		// a local path under "./" + the stripped leading slash. If the
		// stat fails we fall through to returning href unchanged —
		// strictly worse caching (browser keeps last copy) but never
		// a broken link.
		path := "." + href
		if i := strings.IndexByte(path, '?'); i >= 0 {
			path = path[:i]
		}
		if i := strings.IndexByte(path, '#'); i >= 0 {
			path = path[:i]
		}
		if fi, err := os.Stat(path); err == nil {
			h = strconv.FormatInt(fi.ModTime().Unix(), 10)
		}
	}
	if h == "" {
		return href
	}

	// Split off any fragment ("#...") before deciding the separator and
	// building the result. The cache-bust parameter must land in the query
	// component, not inside the fragment — browsers treat everything after
	// "#" as the fragment and do not send it to the server.
	base := href
	fragment := ""
	if i := strings.IndexByte(href, '#'); i >= 0 {
		base = href[:i]
		fragment = href[i:] // includes the '#' character
	}

	sep := "?"
	if strings.ContainsRune(base, '?') {
		sep = "&"
	}
	return base + sep + "v=" + h + fragment
}

// AsyncStylesheetCSPHash is the Content-Security-Policy source expression a
// nonce-based (strict) CSP must add to script-src — alongside 'unsafe-hashes'
// — to keep the AsyncStylesheet media="print"→"all" swap working. It is the
// SHA-256 of the exact inline onload handler AsyncStylesheet emits
// ("this.media='all'"), written in the ready-to-paste 'sha256-…' form
// including the surrounding single quotes.
//
// # Why this constant exists
//
// AsyncStylesheet's async-load trick relies on an inline onload event handler
// (see below). Inline event handlers are governed by CSP's script-src, and —
// critically — a nonce ('nonce-…') does NOT cover them: nonces apply only to
// <script> and <style> ELEMENTS, never to on*= attribute handlers. So an
// operator who follows the documented hardening path (replace 'unsafe-inline'
// in script-src with a per-request nonce) silently BLOCKS every AsyncStylesheet
// swap — the media never flips from "print" to "all" and the stylesheet is
// fetched but never applied, leaving the page unstyled (issue #3463). The
// <noscript> fallback does not help: it fires only when JavaScript is disabled
// entirely, not when JS runs but CSP blocks the inline handler.
//
// The only CSP mechanism that re-permits one specific inline handler under a
// nonce policy is 'unsafe-hashes' plus the handler's hash. Because the handler
// string is a fixed literal, its hash is stable and can be published. Add both
// to script-src, e.g.:
//
//	script-src 'self' 'nonce-…' 'unsafe-hashes' 'sha256-MhtPZXr7+LpJUY5qtMutB+qWfQtMaPccfe7QXtCcEYc=';
//
// The generated Caddyfile's OPERATOR ACTION REQUIRED note documents this, and
// TestAsyncStylesheetCSPHash_MatchesEmittedHandler pins the value to the actual
// emitted handler so the two can never drift. Note that 'unsafe-hashes' is a
// deliberate, minimal relaxation scoped to this one benign media-swap; the
// stricter alternative is to keep first-paint-critical CSS on synchronous
// <link rel="stylesheet"> tags (which need no inline handler at all — see the
// note below) and reserve AsyncStylesheet for genuinely non-critical sheets.
const AsyncStylesheetCSPHash = "'sha256-MhtPZXr7+LpJUY5qtMutB+qWfQtMaPccfe7QXtCcEYc='"

// AsyncStylesheet returns a non-render-blocking <link> node for the
// given CSS href. Uses the media="print" → media="all" async-load
// pattern: the browser fetches the file but does not apply it during
// initial render (it is marked print-only), then the inline onload
// handler swaps media to "all" once the bytes arrive. Lighthouse stops
// flagging it as render-blocking. A <noscript> fallback covers
// JavaScript-disabled visitors.
//
// Typical usage in a head builder:
//
//	head = append(head, serveassets.AsyncStylesheet("/assets/css/app.css"))
//
// Note: first-paint critical styles (e.g. theme tokens or above-the-fold
// layout) should remain synchronous or inlined — AsyncStylesheet is for
// stylesheets whose absence on first paint does not produce visible layout
// shift (secondary page-type CSS, print styles, non-critical components).
//
// CSP note: the onload media-swap is an inline event handler. It works under
// the default script-src 'unsafe-inline' the generated Caddyfile ships, but a
// nonce-based (strict) CSP blocks it — a nonce does not cover on*= attribute
// handlers. To keep the swap working under a hardened CSP, add 'unsafe-hashes'
// and AsyncStylesheetCSPHash to script-src (see that constant), or keep
// critical CSS on synchronous <link> tags. Issue #3463.
//
// Security: href is scheme-sanitized via urlsafe.SanitizeHref (neutralises
// javascript:/data:/vbscript: and C0-control bypass attempts) and then
// HTML-attribute-escaped before interpolation. This applies the same
// chokepoint that view.Stylesheet routes through (htmltmpl/renderer.go
// safeHref, issue #1083/#1801), closing a consistency gap where only
// html.EscapeString was applied here (issue #2459).
// Normal clean URLs ("/assets/css/app.css") pass through byte-identical.
//
// If href is empty the returned node is a no-op RawHTML (empty string),
// which renders as nothing. This is intentional — callers that build href
// conditionally should not need a nil check.
func AsyncStylesheet(href string) view.Node {
	if href == "" {
		return view.RawHTML{}
	}
	safeHref := html.EscapeString(urlsafe.SanitizeHref(href))
	return view.RawHTML{HTML: `<link rel="stylesheet" href="` + safeHref + `" media="print" onload="this.media='all'">` +
		`<noscript><link rel="stylesheet" href="` + safeHref + `"></noscript>`}
}

// FontPreload returns a <link rel="preload"> node for a self-hosted font
// so the browser fetches it in parallel with CSS rather than waiting for
// the font-face rule inside the stylesheet to be parsed. This shrinks
// the gap between First Contentful Paint and the font swap, reducing
// the visible flash of unstyled text (FOUT) on repeat loads.
//
// mimeType should match the font format: "font/woff2" for WOFF2 (the
// standard for modern browsers), "font/woff" for WOFF, "font/ttf" for
// TrueType. The crossorigin attribute is always included — the HTML spec
// requires it for font preloads regardless of whether the font is
// same-origin or cross-origin; without it the browser fetches the font
// twice (once for the preload, once for the actual font-face use).
//
// Typical usage in a head builder:
//
//	head = append(head, serveassets.FontPreload("/assets/fonts/Inter.woff2", "font/woff2"))
//
// Security: href is scheme-sanitized via urlsafe.SanitizeHref (neutralises
// javascript:/data:/vbscript: and C0-control bypass attempts) and then
// HTML-attribute-escaped before interpolation — same chokepoint applied by
// view.Stylesheet (issue #2459). mimeType is HTML-attribute-escaped.
// A dynamic value containing `"`, `<`, `>`, or other metacharacters cannot
// break out of the attribute context or inject additional attributes / event
// handlers. Normal clean values ("/assets/fonts/Inter.woff2", "font/woff2")
// pass through byte-identical.
//
// If href is empty the returned node is a no-op RawHTML (empty string).
// This is intentional — callers that build href conditionally should not
// need a nil check.
//
// If mimeType is empty the type attribute is omitted entirely (the
// emitted tag contains no type= token). This is safer than emitting
// type="" — browsers that inspect the type attribute to decide whether
// to honour a preload treat an empty string as an unrecognised type and
// may skip the preload, defeating the primitive's purpose.
func FontPreload(href, mimeType string) view.Node {
	if href == "" {
		return view.RawHTML{}
	}
	safeHref := html.EscapeString(urlsafe.SanitizeHref(href))
	if mimeType == "" {
		return view.RawHTML{HTML: `<link rel="preload" href="` + safeHref + `" as="font" crossorigin>`}
	}
	return view.RawHTML{HTML: `<link rel="preload" href="` + safeHref + `" as="font" type="` + html.EscapeString(mimeType) + `" crossorigin>`}
}

// vendoredJSFS holds the pinned, minified JavaScript libraries every generated
// Hexago HTMX app depends on for interactivity, embedded in the binary so the
// app serves them from its OWN origin instead of a third-party CDN (unpkg).
//
// Pinned versions (bump = replace the file byte-for-byte + update the sha384
// pins in serveassets_vendored_test.go; verify with:
//
//	openssl dgst -sha384 -binary vendored/<file> | openssl base64 -A ):
//
//	htmx.min.js       htmx.org@1.9.12
//	alpine.min.js     alpinejs@3.14.9 (dist/cdn.min.js)
//	alpine-csp.min.js @alpinejs/csp@3.17.4 (dist/cdn.min.js, plus one leading
//	                  provenance comment line; MIT, Copyright (c) Caleb Porzio)
//
// alpine-csp.min.js is Alpine's CSP build (#5085, #5627). It evaluates
// directive expressions with its own parser instead of the AsyncFunction
// constructor, so it runs under a script-src without 'unsafe-eval'. It is
// served ADDITIVELY beside the unchanged standard build: no generated shell
// requests it yet (phased migration, step 1), and a page must NEVER load both
// builds, because each one registers itself as window.Alpine and starts on
// DOMContentLoaded.
//
// # Why embedded, not CDN + Subresource-Integrity
//
// The generated shell previously loaded these from unpkg.com with sha384 SRI
// hashes. SRI narrows a compromised-CDN attack to "tamper is detected and the
// script is refused" — but it leaves a hard runtime dependency on unpkg being
// reachable (offline / air-gapped deploys lose ALL interactivity) and a live
// third-party supply-chain surface. Serving our own vetted, version-pinned
// bytes over our OWN origin removes the third party from the request path
// entirely: there is no CDN to compromise, so SRI is no longer applicable —
// same-origin is strictly stronger than CDN + SRI here.
//
//go:embed vendored/htmx.min.js vendored/alpine.min.js vendored/alpine-csp.min.js
var vendoredJSFS embed.FS

// vendoredJS maps each served /assets/js basename to its embedded bytes, read
// ONCE at package init from constant, literal paths. Keying the request-time
// lookup off the URL basename selects among these fixed, vetted payloads but
// never lets the request path reach a file read: the closed key set IS the
// allowlist (any other name 404s), and the served bytes are compile-time
// constants, never derived from request input.
var vendoredJS = map[string][]byte{
	"htmx.min.js":       mustReadVendoredJS("vendored/htmx.min.js"),
	"alpine.min.js":     mustReadVendoredJS("vendored/alpine.min.js"),
	"alpine-csp.min.js": mustReadVendoredJS("vendored/alpine-csp.min.js"),
}

// vendoredJSCacheControl is deliberately NOT immutable: the vendored libraries
// live at fixed, unversioned URLs and an upgrade replaces the bytes in place
// (#5449), so a short max-age + ETag revalidation lets the new build reach
// returning browsers within the hour.
const vendoredJSCacheControl = "public, max-age=3600"

// vendoredJSETag holds each pinned library's strong ETag (quoted hex SHA-256
// prefix of its bytes), computed once at init alongside vendoredJS.
var vendoredJSETag = func() map[string]string {
	m := make(map[string]string, len(vendoredJS))
	for name, b := range vendoredJS {
		sum := sha256.Sum256(b)
		m[name] = `"` + hex.EncodeToString(sum[:16]) + `"`
	}
	return m
}()

// mustReadVendoredJS reads a constant embedded path at package init, panicking
// if the embed is missing. The go:embed directive guarantees the files are
// present at build time, so this can never fail at request time.
func mustReadVendoredJS(p string) []byte {
	b, err := vendoredJSFS.ReadFile(p)
	if err != nil {
		panic("serveassets: embedded vendored JS " + p + " missing: " + err.Error())
	}
	return b
}

// VendoredJS returns an http.Handler that serves the pinned, same-origin
// vendored JavaScript libraries (htmx, Alpine, Alpine's CSP build) embedded in
// this package. The final path segment of the request URL selects the payload
// from the closed vendoredJS allowlist; any other name (including a traversal
// attempt, which path.Base collapses) 404s. The served bytes are compile-time
// constants read at init — the request path never reaches a file read.
//
// Wire it in cmd/app/main.go as an EXACT route so Go's ServeMux prefers it
// over the broader on-disk "GET /assets/" file server:
//
//	htmxMux.Handle("GET /assets/js/htmx.min.js", serveassets.VendoredJS())
//	htmxMux.Handle("GET /assets/js/alpine.min.js", serveassets.VendoredJS())
//
// The CSP build is served at its own exact key, "alpine-csp.min.js", but the
// generated main.go does not mount that route yet (nothing references it until
// the shell conversion step of #5085); an app that wants it adds
// htmxMux.Handle("GET /assets/js/alpine-csp.min.js", serveassets.VendoredJS())
// and loads it INSTEAD of alpine.min.js, never beside it.
//
// The URLs are fixed (no hash or ?v=) and the documented upgrade path is to
// replace the bytes in place, so the handler must NOT be immutable: it sets
// "public, max-age=3600" plus a strong content-hash ETag, and delivers via
// http.ServeContent so a returning browser revalidates (bodyless 304) within
// an hour and picks up a patched build instead of pinning the old one for a
// year (#5449). X-Content-Type-Options: nosniff is also set. To pin a
// different version, bump the file under serveassets/vendored/ and
// the sha384 assertions in serveassets_vendored_test.go together.
func VendoredJS() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := path.Base(r.URL.Path)
		b, ok := vendoredJS[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", vendoredJSCacheControl)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("ETag", vendoredJSETag[name])
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(b))
	})
}

// defaultFaviconSVG is the brand-neutral default favicon served same-origin by
// Favicon(). It is a hexagon mark (evoking "hexago" / hexagonal architecture)
// filled in the emerald primary the tailwind-admin-id chrome ships, so a fresh
// app has a recognisable browser-tab icon out of the box. It is a compile-time
// string constant — the request path never reaches a file read. Projects that
// want a real brand mark plus legacy .ico/.png crawler fallbacks run
// `hexago scaffold ui studio`, which layers editable favicon assets over this.
const defaultFaviconSVG = `<svg xmlns="http://www.w3.org/2000/svg" width="32" height="32" viewBox="0 0 32 32"><path d="M16 2 28 9v14L16 30 4 23V9z" fill="#059669"/></svg>`

// Favicon returns an http.Handler that serves a brand-neutral default favicon
// (an embedded SVG) SAME-ORIGIN, so a fresh hexago app shows a browser-tab icon
// instead of a 404 for the favicon. The served bytes are a compile-time
// constant — the request path never reaches a file read, mirroring VendoredJS.
//
// Wire it in cmd/app/main.go as EXACT routes so Go's ServeMux prefers them over
// the broader on-disk "GET /assets/" file server, and mount on the PUBLIC mux so
// the icon is reachable by unauthenticated browsers and crawlers:
//
//	htmxMux.Handle("GET /favicon.ico", serveassets.Favicon())
//	htmxMux.Handle("GET /favicon.svg", serveassets.Favicon())
//
// The generated chrome shell also emits <link rel="icon" href="/favicon.svg">
// in its <head>, so modern browsers load the SVG mark directly. The handler
// sets image/svg+xml plus a one-day Cache-Control (shorter than the vendored-JS
// year because a brand favicon is more likely to be swapped in) and
// X-Content-Type-Options: nosniff. To ship a real brand favicon plus legacy
// .ico/.png fallbacks for old crawlers, run `hexago scaffold ui studio`.
func Favicon() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write([]byte(defaultFaviconSVG))
	})
}
