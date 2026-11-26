package middleware

import (
	"cmp"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/inxpired/hexago-runtime/i18n"
)

// LocaleResolverOpts configures [LocaleResolver]. All knobs are
// optional; the zero value resolves Accept-Language only and falls
// back to [i18n.DefaultLocale] (or whatever was passed via
// [i18n.SetDefaultLocale]) when no header is present.
//
// Resolution order is fixed and matches typical web-app expectations:
//
//  0. Locale-switch query parameter (when QueryParam != "") — the
//     user's in-the-act language choice, carried by the switch link
//     the chrome toggle renders. Highest priority: it must beat the
//     cookie it is about to (re)write.
//  1. Cookie (when CookieName != "") — the user's persisted on-site
//     preference, set by the locale switch below (or by the project's
//     own switcher).
//  2. Default (when Default != "" AND it is a member of Supported) —
//     the locale the OPERATOR declared this product opens in. It
//     deliberately outranks Accept-Language: `locales: {default: id}`
//     is a product decision ("this app is Indonesian-first"), not a
//     hint to be overridden by whatever language the visitor's browser
//     happens to advertise. The visitor is never stuck with it — the
//     locale toggle writes the cookie, which outranks Default.
//     Leaving Default empty (the zero value) removes this step
//     entirely, so the historical cookie → header → claim → fallback
//     chain is byte-identical for a project that declares no locales.
//  3. Accept-Language header — the browser-default, lowest-friction
//     signal. Reachable when Default is unset, or when Default names a
//     locale outside Supported (a misconfiguration the resolver
//     refuses to honour rather than serve an untranslated page). The
//     header is read up to 4096 bytes (cut at the last complete entry)
//     and up to 32 entries; the rest is ignored.
//  4. ClaimResolver(r) — escape hatch for projects that store the
//     locale in a JWT claim, session record, or any other request-
//     attached value. Runs after cookie + header so a user who
//     explicitly switches always overrides their stored profile
//     preference.
//  5. Fallback — when nothing matched, the configured Fallback (or the
//     package default).
//
// The resolved [i18n.Locale] is normalized to lowercase before being
// matched against [Supported]. If [Supported] is non-empty, only
// locales in the list are accepted; an unsupported resolution falls
// through to the next strategy. A tag longer than 64 bytes is ignored,
// whichever source it came from.
//
// # In-app locale switch (opt-in)
//
// Setting QueryParam + SetCookie + CookieName activates the in-app
// locale-switch contract: a
// request carrying `?<QueryParam>=<supported-locale>` resolves to that
// locale, persists it via Set-Cookie, and — for GET/HEAD — is answered
// with a 303 See Other to the same URL with the parameter stripped
// (htmx requests get `HX-Refresh: true` instead of the 303; unsafe
// methods set the cookie and continue so a request body is never
// lost). A parameter value outside Supported — or one that fails
// BCP-47 validation (POSIX locales, header-injection attempts) — is
// IGNORED before any header is written, which also makes a redirect
// loop structurally impossible. On this opt-in path the middleware
// additionally appends `Vary: Cookie` / `Vary: Accept-Language` and
// stashes the supported set + per-locale switch hrefs on the request
// context ([i18n.WithSupported] / [i18n.WithSwitchHrefs]) for the
// chrome toggle to read back. With the zero value none of this is
// reachable and the middleware never writes to the response.
type LocaleResolverOpts struct {
	// CookieName is the cookie name the resolver reads (e.g. "lang").
	// Empty disables cookie resolution (and, because a switch choice
	// would have nowhere to persist, the locale-switch write path).
	CookieName string

	// QueryParam is the query-parameter name of the in-app locale
	// switch (e.g. "setlang" — chosen because no generated query
	// param uses it; "q", "page", "new", "drawer", "sort" are the
	// existing set). Empty disables the switch entirely — the zero
	// value keeps the historical resolve-only behavior byte-for-byte.
	QueryParam string

	// SetCookie enables persisting a validated QueryParam choice via
	// Set-Cookie (and the accompanying 303 strip-redirect / Vary
	// emission). Kept as a separate switch so QueryParam alone can be
	// used as a stateless per-URL override without ever writing to
	// the response.
	SetCookie bool

	// CookieMaxAge is the Max-Age (seconds) of the persisted locale
	// cookie. 0 means the default of one year (31536000).
	CookieMaxAge int

	// CookiePath is the Path attribute of the persisted locale
	// cookie. Empty means "/" — on a path-prefix-routed gateway the
	// choice must be visible to every service behind the origin.
	CookiePath string

	// CookieSecure overrides the Secure attribute of the persisted
	// locale cookie. Nil (the default) auto-detects: Secure is set
	// iff the request arrived over TLS (r.TLS != nil) or behind a
	// TLS-terminating proxy (X-Forwarded-Proto: https).
	CookieSecure *bool

	// Default is the locale an un-cookied visit resolves to — the
	// `locales:` DECLARED default (the first entry of the project's
	// `.hexago.yaml` `locales:` list; `locales.default` in a workspace
	// manifest). It is consulted AFTER the cookie and BEFORE
	// Accept-Language, so an operator who declares "this product is
	// Indonesian-first" gets Indonesian for a first-time visitor whose
	// browser advertises `Accept-Language: en-US` — the visitor can
	// still switch, and the switch writes the cookie that outranks
	// this.
	//
	// It is validated against Supported like every other non-terminal
	// strategy: a Default outside Supported is ignored and resolution
	// continues to Accept-Language, so a typo degrades to the previous
	// behavior instead of pinning every request to a locale the
	// project ships no translations for.
	//
	// Empty (the zero value) removes the step entirely: the resolution
	// chain is then byte-identical to the historical cookie →
	// Accept-Language → claim → fallback order. That is the
	// byte-stability contract for a project declaring no `locales:`.
	// It is also the opt-OUT for a project that DOES declare locales
	// but genuinely wants browser negotiation: drop `Default` from the
	// generated `main.go` literal (the `main-locale-resolver-opts`
	// upgrade rule then reads the opts as operator-customized and
	// stands down, leaving the hand-tuned chain alone).
	Default i18n.Locale

	// Supported is the closed set of locales this project ships
	// translations for. Resolutions outside this set are rejected and
	// the resolver continues to the next strategy. Empty allows any
	// locale through (useful for projects that defer locale matching to
	// the translator's own fallback chain).
	Supported []i18n.Locale

	// Fallback is the locale used when no strategy yields a supported
	// locale. Empty defers to the package-level default
	// ([i18n.DefaultLocale] unless overridden via
	// [i18n.SetDefaultLocale]).
	Fallback i18n.Locale

	// ClaimResolver is an optional hook for projects that resolve the
	// locale from a JWT claim, session, or other request-attached
	// value. Runs after Cookie + Accept-Language; returning empty
	// string defers to the Fallback. Nil disables claim-based
	// resolution.
	ClaimResolver func(r *http.Request) i18n.Locale
}

// LocaleResolver returns a stdlib middleware that resolves the
// per-request locale from (switch query param, cookie, declared
// default, Accept-Language, optional claim resolver) and stores it on
// the context via [i18n.WithLocale]. View code downstream reads it via
// [i18n.FromContext] / [i18n.TC].
//
// The declared-default step is what makes `locales: {default: id}` mean
// "this product opens in Indonesian" rather than "Indonesian is what we
// fall back to once the browser has had its say"; it is inert when
// [LocaleResolverOpts.Default] is empty.
//
// With the zero-value opts the middleware never writes to the
// response — failure to resolve a locale is not an error; it falls
// back to opts.Fallback (or the package default). Writing (Set-Cookie
// / 303 / HX-Refresh / Vary) happens ONLY on the opt-in locale-switch
// path: QueryParam + SetCookie + CookieName all set AND the request
// carrying a validated, supported switch parameter. See the
// [LocaleResolverOpts] doc for the full switch contract.
func LocaleResolver(opts LocaleResolverOpts) func(http.Handler) http.Handler {
	supported := normalizeLocaleSet(opts.Supported)
	// Ordered, normalized copy of the declared supported set for the
	// context stash — the toggle renders one control per entry in
	// DECLARED order, which a map cannot preserve.
	orderedSupported := normalizeLocaleList(opts.Supported)
	// The full write path (cookie + redirect + Vary) requires all
	// three: a param to read, permission to persist, and a cookie
	// name to persist under. Anything less degrades to resolve-only.
	switchActive := opts.QueryParam != "" && opts.SetCookie && opts.CookieName != ""

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()

			if opts.QueryParam != "" {
				// Stash the supported set + per-locale switch hrefs for
				// the chrome toggle. Context-only: does not touch the
				// response. The hrefs are computed HERE because the
				// middleware is the only component that has r.URL — a
				// naive relative "?setlang=id" in the view layer would
				// drop the existing filter/page/sort params.
				ctx = i18n.WithSupported(ctx, orderedSupported)
				ctx = i18n.WithSwitchHrefs(ctx, switchHrefs(r.URL, opts.QueryParam, orderedSupported))
			}
			if switchActive {
				// Shared caches must key on the signals that can change
				// the response language. Opt-in path only — the
				// zero-value contract stays byte-identical.
				w.Header().Add("Vary", "Cookie")
				w.Header().Add("Vary", "Accept-Language")
			}

			// 0. Locale-switch query parameter. Validated (BCP-47 +
			//    Supported) BEFORE any header write: a hostile value
			//    (POSIX locale, CR/LF/";" injection, unsupported tag)
			//    is ignored and resolution falls through to the
			//    historical chain — no cookie, no redirect, no loop.
			var loc i18n.Locale
			fromParam := false
			if opts.QueryParam != "" {
				if raw := r.URL.Query().Get(opts.QueryParam); raw != "" {
					if l, ok := acceptLocale(i18n.Locale(raw), supported); ok {
						loc, fromParam = l, true
					}
				}
			}
			if !fromParam {
				loc = resolveLocale(r, opts, supported)
			}
			ctx = i18n.WithLocale(ctx, loc)

			if fromParam && switchActive {
				writeLocaleCookie(w, r, opts, loc)
				if r.Method == http.MethodGet || r.Method == http.MethodHead {
					if r.Header.Get("HX-Request") == "true" {
						// htmx-initiated request: a 303 would swap the
						// redirect target into the htmx target fragment.
						// HX-Refresh makes the client do a full page
						// reload instead (the cookie is already set, so
						// the reload renders in the new locale).
						w.Header().Set("HX-Refresh", "true")
						w.WriteHeader(http.StatusOK)
						return
					}
					// 303 See Other to the same URL with ONLY the switch
					// param removed — filters, page, sort survive. The
					// target is same-origin by construction (path +
					// query, no scheme/host), and safeRedirectPath
					// collapses the protocol-relative "//host/…" shape.
					//nolint:gosec // G710: target is r.URL's own path+query with the switch param excised — no scheme/host can enter, and safeRedirectPath neutralizes the scheme-relative form (regression-tested in locale_switch_test.go).
					http.Redirect(w, r, stripSwitchParam(r.URL, opts.QueryParam), http.StatusSeeOther)
					return
				}
				// Unsafe method (POST/PUT/...): never lose a request
				// body to a redirect — the cookie is set and the
				// request proceeds in the new locale.
			}

			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// writeLocaleCookie persists a validated locale-switch choice.
// Attributes per the switch contract: Path=/ (visible to every
// service behind a path-prefix gateway), Max-Age one year,
// SameSite=Lax (a top-level GET navigation from an external link
// still carries it), HttpOnly (no JS needs to read it —
// document.documentElement.lang is the JS-side locale signal), and
// Secure iff the request is TLS-terminated here or upstream.
func writeLocaleCookie(w http.ResponseWriter, r *http.Request, opts LocaleResolverOpts, loc i18n.Locale) {
	path := opts.CookiePath
	if path == "" {
		path = "/"
	}
	maxAge := opts.CookieMaxAge
	if maxAge == 0 {
		maxAge = 31536000 // one year
	}
	secure := requestIsTLS(r)
	if opts.CookieSecure != nil {
		secure = *opts.CookieSecure
	}
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: HttpOnly=true and SameSite=Lax are set below; Secure deliberately tracks the request scheme (TLS / X-Forwarded-Proto, CookieSecure override) so plain-HTTP dev setups still persist the choice — same pattern as the CSRF cookie in runtime/htmx
		Name:     opts.CookieName,
		Value:    string(loc),
		Path:     path,
		MaxAge:   maxAge,
		SameSite: http.SameSiteLaxMode,
		HttpOnly: true,
		Secure:   secure,
	})
}

// requestIsTLS reports whether the request arrived over TLS, either
// directly (r.TLS) or behind a TLS-terminating proxy announcing
// X-Forwarded-Proto: https. Only the first comma-separated token is
// consulted (proxy chains append).
func requestIsTLS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	proto := r.Header.Get("X-Forwarded-Proto")
	if i := strings.IndexByte(proto, ','); i >= 0 {
		proto = proto[:i]
	}
	return strings.EqualFold(strings.TrimSpace(proto), "https")
}

// switchHrefs builds one switch href per supported locale from the
// current request URL: existing query params preserved in their
// original order, any existing switch param replaced (not appended),
// and the switch param for the target locale appended last.
func switchHrefs(u *url.URL, param string, supported []i18n.Locale) map[i18n.Locale]string {
	if len(supported) == 0 {
		return nil
	}
	path := safeRedirectPath(u)
	base := removeQueryParam(u.RawQuery, param)
	out := make(map[i18n.Locale]string, len(supported))
	for _, loc := range supported {
		q := base
		if q != "" {
			q += "&"
		}
		q += url.QueryEscape(param) + "=" + url.QueryEscape(string(loc))
		out[loc] = path + "?" + q
	}
	return out
}

// stripSwitchParam returns the redirect target for a validated switch
// request: the current path + query with every occurrence of the
// switch param removed, other params byte-preserved in order.
func stripSwitchParam(u *url.URL, param string) string {
	path := safeRedirectPath(u)
	if q := removeQueryParam(u.RawQuery, param); q != "" {
		return path + "?" + q
	}
	return path
}

// safeRedirectPath returns the request's escaped path, hardened
// against the protocol-relative open-redirect shape: a raw request
// path of "//evil.example/x" would otherwise surface in Location as a
// scheme-relative URL. Collapsing the leading slashes keeps the
// redirect same-origin (the odd path 404s harmlessly instead).
func safeRedirectPath(u *url.URL) string {
	p := u.EscapedPath()
	if strings.HasPrefix(p, "//") {
		p = "/" + strings.TrimLeft(p, "/")
	}
	if p == "" {
		p = "/"
	}
	return p
}

// removeQueryParam removes every pair whose key equals param from a
// raw query string, preserving the remaining pairs byte-for-byte in
// their original order (url.Values.Encode would re-sort and
// re-encode, breaking the "same URL minus the param" contract).
func removeQueryParam(rawQuery, param string) string {
	if rawQuery == "" {
		return ""
	}
	parts := strings.Split(rawQuery, "&")
	kept := parts[:0]
	for _, part := range parts {
		key, _, _ := strings.Cut(part, "=")
		// Match both the literal and the percent-decoded key so an
		// encoded "set%6Cang=..." cannot smuggle the param past the
		// strip (Query() decodes when reading; the strip must agree).
		if key == param {
			continue
		}
		if dec, err := url.QueryUnescape(key); err == nil && dec == param {
			continue
		}
		kept = append(kept, part)
	}
	return strings.Join(kept, "&")
}

// normalizeLocaleList is the order-preserving sibling of
// normalizeLocaleSet: lowercases + trims each declared locale,
// dropping empties and duplicates, keeping declared order (the chrome
// toggle renders its controls in this order).
func normalizeLocaleList(in []i18n.Locale) []i18n.Locale {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[i18n.Locale]struct{}, len(in))
	out := make([]i18n.Locale, 0, len(in))
	for _, l := range in {
		l = i18n.Locale(strings.ToLower(strings.TrimSpace(string(l))))
		if l == "" {
			continue
		}
		if _, dup := seen[l]; dup {
			continue
		}
		seen[l] = struct{}{}
		out = append(out, l)
	}
	return out
}

func resolveLocale(r *http.Request, opts LocaleResolverOpts, supported map[i18n.Locale]struct{}) i18n.Locale {
	// 1. Cookie.
	if opts.CookieName != "" {
		if c, err := r.Cookie(opts.CookieName); err == nil {
			if loc, ok := acceptLocale(i18n.Locale(c.Value), supported); ok {
				return loc
			}
		}
	}

	// 2. Declared default — the operator's product decision about what
	//    language this app OPENS in, outranking the browser's advertised
	//    preference. Filtered through acceptLocale like every other
	//    non-terminal strategy, so a Default outside Supported (or a
	//    non-BCP-47 value) falls through to Accept-Language instead of
	//    pinning every request to an untranslated locale.
	//
	//    Empty Default ⇒ this step does not exist ⇒ the chain below is
	//    exactly the historical one. That equivalence is the
	//    byte-stability contract for non-declaring projects and is
	//    asserted directly in locale_test.go.
	if opts.Default != "" {
		if loc, ok := acceptLocale(opts.Default, supported); ok {
			return loc
		}
	}

	// 3. Accept-Language header.
	if h := r.Header.Get("Accept-Language"); h != "" {
		for _, tag := range parseAcceptLanguage(h) {
			if loc, ok := acceptLocale(tag, supported); ok {
				return loc
			}
		}
	}

	// 4. Claim resolver (e.g. JWT locale claim, session preference).
	if opts.ClaimResolver != nil {
		if v := opts.ClaimResolver(r); v != "" {
			if loc, ok := acceptLocale(v, supported); ok {
				return loc
			}
		}
	}

	// 5. Fallback. Empty Fallback defers to FromContext's default
	//    behavior, but we want WithLocale to actually carry a value so
	//    downstream FromContext calls return the same value the
	//    middleware decided on (not whatever SetDefaultLocale was at
	//    request time vs. resolution time).
	//
	//    Normalize to lowercase+trim so the Fallback obeys the same
	//    all-locales-lowercased contract as every other resolution path;
	//    a configured "en-US" fallback must not arrive at translators as
	//    "en-US" when every other locale is "en-us". The Fallback is ALSO
	//    validated for BCP-47 grammar: a mis-configured POSIX-style value
	//    ("en_US.UTF-8") is the operator's terminal answer but must not
	//    propagate unvalidated to <html lang> — a malformed Fallback is
	//    ignored and resolution falls through to the package default.
	if opts.Fallback != "" {
		if fb, ok := normalizeTerminalLocale(opts.Fallback); ok {
			return fb
		}
	}
	// Resolve the current default eagerly so the value stored on the
	// context is stable for the duration of the request even if
	// SetDefaultLocale is called concurrently. The process default is
	// subject to the same normalize+validate contract: a mis-configured
	// POSIX default must not reach <html lang> either. When even the
	// default is malformed, return the guaranteed-valid package constant
	// [i18n.DefaultLocale] — never "" (which WithLocale treats as a no-op,
	// re-leaking the invalid process default back through FromContext).
	if def, ok := normalizeTerminalLocale(i18n.CurrentDefault()); ok {
		return def
	}
	return i18n.DefaultLocale
}

// normalizeTerminalLocale lowercases + trims a terminal locale (the
// configured Fallback or the process-wide default) and reports whether it
// is a syntactically valid BCP-47 tag. Terminal locales are the
// operator's explicit "nothing matched" answer, so — unlike the cookie /
// Accept-Language / claim strategies — they bypass the Supported filter;
// they must still obey BCP-47 grammar ([isBCP47Tag]) so a POSIX-style
// value such as "en_US.UTF-8" never reaches <html lang> unvalidated.
func normalizeTerminalLocale(loc i18n.Locale) (i18n.Locale, bool) {
	n := i18n.Locale(strings.ToLower(strings.TrimSpace(string(loc))))
	if !isBCP47Tag(string(n)) {
		return "", false
	}
	return n, true
}

func normalizeLocaleSet(in []i18n.Locale) map[i18n.Locale]struct{} {
	if len(in) == 0 {
		return nil
	}
	out := make(map[i18n.Locale]struct{}, len(in))
	for _, l := range in {
		l = i18n.Locale(strings.ToLower(strings.TrimSpace(string(l))))
		if l == "" {
			continue
		}
		out[l] = struct{}{}
	}
	return out
}

// isBCP47Tag reports whether s looks like a syntactically valid BCP-47
// language tag after lowercasing. BCP-47 (RFC 5646) permits only ASCII
// letters, digits, and hyphens; subtags are hyphen-separated. POSIX
// locales ("en_US.UTF-8") use underscores and dots that are NOT part of
// BCP-47 grammar and must be rejected so they never reach <html lang>.
// A tag longer than maxLocaleTagBytes is rejected too: the value can come
// from the client and is echoed into the page and the locale cookie.
func isBCP47Tag(s string) bool {
	if s == "" || len(s) > maxLocaleTagBytes {
		return false
	}
	for _, ch := range s {
		ok := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-'
		if !ok {
			return false
		}
	}
	return true
}

// acceptLocale lowercases the candidate, validates BCP-47 grammar, and
// checks it against the supported set. When the supported set is nil
// (unrestricted), the lowercased candidate passes through. Returns
// ok=false when the candidate is empty after trimming, is longer than
// maxLocaleTagBytes, or contains non-BCP-47 characters (e.g. POSIX locales
// like "en_US.UTF-8").
func acceptLocale(candidate i18n.Locale, supported map[i18n.Locale]struct{}) (i18n.Locale, bool) {
	c := i18n.Locale(strings.ToLower(strings.TrimSpace(string(candidate))))
	if c == "" {
		return "", false
	}
	// Reject tags that do not conform to BCP-47 grammar. This guards
	// open-mode (Supported==nil) where malformed POSIX-style values such
	// as "en_US.UTF-8" would otherwise propagate to <html lang>.
	if !isBCP47Tag(string(c)) {
		return "", false
	}
	if supported == nil {
		return c, true
	}
	if _, ok := supported[c]; ok {
		return c, true
	}
	// Try the language-only prefix ("id-ID" → "id"). Common case for
	// Accept-Language headers that send a region-specific tag when the
	// project only ships generic-language translations.
	if i := strings.IndexByte(string(c), '-'); i > 0 {
		base := c[:i]
		if _, ok := supported[base]; ok {
			return base, true
		}
	}
	return "", false
}

// Limits on the Accept-Language header, far above what browsers send.
const (
	maxAcceptLanguageBytes = 4096
	maxAcceptLanguageTags  = 32
)

// maxLocaleTagBytes caps one language tag from any source. RFC 5646 section
// 4.4.1 asks a limited buffer to hold at least 35 characters; browsers send
// far shorter tags.
const maxLocaleTagBytes = 64

// parseAcceptLanguage parses a (simplified) RFC 7231 Accept-Language
// header into an ordered list of locales sorted by descending q-value.
// Tags without an explicit q default to 1.0; malformed q-values are
// treated as 0 (and effectively dropped at the bottom of the list).
//
// Wildcards ("*") are skipped — the caller will fall through to the
// next strategy if no concrete tag matches the supported set.
//
// The header is client-controlled and reaches this function before any
// authentication, so the work is bounded: only the first
// maxAcceptLanguageBytes bytes are read (cut back to the last complete
// comma-separated entry, so a truncated tag is never returned; a header
// with no comma inside that limit yields nothing), and only the first
// maxAcceptLanguageTags entries — empty and "*" entries included — are
// examined. Later entries are ignored whatever their q-value.
func parseAcceptLanguage(h string) []i18n.Locale {
	if len(h) > maxAcceptLanguageBytes {
		// The byte at index maxAcceptLanguageBytes may be the comma that
		// ends an entry lying wholly inside the limit.
		cut := strings.LastIndexByte(h[:maxAcceptLanguageBytes+1], ',')
		if cut < 0 {
			return nil
		}
		h = h[:cut]
	}

	type weighted struct {
		tag i18n.Locale
		q   float64
	}
	var out []weighted

	examined := 0
	for part := range strings.SplitSeq(h, ",") {
		if examined == maxAcceptLanguageTags {
			break
		}
		examined++
		part = strings.TrimSpace(part)
		if part == "" || part == "*" {
			continue
		}
		tag := part
		q := 1.0
		if before, params, ok := strings.Cut(part, ";"); ok {
			tag = strings.TrimSpace(before)
			// Loop over all ';'-separated parameters to find q= regardless of
			// position. RFC 7231 places q first, but real proxies/browsers may
			// emit non-q parameters before q (e.g. "en;ext=foo;q=0.5").
			for param := range strings.SplitSeq(params, ";") {
				if key, val, ok := strings.Cut(param, "="); ok {
					key = strings.TrimSpace(key)
					val = strings.TrimSpace(val)
					if strings.EqualFold(key, "q") {
						q = parseQ(val)
						break
					}
				}
			}
		}
		if tag == "" || tag == "*" {
			continue
		}
		out = append(out, weighted{tag: i18n.Locale(tag), q: q})
	}

	// Descending q; equal q keeps header order.
	slices.SortStableFunc(out, func(a, b weighted) int { return cmp.Compare(b.q, a.q) })

	res := make([]i18n.Locale, 0, len(out))
	for _, w := range out {
		if w.q <= 0 {
			continue
		}
		res = append(res, w.tag)
	}
	return res
}

func parseQ(s string) float64 {
	// q-values in Accept-Language are in [0, 1] with at most three
	// fractional digits (RFC 7231 §5.3.1). Hand-parse to avoid
	// importing strconv only for one call site and to match the
	// constrained grammar exactly.
	if s == "" {
		return 0
	}
	neg := false
	if s[0] == '-' {
		neg = true
		s = s[1:]
	}
	var whole int
	i := 0
	for ; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			break
		}
		whole = whole*10 + int(c-'0')
		// Overflow guard: q is in [0,1]; any whole-part > 1 is invalid.
		// Detect early to avoid int overflow on crafted long digit strings.
		if whole > 1 {
			return 0
		}
	}
	frac := 0.0
	if i < len(s) && s[i] == '.' {
		i++
		denom := 1.0
		for ; i < len(s); i++ {
			c := s[i]
			if c < '0' || c > '9' {
				break
			}
			denom *= 10
			frac += float64(c-'0') / denom
		}
	}
	v := float64(whole) + frac
	if neg {
		v = -v
	}
	if v < 0 || v > 1 {
		return 0
	}
	return v
}
