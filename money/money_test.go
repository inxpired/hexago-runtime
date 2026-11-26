package money_test

import (
	"math"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/money"
)

// TestFormatIDR pins the Indonesian-rupiah formatting contract:
// dot-as-thousands-separator, no "Rp" prefix (callers add it via
// FormatTotal), negative amounts keep the leading minus sign.
//
// Why a table-driven test: the IDR formatter has subtle boundary
// behavior at lengths ≤3, the leading-modulo split, and negative
// numbers — three independent code paths in one ~20-line function.
// Cover each path explicitly.
func TestFormatIDR(t *testing.T) {
	cases := []struct {
		name   string
		amount int64
		want   string
	}{
		{"zero", 0, "0"},
		{"single digit", 5, "5"},
		{"two digits", 85, "85"},
		{"three digits no separator", 850, "850"},
		{"four digits one separator", 1234, "1.234"},
		{"six digits", 850000, "850.000"},
		{"seven digits", 1350000, "1.350.000"},
		{"nine digits", 850000000, "850.000.000"},
		{"twelve digits (max realistic IDR amount)", 850000000000, "850.000.000.000"},
		{"negative four digits", -1234, "-1.234"},
		{"negative seven digits", -1350000, "-1.350.000"},
		{"negative single digit", -5, "-5"},
		{"negative three digits", -850, "-850"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := money.FormatIDR(tc.amount)
			if got != tc.want {
				t.Errorf("FormatIDR(%d) = %q, want %q", tc.amount, got, tc.want)
			}
		})
	}
}

// TestFormatUSDCents pins the US-dollar-from-cents formatting
// contract: leading "$", two-decimal precision, comma thousands-grouping
// on the whole-dollar part (US convention), no "USD" suffix
// (FormatTotal adds that).
func TestFormatUSDCents(t *testing.T) {
	cases := []struct {
		name  string
		cents int64
		want  string
	}{
		// Basic precision cases — fewer than 4 digits, no grouping needed.
		{"zero", 0, "$0.00"},
		{"one cent", 1, "$0.01"},
		{"ten cents", 10, "$0.10"},
		{"one dollar", 100, "$1.00"},
		{"$85.00", 8500, "$85.00"},
		{"$85.99", 8599, "$85.99"},
		{"three-digit dollars no comma", 99900, "$999.00"},
		// Grouping regression cases — ≥4 digits in whole-dollar part.
		{"exact thousand", 100000, "$1,000.00"},
		{"four-digit dollars", 10000, "$100.00"},
		{"$10,000.00", 1000000, "$10,000.00"},
		{"$1,234,567.89", 123456789, "$1,234,567.89"},
		{"nine-digit dollars", 100000000000, "$1,000,000,000.00"},
		// Negative amounts: "$-N,NNN.NN" — dollar anchor stays at front.
		{"negative $85", -8500, "$-85.00"},
		{"negative $1,000", -100000, "$-1,000.00"},
		{"negative zero", 0, "$0.00"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := money.FormatUSDCents(tc.cents)
			if got != tc.want {
				t.Errorf("FormatUSDCents(%d) = %q, want %q", tc.cents, got, tc.want)
			}
		})
	}
}

// TestFormatUSDCentsGrouping is an explicit regression guard for the
// comma thousands-grouping introduced in #1468.  It covers the exact
// boundary cases that motivated the fix: ≥4-digit dollar amount,
// exact-thousand, negative with grouping, and zero.
func TestFormatUSDCentsGrouping(t *testing.T) {
	cases := []struct {
		cents int64
		want  string
	}{
		{0, "$0.00"},                   // zero — no grouping
		{99900, "$999.00"},             // three dollars — no grouping
		{100000, "$1,000.00"},          // exact thousand
		{1000000, "$10,000.00"},        // five-digit dollars
		{100000000, "$1,000,000.00"},   // seven-digit dollars
		{123456789, "$1,234,567.89"},   // non-round, mixed cents
		{-100000, "$-1,000.00"},        // negative with grouping
		{-123456789, "$-1,234,567.89"}, // negative non-round
	}
	for _, tc := range cases {
		got := money.FormatUSDCents(tc.cents)
		if got != tc.want {
			t.Errorf("FormatUSDCents(%d) grouping = %q, want %q", tc.cents, got, tc.want)
		}
	}
}

// TestFormatTotal pins the combined-label contract: "$85.00" for USD
// (no trailing ISO code — symbol is sufficient), "Rp 1.350.000" for
// IDR. Empty currency defaults to IDR. Unknown currencies fall through
// to IDR formatting with the caller's suffix preserved (the suffix is
// the only disambiguator for unregistered currencies).
func TestFormatTotal(t *testing.T) {
	cases := []struct {
		name     string
		amount   int64
		currency money.Currency
		want     string
	}{
		{"USD zero", 0, money.USD, "$0.00"},
		{"USD $85", 8500, money.USD, "$85.00"},
		{"IDR zero", 0, money.IDR, "Rp 0"},
		{"IDR Rp 1,350,000", 1350000, money.IDR, "Rp 1.350.000"},
		{"IDR negative", -1350000, money.IDR, "Rp -1.350.000"},
		{"empty currency defaults to IDR", 8500, money.Currency(""), "Rp 8.500"},
		{"unknown currency falls through to IDR formatting with suffix preserved", 8500, money.Currency("MYR"), "Rp 8.500 MYR"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := money.FormatTotal(tc.amount, tc.currency)
			if got != tc.want {
				t.Errorf("FormatTotal(%d, %q) = %q, want %q", tc.amount, tc.currency, got, tc.want)
			}
		})
	}
}

// TestFormatTotal_NoRedundantISOForKnownCurrencies is a regression guard for
// issue #9: FormatTotal was appending the ISO-4217 code after the currency
// symbol for USD and IDR ("$85.00 USD", "Rp 1.350.000 IDR"), double-annotating
// the currency. Known currencies must NOT carry a trailing ISO code; the symbol
// is already unambiguous. Unknown currencies MUST still carry the suffix because
// it is the only disambiguator.
func TestFormatTotal_NoRedundantISOForKnownCurrencies(t *testing.T) {
	// USD: symbol "$" is sufficient — no " USD" suffix.
	if got := money.FormatTotal(8500, money.USD); strings.HasSuffix(got, " USD") {
		t.Errorf("#9 regression: FormatTotal(8500, USD) = %q — must not end with \" USD\"", got)
	}
	// IDR: symbol "Rp" is sufficient — no " IDR" suffix.
	if got := money.FormatTotal(1350000, money.IDR); strings.HasSuffix(got, " IDR") {
		t.Errorf("#9 regression: FormatTotal(1350000, IDR) = %q — must not end with \" IDR\"", got)
	}
	// Empty string defaults to IDR — likewise no redundant suffix.
	if got := money.FormatTotal(8500, money.Currency("")); strings.HasSuffix(got, " IDR") {
		t.Errorf("#9 regression: FormatTotal(8500, \"\") = %q — must not end with \" IDR\"", got)
	}
	// Unknown currency MYR: the suffix IS the only disambiguator — must be kept.
	if got := money.FormatTotal(8500, money.Currency("MYR")); !strings.HasSuffix(got, " MYR") {
		t.Errorf("#9 regression: FormatTotal(8500, MYR) = %q — unknown currency must retain \" MYR\" suffix", got)
	}
}

// TestFormatUSDCents_MinInt64 is a regression guard for issue #2027:
// FormatUSDCents(math.MinInt64) overflowed because negating math.MinInt64
// via int64 arithmetic (-cents where cents==MinInt64) wraps back to MinInt64
// (two's-complement overflow), producing garbled output.
//
// Design property: FormatUSDCents must return a well-formed "$-NNN.NN" string
// for math.MinInt64 — the overflow-safe path must yield the correct magnitude
// 9223372036854775808 (= MaxInt64 + 1) and thus "$-92,233,720,368,547,758.08".
func TestFormatUSDCents_MinInt64(t *testing.T) {
	got := money.FormatUSDCents(math.MinInt64)
	// MinInt64 = -9223372036854775808 cents = -92233720368547758.08 dollars
	want := "$-92,233,720,368,547,758.08"
	if got != want {
		t.Errorf("#2027 regression: FormatUSDCents(math.MinInt64) = %q, want %q", got, want)
	}
}

// TestCurrencyIsValid pins the closed-set membership: USD and IDR
// are valid; everything else (including the empty string) is not.
// Callers that want strict validation use this; FormatTotal is
// permissive by design.
func TestCurrencyIsValid(t *testing.T) {
	cases := []struct {
		name string
		c    money.Currency
		want bool
	}{
		{"USD", money.USD, true},
		{"IDR", money.IDR, true},
		{"empty", money.Currency(""), false},
		{"unknown MYR", money.Currency("MYR"), false},
		{"lowercase usd (case-sensitive)", money.Currency("usd"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.c.IsValid()
			if got != tc.want {
				t.Errorf("Currency(%q).IsValid() = %v, want %v", tc.c, got, tc.want)
			}
		})
	}
}
