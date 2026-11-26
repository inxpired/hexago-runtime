// Package viewrender provides pure value→display helpers used by the
// HTMX adapter's scaffolded views.go to render entity field values as
// user-visible strings. Each helper takes a typed value and returns
// the display text — never HTML, never escaped markup; the IR
// renderer downstream does the HTML escaping.
//
// Why a runtime package: every Hexago project that scaffolds HTMX
// views re-implements the same handful of formatters — nullable
// dates, "Yes"/"No" booleans, masked PII, ref-id-to-label lookups.
// Pulling them into viewrender eliminates the duplication
// and pins a closed vocabulary of 10 renderers (text · date-short ·
// date-long · datetime · bool-yesno · bool-check · ref-label · badge
// · money · mask) chosen by default from the spec field's type. Move
// 2 adds a per-field `render:` spec override that maps to the same
// vocabulary.
//
// Empty-state contract: a renderer collapses an ABSENT value — a nil
// pointer, an empty string, the false bool, the zero time.Time — to the
// string "—" (em-dash) so list and detail pages never render Go's
// reflection-dump fallbacks ("<nil>", "0001-01-01 00:00:00 +0000 UTC")
// to end users. A PRESENT numeric zero is NOT absent: a non-pointer
// number renders its digits ("0"), and a non-nil numeric pointer that
// points at zero renders "0" too — only a NIL numeric pointer is "unset"
// and collapses to "—". This is the *T-vs-T nullability distinction (a
// plain number is never null; a *T can be nil→"—" or &0→"0") so a genuine
// zero (a 0-bps tax rate, a 0 amount) is never confused with an unset
// value. Callers compose the returned string into a view.Text node — no
// HTML is constructed inside this package.
//
// NOT viewhelpers: viewhelpers is an html/template FuncMap
// used by the templ-style renderer; viewrender is plain Go funcs
// called from the scaffolded views.go. They serve different layers.
package viewrender

import (
	"context"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/inxpired/hexago-runtime/i18n"
	"github.com/inxpired/hexago-runtime/money"
)

// EmptyDisplay is the sentinel string emitted when a renderer
// receives a nil-pointer or zero-value input. Exported so callers
// and tests can pin the contract without re-typing the em-dash.
const EmptyDisplay = "—"

// RenderText is the catch-all formatter — converts any value to its
// string form. An ABSENT value collapses to EmptyDisplay: nil, the empty
// string, the false bool, a nil pointer, a nil or empty []string. A
// PRESENT numeric value ALWAYS renders its digits, INCLUDING zero — a
// non-pointer number renders "0", and a non-nil numeric pointer renders
// the pointed-to value including 0; only a NIL numeric pointer collapses
// to EmptyDisplay. This is the *T-vs-T nullability distinction: a plain
// number is never "null" (0 is a real value → "0"), while a *T can be
// unset (nil → "—") or present-and-zero (&0 → "0"). So a genuine 0 (a
// 0-bps tax rate, a 0 amount) renders "0", never the "—" that means
// "unset" (#3711: 0-vs-null). A []string is joined with ", "; a nil or
// empty []string collapses to EmptyDisplay. A non-nil numeric pointer
// also never leaks a raw pointer address (#1837). Callers that need
// type-specific formatting should use the matching Render* helper instead
// (RenderDateShort, RenderBoolYesNo, RenderMoney).
//
// Examples:
//
//	RenderText(nil)                    → "—"
//	RenderText("")                     → "—"
//	RenderText("hello")                → "hello"
//	RenderText(0)                      → "0"
//	RenderText(42)                     → "42"
//	RenderText(false)                  → "—"
//	RenderText(true)                   → "true"
//	RenderText([]string{"a", "b"})     → "a, b"
//	RenderText([]string{})             → "—"
//	RenderText((*int64)(nil))          → "—"
//	RenderText(ptr(int64(0)))          → "0"
//	RenderText(ptr(int64(5000)))       → "5000"
//
// A non-pointer number and a non-nil numeric pointer both render 0 as
// "0" because the value is PRESENT; a field where "unset" must be
// distinguishable from 0 is typed as a nullable *T (nil → "—"). Money and
// count fields with a currency/unit still route through RenderMoney /
// RenderInt64 (the generator picks those).
func RenderText(v any) string {
	if v == nil {
		return EmptyDisplay
	}
	switch x := v.(type) {
	case string:
		if x == "" {
			return EmptyDisplay
		}
		return x
	case []string:
		if len(x) == 0 {
			return EmptyDisplay
		}
		return strings.Join(x, ", ")
	case bool:
		if !x {
			return EmptyDisplay
		}
		return "true"
	case int:
		// #3711: a non-pointer number is PRESENT — 0 renders "0", not "—".
		return renderInt64(int64(x))
	case int8, int16, int32, int64:
		return renderInt64(toInt64(x))
	case uint, uint8, uint16, uint32, uint64:
		return renderUint64(toUint64(x))
	case float32:
		return strconv.FormatFloat(float64(x), 'f', -1, 32)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case *string:
		if x == nil || *x == "" {
			return EmptyDisplay
		}
		return *x
	case *time.Time:
		return RenderDateShort(x)
	case time.Time:
		t := x
		return RenderDateShort(&t)
	// Pointer-numeric fields (a nullable spec field such as
	// `target_price_idr` typed `*int64`) reach RenderText as a pointer. A
	// non-nil pointer must render the pointed-to value — without these
	// cases the value fell through to the Stringer fallback below and
	// collapsed to EmptyDisplay ("—"), while pre-RenderText scaffolds emit
	// fmt.Sprint of the pointer → a hex address (#1837). Nil and
	// pointed-to zero collapse to EmptyDisplay, matching the value-numeric
	// cases via the shared renderInt64 / renderUint64 helpers + float guards.
	case *int:
		if x == nil {
			return EmptyDisplay
		}
		return renderInt64(int64(*x))
	case *int8:
		if x == nil {
			return EmptyDisplay
		}
		return renderInt64(int64(*x))
	case *int16:
		if x == nil {
			return EmptyDisplay
		}
		return renderInt64(int64(*x))
	case *int32:
		if x == nil {
			return EmptyDisplay
		}
		return renderInt64(int64(*x))
	case *int64:
		if x == nil {
			return EmptyDisplay
		}
		return renderInt64(*x)
	case *uint:
		if x == nil {
			return EmptyDisplay
		}
		return renderUint64(uint64(*x))
	case *uint8:
		if x == nil {
			return EmptyDisplay
		}
		return renderUint64(uint64(*x))
	case *uint16:
		if x == nil {
			return EmptyDisplay
		}
		return renderUint64(uint64(*x))
	case *uint32:
		if x == nil {
			return EmptyDisplay
		}
		return renderUint64(uint64(*x))
	case *uint64:
		if x == nil {
			return EmptyDisplay
		}
		return renderUint64(*x)
	case *float32:
		// #3711: a nil *T is unset ("—"); a non-nil pointer at 0 is present ("0").
		if x == nil {
			return EmptyDisplay
		}
		return strconv.FormatFloat(float64(*x), 'f', -1, 32)
	case *float64:
		if x == nil {
			return EmptyDisplay
		}
		return strconv.FormatFloat(*x, 'f', -1, 64)
	}
	// Fallback — caller passed a custom type. Use fmt.Sprint via
	// reflection-free path: convert via interface assertion to
	// fmt.Stringer first.
	if s, ok := v.(interface{ String() string }); ok {
		out := s.String()
		if out == "" {
			return EmptyDisplay
		}
		return out
	}
	return EmptyDisplay
}

func toInt64(v any) int64 {
	switch x := v.(type) {
	case int8:
		return int64(x)
	case int16:
		return int64(x)
	case int32:
		return int64(x)
	case int64:
		return x
	}
	return 0
}

func toUint64(v any) uint64 {
	switch x := v.(type) {
	case uint:
		return uint64(x)
	case uint8:
		return uint64(x)
	case uint16:
		return uint64(x)
	case uint32:
		return uint64(x)
	case uint64:
		return x
	}
	return 0
}

// renderInt64 / renderUint64 render a PRESENT integer, including 0 as
// "0" (#3711). RenderText's value-int cases pass the value directly and
// its pointer-int cases nil-guard BEFORE calling these, so a nil *T still
// collapses to "—" while a non-pointer 0 or a non-nil &0 renders "0".
func renderInt64(v int64) string {
	return strconv.FormatInt(v, 10)
}

func renderUint64(v uint64) string {
	return strconv.FormatUint(v, 10)
}

// RenderInt64 formats a signed 64-bit integer as a decimal string.
// Unlike RenderText (which collapses the typed zero to EmptyDisplay),
// RenderInt64 renders 0 as "0" — zero is a meaningful value for
// count and money-amount fields (#1923). Negative values are rendered
// with a leading "-".
//
// This is the renderer the generated views.go uses for int64 fields
// that carry a money or count semantic where 0 must be visible to the
// user (e.g. `price_idr = 0`, `stock_count = 0`).
//
// Examples:
//
//	RenderInt64(0)    → "0"
//	RenderInt64(42)   → "42"
//	RenderInt64(-7)   → "-7"
func RenderInt64(v int64) string {
	return strconv.FormatInt(v, 10)
}

// RenderDateShort renders a *time.Time as a short calendar date in
// YYYY-MM-DD form (ISO-8601 calendar date). Nil pointer and zero
// time both collapse to EmptyDisplay so the user never sees Go's
// `<nil>` or `0001-01-01 …` defaults. Closes the display half of
// #1482.
//
// Examples:
//
//	RenderDateShort(nil)                  → "—"
//	RenderDateShort(&time.Time{})         → "—"
//	RenderDateShort(t /* 2026-05-23 */)   → "2026-05-23"
func RenderDateShort(v *time.Time) string {
	if v == nil || v.IsZero() {
		return EmptyDisplay
	}
	return v.Format("2006-01-02")
}

// RenderDateLong renders a *time.Time as a long-form calendar date
// (e.g. "May 23, 2026"). Nil and zero collapse to EmptyDisplay.
// Picked the US-English long form as the default; non-English
// projects override via a hand-edited views.go.
//
// Examples:
//
//	RenderDateLong(nil)                  → "—"
//	RenderDateLong(&time.Time{})         → "—"
//	RenderDateLong(t /* 2026-05-23 */)   → "May 23, 2026"
func RenderDateLong(v *time.Time) string {
	if v == nil || v.IsZero() {
		return EmptyDisplay
	}
	return v.Format("January 2, 2006")
}

// RenderDateTime renders a *time.Time as a date+time in YYYY-MM-DD
// HH:MM form (calendar date plus 24-hour wall clock, no timezone
// suffix). Nil and zero collapse to EmptyDisplay. Use RenderDateShort
// for date-only fields; this one is for timestamps where the time-of-
// day is meaningful (created_at, updated_at, scheduled_at).
//
// Examples:
//
//	RenderDateTime(nil)                          → "—"
//	RenderDateTime(&time.Time{})                 → "—"
//	RenderDateTime(t /* 2026-05-23 14:30 UTC */) → "2026-05-23 14:30"
func RenderDateTime(v *time.Time) string {
	if v == nil || v.IsZero() {
		return EmptyDisplay
	}
	return v.Format("2006-01-02 15:04")
}

// localeDateLayouts maps a request locale to the Go reference layout the
// date Ctx renderers use for SHORT and LONG calendar dates. A locale absent
// from the map falls back to the layout the matching non-ctx renderer uses
// today (see the per-renderer fallback in RenderDateShortCtx /
// RenderDateLongCtx), so en / the default locale / any unconfigured locale
// keep byte-identical output. Indonesian (`id` / `id-ID`) renders the
// little-endian dd/mm/yyyy form Indonesian readers expect (#10).
var localeDateLayouts = map[i18n.Locale]string{
	"id":    "02/01/2006",
	"id-ID": "02/01/2006",
}

// localeDateTimeLayouts is localeDateLayouts' timestamp sibling: it adds the
// 24-hour wall clock used by RenderDateTimeCtx. Same fallback contract — an
// unmatched locale uses the non-ctx RenderDateTime layout.
var localeDateTimeLayouts = map[i18n.Locale]string{
	"id":    "02/01/2006 15:04",
	"id-ID": "02/01/2006 15:04",
}

// englishDateLayouts / englishDateTimeLayouts are localeDateLayouts /
// localeDateTimeLayouts' English-locale siblings (#4173): a numeric
// MM/DD/YYYY short form (mirroring the numeric convention localeDateLayouts
// already gives Indonesian, rather than the wordier US long form) applied
// when the request locale is genuinely, actively English.
//
// Unlike Indonesian, English CANNOT be matched unconditionally the way
// localeDateLayouts is: i18n.DefaultLocale is "en", so i18n.FromContext(ctx)
// resolves to "en" for EVERY project that never wires the in-app locale
// switch at all (the overwhelming majority of hexago-generated apps).
// Consulting this table unconditionally would silently reformat every such
// project's dates, breaking the exact byte-stability contract
// RenderDateShortCtx documents ("en / the default locale / any unconfigured
// locale... byte-identical"). dateLayoutForLocale therefore gates this table
// behind i18n.SupportedFromContext(ctx) carrying >= 2 entries — the same
// signal LocaleResolver only stashes when the in-app switch is genuinely
// configured (QueryParam + SetCookie + CookieName all set, Supported >= 2
// declared locales), and the same threshold the chrome locale toggle and the
// auth-page locale links self-suppress below. Only a project that DECLARED a
// real multi-locale set (English one of >= 2 active locales, not a silent
// fallback) gets this table; every unwired / single-locale project keeps the
// pre-#4173 ISO output unchanged.
var englishDateLayouts = map[i18n.Locale]string{
	"en":    "01/02/2006",
	"en-us": "01/02/2006",
}

// englishDateTimeLayouts is englishDateLayouts' timestamp sibling, gated the
// same way.
var englishDateTimeLayouts = map[i18n.Locale]string{
	"en":    "01/02/2006 15:04",
	"en-us": "01/02/2006 15:04",
}

// localeLayout returns table[loc] when present, else fallback. Shared by
// dateLayoutForLocale so the "configured locale wins, everyone else keeps
// the substrate default" rule lives in one place.
//
// Matching is case-and-region tolerant: the i18n request middleware
// lowercases the resolved locale ("Accept-Language: id-ID" → locale "id-id"),
// so an exact map lookup for "id-ID" would silently fall through to the
// fallback. The lookup order is:
//  1. Exact match (fast path — avoids normalization for keys that match as-is).
//  2. Lowercase match (handles "id-id" → "id-id" key if the table has it).
//  3. Lowercase-with-region-stripped match (handles "id-id" → "id" key, which
//     is the normal map entry for Indonesian).
//
// This means "id", "id-ID", "id-id", "id-ID,...", etc. all resolve to the
// same layout entry. Locales not in the table (e.g. "en", "en-US") fall
// through to fallback unchanged.
func localeLayout(loc i18n.Locale, table map[i18n.Locale]string, fallback string) string {
	// 1. Exact match.
	if layout, ok := table[loc]; ok {
		return layout
	}
	// 2. Normalize: lowercase.
	lang := strings.ToLower(string(loc))
	if layout, ok := table[i18n.Locale(lang)]; ok {
		return layout
	}
	// 3. Strip region suffix (e.g. "id-id" → "id").
	if before, _, hasSuffix := strings.Cut(lang, "-"); hasSuffix {
		if layout, ok := table[i18n.Locale(before)]; ok {
			return layout
		}
	}
	return fallback
}

// dateLayoutForLocale resolves the Go reference layout for ctx's request
// locale, consulting idTable (localeDateLayouts / localeDateTimeLayouts)
// UNCONDITIONALLY — matching #10, even an Accept-Language-only resolution to
// "id" on a project with no declared `locales:` gets the Indonesian layout —
// then enTable (englishDateLayouts / englishDateTimeLayouts) ONLY when the
// request carries a genuinely-declared multi-locale switch (#4173; see
// englishDateLayouts' doc for why English needs this extra gate and
// Indonesian does not: i18n.DefaultLocale IS "en", so an ungated English
// entry would reformat every unwired project's dates too). fallback applies
// when neither table matches (including every unwired project, whose
// resolved locale is englishDateLayouts' own "en" key but whose
// SupportedFromContext is empty).
func dateLayoutForLocale(ctx context.Context, idTable, enTable map[i18n.Locale]string, fallback string) string {
	loc := i18n.FromContext(ctx)
	const noMatch = "" // layouts are never the empty string, so "" is a safe sentinel.
	if layout := localeLayout(loc, idTable, noMatch); layout != noMatch {
		return layout
	}
	if len(i18n.SupportedFromContext(ctx)) >= 2 {
		if layout := localeLayout(loc, enTable, noMatch); layout != noMatch {
			return layout
		}
	}
	return fallback
}

// RenderDateShortCtx is the locale-aware sibling of RenderDateShort. It reads
// the request locale via i18n.FromContext(ctx) and formats v with that
// locale's short-date layout: Indonesian → dd/mm/yyyy always (#10); English →
// mm/dd/yyyy ONLY when the request is part of a genuinely-declared
// multi-locale deployment (#4173 — see dateLayoutForLocale). Every unwired /
// single-locale project keeps the ISO YYYY-MM-DD layout RenderDateShort uses,
// so its output stays byte-identical. Nil pointer and zero time both collapse
// to EmptyDisplay, matching RenderDateShort. Pass the htmx request context so
// list/detail dates render per the request locale. A nil ctx is treated as
// the default locale (i18n.FromContext is nil-safe).
func RenderDateShortCtx(ctx context.Context, v *time.Time) string {
	if v == nil || v.IsZero() {
		return EmptyDisplay
	}
	return v.Format(dateLayoutForLocale(ctx, localeDateLayouts, englishDateLayouts, "2006-01-02"))
}

// RenderDateLongCtx is the locale-aware sibling of RenderDateLong. Indonesian
// renders the numeric dd/mm/yyyy form (unconditionally, #10); English renders
// the numeric mm/dd/yyyy form (ONLY when genuinely multi-locale, #4173) —
// both siblings deliberately reuse the SAME short-numeric layout tables as
// RenderDateShortCtx rather than a distinct worded long form, mirroring
// Indonesian's existing "long" == "short" convention. Every unwired /
// single-locale project falls back to the US long form ("January 2, 2006")
// RenderDateLong uses, so its output stays byte-identical. Nil and zero
// collapse to EmptyDisplay. A nil ctx is treated as the default locale.
func RenderDateLongCtx(ctx context.Context, v *time.Time) string {
	if v == nil || v.IsZero() {
		return EmptyDisplay
	}
	return v.Format(dateLayoutForLocale(ctx, localeDateLayouts, englishDateLayouts, "January 2, 2006"))
}

// RenderDateTimeCtx is the locale-aware sibling of RenderDateTime. Indonesian
// renders dd/mm/yyyy HH:MM (unconditionally, #10); English renders mm/dd/yyyy
// HH:MM (ONLY when genuinely multi-locale, #4173). Every unwired /
// single-locale project falls back to the ISO "2006-01-02 15:04" layout
// RenderDateTime uses, so its output stays byte-identical. Nil and zero
// collapse to EmptyDisplay. A nil ctx is treated as the default locale.
func RenderDateTimeCtx(ctx context.Context, v *time.Time) string {
	if v == nil || v.IsZero() {
		return EmptyDisplay
	}
	return v.Format(dateLayoutForLocale(ctx, localeDateTimeLayouts, englishDateTimeLayouts, "2006-01-02 15:04"))
}

// RenderDateAuto renders a time value as its short calendar date,
// auto-extended with the HH:MM clock when the value carries a
// non-midnight time-of-day: "2000-01-02" for exactly midnight
// (00:00:00.000000000 — the date-only storage convention), "2000-01-02
// 18:49" otherwise. It is the date FORMATTER of the display-label
// family — RenderDateLabel routes through it, and the generated
// composite `display:` label expressions call it directly for their
// DATETIME-typed (datetime/timestamp alias) placeholder segments — so a
// date-keyed label gains the time-of-day exactly when the stored value
// actually has one. (A DATE-typed `time` composite placeholder renders
// through RenderDateShort instead — the same formatter its own detail
// cells use — so a stored time-of-day artifact never leaks into the
// title.) The
// outbound adapters' ListOptions label projection mirrors the same
// exactly-midnight rule at the persistence boundary (no viewrender
// import there), so the pre-formatted-string path
// (RenderOptionDateLabel) composes byte-identical output. Nil and zero
// collapse to EmptyDisplay like every other viewrender empty state.
//
// Examples:
//
//	RenderDateAuto(t /* 2000-01-02 00:00:00 */) → "2000-01-02"
//	RenderDateAuto(t /* 2000-01-02 18:49:07 */) → "2000-01-02 18:49"
//	RenderDateAuto(nil)                         → "—"
func RenderDateAuto(v *time.Time) string {
	if v == nil || v.IsZero() {
		return EmptyDisplay
	}
	if v.Hour() == 0 && v.Minute() == 0 && v.Second() == 0 && v.Nanosecond() == 0 {
		return v.Format("2006-01-02")
	}
	return v.Format("2006-01-02 15:04")
}

// RenderCompositeLabel joins an already-rendered label body ("" or
// EmptyDisplay both mean "no body") and the record's own id short form
// into the canonical collision-proof display label,
// "<body> · #<short-id>" — e.g. "Jane Example — 2000-01-02 18:49 ·
// #0a1b2c3d…". It is the ONE suffix-policy helper of the label family:
// RenderDateLabel and RenderOptionDateLabel are thin wrappers over it,
// and the generated composite `display:` label expressions call it
// directly with their composed body — so every label surface
// (options rows, ref-label maps, combobox seeds, locked-ref values,
// detail titles) shares the same `· #<short-id>` disambiguation shape
// and two same-bodied rows never collide. An empty body renders just
// "#<short-id>" (no dangling separator); an empty id renders just the
// body; both empty collapses to EmptyDisplay.
//
// Examples:
//
//	RenderCompositeLabel("Jane — 2000-01-02", "0a1b2c3d-0000-…") → "Jane — 2000-01-02 · #0a1b2c3d…"
//	RenderCompositeLabel("", "0a1b2c3d-0000-…")                  → "#0a1b2c3d…"
//	RenderCompositeLabel("Jane — 2000-01-02", "")                → "Jane — 2000-01-02"
//	RenderCompositeLabel("", "")                                 → "—"
func RenderCompositeLabel(body, id string) string {
	shortID := RenderShortID(id)
	switch {
	case body == "" || body == EmptyDisplay:
		if shortID == EmptyDisplay {
			return EmptyDisplay
		}
		return "#" + shortID
	case shortID == EmptyDisplay:
		return body
	default:
		return body + " · #" + shortID
	}
}

// composeDateLabel is the shared tail of RenderDateLabel and
// RenderOptionDateLabel — kept as a named seam so both callers
// provably produce byte-identical output for the same date+id pair
// regardless of which one holds a *time.Time and which holds an
// already-formatted string. Delegates to RenderCompositeLabel (the
// suffix-policy helper the composite `display:` labels share).
func composeDateLabel(date, id string) string {
	return RenderCompositeLabel(date, id)
}

// RenderDateLabel renders the canonical label for a time-typed
// display_field: the short calendar date, auto-extended with the HH:MM
// clock when the value carries a non-midnight time-of-day
// (RenderDateAuto's "2000-01-02" / "2000-01-02 18:49" forms), suffixed
// with the record's own short id ("2000-01-02 18:49 · #0a1b2c3d").
// Every surface a display_field feeds — the
// Options-endpoint dropdown, the ref-picker combobox seed, the batch-
// resolved ref-label map that list/detail ref cells read, and the
// detail-page <title>/<h1>/breadcrumb — renders a time-typed
// display_field through this one shape, so two same-day records (two
// Records both dated 2000-01-02) never collide on an indistinguishable
// bare date. id is the entity's OWN record id (never a foreign/ref id —
// callers resolving a ref through a labels map already have it at hand
// from the same row the *time.Time came from). A nil/zero time renders
// just "#0a1b2c3d" (no dangling separator); an empty id renders just the
// date; both empty collapses to EmptyDisplay, matching every other
// viewrender helper's empty-state contract.
//
// Examples:
//
//	RenderDateLabel(nil, "0a1b2c3d-0000-4000-8000-000000000000")   → "#0a1b2c3d…"
//	RenderDateLabel(t /* 2000-01-02 00:00 */, "0a1b2c3d-0000-...") → "2000-01-02 · #0a1b2c3d…"
//	RenderDateLabel(t /* 2000-01-02 18:49 */, "0a1b2c3d-0000-...") → "2000-01-02 18:49 · #0a1b2c3d…"
//	RenderDateLabel(t /* 2000-01-02 */, "")                        → "2000-01-02"
//	RenderDateLabel(nil, "")                                       → "—"
func RenderDateLabel(v *time.Time, id string) string {
	return composeDateLabel(RenderDateAuto(v), id)
}

// RenderOptionDateLabel is RenderDateLabel's sibling for callers that hold
// the display_field's date as an ALREADY-FORMATTED "YYYY-MM-DD" /
// "YYYY-MM-DD HH:MM" (or "") string rather than a *time.Time. The
// outbound SQL/document adapters project a time-typed display_field's
// Options-row label as a plain pre-formatted string — short date at
// exactly midnight, date + HH:MM otherwise, mirroring RenderDateAuto's
// rule (no view-layer import at the persistence boundary — see
// viewrender's package doc "NOT viewhelpers" split
// and the rule that an application core must not import view code); the
// HTMX adapter boundary then composes THIS helper with the row's own id to
// produce the exact same "2000-01-02 18:49 · #0a1b2c3d" shape
// RenderDateLabel produces from a live *time.Time. Both empty date and
// empty id degrade exactly like RenderDateLabel.
//
// Examples:
//
//	RenderOptionDateLabel("2000-01-02", "0a1b2c3d-0000-...") → "2000-01-02 · #0a1b2c3d…"
//	RenderOptionDateLabel("", "0a1b2c3d-0000-...")            → "#0a1b2c3d…"
func RenderOptionDateLabel(date, id string) string {
	return composeDateLabel(date, id)
}

// RenderBoolYesNo renders a bool as "Yes" or "No". Unlike RenderText,
// false does NOT collapse to EmptyDisplay — for a bool field, false
// is a meaningful value (the row IS not-active), not a missing one.
// Picked the English Yes/No pair as the substrate default; non-English
// projects override in a hand-edited views.go. Closes the display
// half of #1485.
//
// Examples:
//
//	RenderBoolYesNo(true)  → "Yes"
//	RenderBoolYesNo(false) → "No"
func RenderBoolYesNo(v bool) string {
	if v {
		return "Yes"
	}
	return "No"
}

// RenderBoolYesNoCtx is the i18n-aware variant of RenderBoolYesNo.
// It resolves "common.yes" / "common.no" for the request locale via
// i18n.TCF with "Yes" / "No" as the English fallback literals, so
// non-English apps with a wired catalog get translated output while
// an UNWIRED project renders exactly what RenderBoolYesNo renders.
// Pass the request context from the htmx handler.
//
// The TCF guard fixes a latent raw-key bug: the earlier bare
// i18n.TC(ctx, "common.yes") call rendered the literal string
// "common.yes" under the default identity translator — a raw i18n key
// on screen (#2695 regression class).
func RenderBoolYesNoCtx(ctx context.Context, v bool) string {
	if v {
		return i18n.TCF(ctx, "common.yes", "Yes")
	}
	return i18n.TCF(ctx, "common.no", "No")
}

// RenderBoolCheck renders a bool as a Unicode check mark "✓" (U+2713)
// for true and an em-dash "—" for false. Use this variant when the
// list/detail page is space-constrained (table cells) and "Yes"/"No"
// would steal too much horizontal room.
//
// Examples:
//
//	RenderBoolCheck(true)  → "✓"
//	RenderBoolCheck(false) → "—"
func RenderBoolCheck(v bool) string {
	if v {
		return "✓"
	}
	return EmptyDisplay
}

// RenderRefLabel resolves a ref-target id to its human display label
// via the labels map and returns the label. When id is empty the
// helper returns EmptyDisplay; when the id is non-empty and present
// in labels the label is returned unchanged (even if it is a UUID).
//
// When the id is NOT resolvable (absent from labels or labels is nil)
// and the id looks like a long opaque machine-generated identifier,
// the first 8 characters followed by "…" are returned (e.g.
// "21f80c0c…"). Short or structurally human-readable ids (account
// codes, member numbers, slugs, anything < 16 chars or containing
// non-hex structure) pass through unchanged because they are already
// readable to end users.
//
// Shorten-on-unresolvable rule (conservative — only genuinely opaque ids):
//   - length ≥ 16 AND all chars in [0-9a-fA-F]: plain hex id (MD5-style UUID without dashes)
//   - length == 36 AND dashes at positions 8/13/18/23 AND hex elsewhere: standard UUID
//   - length == 26 AND all Crockford base32 [0-9A-Z] excluding I/L/O/U: ULID
//
// The labels map is populated by the htmx handler's per-render
// batch-resolve step (one Options() call per ref-target). v1 of this
// renderer treats the map as authoritative; callers that want a custom
// fallback should pre-populate the map with display strings of their own.
//
// Examples:
//
//	RenderRefLabel("", nil)                                     → "—"
//	RenderRefLabel("u-1", nil)                                  → "u-1"
//	RenderRefLabel("1000", nil)                                 → "1000"
//	RenderRefLabel("AB-00000001", nil)                          → "AB-00000001"
//	RenderRefLabel("21f80c0cc8937fbffaae3045dac2991d", nil)     → "21f80c0c…"
//	RenderRefLabel("550e8400-e29b-41d4-a716-446655440000", nil) → "550e8400…"
//	RenderRefLabel("01ARZ3NDEKTSV4RRFFQ69G5FAV", nil)           → "01ARZ3ND…"
//	RenderRefLabel("u-1", map[string]string{"u-1":"Ada"})       → "Ada"
func RenderRefLabel(id string, labels map[string]string) string {
	if id == "" {
		return EmptyDisplay
	}
	if label, ok := labels[id]; ok && label != "" {
		return label
	}
	return RenderShortID(id)
}

// RenderShortID returns a compact, human-friendly rendering of an opaque
// machine-generated identifier: an empty id collapses to EmptyDisplay, a
// long opaque id (UUID / hex / ULID — see isOpaqueID) is truncated to its
// first 8 characters followed by "…", and a short or structurally
// human-readable id (account code, member number, slug) passes through
// unchanged.
//
// This is the friendly fallback used in two places:
//   - RenderRefLabel's unresolved-ref path (an id absent from the labels
//     map), so a ref cell never leaks a raw 32-char hash.
//   - the generated HTMX detail-page <title>/<h1>/breadcrumb for a
//     label-less entity (no display_field / name-like field), where the
//     builder emits "<Entity> " + RenderShortID(it.ID) instead of the bare
//     UUID.
//
// Examples:
//
//	RenderShortID("")                                    → "—"
//	RenderShortID("AB-00000001")                         → "AB-00000001"
//	RenderShortID("21f80c0cc8937fbffaae3045dac2991d")    → "21f80c0c…"
//	RenderShortID("550e8400-e29b-41d4-a716-446655440000")→ "550e8400…"
func RenderShortID(id string) string {
	if id == "" {
		return EmptyDisplay
	}
	if isOpaqueID(id) {
		return id[:8] + "…"
	}
	return id
}

// isOpaqueID reports whether id looks like a long, machine-generated
// opaque identifier that should be shortened for display. It returns
// false for short ids or ids with human-readable structure (account
// codes, slugs, member numbers, anything < 16 chars or containing
// non-hex structure).
//
// Recognised opaque shapes:
//   - length ≥ 16, all hex [0-9a-fA-F] with at least one a-f letter
//     (plain hex / UUID without dashes; an all-digit id is never shortened)
//   - length == 36, UUID with dashes (xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx)
//   - length == 26, Crockford base32 ULID
func isOpaqueID(id string) bool {
	n := len(id)
	if isAllDigits(id) {
		return false // also stops a 26-digit run matching the ULID shape
	}
	switch {
	case n >= 16 && isAllHex(id) && hasHexLetter(id):
		// A purely numeric run (16-digit NIK, snowflake id) is a natural key
		// a person reads and compares, never an opaque hash: truncating it
		// makes ids sharing a prefix indistinguishable (#5468).
		return true
	case n == 36 && id[8] == '-' && id[13] == '-' && id[18] == '-' && id[23] == '-':
		return isHexUUID(id)
	case n == 26 && isAllCrockfordBase32(id):
		return true
	}
	return false
}

// isAllDigits reports whether s is non-empty and made only of ASCII digits.
func isAllDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}

// hasHexLetter reports whether s contains at least one a-f / A-F letter.
func hasHexLetter(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') {
			return true
		}
	}
	return false
}

// isAllHex reports whether every byte of s is in [0-9a-fA-F].
func isAllHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

// isHexUUID reports whether s (already confirmed to be length 36 with
// dashes at positions 8, 13, 18, 23) consists only of hex digits at
// the non-dash positions, confirming the standard UUID layout.
func isHexUUID(s string) bool {
	for i := 0; i < len(s); i++ {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			continue // dashes already confirmed by caller
		}
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

// isAllCrockfordBase32 reports whether every byte of s is in the
// Crockford base32 alphabet: digits 0-9 and uppercase A-Z excluding
// the four visually-ambiguous letters I, L, O, U.
func isAllCrockfordBase32(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9':
		case c >= 'A' && c <= 'Z' && c != 'I' && c != 'L' && c != 'O' && c != 'U':
		default:
			return false
		}
	}
	return true
}

// RenderBadge renders an enum / status value as a human-friendly label.
// It trims surrounding whitespace, collapses empty input to EmptyDisplay,
// then splits on underscores and Title-cases each word so stored snake_case
// values display naturally in UI (e.g. "partially_paid" → "Partially Paid",
// "draft" → "Draft", "bpjs" → "Bpjs"). Already-title-cased values such as
// "Active" or "Draft" pass through unchanged. The "badge" framing is consumed
// downstream by the HTML renderer's CSS — viewrender itself just produces the
// text payload; the renderer's badge class adds the pill chrome.
//
// Per-segment capitalization is rune-safe, not byte-safe: the leading rune
// of each underscore-delimited segment is decoded with utf8.DecodeRuneInString
// before upper-casing, so a segment that starts with a multi-byte UTF-8 rune
// (e.g. "ünique_city") upper-cases the whole leading rune correctly instead
// of splitting its first byte and corrupting the encoding (#4246). Enum /
// status fields are ASCII-safe by spec-validation, but this function is also
// reached by free-text "badge"-rendered report columns, which are not.
//
// Examples:
//
//	RenderBadge("")              → "—"
//	RenderBadge("  ")            → "—"
//	RenderBadge("Active")        → "Active"
//	RenderBadge(" Draft ")       → "Draft"
//	RenderBadge("partially_paid") → "Partially Paid"
//	RenderBadge("draft")          → "Draft"
//	RenderBadge("bpjs")           → "Bpjs"
//	RenderBadge("Ünique_city")    → "Ünique City"
func RenderBadge(v string) string {
	trimmed := strings.TrimSpace(v)
	if trimmed == "" {
		return EmptyDisplay
	}
	parts := strings.Split(trimmed, "_")
	for i, p := range parts {
		if p == "" {
			continue
		}
		r, size := utf8.DecodeRuneInString(p)
		parts[i] = string(unicode.ToUpper(r)) + p[size:]
	}
	return strings.Join(parts, " ")
}

// RenderBadgeLabel renders an enum / status value as a human-friendly label,
// with an explicit override map for values that auto-humanize cannot handle
// correctly — single letters ("M" → "Male"), acronyms ("bpjs" → "BPJS"), or
// any value whose intended display differs from the underscore-split title-case
// that RenderBadge produces.
//
// Look-up order: if v is found in labels (case-sensitive key match) and the
// stored label is non-empty, that label is returned unchanged. If v is absent
// from labels (or labels is nil), RenderBadge(v) is called as the fallback,
// which auto-humanizes snake_case values. Empty input collapses to EmptyDisplay
// via the RenderBadge fallback path.
//
// Examples:
//
//	RenderBadgeLabel("M",   map[string]string{"M":"Male","F":"Female"})  → "Male"
//	RenderBadgeLabel("bpjs", map[string]string{"bpjs":"BPJS"})          → "BPJS"
//	RenderBadgeLabel("draft", nil)                                       → "Draft"
//	RenderBadgeLabel("partially_paid", nil)                              → "Partially Paid"
//	RenderBadgeLabel("", nil)                                            → "—"
func RenderBadgeLabel(v string, labels map[string]string) string {
	if label, ok := labels[v]; ok && label != "" {
		return label
	}
	return RenderBadge(v)
}

// BadgeClass returns the CSS class attribute for an enum/status badge span:
// the base "badge" class, plus a semantic tone modifier ("badge-success",
// "badge-warning", or "badge-danger") when the value names a recognised
// status. The tone lets status be conveyed by colour, not text alone
// (WCAG 1.4.1 Use of Color) — unrecognised values return the neutral "badge"
// alone, so a "Male" / "bpjs" enum stays uncoloured.
//
// The generated list/detail/cards views emit
//
//	view.Section{Tag: view.SectionSpan, Class: viewrender.BadgeClass(<label>), …}
//
// passing the SAME value they render as the badge text (the auto-humanized
// label), so a "Paid" value tints green, "Pending" amber, "Overdue" red.
// Classification is case-insensitive and matches on whole words — the value is
// lowercased and split on any non-alphanumeric run, so "partially_paid",
// "Partially Paid", and "pending_review" all classify, but never on a substring
// ("prepaid" does not match "paid", "inactive" does not match "active"). When a
// compound names more than one tone, worst-state wins (danger > warning >
// success), so "payment_failed" reads as danger. Both scaffold CSS files style
// .badge / .badge-success / .badge-warning / .badge-danger; the base .badge is a
// registered semantic class (drift-gated), the tone variants ride inline like
// the .alert-* family. A negation word (not, non, no, never, without) makes the
// value neutral: "not_completed" and "non_active" never tint success-green.
//
// Examples:
//
//	BadgeClass("Active")          → "badge badge-success"
//	BadgeClass("Partially Paid")  → "badge badge-warning"
//	BadgeClass("Overdue")         → "badge badge-danger"
//	BadgeClass("Male")            → "badge"
//	BadgeClass("")                → "badge"
func BadgeClass(v string) string {
	if tone := badgeTone(v); tone != "" {
		return "badge " + tone
	}
	return "badge"
}

// badgeTone classifies a displayed status value into a semantic tone modifier
// class ("badge-success" / "badge-warning" / "badge-danger"), or "" when the
// value names no recognised status. Matching is case-insensitive and
// word-boundary based (see [BadgeClass]); worst-state wins (danger checked
// first) so a compound status reads by its most severe component.
func badgeTone(v string) string {
	trimmed := strings.TrimSpace(v)
	if trimmed == "" {
		return ""
	}
	words := strings.FieldsFunc(strings.ToLower(trimmed), func(r rune) bool {
		isAlnum := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		return !isAlnum // split on every non-alphanumeric run
	})
	// A negation word ("not_completed", "non_active", "no_errors") flips the
	// meaning of whatever status word it qualifies, so a negated value reads
	// neutral rather than being tinted by the word it negates (#5469).
	for _, w := range words {
		if badgeNegation[w] {
			return ""
		}
	}
	for _, w := range words {
		if badgeDanger[w] {
			return "badge-danger"
		}
	}
	for _, w := range words {
		if badgeWarning[w] {
			return "badge-warning"
		}
	}
	for _, w := range words {
		if badgeSuccess[w] {
			return "badge-success"
		}
	}
	return ""
}

// Curated status-token sets for badgeTone. Only clearly-signed words are
// included — ambiguous tokens ("open", "closed", "won", "lost") are omitted so
// a badge is never mis-tinted. The sets grow only when real use shows a
// need.
var (
	badgeSuccess = map[string]bool{
		"active": true, "paid": true, "approved": true, "completed": true,
		"complete": true, "done": true, "success": true, "successful": true,
		"enabled": true, "verified": true, "published": true, "confirmed": true,
		"settled": true, "fulfilled": true, "delivered": true, "accepted": true,
		"passed": true, "resolved": true,
	}
	badgeWarning = map[string]bool{
		"pending": true, "processing": true, "partial": true, "partially": true,
		"draft": true, "review": true, "paused": true, "hold": true,
		"onhold": true, "awaiting": true, "submitted": true, "queued": true,
		"scheduled": true, "warning": true, "trial": true, "waiting": true,
		"unverified": true,
	}
	// badgeNegation words make a status neutral (see badgeTone, #5469).
	badgeNegation = map[string]bool{
		"not": true, "non": true, "no": true, "never": true, "without": true,
	}
	badgeDanger = map[string]bool{
		"errors": true, "failed": true, "failure": true, "cancelled": true, "canceled": true,
		"rejected": true, "overdue": true, "error": true, "expired": true,
		"void": true, "voided": true, "declined": true, "suspended": true,
		"deleted": true, "inactive": true, "disabled": true, "blocked": true,
		"unpaid": true, "banned": true, "denied": true, "refunded": true,
		"delinquent": true,
	}
)

// RenderMoney renders an int64 amount in minor units (cents for USD,
// rupiah for IDR) with the currency's symbol label via
// money.FormatTotal. Known currencies (USD, IDR) use the symbol only
// — no trailing ISO code — because the symbol is already unambiguous.
// An unknown currency falls through to IDR formatting with the
// caller-supplied code as a suffix; callers that want strict
// validation should check c.IsValid() before calling.
//
// Examples:
//
//	RenderMoney(8500, money.USD)    → "$85.00"
//	RenderMoney(1350000, money.IDR) → "Rp 1.350.000"
//	RenderMoney(0, money.IDR)       → "Rp 0"
//
// Zero amounts do NOT collapse to EmptyDisplay — a zero balance is a
// meaningful value for a money field (unlike RenderText). Callers
// that want "—" for zero balances should branch in views.go.
func RenderMoney(amount int64, c money.Currency) string {
	return money.FormatTotal(amount, c)
}

// RenderMask returns the fixed "***" sentinel used by encrypted-field
// display in list and detail views. Always the same three asterisks —
// no length leak, no per-field variation. The HTMX adapter's views.go
// scaffold routes encrypted fields through this renderer so plaintext
// PII / secrets never appear in rendered HTML.
//
// Examples:
//
//	RenderMask() → "***"
func RenderMask() string {
	return "***"
}
