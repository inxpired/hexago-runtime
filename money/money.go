// Package money provides currency formatting helpers for amounts
// stored as int64 minor units (cents for USD, rupiah for IDR — IDR
// has no sub-unit in practice, so 1 rupiah = 1 minor unit).
//
// Why a runtime package: every Hexago project that displays money
// re-implements these formatters. Production commerce sites each
// register their own; pulling them into money eliminates
// the duplication and gives Hexago a stable home for future
// currency additions (EUR, GBP, JPY, SGD, MYR, etc.).
//
// Scope (today): IDR + USD. The production-validated minimum set.
// Add currencies as needed; each addition is additive (new constant +
// case branch in FormatTotal).
//
// Hexagonal-architecture note: this package is a substrate primitive
// (utility, not abstraction). Domain code is free to import it the
// same way it imports stdlib helpers. There is no Port to define
// and no implementation to swap — formatting is a pure function of
// the input.
package money

import (
	"fmt"
	"strconv"
	"strings"
)

// Currency identifies an ISO-4217-style currency. Today's set is
// the production-validated minimum (IDR for Indonesian-domestic
// pricing, USD for international). Add more as projects need them.
type Currency string

const (
	// USD is the ISO-4217 code for the United States dollar; amounts are represented as cents (int64).
	USD Currency = "USD"
	// IDR is the ISO-4217 code for the Indonesian rupiah; amounts are represented as whole rupiah (int64) since IDR has no sub-unit in practice.
	IDR Currency = "IDR"
)

// FormatIDR renders an int64 amount as an Indonesian rupiah string
// with dot-as-thousands-separator (the Indonesian convention).
//
// Examples:
//
//	FormatIDR(0)         → "0"
//	FormatIDR(85)        → "85"
//	FormatIDR(1350000)   → "1.350.000"
//	FormatIDR(-1350000)  → "-1.350.000"
//
// Negative amounts retain the leading minus sign before the digit
// grouping. The function does NOT prepend "Rp" — callers that want
// a full currency label should use FormatTotal.
func FormatIDR(amount int64) string {
	s := strconv.FormatInt(amount, 10)
	neg := false
	if strings.HasPrefix(s, "-") {
		neg = true
		s = s[1:]
	}
	if len(s) <= 3 {
		if neg {
			return "-" + s
		}
		return s
	}
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	rem := len(s) % 3
	if rem > 0 {
		b.WriteString(s[:rem])
		if len(s) > rem {
			b.WriteByte('.')
		}
	}
	for i := rem; i < len(s); i += 3 {
		b.WriteString(s[i : i+3])
		if i+3 < len(s) {
			b.WriteByte('.')
		}
	}
	return b.String()
}

// groupUSDDollars inserts comma thousands-separators into the integer
// (whole-dollar) part of a US dollar amount string.
// Input is the raw decimal representation of the whole-dollar part;
// output is the same string with commas every three digits from the right.
// Examples: "0" → "0", "85" → "85", "1000" → "1,000", "1234567" → "1,234,567".
func groupUSDDollars(s string) string {
	if len(s) <= 3 {
		return s
	}
	var b strings.Builder
	rem := len(s) % 3
	if rem > 0 {
		b.WriteString(s[:rem])
		if len(s) > rem {
			b.WriteByte(',')
		}
	}
	for i := rem; i < len(s); i += 3 {
		b.WriteString(s[i : i+3])
		if i+3 < len(s) {
			b.WriteByte(',')
		}
	}
	return b.String()
}

// FormatUSDCents renders an int64 amount of cents as a US dollar
// string with two-decimal precision, comma thousands-grouping on the
// integer part, and a leading "$".
//
// Examples:
//
//	FormatUSDCents(0)        → "$0.00"
//	FormatUSDCents(8500)     → "$85.00"
//	FormatUSDCents(8599)     → "$85.99"
//	FormatUSDCents(1000000)  → "$10,000.00"
//	FormatUSDCents(-8500)    → "$-85.00"
//
// Note: negative amounts produce "$-N,NNN.NN" rather than "-$N,NNN.NN" —
// the leading $ stays anchored. Callers concerned with accounting
// negative-prefix conventions should wrap the output themselves.
//
// The function does NOT append "USD" — callers that want the full
// currency label should use FormatTotal.
func FormatUSDCents(cents int64) string {
	neg := cents < 0
	// Compute the magnitude as uint64 to avoid int64 overflow:
	// negating math.MinInt64 via int64 arithmetic wraps back to math.MinInt64
	// (two's-complement overflow). We instead compute the magnitude as
	// uint64(-(cents+1))+1, which keeps the intermediate value in [0, MaxInt64]
	// and avoids an integer-overflow conversion (issue #2027).
	var mag uint64
	if neg {
		// Avoid int64 overflow on negation: -(cents+1) is in [0, MaxInt64]
		// for all negative cents including MinInt64 (where -(MinInt64+1)
		// = MaxInt64). The uint64 cast is safe here because safe >= 0.
		safe := -(cents + 1)   // always in [0, MaxInt64]
		mag = uint64(safe) + 1 // #nosec G115 -- safe is non-negative; see comment above
	} else {
		mag = uint64(cents)
	}
	dollars := mag / 100
	fractional := mag % 100
	// Build the formatted dollar part with comma grouping.
	dollarsStr := groupUSDDollars(strconv.FormatUint(dollars, 10))
	result := fmt.Sprintf("$%s.%02d", dollarsStr, fractional)
	if neg {
		// Insert minus after the "$" anchor.
		result = "$-" + result[1:]
	}
	return result
}

// FormatTotal renders an amount in its currency's full label form.
// Known currencies (USD, IDR) use the currency symbol only — no
// trailing ISO-4217 code — because the symbol is already unambiguous.
// An unknown currency appends the caller-supplied code as a suffix so
// a typo doesn't produce a mislabelled string.
//
// Examples:
//
//	FormatTotal(8500, USD)     → "$85.00"
//	FormatTotal(1350000, IDR)  → "Rp 1.350.000"
//	FormatTotal(0, IDR)        → "Rp 0"
//	FormatTotal(8500, "")      → "Rp 8.500"    (empty defaults to IDR)
//	FormatTotal(8500, "MYR")   → "Rp 8.500 MYR" (unknown: suffix preserved)
//
// Callers that want strict validation should check c.IsValid() before
// calling.
func FormatTotal(amount int64, c Currency) string {
	if c == USD {
		return FormatUSDCents(amount)
	}
	suffix := string(c)
	if suffix == "" || c == IDR {
		return "Rp " + FormatIDR(amount)
	}
	return "Rp " + FormatIDR(amount) + " " + suffix
}

// IsValid reports whether c is a recognized currency. Today's set
// is {USD, IDR}; expand the case as new currencies are added.
func (c Currency) IsValid() bool {
	switch c {
	case USD, IDR:
		return true
	}
	return false
}
