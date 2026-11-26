package i18n

import (
	"context"
	"maps"
	"strings"
)

// This file carries the locale-SWITCH contract: the context accessors
// the request-edge middleware
// ([github.com/inxpired/hexago-runtime/middleware.LocaleResolver])
// uses to stash the project's supported-locale set and the per-locale
// switch hrefs it pre-computes from the request URL, plus the
// [DisplayName] table the toggle UI renders and [TCF] — the promoted
// single-source raw-key-passthrough guard every keyed render site
// shares.

// supportedKey is the unexported context key used by [WithSupported] /
// [SupportedFromContext]. A dedicated unexported type prevents
// collisions with other packages' context values.
type supportedKey struct{}

// switchHrefsKey is the unexported context key used by
// [WithSwitchHrefs] / [SwitchHref].
type switchHrefsKey struct{}

// WithSupported returns a derived context carrying the ordered set of
// locales the project ships translations for. Set once per request by
// the locale-switch middleware; view code (the chrome locale toggle)
// reads it back via [SupportedFromContext] to decide whether — and in
// what order — to render one switch control per locale.
//
// The slice is defensively copied so later caller mutations cannot
// leak into the stored value. A nil parent ctx is treated as
// [context.Background]; an empty or nil slice is a no-op (the context
// is returned unchanged so [SupportedFromContext] keeps returning nil,
// which self-suppresses the toggle).
func WithSupported(ctx context.Context, supported []Locale) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(supported) == 0 {
		return ctx
	}
	cp := make([]Locale, len(supported))
	copy(cp, supported)
	return context.WithValue(ctx, supportedKey{}, cp)
}

// SupportedFromContext returns the ordered supported-locale set stored
// by [WithSupported], or nil when none is stored. Nil-safe. The
// returned slice is shared — treat it as read-only.
//
// A project that never opts into the locale switch stores nothing, so
// this returns nil and the chrome toggle renders no control at all —
// that self-suppression is what preserves the non-adopter visual
// baseline. The toggle also self-suppresses when fewer than two
// locales are supported (a one-language project has nothing to switch
// to).
func SupportedFromContext(ctx context.Context) []Locale {
	if ctx == nil {
		return nil
	}
	if v, ok := ctx.Value(supportedKey{}).([]Locale); ok {
		return v
	}
	return nil
}

// WithSwitchHrefs returns a derived context carrying the per-locale
// switch hrefs pre-computed by the locale-switch middleware. Each href
// is the CURRENT request URL with the switch query parameter (default
// "setlang") set to the target locale — existing query params (filters,
// page, sort) preserved, any existing switch param replaced. The
// middleware is the only component that has r.URL, which is why the
// hrefs are computed there and ferried to the view layer via context.
//
// A nil parent ctx is treated as [context.Background]; an empty or nil
// map is a no-op.
func WithSwitchHrefs(ctx context.Context, hrefs map[Locale]string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(hrefs) == 0 {
		return ctx
	}
	cp := make(map[Locale]string, len(hrefs))
	maps.Copy(cp, hrefs)
	return context.WithValue(ctx, switchHrefsKey{}, cp)
}

// SwitchHref returns the pre-computed switch href for loc stored by
// [WithSwitchHrefs], and reports whether one was present. View code
// renders it as a plain `<a href>` — no JavaScript required. Nil-safe:
// a nil ctx (or a context without hrefs) returns ("", false), which
// the toggle treats as "do not render a control for this locale".
func SwitchHref(ctx context.Context, loc Locale) (string, bool) {
	if ctx == nil {
		return "", false
	}
	m, ok := ctx.Value(switchHrefsKey{}).(map[Locale]string)
	if !ok {
		return "", false
	}
	href, ok := m[loc]
	return href, ok
}

// displayNames maps known locale tags (lowercased, language-only) to
// their native-language display name — the label the locale toggle
// shows for each choice. Deliberately tiny: only the locales the
// substrate has first-class demand for. Unknown tags fall back to the
// uppercased tag (e.g. "fr-CA" → "FR-CA"), which is short, unambiguous
// and needs no external CLDR data (no new dependency).
var displayNames = map[Locale]string{
	"en": "English",
	"id": "Bahasa Indonesia",
}

// DisplayName returns a human-readable display name for loc, for use
// as the locale toggle's link label. Known tags resolve via a built-in
// table ("en" → "English", "id" → "Bahasa Indonesia"); a region
// subtag falls back to its base language ("id-ID" → "Bahasa
// Indonesia"); anything else returns the uppercased tag itself.
func DisplayName(loc Locale) string {
	n := Locale(strings.ToLower(strings.TrimSpace(string(loc))))
	if name, ok := displayNames[n]; ok {
		return name
	}
	// Region-qualified tag: try the base language ("id-id" → "id").
	if i := strings.IndexByte(string(n), '-'); i > 0 {
		if name, ok := displayNames[n[:i]]; ok {
			return name
		}
	}
	return strings.ToUpper(string(loc))
}

// TCF ("translate context, fallback") is the raw-key-passthrough guard
// promoted from its per-consumer copies (the generated auth/htmx
// tc(ctx, key, fallback) helper, filterbar's internal tcDefault) into
// the one shared implementation. It resolves key for the request
// locale carried by ctx and returns the translation — unless the
// translator left the key unresolved, in which case the English
// fallback literal is returned instead.
//
// "Unresolved" covers both failure shapes real translators produce:
//
//   - the default identity [Translator] returns the key unchanged, and
//   - a wired catalog returns "" (the [MapTranslator] chain's terminal
//     value) or echoes the key for a missing entry.
//
// Either way the user sees the readable English fallback, never a raw
// key like "common.yes" on screen (#2695 / #1864 regression class). A
// catalog that DOES resolve the key wins: its translation differs from
// the key, so it is returned.
func TCF(ctx context.Context, key, fallback string) string {
	if v := TC(ctx, key); v != "" && v != key {
		return v
	}
	return fallback
}
