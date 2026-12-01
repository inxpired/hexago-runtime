// Package sw generates a Service Worker (sw.js) tailored to the
// consumer's asset layout, plus the http.HandlerFunc that serves it
// and the inline registration snippet the page uses to install it.
//
// Why generated, not embedded. The Service Worker's cache names are
// keyed off the registration scope and Config.BuildVersion. Pass
// serveassets.BuildHash() into BuildVersion and every deploy gets fresh
// names — the caches this registration made for earlier builds are
// deleted on the new SW's activate event, no manual cache-purge flow
// needed. An embedded sw.js would mean the cache namespace is frozen at
// hexago-build time rather than at consumer-deploy time, which is the
// pathology that strands users on yesterday's bundle.
//
// Cache ownership (#5919). Cache storage is shared by the whole origin,
// so every name starts with "hexago-sw <registration scope> " and
// activate deletes only names with that prefix. Caches the page made
// itself and caches of an app registered under another scope are left
// alone. So are the unprefixed html-<v> and assets-<v> caches that
// earlier releases of this package made: their names do not say which
// app owns them. The worker never reads them. An app on the same origin
// that still runs such a release deletes every cache that does not end in
// its own build version, these ones included, until it is upgraded.
//
// Caching strategy. Three tiers, picked by URL path against the
// configured prefixes:
//
//   - AssetPaths get cache-first. These are content-addressed
//     hashed assets (e.g. /assets/css/public.<hash>.css) where the
//     URL changes when the bytes change, so the cached response is
//     always equivalent to the network response. Background
//     revalidation is wasted bandwidth.
//
//   - HTMLPaths get stale-while-revalidate. Cached HTML serves
//     immediately for an instant paint; the network request fires
//     in the background and updates the cache for next time, or
//     removes the cached page when the server no longer serves it:
//     401, 403, 404, 410, any redirect, or a 2xx marked private or
//     no-store (#5922). A failed request, a 5xx and every other
//     answer keep the cached page.
//     Requests carrying an `HX-Request` request header (htmx XHR)
//     bypass the SW entirely, since the same URL serves a fragment to
//     htmx and a full page to direct nav, and conflating the two would
//     break direct-nav after an htmx swap. The bypass keys on the
//     REQUEST header, not the response `Vary: HX-Request` (which
//     full-page responses also carry, so keying on it would leave
//     generated pages permanently uncached, #5456). Only full 200
//     responses are written (206 partials make cache.put reject).
//     Responses carrying `Cache-Control: private` or `no-store` are
//     never written to the cache (issue #2460), and an HTML response
//     that followed a redirect is not either: this backstop prevents
//     authenticated responses from being served to a different user on
//     the same device, even if an operator misconfigures HTMLPaths to
//     include an authenticated route.
//
//   - ExcludePaths skip the SW entirely (delegate to the network).
//     Use for /api/, admin routes, anything authenticated, anything
//     with mutation side effects.
//
// What this is NOT. Not a load-bearing offline mode — iOS Safari
// evicts SW caches under storage pressure, so a backgrounded tab
// can lose its cache; the SW is a progressive enhancement that
// makes repeat visits faster, not a guarantee that the site works
// disconnected. Not a CDN replacement — Cloudflare/Fastly still
// edge-cache; the SW is the in-browser layer below them.
//
// Pairs with htmx. The HX-Request request-header bypass
// relies on htmx sending that header on every fragment XHR; the
// response helpers (RenderListResponse) additionally set
// Vary: HX-Request so shared caches keep the two variants apart.
// Asset and HTML cache writes are both bound to event.waitUntil
// (#5455, #2688) so a terminated worker cannot drop them.
//
// Pairs with seo (RegisterScript). The page registers the
// SW via a small inline script returned by RegisterScript. Default
// scaffolding emits the registration with enabled:false so the
// consumer opts in by flipping a single boolean — the operational
// tax of running an SW (cache-invalidation flows, kill-switch story)
// is real, and the substrate's job is to make the wiring trivial,
// not to enable it by default.
package sw

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/inxpired/hexago-runtime/view"
)

// Config drives sw.js generation. BuildVersion is the cache-name
// suffix — the caches are named
// `hexago-sw <registration scope> html-<BuildVersion>` and
// `hexago-sw <registration scope> assets-<BuildVersion>`, so changing
// BuildVersion atomically invalidates the previous deploy's caches of the
// same registration when the new SW activates.
//
// HTMLPaths/AssetPaths/ExcludePaths use the same prefix-or-exact
// matching convention as serveassets.CacheControl: a path ending in
// "/" prefix-matches everything beneath it; a path without a trailing
// slash exact-matches only itself.
//
// Scope sets the SW's effective scope — the URL prefix the SW will
// intercept fetches for. Defaults to "/" (whole origin) when empty.
// If the SW is served from a non-root path, the Handler's
// Service-Worker-Allowed header expands the registration scope to
// match Scope (without the header, browsers restrict scope to the
// SW's directory).
type Config struct {
	BuildVersion string
	HTMLPaths    []string
	AssetPaths   []string
	ExcludePaths []string
	Scope        string
}

// swSanitizeJSString strips characters that could break out of a
// single-quoted JavaScript string literal: single-quotes, backticks,
// backslashes, and every ECMAScript LineTerminator. BuildVersion and
// Scope are substituted into the template inside `'...'` literals, so
// these are the breakout bytes. Values that survive the strip are safe
// to embed verbatim.
//
// The ECMAScript grammar defines LineTerminator as <LF> | <CR> |
// <LS> (U+2028) | <PS> (U+2029). Pre-ES2019 engines reject an
// unescaped LS/PS inside a string literal as a syntax error (they
// terminate the line the same as CR/LF), so stripping only CR/LF left
// two line terminators that could still break the generated sw.js.
// All four are stripped here so the emitted `'...'` literal is
// well-formed on every engine (#3248).
func swSanitizeJSString(s string) string {
	return strings.NewReplacer(
		"'", "",
		"`", "",
		"\\", "",
		"\r", "",
		"\n", "",
		"\u2028", "", // LINE SEPARATOR (LS)
		"\u2029", "", // PARAGRAPH SEPARATOR (PS)
	).Replace(s)
}

// swSanitizeHeader strips CR and LF from s to prevent HTTP response
// header injection (CRLF injection) in the Service-Worker-Allowed header.
func swSanitizeHeader(s string) string {
	return strings.NewReplacer("\r", "", "\n", "").Replace(s)
}

// Script returns the sw.js body as bytes. The configured paths and
// build version are baked into the source so the SW does not need
// to fetch its own config at install time.
//
// BuildVersion and Scope are sanitized before substitution to prevent
// JS string breakout (single-quote injection) — both values land inside
// single-quoted JS string literals in the template. The path arrays are
// serialized via json.Marshal, which already produces safe JSON strings.
//
// Returned bytes are []byte (not string) for byte-identity in tests
// — substring + content-equality assertions are how Script's output
// is exercised, mirroring the serveassets minifier test pattern.
func Script(c Config) []byte {
	// json.Marshal(nil) produces "null"; the SW JS iterates these
	// arrays via paths.length / for-of which crashes on null.
	// Ensure nil slices are treated as empty arrays before marshalling.
	htmlPaths := c.HTMLPaths
	if htmlPaths == nil {
		htmlPaths = []string{}
	}
	assetPaths := c.AssetPaths
	if assetPaths == nil {
		assetPaths = []string{}
	}
	excludePaths := c.ExcludePaths
	if excludePaths == nil {
		excludePaths = []string{}
	}
	htmlJSON, _ := json.Marshal(htmlPaths)
	assetJSON, _ := json.Marshal(assetPaths)
	excludeJSON, _ := json.Marshal(excludePaths)
	body := strings.NewReplacer(
		"__BUILD_VERSION__", swSanitizeJSString(c.BuildVersion),
		"__HTML_PATHS__", string(htmlJSON),
		"__ASSET_PATHS__", string(assetJSON),
		"__EXCLUDE_PATHS__", string(excludeJSON),
	).Replace(scriptTemplate)
	return []byte(body)
}

// Handler returns an http.HandlerFunc that serves the generated
// sw.js. Headers set:
//
//   - Content-Type: application/javascript
//   - Cache-Control: no-cache (the SW spec mandates the SW response
//     itself be checked on every page load — `no-cache` ensures the
//     browser revalidates against the server but can use the cached
//     bytes if they're unchanged, which is the right balance between
//     bandwidth and update-promptness)
//   - Service-Worker-Allowed: <Scope> (expands registration scope
//     beyond the SW's own directory; required when serving sw.js
//     from /sw.js but registering for scope "/")
//   - X-Content-Type-Options: nosniff (consistent with ServeMinified
//     and CacheControl in the package family; prevents an intermediate
//     proxy that missets Content-Type from failing SW MIME validation)
//
// Scope is sanitized (CR/LF stripped) before being written into the
// Service-Worker-Allowed header to prevent CRLF injection.
func Handler(c Config) http.HandlerFunc {
	body := Script(c)
	scope := c.Scope
	if scope == "" {
		scope = "/"
	}
	safeScope := swSanitizeHeader(scope)
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Service-Worker-Allowed", safeScope)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(body)
	}
}

// RegisterScript returns an inline <script> head node carrying the
// SW registration snippet. The snippet is feature-gated on
// `'serviceWorker' in navigator` AND `window.isSecureContext` — the
// secure-context check rather than a `https:` protocol check so the
// snippet works on http://localhost (a secure context per the spec)
// while rejecting http://192.168.x (not a secure context, SW
// registration would throw).
//
// scope sets the registration scope option passed to
// navigator.serviceWorker.register(url, {scope: scope}). It must match
// Config.Scope used to build the sw.Handler so the Service-Worker-Allowed
// header and the registration scope agree. Pass an empty string to use the
// default scope "/" (whole origin). Without the scope option the browser
// defaults scope to the SW script's directory, which silently fails for
// sw.js served from a non-root path (#2247).
//
// When enabled is false the helper returns an empty RawHTML node so
// callers can wire `RegisterScript("/sw.js", "/", false)` unconditionally
// in the head builder and toggle the SW via the boolean rather than
// a per-call branch — matches the precedent in seo.SpeculationRulesScript.
func RegisterScript(scriptURL string, scope string, enabled bool) view.Node {
	if !enabled || scriptURL == "" {
		return view.RawHTML{}
	}
	if scope == "" {
		scope = "/"
	}
	// Use json.Marshal (not fmt.Sprintf %q) to produce the JS string literal.
	// json.Marshal escapes "<" as "<" (a Unicode escape), so a scriptURL
	// containing "</script>" becomes "</script>" in the output —
	// the HTML tokenizer's "</script>" pattern never matches, preventing both
	// a renderer error and a script-tag breakout (issue #2047). fmt.Sprintf %q
	// only escapes Go string metacharacters (newlines, double-quotes, etc.);
	// it leaves "</" verbatim, which causes the renderer to reject the node.
	// json.Marshal only errors on types with unsupported kinds (never for
	// strings), so the error is safely ignored here.
	urlJSON, _ := json.Marshal(scriptURL)
	scopeJSON, _ := json.Marshal(scope)
	body := fmt.Sprintf(
		`if(window.isSecureContext&&'serviceWorker' in navigator){navigator.serviceWorker.register(%s,{scope:%s});}`,
		urlJSON, scopeJSON,
	)
	return view.Script{Body: body}
}

// scriptTemplate is the SW source. Placeholders are replaced by
// Script() with the consumer's Config values.
//
// Caching strategy summary (full doc in package comment):
//   - install: skipWaiting so a new SW takes over on the next nav
//   - activate: claim clients + delete this registration's caches that
//     belong to another BuildVersion; no other cache is touched
//   - fetch: GET only, same-origin only; exclude > asset > html >
//     bypass.
//
// Note: the SCOPE constant was removed (#2249) because it was declared
// but never referenced in the fetch handler — dead code that misled
// consumers. The registration scope is carried by RegisterScript's scope
// parameter (#2247) and the Service-Worker-Allowed response header.
const scriptTemplate = `// Generated by hexago runtime/sw — do not edit by hand.
const BUILD_VERSION = '__BUILD_VERSION__';
const HTML_PATHS = __HTML_PATHS__;
const ASSET_PATHS = __ASSET_PATHS__;
const EXCLUDE_PATHS = __EXCLUDE_PATHS__;
// Cache storage is shared by the whole origin. The prefix names the owner of a
// cache; a serialized URL holds no space, so one registration's prefix never
// matches another's.
const CACHE_PREFIX = 'hexago-sw ' + self.registration.scope + ' ';
const HTML_CACHE = CACHE_PREFIX + 'html-' + BUILD_VERSION;
const ASSET_CACHE = CACHE_PREFIX + 'assets-' + BUILD_VERSION;

self.addEventListener('install', () => self.skipWaiting());

self.addEventListener('activate', (event) => {
  event.waitUntil((async () => {
    await self.clients.claim();
    const keys = await caches.keys();
    await Promise.all(keys
      .filter((k) => k.startsWith(CACHE_PREFIX) && k !== HTML_CACHE && k !== ASSET_CACHE)
      .map((k) => caches.delete(k)));
  })());
});

function matchAny(path, prefixes) {
  for (const p of prefixes) {
    if (p === '') continue;
    if (p.endsWith('/')) {
      if (path.startsWith(p)) return true;
    } else if (path === p) {
      return true;
    }
  }
  return false;
}

function cacheControlPrivate(resp) {
  const cc = (resp.headers.get('Cache-Control') || '').toLowerCase();
  return cc.indexOf('private') !== -1 || cc.indexOf('no-store') !== -1;
}

// cacheFirst serves an asset from cache, falling back to the network.
// Returns [responsePromise, bgCachePut] so the fetch handler can bind the
// cache write to event.waitUntil (#5455): a fire-and-forget put lets
// WebKit terminate the worker before the write completes, so assets are
// never cached offline.  Partial (206) and non-200 responses are not
// cached (cache.put rejects 206), and a rejected put is swallowed so it
// cannot surface as an unhandled rejection.
function cacheFirst(req, cacheName) {
  const staged = caches.open(cacheName).then(async (cache) => {
    const cached = await cache.match(req);
    if (cached) return {cache: cache, response: cached, cacheable: null};
    const resp = await fetch(req);
    const cacheable = (resp.status === 200 && !cacheControlPrivate(resp)) ? resp.clone() : null;
    return {cache: cache, response: resp, cacheable: cacheable};
  });
  const responsePromise = staged.then((p) => p.response);
  const bgCachePut = staged.then(async (p) => {
    if (!p.cacheable) return;
    await p.cache.put(req, p.cacheable);
  }).catch(() => {});
  return [responsePromise, bgCachePut];
}

// htmlSWR implements stale-while-revalidate for HTML pages.  Returns a
// two-element array [responsePromise, bgCachePut] so the fetch handler
// can independently call event.respondWith(responsePromise) for the
// immediate response and event.waitUntil(bgCachePut) to keep the SW
// alive until the background cache write completes — without waitUntil
// the UA (notably WebKit/Safari with aggressive SW termination) may
// terminate the worker before cache.put resolves, leaving HTML stale
// until the next successful revalidation (#2688).
//
// Both promises derive from a single coordinated 'plan' chain so a
// cold-cache first visit issues exactly ONE network fetch and caches the
// EXACT response served to the user (#3350).  The earlier design ran two
// independent cachePromise.then() chains that EACH called fetch(req): on
// an empty cache that fired two parallel requests to the same URL, and
// the response returned to the page was never cache.put — only the
// background fetch's response was, so served-vs-cached could diverge if
// server state changed between the two requests.  Now the miss path
// fetches once, serves that response, and caches a clone of the same
// bytes; the warm path serves the cached copy and revalidates with a
// single background fetch.
//
// The revalidation also removes a cached page the server has stopped serving
// (#5922). The page already on screen is the stale copy; the next navigation
// goes to the network.
function htmlSWR(req, cacheName) {
  const cachePromise = caches.open(cacheName);
  const plan = cachePromise.then(async (cache) => {
    const cached = await cache.match(req);
    if (cached) {
      // Warm cache: serve the cached copy for an instant paint and
      // revalidate in the background with one fresh fetch.
      return {cache: cache, response: cached, revalidate: true, cacheable: null};
    }
    // Cold cache: fetch exactly once. Serve the response to the page and
    // cache a clone of the very same bytes — no second request, no
    // served-vs-cached divergence.
    const resp = await fetch(req).catch(() => null);
    if (!resp) {
      return {cache: cache, response: new Response('', {status: 503, statusText: 'Service Unavailable'}), revalidate: false, cacheable: null};
    }
    return {cache: cache, response: resp, revalidate: false, cacheable: resp.clone()};
  });
  const responsePromise = plan.then((p) => p.response);
  const bgCachePut = plan.then(async (p) => {
    // Warm cache revalidates with a fresh fetch; cold cache reuses the
    // clone of the response already served, so the cached bytes are
    // exactly what the user received.
    const resp = p.revalidate ? await fetch(req).catch(() => null) : p.cacheable;
    // No answer or a server error is transient: keep the cached page, also
    // when the error page says no-store.
    if (!resp || resp.status >= 500) return;
    // The server no longer serves this page to this client: it is gone or
    // refused, it redirects (a navigation sees an opaqueredirect with status 0,
    // any other request a followed response), or it may not be cached. Drop
    // every cached variant.
    const refused = resp.status === 401 || resp.status === 403 || resp.status === 404 || resp.status === 410;
    const redirected = resp.type === 'opaqueredirect' || resp.redirected;
    if (refused || redirected || (resp.ok && cacheControlPrivate(resp))) {
      await p.cache.delete(req, {ignoreVary: true});
      return;
    }
    // Only cache full 200s: partial (206) responses make cache.put reject.
    if (resp.status !== 200) return;
    await p.cache.put(req, resp);
  }).catch(() => {});
  return [responsePromise, bgCachePut];
}

self.addEventListener('fetch', (event) => {
  const req = event.request;
  if (req.method !== 'GET') return;
  const url = new URL(req.url);
  if (url.origin !== self.location.origin) return;
  if (matchAny(url.pathname, EXCLUDE_PATHS)) return;
  if (matchAny(url.pathname, ASSET_PATHS)) {
    const [assetResponse, assetCachePut] = cacheFirst(req, ASSET_CACHE);
    event.respondWith(assetResponse);
    event.waitUntil(assetCachePut);
    return;
  }
  if (matchAny(url.pathname, HTML_PATHS)) {
    // htmx fragment requests carry an HX-Request request header; they must
    // never be served from or written to the HTML cache.  Keying the bypass
    // on the REQUEST header (not the response Vary, which full-page
    // responses also set, #5456) leaves full-page navigations cacheable.
    if (req.headers.get('HX-Request') !== null) return;
    const [responsePromise, bgCachePut] = htmlSWR(req, HTML_CACHE);
    event.respondWith(responsePromise);
    event.waitUntil(bgCachePut);
    return;
  }
});
`
