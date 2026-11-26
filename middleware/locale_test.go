package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/inxpired/hexago-runtime/i18n"
)

// captureHandler records the locale present on the request context at
// the moment the wrapped handler runs. Tests inspect *got after
// ServeHTTP returns.
func captureHandler() (http.Handler, *i18n.Locale) {
	var got i18n.Locale
	h := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = i18n.FromContext(r.Context())
	})
	return h, &got
}

func TestLocaleResolver_FallbackWhenNothingSet(t *testing.T) {
	h, got := captureHandler()
	// Fallback is normalized to lowercase, matching the all-locales-lowercased
	// contract that every other resolution path (cookie / Accept-Language /
	// claim) already honors. Pre-#2026-fix this test expected "id-ID" verbatim,
	// masking the normalization gap.
	mw := LocaleResolver(LocaleResolverOpts{Fallback: "id-ID"})
	mw(h).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if *got != "id-id" {
		t.Errorf("locale = %q, want id-id (fallback must be lowercased)", *got)
	}
}

func TestLocaleResolver_FallbackEmptyUsesPackageDefault(t *testing.T) {
	prev := i18n.CurrentDefault()
	i18n.SetDefaultLocale("fr")
	t.Cleanup(func() { i18n.SetDefaultLocale(prev) })

	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{})
	mw(h).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if *got != "fr" {
		t.Errorf("locale = %q, want fr", *got)
	}
}

func TestLocaleResolver_AcceptLanguageHeader(t *testing.T) {
	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{Fallback: "en"})
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Accept-Language", "id-ID,en;q=0.8")
	mw(h).ServeHTTP(httptest.NewRecorder(), req)
	if *got != "id-id" {
		t.Errorf("locale = %q, want id-id (lowercased)", *got)
	}
}

func TestLocaleResolver_AcceptLanguageQValueOrdering(t *testing.T) {
	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{Fallback: "en"})
	req := httptest.NewRequest("GET", "/", nil)
	// Lower q on the first listed tag — resolver must pick the higher-q
	// "fr" even though it appears second.
	req.Header.Set("Accept-Language", "de;q=0.3, fr;q=0.9, en;q=0.5")
	mw(h).ServeHTTP(httptest.NewRecorder(), req)
	if *got != "fr" {
		t.Errorf("locale = %q, want fr (highest q)", *got)
	}
}

func TestLocaleResolver_CookieBeatsHeader(t *testing.T) {
	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{
		CookieName: "lang",
		Fallback:   "en",
	})
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Accept-Language", "fr")
	req.AddCookie(&http.Cookie{Name: "lang", Value: "id-ID"})
	mw(h).ServeHTTP(httptest.NewRecorder(), req)
	if *got != "id-id" {
		t.Errorf("locale = %q, want id-id (cookie wins)", *got)
	}
}

func TestLocaleResolver_SupportedFiltersUnsupported(t *testing.T) {
	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{
		Supported: []i18n.Locale{"en", "id"},
		Fallback:  "en",
	})
	req := httptest.NewRequest("GET", "/", nil)
	// "fr" is not in Supported → falls back.
	req.Header.Set("Accept-Language", "fr")
	mw(h).ServeHTTP(httptest.NewRecorder(), req)
	if *got != "en" {
		t.Errorf("locale = %q, want en (unsupported fr)", *got)
	}
}

func TestLocaleResolver_SupportedAcceptsLanguagePrefix(t *testing.T) {
	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{
		Supported: []i18n.Locale{"en", "id"},
		Fallback:  "en",
	})
	req := httptest.NewRequest("GET", "/", nil)
	// "id-ID" not in supported but its language prefix "id" is.
	req.Header.Set("Accept-Language", "id-ID")
	mw(h).ServeHTTP(httptest.NewRecorder(), req)
	if *got != "id" {
		t.Errorf("locale = %q, want id (prefix match)", *got)
	}
}

func TestLocaleResolver_ClaimRunsLast(t *testing.T) {
	h, got := captureHandler()
	called := false
	mw := LocaleResolver(LocaleResolverOpts{
		CookieName: "lang",
		Fallback:   "en",
		ClaimResolver: func(_ *http.Request) i18n.Locale {
			called = true
			return "fr"
		},
	})
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: "lang", Value: "id"})
	mw(h).ServeHTTP(httptest.NewRecorder(), req)
	if *got != "id" {
		t.Errorf("locale = %q, want id (cookie still wins over claim)", *got)
	}
	if called {
		t.Errorf("ClaimResolver should NOT have been called when cookie matched")
	}
}

func TestLocaleResolver_ClaimUsedWhenOthersAbsent(t *testing.T) {
	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{
		Fallback: "en",
		ClaimResolver: func(_ *http.Request) i18n.Locale {
			return "id-ID"
		},
	})
	req := httptest.NewRequest("GET", "/", nil)
	mw(h).ServeHTTP(httptest.NewRecorder(), req)
	if *got != "id-id" {
		t.Errorf("locale = %q, want id-id (from claim)", *got)
	}
}

func TestLocaleResolver_ClaimEmptyFallsThrough(t *testing.T) {
	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{
		Fallback:      "en",
		ClaimResolver: func(_ *http.Request) i18n.Locale { return "" },
	})
	mw(h).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if *got != "en" {
		t.Errorf("locale = %q, want en (fallback)", *got)
	}
}

func TestLocaleResolver_AcceptLanguageWildcardSkipped(t *testing.T) {
	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{Fallback: "en"})
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Accept-Language", "*")
	mw(h).ServeHTTP(httptest.NewRecorder(), req)
	if *got != "en" {
		t.Errorf("locale = %q, want en (wildcard skipped)", *got)
	}
}

func TestLocaleResolver_AcceptLanguageMalformedQTreatedAsZero(t *testing.T) {
	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{Fallback: "en"})
	req := httptest.NewRequest("GET", "/", nil)
	// Bad q-value drops the tag (q=0); fr survives at q=0.5.
	req.Header.Set("Accept-Language", "de;q=garbage, fr;q=0.5")
	mw(h).ServeHTTP(httptest.NewRecorder(), req)
	if *got != "fr" {
		t.Errorf("locale = %q, want fr (de dropped on bad q)", *got)
	}
}

func TestLocaleResolver_NoSupportedAllowsAnything(t *testing.T) {
	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{Fallback: "en"})
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Accept-Language", "xx-YY")
	mw(h).ServeHTTP(httptest.NewRecorder(), req)
	if *got != "xx-yy" {
		t.Errorf("locale = %q, want xx-yy (no Supported filter)", *got)
	}
}

func TestLocaleResolver_CookieEmptyValueIgnored(t *testing.T) {
	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{
		CookieName: "lang",
		Fallback:   "en",
	})
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: "lang", Value: ""})
	req.Header.Set("Accept-Language", "fr")
	mw(h).ServeHTTP(httptest.NewRecorder(), req)
	if *got != "fr" {
		t.Errorf("locale = %q, want fr (empty cookie should fall through)", *got)
	}
}

func TestLocaleResolver_NoCookieNameSkipsCookieStrategy(t *testing.T) {
	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{Fallback: "en"})
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: "lang", Value: "id"})
	req.Header.Set("Accept-Language", "fr")
	mw(h).ServeHTTP(httptest.NewRecorder(), req)
	if *got != "fr" {
		t.Errorf("locale = %q, want fr (cookie strategy disabled)", *got)
	}
}

// TestLocaleResolver_PosixLocaleRejectedInOpenMode pins #2839:
// A POSIX-style locale (en_US.UTF-8) in the Accept-Language header must
// NOT reach <html lang> as "en_us.utf-8". In open-mode (Supported empty),
// the BCP-47 grammar check must reject it and the resolver falls back.
func TestLocaleResolver_PosixLocaleRejectedInOpenMode(t *testing.T) {
	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{Fallback: "en"})
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Accept-Language", "en_US.UTF-8")
	mw(h).ServeHTTP(httptest.NewRecorder(), req)
	if *got != "en" {
		t.Errorf("locale = %q, want en (POSIX locale must be rejected, not stored as en_us.utf-8)", *got)
	}
}

// TestLocaleResolver_PosixLocaleInCookieRejected pins #2839:
// Same rejection applies when the POSIX locale arrives via cookie.
func TestLocaleResolver_PosixLocaleInCookieRejected(t *testing.T) {
	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{
		CookieName: "lang",
		Fallback:   "en",
	})
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: "lang", Value: "en_US.UTF-8"})
	mw(h).ServeHTTP(httptest.NewRecorder(), req)
	if *got != "en" {
		t.Errorf("locale = %q, want en (POSIX locale in cookie must be rejected)", *got)
	}
}

// TestLocaleResolver_PosixFallbackRejected pins #3324:
// A mis-configured POSIX-style Fallback ("en_US.UTF-8") must NOT reach
// <html lang> as "en_us.utf-8". Because the Fallback fails BCP-47
// validation, the resolver ignores it and falls through to the (valid)
// process default instead of propagating the malformed value.
func TestLocaleResolver_PosixFallbackRejected(t *testing.T) {
	prev := i18n.CurrentDefault()
	i18n.SetDefaultLocale("de")
	t.Cleanup(func() { i18n.SetDefaultLocale(prev) })

	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{Fallback: "en_US.UTF-8"})
	mw(h).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if *got != "de" {
		t.Errorf("locale = %q, want de (POSIX fallback rejected → falls through to valid default)", *got)
	}
}

// TestLocaleResolver_PosixDefaultRejected pins #3324:
// A mis-configured POSIX-style process default (set via SetDefaultLocale)
// with an empty Fallback must NOT reach <html lang>. The resolver returns
// the guaranteed-valid package constant i18n.DefaultLocale — and crucially
// never "" (WithLocale would treat "" as a no-op, re-leaking the invalid
// process default back through FromContext).
func TestLocaleResolver_PosixDefaultRejected(t *testing.T) {
	prev := i18n.CurrentDefault()
	i18n.SetDefaultLocale("en_US.UTF-8")
	t.Cleanup(func() { i18n.SetDefaultLocale(prev) })

	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{}) // empty Fallback
	mw(h).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if *got != i18n.DefaultLocale {
		t.Errorf("locale = %q, want %q (POSIX default rejected → guaranteed-valid constant)", *got, i18n.DefaultLocale)
	}
	if *got == "en_US.UTF-8" || *got == "en_us.utf-8" {
		t.Errorf("locale = %q — malformed POSIX default leaked to <html lang>", *got)
	}
}

// TestLocaleResolver_PosixFallbackFallsToPackageConstantWhenDefaultAlsoBad
// pins #3324: when BOTH the Fallback and the process default are malformed,
// the resolver still yields the guaranteed-valid package constant, never a
// POSIX value and never "".
func TestLocaleResolver_PosixFallbackFallsToPackageConstantWhenDefaultAlsoBad(t *testing.T) {
	prev := i18n.CurrentDefault()
	i18n.SetDefaultLocale("de_DE.UTF-8")
	t.Cleanup(func() { i18n.SetDefaultLocale(prev) })

	h, got := captureHandler()
	mw := LocaleResolver(LocaleResolverOpts{Fallback: "en_US.UTF-8"})
	mw(h).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if *got != i18n.DefaultLocale {
		t.Errorf("locale = %q, want %q (both fallback + default malformed → package constant)", *got, i18n.DefaultLocale)
	}
}

func TestLocaleResolver_ChainsWithDownstreamHandler(t *testing.T) {
	// Smoke test: resolver does not write to the response or block the
	// downstream handler from doing so.
	mw := LocaleResolver(LocaleResolverOpts{Fallback: "en"})
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusTeapot {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusTeapot)
	}
}

func TestLocaleResolver_TCRoundTrip(t *testing.T) {
	// End-to-end: resolver attaches locale → handler calls TC →
	// installed translator sees the resolved locale.
	prevTrans := func(loc i18n.Locale, key string) string { return string(loc) + ":" + key }
	i18n.SetTranslator(prevTrans)
	t.Cleanup(func() { i18n.SetTranslator(nil) })

	var rendered string
	h := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		rendered = i18n.TC(r.Context(), "common.search")
	})
	mw := LocaleResolver(LocaleResolverOpts{
		CookieName: "lang",
		Fallback:   "en",
	})
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: "lang", Value: "id-ID"})
	mw(h).ServeHTTP(httptest.NewRecorder(), req)

	if rendered != "id-id:common.search" {
		t.Errorf("TC output = %q, want id-id:common.search", rendered)
	}
}
