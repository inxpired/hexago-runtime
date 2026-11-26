package viewrender_test

import (
	"context"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/inxpired/hexago-runtime/i18n"
	"github.com/inxpired/hexago-runtime/money"
	"github.com/inxpired/hexago-runtime/viewrender"
)

// TestEmptyDisplay pins the em-dash sentinel string. Tests rely on
// this constant to encode the "nil/zero → —" contract — any change
// must be a deliberate edit, not a typo.
func TestEmptyDisplay(t *testing.T) {
	if viewrender.EmptyDisplay != "—" {
		t.Errorf("EmptyDisplay = %q, want %q (em-dash U+2014)", viewrender.EmptyDisplay, "—")
	}
}

func TestRenderText(t *testing.T) {
	s := "world"
	// Pointer-numeric vars for the *int64 / *float / *uint cases below.
	// Nullable spec fields (e.g. `target_price_idr` typed `*int64`) reach
	// RenderText as a pointer; a non-nil pointer must render the pointed-to
	// value, not the pointer address or EmptyDisplay (#1837).
	pi := 42
	pi8 := int8(12)
	pi16 := int16(300)
	pi32 := int32(70000)
	pi64 := int64(5000)
	pi64zero := int64(0)
	pu := uint(7)
	pu8 := uint8(8)
	pu16 := uint16(600)
	pu32 := uint32(80000)
	pu64 := uint64(99)
	pf32 := float32(3.5)
	pf32zero := float32(0)
	pf64 := 1.25
	pf64zero := 0.0
	cases := []struct {
		name string
		in   any
		want string
	}{
		{"nil", nil, "—"},
		{"empty string", "", "—"},
		{"non-empty string", "hello", "hello"},
		{"unicode string", "héllo 世界", "héllo 世界"},
		// #3711: a non-pointer number is PRESENT — its zero renders "0", not
		// the "—" that means "unset" (a genuine 0-bps rate / 0 amount).
		{"int zero", 0, "0"},
		{"int positive", 42, "42"},
		{"int negative", -7, "-7"},
		{"int64 zero", int64(0), "0"},
		{"int64 positive", int64(123), "123"},
		{"uint zero", uint(0), "0"},
		{"uint positive", uint(99), "99"},
		{"float32 zero", float32(0), "0"},
		{"float32 positive", float32(3.5), "3.5"},
		{"float64 zero", float64(0), "0"},
		{"float64 positive", 1.25, "1.25"},
		{"bool false", false, "—"},
		{"bool true", true, "true"},
		{"*string nil", (*string)(nil), "—"},
		{"*string non-nil", &s, "world"},
		{"*time.Time nil", (*time.Time)(nil), "—"},
		{"time.Time zero", time.Time{}, "—"},
		// Pointer-numeric fields (nullable spec fields) — #1837 / #3711. A
		// NIL pointer is "unset" → "—"; a non-nil pointer renders the
		// pointed-to value INCLUDING zero → "0". This is the *T-vs-T
		// nullability distinction: only nil collapses, &0 is present.
		{"*int nil", (*int)(nil), "—"},
		{"*int positive", &pi, "42"},
		{"*int8 nil", (*int8)(nil), "—"},
		{"*int8 positive", &pi8, "12"},
		{"*int16 nil", (*int16)(nil), "—"},
		{"*int16 positive", &pi16, "300"},
		{"*int32 nil", (*int32)(nil), "—"},
		{"*int32 positive", &pi32, "70000"},
		{"*int64 nil", (*int64)(nil), "—"},
		{"*int64 positive", &pi64, "5000"},
		{"*int64 zero", &pi64zero, "0"},
		{"*uint nil", (*uint)(nil), "—"},
		{"*uint positive", &pu, "7"},
		{"*uint8 nil", (*uint8)(nil), "—"},
		{"*uint8 positive", &pu8, "8"},
		{"*uint16 nil", (*uint16)(nil), "—"},
		{"*uint16 positive", &pu16, "600"},
		{"*uint32 nil", (*uint32)(nil), "—"},
		{"*uint32 positive", &pu32, "80000"},
		{"*uint64 nil", (*uint64)(nil), "—"},
		{"*uint64 positive", &pu64, "99"},
		{"*float32 nil", (*float32)(nil), "—"},
		{"*float32 zero", &pf32zero, "0"},
		{"*float32 positive", &pf32, "3.5"},
		{"*float64 nil", (*float64)(nil), "—"},
		{"*float64 positive", &pf64, "1.25"},
		{"*float64 zero", &pf64zero, "0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := viewrender.RenderText(tc.in)
			if got != tc.want {
				t.Errorf("RenderText(%v) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestRenderText_Stringer(t *testing.T) {
	// A type with a String() method (fmt.Stringer) renders via that
	// method — covers the custom-VO and enum cases (e.g. ArticleStatus).
	type status string
	if got := viewrender.RenderText(stringerCase{s: "Active"}); got != "Active" {
		t.Errorf("RenderText(Stringer) = %q, want %q", got, "Active")
	}
	if got := viewrender.RenderText(stringerCase{s: ""}); got != "—" {
		t.Errorf("RenderText(empty Stringer) = %q, want %q", got, "—")
	}
	// status has no String(); falls through to the default "—" branch.
	if got := viewrender.RenderText(status("Active")); got != "—" {
		t.Errorf("RenderText(custom string type without Stringer) = %q, want %q (default)", got, "—")
	}
}

type stringerCase struct{ s string }

func (s stringerCase) String() string { return s.s }

func TestRenderDateShort(t *testing.T) {
	d := time.Date(2026, 5, 23, 14, 30, 0, 0, time.UTC)
	cases := []struct {
		name string
		in   *time.Time
		want string
	}{
		{"nil", nil, "—"},
		{"zero", &time.Time{}, "—"},
		{"set", &d, "2026-05-23"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := viewrender.RenderDateShort(tc.in)
			if got != tc.want {
				t.Errorf("RenderDateShort(%v) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestRenderDateLong(t *testing.T) {
	d := time.Date(2026, 5, 23, 14, 30, 0, 0, time.UTC)
	cases := []struct {
		name string
		in   *time.Time
		want string
	}{
		{"nil", nil, "—"},
		{"zero", &time.Time{}, "—"},
		{"set", &d, "May 23, 2026"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := viewrender.RenderDateLong(tc.in)
			if got != tc.want {
				t.Errorf("RenderDateLong(%v) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestRenderDateTime(t *testing.T) {
	d := time.Date(2026, 5, 23, 14, 30, 45, 0, time.UTC)
	cases := []struct {
		name string
		in   *time.Time
		want string
	}{
		{"nil", nil, "—"},
		{"zero", &time.Time{}, "—"},
		{"set", &d, "2026-05-23 14:30"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := viewrender.RenderDateTime(tc.in)
			if got != tc.want {
				t.Errorf("RenderDateTime(%v) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestRenderBoolYesNo(t *testing.T) {
	if got := viewrender.RenderBoolYesNo(true); got != "Yes" {
		t.Errorf("RenderBoolYesNo(true) = %q, want %q", got, "Yes")
	}
	if got := viewrender.RenderBoolYesNo(false); got != "No" {
		t.Errorf("RenderBoolYesNo(false) = %q, want %q", got, "No")
	}
}

func TestRenderBoolCheck(t *testing.T) {
	if got := viewrender.RenderBoolCheck(true); got != "✓" {
		t.Errorf("RenderBoolCheck(true) = %q, want %q", got, "✓")
	}
	if got := viewrender.RenderBoolCheck(false); got != "—" {
		t.Errorf("RenderBoolCheck(false) = %q, want %q", got, "—")
	}
}

func TestRenderRefLabel(t *testing.T) {
	cases := []struct {
		name   string
		id     string
		labels map[string]string
		want   string
	}{
		// --- empty id always → EmptyDisplay ---
		{"empty id, nil labels", "", nil, "—"},
		{"empty id, with labels", "", map[string]string{"u-1": "Ada"}, "—"},

		// --- resolved via labels → label unchanged ---
		{"id present in labels", "u-1", map[string]string{"u-1": "Ada"}, "Ada"},
		{"id present but empty label falls back", "u-1", map[string]string{"u-1": ""}, "u-1"},
		{"unicode label", "u-1", map[string]string{"u-1": "Adë 世界"}, "Adë 世界"},
		// opaque id that IS in labels returns the label, not a shortened form
		{"opaque id resolved via labels", "21f80c0cc8937fbffaae3045dac2991d", map[string]string{"21f80c0cc8937fbffaae3045dac2991d": "Invoice #001"}, "Invoice #001"},

		// --- short / structured ids → unchanged (not opaque) ---
		{"short id missing from labels", "u-2", map[string]string{"u-1": "Ada"}, "u-2"},
		{"nil labels short id", "u-1", nil, "u-1"},
		{"account code 1000", "1000", nil, "1000"},
		{"member number with hyphen", "AB-00000001", nil, "AB-00000001"},
		{"slug with hyphens", "my-account-code", nil, "my-account-code"},
		// 15 hex chars — below the ≥16 threshold, must NOT shorten
		{"15-char hex below threshold", "abcdef012345678", nil, "abcdef012345678"},

		// --- unresolvable long opaque ids → first8… ---
		// 32-char hex (MD5-style UUID without dashes)
		{"32-char hex UUID no dashes nil labels", "21f80c0cc8937fbffaae3045dac2991d", nil, "21f80c0c…"},
		// Same id absent from a non-nil labels map
		{"32-char hex absent from labels", "21f80c0cc8937fbffaae3045dac2991d", map[string]string{"u-1": "Ada"}, "21f80c0c…"},
		// 33-char hex (odd-length hex blob, still all-hex ≥16)
		{"33-char hex blob", "21f80c0cc8937fbffaae3045dac2991d7", nil, "21f80c0c…"},
		// 16-char hex — exactly at the boundary
		{"16-char hex at boundary", "abcdef0123456789", nil, "abcdef01…"},
		// Standard UUID with dashes
		{"standard UUID with dashes", "550e8400-e29b-41d4-a716-446655440000", nil, "550e8400…"},
		// UUID with uppercase hex
		{"UUID uppercase hex", "550E8400-E29B-41D4-A716-446655440000", nil, "550E8400…"},
		// ULID (26-char Crockford base32)
		{"ULID 26 chars", "01ARZ3NDEKTSV4RRFFQ69G5FAV", nil, "01ARZ3ND…"},
		// nil labels + long hex → shorten
		{"nil labels + 32-char hex", "deadbeefcafebabe0102030405060708", nil, "deadbeef…"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := viewrender.RenderRefLabel(tc.id, tc.labels)
			if got != tc.want {
				t.Errorf("RenderRefLabel(%q, %v) = %q, want %q", tc.id, tc.labels, got, tc.want)
			}
		})
	}
}

func TestRenderBadge(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		// Empty / whitespace collapses to EmptyDisplay.
		{"empty", "", "—"},
		{"whitespace only", "   ", "—"},
		// Already-title-cased or already-clean values pass through unchanged.
		{"already title-cased", "Active", "Active"},
		{"value with surrounding whitespace", "  Draft  ", "Draft"},
		// Auto-humanize: snake_case values split on "_" and are title-cased per word.
		{"single word lowercase", "draft", "Draft"},
		{"two words snake_case", "partially_paid", "Partially Paid"},
		{"three words snake_case", "in_progress_now", "In Progress Now"},
		{"single letter — auto title-case only", "m", "M"},
		{"acronym-like — auto title-case only", "bpjs", "Bpjs"},
		// Unicode input: space is not a split character; passes through.
		{"unicode no underscore", "Aktif 世界", "Aktif 世界"},
		// #4246: a segment whose leading rune is multi-byte UTF-8 must be
		// upper-cased by RUNE, not by raw byte slice — a byte-slice split
		// (p[:1]) would cut the leading rune's first byte and corrupt the
		// encoding. Report/aggregate "badge" columns render free-text,
		// unlike enum fields which are ASCII-safe by spec-validation.
		{"multi-byte leading rune already uppercase", "Ünique_city", "Ünique City"},
		{"multi-byte leading rune needs uppercasing", "école_ville", "École Ville"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := viewrender.RenderBadge(tc.in)
			if got != tc.want {
				t.Errorf("RenderBadge(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if !utf8.ValidString(got) {
				t.Errorf("RenderBadge(%q) = %q is not valid UTF-8", tc.in, got)
			}
		})
	}
}

// TestRenderBadgeLabel pins the lookup-then-fallback contract introduced
// alongside the enum_labels spec key (layer 2 of the enum-friendly-labels PR).
//
// Lookup contract: when v is found in labels and the label is non-empty,
// that label is returned unchanged (bypassing auto-humanize). When v is absent
// or the stored label is empty, RenderBadge(v) is called as the fallback.
func TestRenderBadgeLabel(t *testing.T) {
	sexLabels := map[string]string{"M": "Male", "F": "Female"}
	bpjsLabels := map[string]string{"bpjs": "BPJS"}

	cases := []struct {
		name   string
		v      string
		labels map[string]string
		want   string
	}{
		// Explicit override: single letter resolved by labels.
		{"M → Male", "M", sexLabels, "Male"},
		{"F → Female", "F", sexLabels, "Female"},
		// Acronym override: bpjs → BPJS.
		{"bpjs → BPJS", "bpjs", bpjsLabels, "BPJS"},
		// Absent from labels: fallback to RenderBadge auto-humanize.
		{"absent from labels uses RenderBadge", "partially_paid", sexLabels, "Partially Paid"},
		// Nil labels map: always falls back to RenderBadge.
		{"nil labels", "draft", nil, "Draft"},
		{"nil labels snake_case", "in_progress", nil, "In Progress"},
		// Empty value collapses via RenderBadge fallback.
		{"empty value nil labels", "", nil, "—"},
		{"empty value with labels", "", sexLabels, "—"},
		// Empty stored label falls back to RenderBadge.
		{"empty stored label falls back", "M", map[string]string{"M": ""}, "M"},
		// Key not in map falls back to RenderBadge.
		{"key not in map", "X", sexLabels, "X"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := viewrender.RenderBadgeLabel(tc.v, tc.labels)
			if got != tc.want {
				t.Errorf("RenderBadgeLabel(%q, labels) = %q, want %q", tc.v, got, tc.want)
			}
		})
	}
}

func TestRenderMoney(t *testing.T) {
	cases := []struct {
		name   string
		amount int64
		c      money.Currency
		want   string
	}{
		{"USD non-zero", 8500, money.USD, "$85.00"},
		{"IDR non-zero", 1350000, money.IDR, "Rp 1.350.000"},
		{"IDR zero (not collapsed)", 0, money.IDR, "Rp 0"},
		{"unknown currency falls through to IDR", 8500, money.Currency(""), "Rp 8.500"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := viewrender.RenderMoney(tc.amount, tc.c)
			if got != tc.want {
				t.Errorf("RenderMoney(%d, %q) = %q, want %q", tc.amount, tc.c, got, tc.want)
			}
		})
	}
}

func TestRenderMask(t *testing.T) {
	if got := viewrender.RenderMask(); got != "***" {
		t.Errorf("RenderMask() = %q, want %q", got, "***")
	}
}

// TestRenderInt64 — regression for #1923.
// Zero is a meaningful value for money/count fields; RenderInt64 must
// render 0 as "0", NOT collapse it to EmptyDisplay like RenderText does.
func TestRenderInt64(t *testing.T) {
	cases := []struct {
		name string
		in   int64
		want string
	}{
		// The bug: zero money/integer values were collapsing to "—" via RenderText.
		{"zero is preserved (not collapsed)", 0, "0"},
		{"positive", 42, "42"},
		{"large positive (money minor units)", 1350000, "1350000"},
		{"negative", -7, "-7"},
		{"negative money", -8500, "-8500"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := viewrender.RenderInt64(tc.in)
			if got != tc.want {
				t.Errorf("RenderInt64(%d) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestRenderText_StringSlice_* — regression tests for #1872.
// Before the fix, all []string inputs fell through to EmptyDisplay.

func TestRenderText_StringSlice_NonEmpty(t *testing.T) {
	if got := viewrender.RenderText([]string{"a", "b"}); got != "a, b" {
		t.Errorf("RenderText([]string{\"a\",\"b\"}) = %q, want %q", got, "a, b")
	}
}

func TestRenderText_StringSlice_Single(t *testing.T) {
	if got := viewrender.RenderText([]string{"hello"}); got != "hello" {
		t.Errorf("RenderText([]string{\"hello\"}) = %q, want %q", got, "hello")
	}
}

func TestRenderText_StringSlice_Empty(t *testing.T) {
	if got := viewrender.RenderText([]string{}); got != viewrender.EmptyDisplay {
		t.Errorf("RenderText([]string{}) = %q, want EmptyDisplay %q", got, viewrender.EmptyDisplay)
	}
}

func TestRenderText_StringSlice_Nil(t *testing.T) {
	if got := viewrender.RenderText([]string(nil)); got != viewrender.EmptyDisplay {
		t.Errorf("RenderText([]string(nil)) = %q, want EmptyDisplay %q", got, viewrender.EmptyDisplay)
	}
}

// TestRenderText_NamedStringSlice_ConvertedToPlainSlice_Renders pins the
// #3014 fix contract: the generator now emits a string-cast loop that
// converts []EnumType → []string before calling RenderText, so the plain
// []string path handles multi-value enum/tag fields correctly. This test
// verifies that the converted []string fed to RenderText produces the
// expected ", "-joined output (NOT the em-dash silent-collapse that the
// raw []domain.Tag would have produced via the Stringer fallback).
//
// The test models the generated code pattern:
//
//	ss := make([]string, len(it.Tags))
//	for i, v := range it.Tags { ss[i] = string(v) }
//	viewrender.RenderText(ss)
func TestRenderText_NamedStringSlice_ConvertedToPlainSlice_Renders(t *testing.T) {
	type Tag string
	tags := []Tag{"go", "rust", "zig"}
	// Simulate the generator's string-cast loop.
	ss := make([]string, len(tags))
	for i, v := range tags {
		ss[i] = string(v)
	}
	got := viewrender.RenderText(ss)
	want := "go, rust, zig"
	if got != want {
		t.Errorf("RenderText(converted []Tag→[]string) = %q, want %q", got, want)
	}
}

// TestRenderText_NamedStringSlice_RawFallsThrough pins that passing a raw
// named-string slice ([]Tag) directly to RenderText still returns EmptyDisplay
// — the type switch has only case []string, so []domain.Tag falls through to
// the Stringer fallback which returns EmptyDisplay (type Tag string has no
// String() method). This test documents the KNOWN GAP that the generator fix
// (#3014) works around by emitting the string-cast loop before calling
// RenderText.
func TestRenderText_NamedStringSlice_RawFallsThrough(t *testing.T) {
	type Tag string
	// Directly passing []Tag (not converted to []string) falls through
	// to EmptyDisplay — this is the documented gap that the generator
	// side-steps by converting to []string first.
	tags := []Tag{"go", "rust"}
	// Pass as any so the type switch in RenderText sees the concrete []Tag.
	got := viewrender.RenderText(any(tags))
	if got != viewrender.EmptyDisplay {
		t.Errorf("RenderText([]Tag) raw = %q, want EmptyDisplay %q (known gap — generator converts to []string before calling)", got, viewrender.EmptyDisplay)
	}
}

// TestRenderBoolYesNoCtx_* — originally regression tests for #1865,
// updated by the bilingual-toggle PR-1: the old contract (identity
// translator ⇒ the raw KEY "common.yes" renders) WAS the latent
// raw-key bug. RenderBoolYesNoCtx now routes through the i18n.TCF
// guard, so an unwired project renders the English literals — the
// full unwired/wired matrix lives in bool_yesno_i18n_test.go.

func TestRenderBoolYesNoCtx_DefaultLocale(t *testing.T) {
	// With background context and no translator registered, the TCF
	// guard detects the identity translator's key-echo and substitutes
	// the English fallback literal — never the raw key.
	got := viewrender.RenderBoolYesNoCtx(context.Background(), true)
	if got != "Yes" {
		t.Errorf("RenderBoolYesNoCtx(Background, true) = %q, want %q (TCF guard, not the raw key)", got, "Yes")
	}

	got = viewrender.RenderBoolYesNoCtx(context.Background(), false)
	if got != "No" {
		t.Errorf("RenderBoolYesNoCtx(Background, false) = %q, want %q (TCF guard, not the raw key)", got, "No")
	}
}

func TestRenderBoolYesNoCtx_NilCtx(t *testing.T) {
	// nil context must not panic; i18n.TC / FromContext handle nil ctx
	// gracefully (FromContext returns the default locale on nil).
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("RenderBoolYesNoCtx(nil, false) panicked: %v", r)
		}
	}()
	viewrender.RenderBoolYesNoCtx(nil, false) //nolint:staticcheck // SA1012: testing nil-ctx defensive path
}

// TestRenderDateShortCtx — locale-aware short date (#10). The Indonesian
// locale renders dd/mm/yyyy; en / the default locale keep the ISO YYYY-MM-DD
// form RenderDateShort produces, so existing apps are byte-stable.
//
// R5 regression: the i18n middleware lowercases the resolved locale
// ("Accept-Language: id-ID" → locale "id-id"), so the map lookup must be
// case-and-region tolerant. "id-id", "id-ID", and "id" must all yield
// dd/mm/yyyy. "en-us" and other non-Indonesian region-tagged locales must
// still yield the ISO fallback.
func TestRenderDateShortCtx(t *testing.T) {
	d := time.Date(2026, 1, 15, 14, 30, 0, 0, time.UTC)
	cases := []struct {
		name string
		ctx  context.Context
		in   *time.Time
		want string
	}{
		{"id locale dd/mm/yyyy", i18n.WithLocale(context.Background(), "id"), &d, "15/01/2026"},
		{"id-ID locale dd/mm/yyyy", i18n.WithLocale(context.Background(), "id-ID"), &d, "15/01/2026"},
		// R5: middleware-lowercased region-suffixed locale must still match Indonesian.
		{"id-id locale (middleware-lowercased) dd/mm/yyyy", i18n.WithLocale(context.Background(), "id-id"), &d, "15/01/2026"},
		{"en locale ISO (unchanged)", i18n.WithLocale(context.Background(), "en"), &d, "2026-01-15"},
		// R5: region-tagged non-Indonesian locale must fall through to ISO.
		{"en-us locale ISO (unchanged)", i18n.WithLocale(context.Background(), "en-us"), &d, "2026-01-15"},
		{"default locale ISO", context.Background(), &d, "2026-01-15"},
		{"nil ctx default locale", nil, &d, "2026-01-15"},
		{"nil time", i18n.WithLocale(context.Background(), "id"), nil, "—"},
		{"zero time", i18n.WithLocale(context.Background(), "id"), &time.Time{}, "—"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := viewrender.RenderDateShortCtx(tc.ctx, tc.in); got != tc.want { //nolint:staticcheck // SA1012: nil-ctx is an asserted defensive path
				t.Errorf("RenderDateShortCtx(%s) = %q, want %q", tc.name, got, tc.want)
			}
		})
	}
}

// TestRenderDateLongCtx — locale-aware long date (#10). Indonesian renders
// the numeric dd/mm/yyyy form; en / the default keep the US long form
// ("January 2, 2006") RenderDateLong produces.
//
// R5 regression: same middleware-lowercasing fix as TestRenderDateShortCtx —
// "id-id" and "id-ID" must both yield dd/mm/yyyy.
func TestRenderDateLongCtx(t *testing.T) {
	d := time.Date(2026, 1, 15, 14, 30, 0, 0, time.UTC)
	cases := []struct {
		name string
		ctx  context.Context
		in   *time.Time
		want string
	}{
		{"id locale dd/mm/yyyy", i18n.WithLocale(context.Background(), "id"), &d, "15/01/2026"},
		{"id-ID locale dd/mm/yyyy", i18n.WithLocale(context.Background(), "id-ID"), &d, "15/01/2026"},
		// R5: middleware-lowercased region-suffixed locale must still match Indonesian.
		{"id-id locale (middleware-lowercased) dd/mm/yyyy", i18n.WithLocale(context.Background(), "id-id"), &d, "15/01/2026"},
		{"en locale long form (unchanged)", i18n.WithLocale(context.Background(), "en"), &d, "January 15, 2026"},
		// R5: region-tagged non-Indonesian locale must fall through to the long-form fallback.
		{"en-us locale long form (unchanged)", i18n.WithLocale(context.Background(), "en-us"), &d, "January 15, 2026"},
		{"default locale long form", context.Background(), &d, "January 15, 2026"},
		{"nil ctx default locale", nil, &d, "January 15, 2026"},
		{"nil time", i18n.WithLocale(context.Background(), "id"), nil, "—"},
		{"zero time", context.Background(), &time.Time{}, "—"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := viewrender.RenderDateLongCtx(tc.ctx, tc.in); got != tc.want { //nolint:staticcheck // SA1012: nil-ctx is an asserted defensive path
				t.Errorf("RenderDateLongCtx(%s) = %q, want %q", tc.name, got, tc.want)
			}
		})
	}
}

// TestRenderDateTimeCtx — locale-aware timestamp (#10). Indonesian renders
// dd/mm/yyyy HH:MM; en / the default keep the ISO "2006-01-02 15:04" form
// RenderDateTime produces.
//
// R5 regression: same middleware-lowercasing fix as TestRenderDateShortCtx —
// "id-id" and "id-ID" must both yield dd/mm/yyyy HH:MM.
func TestRenderDateTimeCtx(t *testing.T) {
	d := time.Date(2026, 1, 15, 14, 30, 45, 0, time.UTC)
	cases := []struct {
		name string
		ctx  context.Context
		in   *time.Time
		want string
	}{
		{"id locale dd/mm/yyyy HH:MM", i18n.WithLocale(context.Background(), "id"), &d, "15/01/2026 14:30"},
		{"id-ID locale", i18n.WithLocale(context.Background(), "id-ID"), &d, "15/01/2026 14:30"},
		// R5: middleware-lowercased region-suffixed locale must still match Indonesian.
		{"id-id locale (middleware-lowercased)", i18n.WithLocale(context.Background(), "id-id"), &d, "15/01/2026 14:30"},
		{"en locale ISO (unchanged)", i18n.WithLocale(context.Background(), "en"), &d, "2026-01-15 14:30"},
		// R5: region-tagged non-Indonesian locale must fall through to ISO.
		{"en-us locale ISO (unchanged)", i18n.WithLocale(context.Background(), "en-us"), &d, "2026-01-15 14:30"},
		{"default locale ISO", context.Background(), &d, "2026-01-15 14:30"},
		{"nil ctx default locale", nil, &d, "2026-01-15 14:30"},
		{"nil time", i18n.WithLocale(context.Background(), "id"), nil, "—"},
		{"zero time", context.Background(), &time.Time{}, "—"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := viewrender.RenderDateTimeCtx(tc.ctx, tc.in); got != tc.want { //nolint:staticcheck // SA1012: nil-ctx is an asserted defensive path
				t.Errorf("RenderDateTimeCtx(%s) = %q, want %q", tc.name, got, tc.want)
			}
		})
	}
}

// TestRenderDateCtx_EnglishMultiLocale is the #4173 regression: an English
// list/detail date previously rendered raw ISO ("2026-01-15") even in a
// genuinely bilingual (id/en) deployment, while the SAME field rendered a
// deliberately-formatted dd/mm/yyyy for Indonesian — reading as an
// un-localized fallback rather than an intentional English date style. A
// request that carries the in-app locale switch's stashed supported set
// (i18n.WithSupported, >= 2 entries — what LocaleResolver stashes when the
// switch is genuinely configured) now gets a numeric mm/dd/yyyy English
// form, mirroring Indonesian's own numeric convention.
func TestRenderDateCtx_EnglishMultiLocale(t *testing.T) {
	d := time.Date(2026, 1, 15, 14, 30, 45, 0, time.UTC)
	multiLocaleEnCtx := func() context.Context {
		ctx := i18n.WithLocale(context.Background(), "en")
		return i18n.WithSupported(ctx, []i18n.Locale{"id", "en"})
	}
	t.Run("RenderDateShortCtx", func(t *testing.T) {
		if got := viewrender.RenderDateShortCtx(multiLocaleEnCtx(), &d); got != "01/15/2026" {
			t.Errorf("#4173: RenderDateShortCtx(multi-locale en) = %q, want %q", got, "01/15/2026")
		}
	})
	t.Run("RenderDateLongCtx", func(t *testing.T) {
		if got := viewrender.RenderDateLongCtx(multiLocaleEnCtx(), &d); got != "01/15/2026" {
			t.Errorf("#4173: RenderDateLongCtx(multi-locale en) = %q, want %q", got, "01/15/2026")
		}
	})
	t.Run("RenderDateTimeCtx", func(t *testing.T) {
		if got := viewrender.RenderDateTimeCtx(multiLocaleEnCtx(), &d); got != "01/15/2026 14:30" {
			t.Errorf("#4173: RenderDateTimeCtx(multi-locale en) = %q, want %q", got, "01/15/2026 14:30")
		}
	})
	// Guard: a single-supported-locale context (a project that declares
	// `locales: [en]` alone — no genuine switch, len < 2) must NOT trigger
	// the English table either — it stays byte-identical to the unwired
	// case, matching the >= 2 threshold every other locale-switch surface
	// (the chrome toggle, the auth locale links) self-suppresses on.
	t.Run("single supported locale stays ISO", func(t *testing.T) {
		ctx := i18n.WithLocale(context.Background(), "en")
		ctx = i18n.WithSupported(ctx, []i18n.Locale{"en"})
		if got := viewrender.RenderDateShortCtx(ctx, &d); got != "2026-01-15" {
			t.Errorf("#4173: RenderDateShortCtx(single-locale en) = %q, want ISO %q (unchanged)", got, "2026-01-15")
		}
	})
	// Guard: Indonesian in a genuinely bilingual context is UNCHANGED —
	// #4173 only widens the gated English table, never touches the
	// unconditional Indonesian one.
	t.Run("id in multi-locale context unchanged", func(t *testing.T) {
		ctx := i18n.WithLocale(context.Background(), "id")
		ctx = i18n.WithSupported(ctx, []i18n.Locale{"id", "en"})
		if got := viewrender.RenderDateShortCtx(ctx, &d); got != "15/01/2026" {
			t.Errorf("#4173: RenderDateShortCtx(id, multi-locale) = %q, want %q (unchanged)", got, "15/01/2026")
		}
	})
}

// TestRenderShortID pins the friendly opaque-id fallback used by the
// label-less-entity detail title and by RenderRefLabel's unresolved path: an
// empty id collapses to EmptyDisplay, a long opaque UUID/hex/ULID is truncated
// to 8 chars + "…", and a short/human-readable id passes through unchanged so a
// raw 32-char hash never leaks into a title or ref cell.
func TestRenderShortID(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", viewrender.EmptyDisplay},
		{"human_code", "AB-00000001", "AB-00000001"},
		{"short", "1000", "1000"},
		{"hex_uuid_nodash", "21f80c0cc8937fbffaae3045dac2991d", "21f80c0c…"},
		{"uuid_dashed", "550e8400-e29b-41d4-a716-446655440000", "550e8400…"},
		{"ulid", "01ARZ3NDEKTSV4RRFFQ69G5FAV", "01ARZ3ND…"},
		// #5468: all-digit natural keys are never truncated.
		{"nik_16_digits", "3174012345678901", "3174012345678901"},
		{"snowflake_19_digits", "1234567890123456789", "1234567890123456789"},
		{"digits_26_not_ulid", "31740123456789013174012345", "31740123456789013174012345"},
		{"hex16_with_letter", "3174012345678a01", "31740123…"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := viewrender.RenderShortID(c.in); got != c.want {
				t.Errorf("RenderShortID(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

// TestRenderDateLabel pins the canonical time-typed display_field label
// shape — "2000-01-02 · #0a1b2c3d" — used by the Options-endpoint
// dropdown, ref-picker combobox seed, ref-label maps, and detail-page
// <title>/<h1> whenever a spec's display_field names a time-typed field.
func TestRenderDateLabel(t *testing.T) {
	recordDate := time.Date(2000, 1, 2, 0, 0, 0, 0, time.UTC)
	uuid := "0a1b2c3d-0000-4000-8000-000000000000"
	cases := []struct {
		name string
		v    *time.Time
		id   string
		want string
	}{
		{"date_and_opaque_id", &recordDate, uuid, "2000-01-02 · #0a1b2c3d…"},
		{"date_and_short_id", &recordDate, "AB-00000001", "2000-01-02 · #AB-00000001"},
		{"nil_time_with_id", nil, uuid, "#0a1b2c3d…"},
		{"zero_time_with_id", &time.Time{}, uuid, "#0a1b2c3d…"},
		{"date_with_empty_id", &recordDate, "", "2000-01-02"},
		{"nil_time_empty_id", nil, "", viewrender.EmptyDisplay},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := viewrender.RenderDateLabel(c.v, c.id); got != c.want {
				t.Errorf("RenderDateLabel(%v, %q) = %q, want %q", c.v, c.id, got, c.want)
			}
		})
	}
}

// TestRenderOptionDateLabel pins RenderDateLabel's string-input sibling —
// used by the outbound SQL/document adapters' Options-row projection,
// which formats a time-typed display_field's date at the persistence
// boundary (no view-layer import there) and hands the plain "YYYY-MM-DD"
// (or "") string to this helper at the HTMX adapter boundary. Must
// produce the exact same shape as RenderDateLabel for the same date+id.
func TestRenderOptionDateLabel(t *testing.T) {
	uuid := "0a1b2c3d-0000-4000-8000-000000000000"
	cases := []struct {
		name string
		date string
		id   string
		want string
	}{
		{"date_and_opaque_id", "2000-01-02", uuid, "2000-01-02 · #0a1b2c3d…"},
		{"empty_date_with_id", "", uuid, "#0a1b2c3d…"},
		{"date_with_empty_id", "2000-01-02", "", "2000-01-02"},
		{"empty_date_empty_id", "", "", viewrender.EmptyDisplay},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := viewrender.RenderOptionDateLabel(c.date, c.id); got != c.want {
				t.Errorf("RenderOptionDateLabel(%q, %q) = %q, want %q", c.date, c.id, got, c.want)
			}
			// Cross-check against RenderDateLabel's *time.Time-based value
			// via RenderDateShort so both entry points agree byte-for-byte.
		})
	}
}

// TestRenderDateLabel_AgreesWithRenderOptionDateLabel cross-checks that
// both entry points produce byte-identical output for the same
// date+id — the "reuse it, do NOT fork" contract between the two
// call-site shapes (a live *time.Time vs. a pre-formatted date string).
// The string side feeds RenderDateAuto's output — the same
// exactly-midnight rule the outbound adapters' ListOptions projection
// mirrors — so the agreement holds for midnight AND non-midnight values.
func TestRenderDateLabel_AgreesWithRenderOptionDateLabel(t *testing.T) {
	id := "0a1b2c3d-0000-4000-8000-000000000000"
	for _, recordDate := range []time.Time{
		time.Date(2000, 1, 2, 0, 0, 0, 0, time.UTC),
		time.Date(2000, 1, 2, 18, 49, 7, 0, time.UTC),
	} {
		viaTime := viewrender.RenderDateLabel(&recordDate, id)
		viaString := viewrender.RenderOptionDateLabel(viewrender.RenderDateAuto(&recordDate), id)
		if viaTime != viaString {
			t.Errorf("RenderDateLabel(%v, %q) = %q, RenderOptionDateLabel(RenderDateAuto(...)) = %q — must agree", recordDate, id, viaTime, viaString)
		}
	}
}

// TestRenderDateAuto pins the time-of-day refinement of the label date
// formatter: exactly midnight (the date-only storage convention) omits
// the clock, any non-midnight time-of-day appends HH:MM. Applies to
// plain time-typed display_field labels AND to time-typed placeholder
// segments inside a composite `display:` template — same helper, no
// fork.
func TestRenderDateAuto(t *testing.T) {
	midnight := time.Date(2000, 1, 2, 0, 0, 0, 0, time.UTC)
	evening := time.Date(2000, 1, 2, 18, 49, 7, 0, time.UTC)
	firstMinute := time.Date(2000, 1, 2, 0, 0, 30, 0, time.UTC)
	cases := []struct {
		name string
		v    *time.Time
		want string
	}{
		{"exact_midnight_omits_clock", &midnight, "2000-01-02"},
		{"non_midnight_appends_hhmm", &evening, "2000-01-02 18:49"},
		{"second_past_midnight_is_not_midnight", &firstMinute, "2000-01-02 00:00"},
		{"nil", nil, viewrender.EmptyDisplay},
		{"zero", &time.Time{}, viewrender.EmptyDisplay},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := viewrender.RenderDateAuto(c.v); got != c.want {
				t.Errorf("RenderDateAuto(%v) = %q, want %q", c.v, got, c.want)
			}
		})
	}
}

// TestRenderDateLabel_NonMidnightCarriesClock pins that the canonical
// time-typed display_field label gains the HH:MM clock for values with
// a real time-of-day — the fix for "which record of 2000-01-02?" — while
// exactly-midnight values keep the pre-existing date-only shape
// byte-identical.
func TestRenderDateLabel_NonMidnightCarriesClock(t *testing.T) {
	evening := time.Date(2000, 1, 2, 18, 49, 0, 0, time.UTC)
	uuid := "0a1b2c3d-0000-4000-8000-000000000000"
	if got, want := viewrender.RenderDateLabel(&evening, uuid), "2000-01-02 18:49 · #0a1b2c3d…"; got != want {
		t.Errorf("RenderDateLabel(evening) = %q, want %q", got, want)
	}
}

// TestRenderCompositeLabel pins the shared suffix-policy helper the
// composite `display:` labels ride: "<body> · #<short-id>", with the
// same empty-state degradations as RenderDateLabel (an empty body
// renders "#<short-id>", an empty id renders the bare body, both empty
// collapse to EmptyDisplay), and byte-agreement with
// RenderOptionDateLabel for the same inputs (one helper family, no
// forks).
func TestRenderCompositeLabel(t *testing.T) {
	uuid := "0a1b2c3d-0000-4000-8000-000000000000"
	cases := []struct {
		name string
		body string
		id   string
		want string
	}{
		{"body_and_opaque_id", "Jane Example — 2000-01-02 18:49", uuid, "Jane Example — 2000-01-02 18:49 · #0a1b2c3d…"},
		{"body_and_short_id", "Jane Example", "AB-00000001", "Jane Example · #AB-00000001"},
		{"empty_body_with_id", "", uuid, "#0a1b2c3d…"},
		{"empty_display_body_with_id", viewrender.EmptyDisplay, uuid, "#0a1b2c3d…"},
		{"body_with_empty_id", "Jane Example", "", "Jane Example"},
		{"empty_body_empty_id", "", "", viewrender.EmptyDisplay},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := viewrender.RenderCompositeLabel(c.body, c.id); got != c.want {
				t.Errorf("RenderCompositeLabel(%q, %q) = %q, want %q", c.body, c.id, got, c.want)
			}
			if fromDate := viewrender.RenderOptionDateLabel(c.body, c.id); fromDate != c.want {
				t.Errorf("RenderOptionDateLabel(%q, %q) = %q — must agree with RenderCompositeLabel's %q (shared tail)", c.body, c.id, fromDate, c.want)
			}
		})
	}
}
