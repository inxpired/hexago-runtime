package middleware

// locale_default_precedence_test.go — the D2 teeth.
//
// The declared default used to be wired ONLY to LocaleResolverOpts.Fallback,
// the last rung of the chain, so a project declaring `locales: {default: id}`
// still served English to any browser sending `Accept-Language: en-US`. The
// docs promised "the locale a first, un-cookied visit resolves to"; the code
// delivered "the locale we use once the browser has had its say".
//
// The contract these teeth pin:
//
//	setlang param > cookie > Default > Accept-Language > ClaimResolver > Fallback
//
// with the whole `Default` rung disappearing when Default is empty, so a
// project that declares no `locales:` keeps today's exact behavior.

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/inxpired/hexago-runtime/i18n"
)

// resolveWith runs the middleware over a request built from the given cookie
// and Accept-Language header and returns the locale it stamped on the context.
func resolveWith(t *testing.T, opts LocaleResolverOpts, cookie, acceptLang string) i18n.Locale {
	t.Helper()
	var got i18n.Locale
	h := LocaleResolver(opts)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = i18n.FromContext(r.Context())
	}))
	req := httptest.NewRequest(http.MethodGet, "/invoices", nil)
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: "lang", Value: cookie})
	}
	if acceptLang != "" {
		req.Header.Set("Accept-Language", acceptLang)
	}
	h.ServeHTTP(httptest.NewRecorder(), req)
	return got
}

// TestLocaleResolver_DeclaredDefaultPrecedence is the D2 table: every
// combination of (cookie, Accept-Language, declared default) that distinguishes
// the old chain from the new one.
//
// The `id`-declared rows are the motivating case — an Indonesian-first
// product must open in Indonesian for a first-time visitor on an English
// browser, and must still honour that visitor's explicit switch (the cookie).
func TestLocaleResolver_DeclaredDefaultPrecedence(t *testing.T) {
	supported := []i18n.Locale{"id", "en"}
	cases := []struct {
		name       string
		declared   i18n.Locale // LocaleResolverOpts.Default
		fallback   i18n.Locale
		cookie     string
		acceptLang string
		want       i18n.Locale
		why        string
	}{
		{
			name: "declared id beats en Accept-Language", declared: "id", fallback: "id",
			acceptLang: "en-US,en;q=0.9", want: "id",
			why: "THE defect: the operator declared an Indonesian-first product; the browser's advertised language must not override that on a first visit",
		},
		{
			name: "cookie beats declared default", declared: "id", fallback: "id",
			cookie: "en", acceptLang: "id-ID", want: "en",
			why: "the visitor switched languages in-app; their explicit choice outranks the operator's opening default",
		},
		{
			name: "declared id with no Accept-Language at all", declared: "id", fallback: "id",
			want: "id",
			why:  "un-cookied, header-less visit resolves to the declared default",
		},
		{
			name: "declared en serves English to an Indonesian browser", declared: "en", fallback: "en",
			acceptLang: "id-ID,id;q=0.9", want: "en",
			why: "symmetry — the rule is 'declared default wins', not 'Indonesian wins'",
		},
		{
			name: "no declared default falls through to Accept-Language", declared: "", fallback: "id",
			acceptLang: "en-US,en;q=0.9", want: "en",
			why: "empty Default removes the rung entirely: this is the historical chain, byte-for-byte",
		},
		{
			name: "no declared default, no header, lands on Fallback", declared: "", fallback: "id",
			want: "id",
			why:  "Fallback stays the terminal answer when nothing else resolves",
		},
		{
			name: "declared default outside Supported degrades to Accept-Language", declared: "fr", fallback: "id",
			acceptLang: "en-US", want: "en",
			why: "a misconfigured Default must not pin every request to a locale the project ships no translations for",
		},
		{
			name: "declared default outside Supported, no header, lands on Fallback", declared: "fr", fallback: "id",
			want: "id",
			why:  "the unsupported Default is skipped, not promoted past the rest of the chain",
		},
		{
			name: "malformed POSIX default is ignored", declared: "id_ID.UTF-8", fallback: "en",
			acceptLang: "id-ID", want: "id",
			why: "a non-BCP-47 Default never reaches <html lang>; resolution continues",
		},
		{
			name: "region-qualified declared default matches its base language", declared: "id-ID", fallback: "en",
			acceptLang: "en-US", want: "id",
			why: "Supported carries the generic tag, so a region-qualified declaration resolves through the prefix match",
		},
		{
			name: "cookie outside Supported does not shadow the declared default", declared: "id", fallback: "id",
			cookie: "de", acceptLang: "en-US", want: "id",
			why: "a stale/hostile cookie is rejected by the Supported filter, and the NEXT rung is now the declared default",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := LocaleResolverOpts{
				CookieName: "lang",
				Supported:  supported,
				Default:    tc.declared,
				Fallback:   tc.fallback,
			}
			if got := resolveWith(t, opts, tc.cookie, tc.acceptLang); got != tc.want {
				t.Errorf("locale = %q, want %q\ncookie=%q accept-language=%q declared-default=%q fallback=%q\nwhy: %s",
					got, tc.want, tc.cookie, tc.acceptLang, tc.declared, tc.fallback, tc.why)
			}
		})
	}
}

// TestLocaleResolver_EmptyDefaultIsTheHistoricalChain is the byte-stability
// companion: for every input in the table above, an opts value with Default
// unset must resolve EXACTLY as the same opts did before the rung existed. The
// pre-rung behavior is reconstructed here from its definition (cookie →
// Accept-Language → claim → fallback) rather than trusted, so this is a genuine
// equivalence check and not a restatement of the implementation.
func TestLocaleResolver_EmptyDefaultIsTheHistoricalChain(t *testing.T) {
	supported := []i18n.Locale{"id", "en"}
	claimed := i18n.Locale("")
	opts := LocaleResolverOpts{
		CookieName: "lang",
		Supported:  supported,
		Fallback:   "id",
		ClaimResolver: func(*http.Request) i18n.Locale {
			return claimed
		},
	}
	inputs := []struct{ cookie, acceptLang string }{
		{"", ""},
		{"", "en-US,en;q=0.9"},
		{"", "id-ID"},
		{"en", "id-ID"},
		{"id", "en-US"},
		{"de", "en-US"},
		{"", "*"},
		{"", "xx"},
	}
	for _, claim := range []i18n.Locale{"", "en"} {
		claimed = claim
		for _, in := range inputs {
			got := resolveWith(t, opts, in.cookie, in.acceptLang)
			want := historicalResolve(in.cookie, in.acceptLang, claim, supported, "id")
			if got != want {
				t.Errorf("cookie=%q accept=%q claim=%q: got %q, want %q (historical chain)",
					in.cookie, in.acceptLang, claim, got, want)
			}
		}
	}
}

// historicalResolve is an independent restatement of the PRE-Default chain:
// cookie → Accept-Language → claim → fallback, each filtered by the supported
// set. It exists so the equivalence test above compares the implementation
// against a specification rather than against itself.
func historicalResolve(cookie, acceptLang string, claim i18n.Locale, supported []i18n.Locale, fallback i18n.Locale) i18n.Locale {
	set := normalizeLocaleSet(supported)
	if cookie != "" {
		if loc, ok := acceptLocale(i18n.Locale(cookie), set); ok {
			return loc
		}
	}
	if acceptLang != "" {
		for _, tag := range parseAcceptLanguage(acceptLang) {
			if loc, ok := acceptLocale(tag, set); ok {
				return loc
			}
		}
	}
	if claim != "" {
		if loc, ok := acceptLocale(claim, set); ok {
			return loc
		}
	}
	return fallback
}

// TestLocaleResolver_SwitchParamStillOutranksDeclaredDefault pins that the new
// rung slotted in BELOW the in-app switch: a `?setlang=` choice must still win,
// or the toggle would be inert on a project with a declared default (clicking
// EN would 303 back and re-resolve to the default forever).
func TestLocaleResolver_SwitchParamStillOutranksDeclaredDefault(t *testing.T) {
	var got i18n.Locale
	opts := LocaleResolverOpts{
		CookieName: "lang",
		QueryParam: "setlang",
		SetCookie:  true,
		Supported:  []i18n.Locale{"id", "en"},
		Default:    "id",
		Fallback:   "id",
	}
	h := LocaleResolver(opts)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = i18n.FromContext(r.Context())
	}))
	// POST so the middleware sets the cookie and CONTINUES to the handler
	// (a GET would 303 before the handler could observe the locale).
	req := httptest.NewRequest(http.MethodPost, "/invoices?setlang=en", nil)
	req.Header.Set("Accept-Language", "id-ID")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if got != "en" {
		t.Errorf("switch param must outrank the declared default: got %q, want %q", got, "en")
	}
	var persisted string
	for _, c := range rec.Result().Cookies() {
		if c.Name == "lang" {
			persisted = c.Value
		}
	}
	if persisted != "en" {
		t.Errorf("switch must persist the choice so the NEXT request outranks the declared default; cookie = %q", persisted)
	}
}
