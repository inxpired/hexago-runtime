// Package earlyhints implements the 103 Early Hints status code
// (RFC 8297) as an http.Handler middleware: before the inner handler
// runs, the middleware sends a 103 informational response carrying
// `Link: rel=preload` headers so the browser can start fetching
// critical assets in parallel with the server's slow path (DB query,
// template render, etc.). The win is typically 50–200 ms of cold-load
// LCP improvement, free if the inner handler does any non-trivial
// work.
//
// Why a separate package and not inside serveassets.
// serveassets is the response-path companion (minify, cache-control
// headers on the asset bytes themselves). 103 Early Hints fire
// pre-handler and only carry Link headers — different shape, different
// dependencies (http.NewResponseController is not used by serveassets).
// Splitting them mirrors how httperr / httputil / serveassets stay
// separate even though all three touch HTTP. Hint deliberately
// mirrors serveassets.FontPreload's axes (Href/As/Type/CrossOrigin)
// so the same Hint value can feed both an early hint here and a
// `<link rel="preload">` head node via FontPreload — avoids the "I
// added the hint but forgot the head preload" footgun.
//
// Server requirements. 103 Early Hints requires HTTP/2 or HTTP/3.
// On HTTP/1.1 the middleware no-ops the 103 (RFC 8297 advises against
// 1xx on HTTP/1.1; many proxies misroute or strip the response).
//
// Reverse proxy gotchas.
//   - Caddy 2.6+ supports 103 but the `encode` (compression) directive
//     strips the Link header from the 103 response — see
//     caddyserver/caddy#5294. Workaround: terminate TLS in Caddy but
//     proxy unencoded to the Go origin, or disable `encode` on the
//     specific route.
//   - Cloudflare Free does NOT forward 103 to the client; only Pro
//     and Business plans do. The middleware still sends the 103, but
//     it dies at the edge.
//   - Fastly: same as Cloudflare — forward to client requires a paid
//     tier as of 2026.
//
// Order in the middleware chain. Wrap the *outermost* handler so the
// 103 fires before any inner middleware does work. Wrapping inside a
// slow auth/CSRF check defeats the point.
package earlyhints

import (
	"net/http"
	"strings"
)

// Hint is one Link: rel=preload candidate. The fields mirror
// serveassets.FontPreload so the same Hint value can drive both an
// early hint and a head <link rel="preload"> node — define once,
// thread through both paths, and the two stay in sync without a
// per-asset reminder.
//
// As is the destination type — "style", "script", "font", "image"
// per the HTML spec. Type is the optional MIME type — "font/woff2",
// "image/avif"; the spec recommends including it so the browser can
// reject the preload before downloading bytes when the type is
// unsupported.
//
// CrossOrigin is the legacy boolean "crossorigin" axis: true emits the
// bare `crossorigin` parameter (CORS anonymous mode), false emits
// nothing. A bool cannot express crossorigin=use-credentials (issue
// #3342), so new code should prefer CrossOriginMode, which covers all
// three spec states and takes precedence over CrossOrigin whenever it
// is non-empty. Fonts MUST set one of the two (the spec requires the
// crossorigin attribute for font preloads regardless of origin or the
// browser fetches the font twice — once for the preload, once for the
// actual font-face use).
type Hint struct {
	Href            string
	As              string
	Type            string
	CrossOrigin     bool
	CrossOriginMode CrossOriginMode
}

// CrossOriginMode is the typed "crossorigin" link-parameter axis for a
// Hint. The crossorigin attribute is an HTML enumerated attribute with
// two active states: Anonymous — emitted as bare `crossorigin` — sends
// the CORS preload request without credentials, and Use Credentials —
// emitted as `crossorigin=use-credentials` — sends it with credentials
// (cookies, TLS client certs), which is required when preloading a
// cross-origin resource behind authentication (e.g. a font on a CDN
// that returns 401/403 to anonymous requests; issue #3342). The zero
// value CrossOriginUnset emits no crossorigin parameter and defers to
// the legacy Hint.CrossOrigin bool, so existing bool callers keep
// byte-identical output.
//
// Values are matched ASCII case-insensitively, mirroring how browsers
// parse enumerated attributes. Any non-empty value other than
// use-credentials — including unknown strings — emits the bare
// `crossorigin` (Anonymous) form, mirroring the HTML rule that an
// invalid crossorigin value defaults to the Anonymous state. Operator
// input is never echoed into the header (the use-credentials token is
// a fixed literal), so this axis adds no header-injection surface.
type CrossOriginMode string

const (
	// CrossOriginUnset emits no crossorigin parameter of its own and
	// defers to the legacy Hint.CrossOrigin bool. It is the zero value.
	CrossOriginUnset CrossOriginMode = ""
	// CrossOriginAnonymous emits the bare `crossorigin` parameter —
	// CORS request without credentials. Equivalent to CrossOrigin: true.
	CrossOriginAnonymous CrossOriginMode = "anonymous"
	// CrossOriginUseCredentials emits `crossorigin=use-credentials` —
	// CORS request with credentials (cookies, TLS client certs), for
	// preloading authenticated cross-origin resources. Not expressible
	// via the legacy bool (issue #3342).
	CrossOriginUseCredentials CrossOriginMode = "use-credentials"
)

// Hints captures the set of preload hints to emit on every request
// (Static) and the route-specific hints keyed by URL path or path
// prefix (PerRoute). The PerRoute key matching mirrors
// serveassets.CacheControl's tier map: a key ending in "/" matches
// any path with that prefix, a key without a trailing slash matches
// the path exactly. Longest match wins; the empty-string key is the
// default for paths that match nothing else.
type Hints struct {
	Static   []Hint
	PerRoute map[string][]Hint
}

// Middleware returns an http.Handler that sends 103 Early Hints with
// the configured Link: rel=preload headers, then delegates to inner.
// The middleware is a no-op (delegates immediately) when the request
// is HTTP/1.1, is not a document navigation (a non-GET/HEAD method, an
// htmx request with HX-Request: true, or an Accept header that does not
// name text/html — #5414), when no hints apply to the request, or when
// the configured Hints value is empty.
//
// 103 is sent at most once per request — the middleware accumulates
// every applicable hint (Static plus the matching PerRoute entry)
// and fires a single WriteHeader(103), never once per hint. This is
// a correctness/efficiency choice, not a panic guard: net/http does
// NOT panic on a repeated WriteHeader(103). In net/http's RFC 8297
// handling a 1xx status never sets the response's wroteHeader flag,
// so a second WriteHeader(103) would silently re-send the 103 status
// line (a redundant informational response) — it neither logs the
// "superfluous WriteHeader" warning (that path is guarded by
// wroteHeader, which 1xx leaves unset) nor crashes. We single-fire
// only to avoid that redundant 103. The Link headers stay set on the
// ResponseWriter, so the inner handler's final response also carries
// them — this is intentional and spec-correct (the same Link headers
// on both 103 and 200 don't trigger duplicate preloads in any browser
// observed).
func Middleware(h Hints, inner http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 103 Early Hints requires HTTP/2 or HTTP/3. RFC 8297 advises
		// against 1xx on HTTP/1.1 and most proxies misroute it.
		if r.ProtoMajor < 2 || !wantsDocumentHints(r) {
			inner.ServeHTTP(w, r)
			return
		}
		applied := collectHints(h, r.URL.Path)
		if len(applied) == 0 {
			inner.ServeHTTP(w, r)
			return
		}
		var validCount int
		for _, hint := range applied {
			// linkHeader returns "" for Hint{Href:""} — skip empty results
			// to avoid emitting a malformed "Link: " header (RFC 8288
			// violation) and a spurious 103 with no meaningful Link value.
			if v := linkHeader(hint); v != "" {
				w.Header().Add("Link", v)
				validCount++
			}
		}
		// Only send a 103 if at least one valid Link header was added.
		if validCount > 0 {
			w.WriteHeader(http.StatusEarlyHints)
		}
		inner.ServeHTTP(w, r)
	})
}

// wantsDocumentHints reports whether r is a request whose response is a full
// HTML document a browser will render: a GET or HEAD, not an htmx fragment
// swap (HX-Request: true), whose Accept header is absent or names text/html.
// A POST that will redirect, an htmx fragment XHR and a sub-resource fetch
// (CSS, image, script: Accept without text/html) are leaving no page to
// preload for, so they get neither the 103 nor the Link headers (#5414).
func wantsDocumentHints(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	if strings.EqualFold(r.Header.Get("HX-Request"), "true") {
		return false
	}
	accept := r.Header.Get("Accept")
	return accept == "" || strings.Contains(strings.ToLower(accept), "text/html")
}

// collectHints concatenates Static + the longest-matching PerRoute
// entry for path. Returns an empty slice when nothing applies.
func collectHints(h Hints, path string) []Hint {
	out := append([]Hint(nil), h.Static...)
	if matched, ok := pickPerRoute(h.PerRoute, path); ok {
		out = append(out, matched...)
	}
	return out
}

// pickPerRoute returns the longest-matching PerRoute entry for path,
// using the same key-shape convention as serveassets.pickCacheControl:
// keys ending in "/" prefix-match, keys without a trailing slash
// exact-match. The empty-string key is the catch-all default.
func pickPerRoute(routes map[string][]Hint, path string) ([]Hint, bool) {
	var bestKey string
	var bestVal []Hint
	var bestLen = -1
	for k, v := range routes {
		if k == "" {
			continue
		}
		if !strings.HasSuffix(k, "/") && k == path {
			if len(k) > bestLen {
				bestKey, bestVal, bestLen = k, v, len(k)
			}
			continue
		}
		if strings.HasSuffix(k, "/") && strings.HasPrefix(path, k) {
			if len(k) > bestLen {
				bestKey, bestVal, bestLen = k, v, len(k)
			}
		}
	}
	if bestKey != "" {
		return bestVal, true
	}
	if def, ok := routes[""]; ok {
		return def, true
	}
	return nil, false
}

// hintStripHref removes characters from a Hint.Href that could alter
// RFC 8288 Link header structure or produce an invalid URI-Reference.
// In addition to CR/LF (header injection, issue #2190), '>' and '<' are
// stripped: the Href is wrapped in '<'…'>' per the spec, so a '>' inside
// Href closes the URI-Reference bracket early, allowing injection of extra
// link-value parameters (e.g. "/app.css> as=script; nonce=x"). '<' is
// stripped symmetrically to keep the structure unambiguous (issue #2461).
// ASCII whitespace (space, tab, vertical tab, form feed) is also stripped:
// RFC 3986 §3.3 prohibits unencoded whitespace in a URI-Reference and
// RFC 8288 §2.1 requires the target IRI to conform to RFC 3986, so a raw
// space terminates the URI-Reference early in parsing browsers and the
// preload is silently dropped (issue #3339).
func hintStripHref(s string) string {
	return strings.NewReplacer(
		"\r", "", "\n", "", ">", "", "<", "",
		" ", "", "\t", "", "\v", "", "\f", "",
	).Replace(s)
}

// hintStripParam removes characters from Hint.As and Hint.Type that
// could inject additional link-value parameters or malform the parameter
// token. ';' and ',' are structural delimiters in the Link header: a ';'
// in an unquoted parameter value injects an extra param (e.g. "style;
// as=script"), and ',' separates multiple link-values entirely. CR/LF are
// also stripped (header injection, issue #2190; issue #2461). ASCII
// whitespace (space, tab, vertical tab, form feed) is stripped too: per
// RFC 8288 §3 link-param values are unquoted tokens (1*tchar, RFC 7230
// §3.2.6) where whitespace is not a valid tchar, so a space causes parsers
// to truncate the value at the first space — silently dropping the rest of
// a Hint.As or Hint.Type value (issue #3340).
func hintStripParam(s string) string {
	return strings.NewReplacer(
		"\r", "", "\n", "", ";", "", ",", "",
		" ", "", "\t", "", "\v", "", "\f", "",
	).Replace(s)
}

// linkHeader formats a single Hint as the Link header value the spec
// expects: `</href>; rel=preload; as=type[; type=mime][; crossorigin[=use-credentials]]`.
// Empty Href produces an empty string — the caller drops it before
// calling Header.Add. Href is sanitized by hintStripHref (strips CR/LF,
// '>'/'<' to prevent bracket injection — issue #2461 — and ASCII
// whitespace to keep the URI-Reference valid — issue #3339); As and Type
// are sanitized by hintStripParam (strips CR/LF, ';', and ',' to prevent
// param injection — issue #2461; CR/LF also issue #2190 — and ASCII
// whitespace so the param stays a single unquoted token — issue #3340).
//
// The as= and type= parameters are only emitted when the sanitized value
// is non-empty (issue #2689). A raw value like ";" passes the `!= ""`
// guard but hintStripParam reduces it to "", which would produce a
// malformed "; as=" empty token in the Link header (RFC 8288 §3
// violation). The guard now checks the stripped value instead of the
// raw value.
func linkHeader(h Hint) string {
	if h.Href == "" {
		return ""
	}
	var b strings.Builder
	b.WriteByte('<')
	b.WriteString(hintStripHref(h.Href))
	b.WriteString(">; rel=preload")
	if as := hintStripParam(h.As); as != "" {
		b.WriteString("; as=")
		b.WriteString(as)
	}
	if typ := hintStripParam(h.Type); typ != "" {
		b.WriteString("; type=")
		b.WriteString(typ)
	}
	// CrossOriginMode (typed, three states — issue #3342) takes
	// precedence over the legacy CrossOrigin bool when non-empty.
	// use-credentials is matched ASCII case-insensitively (browsers
	// parse enumerated attributes case-insensitively) and emitted as a
	// fixed literal — operator input never reaches the header. Every
	// other non-empty mode — CrossOriginAnonymous or an unknown value —
	// emits the bare `crossorigin` (Anonymous) form, mirroring the HTML
	// invalid-value-default-is-Anonymous rule.
	switch {
	case strings.EqualFold(string(h.CrossOriginMode), string(CrossOriginUseCredentials)):
		b.WriteString("; crossorigin=use-credentials")
	case h.CrossOriginMode != CrossOriginUnset || h.CrossOrigin:
		b.WriteString("; crossorigin")
	}
	return b.String()
}
