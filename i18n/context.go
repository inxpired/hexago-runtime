// Package i18n provides context-based locale propagation for Hexago
// projects. It exposes [WithLocale] to attach a [Locale] to a
// [context.Context] and [FromContext] / [TC] to read it back at
// translation sites.
//
// # Why context-scoped locale
//
// Locale is a request-scoped concern, the same shape as deadlines,
// trace IDs, and auth identity. Threading a `loc i18n.Locale`
// parameter through every view-layer function (the pre-#456 pattern)
// adds N hand-edits per render path purely to ferry one value down to
// the translator. A production site counted ~250 such call sites.
//
// This package replaces that thread-through with the same
// `context.Context` rail every other request-scoped value already
// uses: a stdlib HTTP middleware ([github.com/inxpired/hexago-runtime/middleware.LocaleResolver])
// resolves the locale per request and stores it via [WithLocale]; view
// code reads it with [TC] (the context-aware sibling of `T(key, loc)`).
//
// # Migration path
//
// This package is purposefully MINIMAL — it ships a `Locale string`
// type local to the package plus the three context helpers + a single
// pluggable [Translator] hook for projects that want to swap in their
// own message catalog. Existing in-tree i18n call sites (if any) are
// NOT migrated by the PR that introduced this package. Migration is
// opt-in per consumer:
//
//  1. Adopt [WithLocale] at the request edge (typically by composing
//     [middleware.LocaleResolver] into the HTTP chain).
//  2. Replace `i18n.T(key, loc)` call sites with `i18n.TC(ctx, key)`
//     incrementally — no big-bang rewrite required.
//  3. Project-local i18n packages that already define their own
//     `Locale` type can adopt this package by aliasing
//     `type Locale = i18n.Locale` and wiring their `T(key, loc)` body
//     through [SetTranslator].
//
// The package intentionally does NOT bundle a message catalog or
// pluralization rules — the actual translated strings and any
// pluralization logic are project-policy decisions and live in the
// consumer. It DOES ship a fallback-chain *mechanism*: [MapTranslator]
// builds a [Translator] over static per-locale message maps with a
// deterministic locale → base-language → configured-default chain, so a
// project can opt into fallback behavior without writing that logic
// itself. The default [Translator] (used until [SetTranslator] is
// called) is the identity function (returns the key unchanged) so a
// project that hasn't wired a catalog still compiles and produces
// useful debug output.
package i18n

import (
	"context"
	"sync/atomic"
)

// Locale is an opaque locale tag (typically a BCP-47 string such as
// "en", "id-ID", "fr-CA"). The package treats it as an opaque value;
// matching, fallback, and pluralization are the responsibility of the
// translator wired via [SetTranslator].
type Locale string

// DefaultLocale is the locale [FromContext] returns when no locale is
// stored in the context. Override at startup with [SetDefaultLocale]
// to match the project's primary language.
const DefaultLocale Locale = "en"

// localeKey is the unexported context key used by [WithLocale] /
// [FromContext]. Using a dedicated unexported type prevents collisions
// with any other package storing values under a string-typed key.
type localeKey struct{}

// defaultLocale holds the process-wide default returned by
// [FromContext] when ctx carries no locale. atomic.Value allows
// concurrent SetDefaultLocale + FromContext without a mutex.
var defaultLocale atomic.Value // Locale

func init() {
	defaultLocale.Store(DefaultLocale)
}

// SetDefaultLocale overrides the package-level default locale returned
// by [FromContext] when ctx carries no locale. Typically called once
// from main() before serving traffic; safe to call concurrently.
func SetDefaultLocale(loc Locale) {
	defaultLocale.Store(loc)
}

// CurrentDefault returns the currently-installed default locale (the
// value [FromContext] returns on a context with no locale attached).
// Useful for components — e.g. the LocaleResolver middleware — that
// need to read the default without going through the nil-context path
// that would trip staticcheck SA1012.
func CurrentDefault() Locale {
	return currentDefault()
}

// WithLocale returns a derived context that carries loc. Set by the
// HTTP middleware (or any request-edge component) that resolves the
// per-request locale from Accept-Language, a cookie, a JWT claim, or a
// stored user preference.
//
// Passing a nil parent ctx is treated as [context.Background].
// Passing an empty loc ("") is a no-op — the context is returned
// unchanged so that [FromContext] falls back to the process-wide
// default rather than returning an empty string. This guards the
// common pattern where middleware calls WithLocale(ctx,
// r.Header.Get("Accept-Language")) on a request with no Accept-Language
// header (the header returns "", which would otherwise be stored and
// shadow the configured default).
func WithLocale(ctx context.Context, loc Locale) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if loc == "" {
		return ctx
	}
	return context.WithValue(ctx, localeKey{}, loc)
}

// FromContext returns the locale stored in ctx by [WithLocale], or the
// process-wide default ([DefaultLocale] unless overridden via
// [SetDefaultLocale]) when no locale is set. Nil-safe: a nil ctx
// returns the default.
func FromContext(ctx context.Context) Locale {
	loc, _ := FromContextOK(ctx)
	return loc
}

// FromContextOK returns the locale explicitly stored in ctx by
// [WithLocale] and reports whether one was present. Unlike
// [FromContext] — which collapses "no locale attached" into the
// process default — FromContextOK distinguishes an explicitly-resolved
// request locale (ok==true) from a context that carries none
// (ok==false, loc is the process default). This mirrors
// [github.com/inxpired/hexago-runtime/intersvcauth.TenantFromContextOK].
//
// Use it when the process default must NOT be propagated as though it
// were a request choice: e.g. the NATS event bus only writes its
// locale header when a locale was explicitly attached, so a consumer
// whose own [SetDefaultLocale] differs from the publisher's is not
// silently overridden by the publisher's default. Nil-safe: a nil ctx
// returns (default, false).
func FromContextOK(ctx context.Context) (Locale, bool) {
	if ctx == nil {
		return currentDefault(), false
	}
	if v, ok := ctx.Value(localeKey{}).(Locale); ok {
		return v, true
	}
	return currentDefault(), false
}

func currentDefault() Locale {
	v, _ := defaultLocale.Load().(Locale)
	if v == "" {
		return DefaultLocale
	}
	return v
}

// Translator renders a translation key for a given locale. Plug a
// project-specific catalog in via [SetTranslator]; the default
// [Translator] is the identity (returns key unchanged) so unwired
// projects still compile and produce useful debug output.
type Translator func(loc Locale, key string) string

// translator stores the active [Translator]. atomic.Value lets
// SetTranslator swap implementations without a mutex on the read path.
var translator atomic.Value // Translator

func init() {
	translator.Store(Translator(identityTranslator))
}

func identityTranslator(_ Locale, key string) string { return key }

// SetTranslator installs a project-specific translator. Pass nil to
// reset to the identity translator. Safe to call concurrently;
// installation is atomic.
func SetTranslator(t Translator) {
	if t == nil {
		translator.Store(Translator(identityTranslator))
		return
	}
	translator.Store(t)
}

// TC ("translate context") is the context-aware sibling of an
// explicit-locale `T(key, loc)`. Equivalent to:
//
//	t := /* active translator */
//	return t(FromContext(ctx), key)
//
// View code carrying a request context can call
// `view.Link{Label: i18n.TC(ctx, "project.list.search")}` instead of
// `i18n.T("project.list.search", loc)` — eliminating the `, loc`
// thread-through that motivates this package.
func TC(ctx context.Context, key string) string {
	t, _ := translator.Load().(Translator)
	if t == nil {
		t = identityTranslator
	}
	return t(FromContext(ctx), key)
}
