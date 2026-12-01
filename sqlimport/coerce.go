package sqlimport

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// ErrColumnMissing is returned by the coercion helpers when the named
// column is absent from the row map. Distinct from "present but nil"
// (which the helpers handle as the column's zero value for its type).
var ErrColumnMissing = errors.New("sqlimport: column missing")

// ErrColumnType is returned when a column is present but its underlying
// Go-side type isn't one of the shapes the coercion helper handles.
// MySQL via database/sql typically yields []byte for text columns,
// time.Time for DATETIME / TIMESTAMP, int64 for INT, float64 for
// FLOAT / DOUBLE, and string only when the driver opts in to text
// scanning (the stdlib pattern is []byte). Helpers below accept all
// four shapes plus nil; anything else surfaces as ErrColumnType.
var ErrColumnType = errors.New("sqlimport: column type")

// CoerceTimestamp parses the column at col into a time.Time, trying
// each layout in order until one parses. Use for legacy columns whose
// stored format is one of several possibilities ("2006-01-02 15:04:05"
// when written by the app, "2006-01-02" when bulk-imported, etc).
//
// If the column is already a time.Time (the standard MySQL-driver
// shape for DATETIME / TIMESTAMP), it is returned unchanged regardless
// of layouts. If it is nil, the zero time.Time is returned with no
// error — the caller can treat that as "no value" if their target
// model uses zero-value semantics.
//
// If layouts is empty, a sensible default set is used:
//
//   - time.RFC3339
//   - "2006-01-02 15:04:05"  (MySQL DATETIME without timezone)
//   - "2006-01-02"           (date-only)
//
// Errors:
//
//   - [ErrColumnMissing] if col isn't in the row.
//   - [ErrColumnType] if col is neither time.Time, string, []byte, nor nil.
//   - A parse error wrapping the last layout's failure if no layout matches.
func CoerceTimestamp(row map[string]any, col string, layouts ...string) (time.Time, error) {
	v, ok := row[col]
	if !ok {
		return time.Time{}, fmt.Errorf("%w: %q", ErrColumnMissing, col)
	}
	switch x := v.(type) {
	case nil:
		return time.Time{}, nil
	case time.Time:
		return x, nil
	case string:
		return parseTimestampString(x, layouts)
	case []byte:
		return parseTimestampString(string(x), layouts)
	default:
		return time.Time{}, fmt.Errorf("%w: %q is %T", ErrColumnType, col, v)
	}
}

// defaultTimestampLayouts is the layout set used when CoerceTimestamp's
// caller passes no explicit layouts. Order matters — RFC3339 first
// because it's the most specific (timezone) and a successful parse
// short-circuits the rest.
var defaultTimestampLayouts = []string{
	time.RFC3339,
	"2006-01-02 15:04:05",
	"2006-01-02",
}

func parseTimestampString(s string, layouts []string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, nil
	}
	if len(layouts) == 0 {
		layouts = defaultTimestampLayouts
	}
	var lastErr error
	for _, layout := range layouts {
		t, err := time.Parse(layout, s)
		if err == nil {
			return t, nil
		}
		lastErr = err
	}
	return time.Time{}, fmt.Errorf("sqlimport: parse timestamp %q: %w", s, lastErr)
}

// CoerceMoney parses a column at col into an int64 representing the
// amount in minor units (cents for USD, rupiah for IDR — IDR has no
// sub-unit so 1 rupiah = 1 minor unit). Aligns with
// [github.com/inxpired/hexago-runtime/money]'s storage convention.
//
// Accepted shapes:
//
//   - int64 — passed through unchanged. Source column is INT / BIGINT.
//   - int / int32 — converted to int64 and passed through unchanged
//     (issue #3930). Source column is a smaller integer type — e.g.
//     SMALLINT / MEDIUMINT scanned as int32, or a driver that scans
//     INT columns into a plain int rather than int64.
//   - float64 — interpreted as a major-unit (dollar/rupiah) amount and
//     converted to minor units via its shortest decimal representation,
//     rounded half-away-from-zero on the exact decimal digits — the
//     SAME rounding rule as the string path, so float64(1.005) and
//     "1.005" both yield 101. Source column is FLOAT / DOUBLE storing
//     dollars/rupiah; this is the legacy schema's "decimal stored as
//     float" pattern.
//   - float32 — rounded by the same rule as float64 (issue #3930). When
//     the shortest decimal representation at float32 precision has three
//     or more fractional digits, that form is rounded, so float32(1.005)
//     also yields 101 (issue #5924). Otherwise the exact stored value is
//     rounded, because at large magnitudes the shortest float32 form
//     drops cents the column holds (float32(1500000.125) shortens to
//     1500000.1) and above 2^24 it can name a different integer. Source
//     column is a single-precision FLOAT.
//   - string / []byte — parsed as decimal. Whitespace, leading "Rp",
//     "$", and grouping separators ("," "." or "_") are stripped.
//     The result is interpreted as minor units when integer (no
//     fractional digits) and as major units multiplied by 100 when
//     containing a single "." or "," fractional part.
//   - nil — returns 0, nil.
//
// Anything else (a driver-specific numeric type not in this list, a
// struct, etc.) returns [ErrColumnType] — see the type switch below for
// the authoritative, exhaustive set.
//
// Decimal-separator policy: the parser accepts both "." and "," as the
// fractional separator but only when there is exactly ONE of either in
// the string. "1,350,000" parses as 1_350_000 minor units (commas
// treated as grouping); "1350.50" parses as 135_050 minor units (dot
// treated as fractional, two-decimal expansion). A single COMMA
// followed by exactly three digits ("1,350") is also read as a
// thousands group — 1_350 minor units, consistent with the multi-comma
// convention — not as a decimal separator: US-formatted exports write
// thousands that way far more often than a three-decimal comma amount
// appears in money data. "1,35" (one or two trailing digits) keeps the
// decimal-comma reading. A single DOT keeps the fractional reading
// regardless of digit count ("1.350" parses as 135 minor units) —
// legacy dollars-as-DOUBLE columns format that way, and the float64
// path relies on it. Strings with mixed separators ("1.350,50" —
// Indonesian convention) are NOT auto-handled here; the caller should
// normalize first.
//
// These rules guess the convention from the text. For a column whose
// currency is known, such as one holding the output of
// [github.com/inxpired/hexago-runtime/money.FormatTotal], use
// [CoerceMoneyCurrency]: CoerceMoney reads "Rp 5.000" as 500 and rejects
// "$1,234.56".
//
// Errors:
//
//   - [ErrColumnMissing] if col isn't in the row.
//   - [ErrColumnType] if col is neither numeric, string, []byte, nor nil.
//   - A parse error wrapping strconv's failure for unparseable strings.
//   - [ErrMoneyOverflow] if the value exceeds the int64 range (float
//     path: |f| > math.MaxInt64/100; string path: integer part exceeds
//     the same bound or a rounding carry pushes it over the limit).
func CoerceMoney(row map[string]any, col string) (int64, error) {
	v, ok := row[col]
	if !ok {
		return 0, fmt.Errorf("%w: %q", ErrColumnMissing, col)
	}
	switch x := v.(type) {
	case nil:
		return 0, nil
	case int64:
		return x, nil
	case int:
		return int64(x), nil
	case int32:
		return int64(x), nil
	case float64:
		return roundFloatToCents(x)
	case float32:
		// The shortest 32-bit form is used only when it has a third
		// fractional digit to round on: widened to float64, float32(1.005)
		// reads 1.00499999523... and rounds down (#5924). A shorter 32-bit
		// form can drop digits the value holds exactly (1500000.125 reads
		// 1500000.1, 123456792 reads 123456790), so those keep 64 bits.
		f := float64(x)
		bitSize := 64
		if _, frac, _ := strings.Cut(strconv.FormatFloat(f, 'f', -1, 32), "."); len(frac) >= 3 {
			bitSize = 32
		}
		return roundFloatToCentsAt(f, bitSize)
	case string:
		return parseMoneyString(x)
	case []byte:
		return parseMoneyString(string(x))
	default:
		return 0, fmt.Errorf("%w: %q is %T", ErrColumnType, col, v)
	}
}

// ErrMoneyOverflow is returned by CoerceMoney and roundFloatToCents
// when the value exceeds the int64 range (roughly ±92.2 quadrillion
// minor units / cents). Silent int64 wrap-around is data corruption —
// reject the input explicitly so the caller can handle the error
// instead of persisting a large negative from a huge positive amount.
var ErrMoneyOverflow = errors.New("sqlimport: money value overflows int64")

// roundFloatToCents converts a float dollar-amount to int64 cents,
// half-away-from-zero (the accountant rounding rule), by formatting the
// SHORTEST decimal representation that round-trips to f
// (strconv.FormatFloat 'f'/-1) and routing it through parseMoneyString.
// That makes the float64 and string paths of CoerceMoney apply the SAME
// rounding rule on the same decimal digits (issue #3426): rounding the
// binary value arithmetically gave CoerceMoney(float64 1.005) = 100
// while CoerceMoney("1.005") = 101, because IEEE-754 stores 1.005 as
// slightly less than 1.005 — the shortest decimal representation
// restores the digits the source system meant, so both paths yield 101.
//
// A formatted float with no fractional digits ("85") gets ".00"
// appended before parsing: parseMoneyString reads a bare integer as
// MINOR units (the documented IDR convention), but a float column is
// always a major-unit amount that must scale by 100.
//
// Returns ErrMoneyOverflow for NaN, ±Inf, and any |f| too large for
// int64 cents. FormatFloat's 'f' output is always well-formed plain
// decimal ([-]digits[.digits], never exponent notation), so every
// possible parseMoneyString failure here — integer part beyond int64,
// integer part beyond math.MaxInt64/100, or a rounding carry past the
// limit — is an overflow by magnitude; all are surfaced uniformly as
// ErrMoneyOverflow.
func roundFloatToCents(f float64) (int64, error) {
	return roundFloatToCentsAt(f, 64)
}

// roundFloatToCentsAt is [roundFloatToCents] for a value of the given
// source precision: bitSize (32 or 64) selects the shortest decimal
// representation that round-trips at that precision.
func roundFloatToCentsAt(f float64, bitSize int) (int64, error) {
	// Reject NaN / ±Inf — they must never silently yield 0 or MinInt64.
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, fmt.Errorf("%w: float is %v", ErrMoneyOverflow, f)
	}
	s := strconv.FormatFloat(f, 'f', -1, bitSize)
	if !strings.Contains(s, ".") {
		s += ".00"
	}
	cents, err := parseMoneyString(s)
	if err != nil {
		return 0, fmt.Errorf("%w: float %.6g out of int64 range", ErrMoneyOverflow, f)
	}
	return cents, nil
}

// parseMoneyString parses a money-shaped string. See [CoerceMoney]
// for the accepted shapes and separator policy.
func parseMoneyString(s string) (int64, error) {
	original := s
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	// Detect a LEADING sign first, then strip the currency label, so
	// "-$12.50" / "-Rp 5.000" parse as negatives (#5452). A sign after the
	// label ("$-12.50", "Rp -5.000") is still honoured, but only one sign
	// is ever consumed: "-$-5" leaves a stray '-' that fails the digit
	// check below instead of double-negating.
	neg := false
	signSeen := false
	consumeSign := func() {
		switch {
		case strings.HasPrefix(s, "-"):
			neg, signSeen = true, true
			s = s[1:]
		case strings.HasPrefix(s, "+"):
			signSeen = true
			s = s[1:]
		}
	}
	consumeSign()
	s = strings.TrimSpace(s)
	// Strip currency labels and whitespace.
	for _, prefix := range []string{"Rp ", "Rp", "$", "USD ", "IDR "} {
		s = strings.TrimPrefix(s, prefix)
	}
	s = strings.TrimSpace(s)
	if !signSeen {
		consumeSign()
	}
	if s == "" {
		return 0, nil
	}

	// Count separators to distinguish grouping from fractional.
	dotCount := strings.Count(s, ".")
	commaCount := strings.Count(s, ",")

	var intPart, fracPart string
	fractional := false // true when a single "."/"," acted as the decimal separator
	switch {
	case dotCount == 0 && commaCount == 0:
		intPart = s
	case dotCount == 1 && commaCount == 0:
		// Single "." — fractional separator if 1-2 trailing digits,
		// otherwise grouping (e.g. "1.350.000" already had commaCount
		// > 0 case-handled below; bare "1.350" with one dot is
		// ambiguous — we treat it as fractional to match the more
		// common legacy app convention of dollars-as-DOUBLE).
		idx := strings.Index(s, ".")
		intPart, fracPart = s[:idx], s[idx+1:]
		fractional = true
	case commaCount == 1 && dotCount == 0:
		idx := strings.Index(s, ",")
		// Disambiguate decimal-comma from thousands grouping (issue
		// #3459): a single comma followed by EXACTLY three characters,
		// with at least one character before it ("1,350", "$12,500"),
		// reads as a US-style thousands group — the old unconditional
		// fractional reading silently shrank "$1,350" to 135 minor
		// units (~1/1000 of the intent). One or two trailing digits
		// keep the decimal-comma reading ("1,35" → 135; European
		// convention), as do four or more ("1,3505" is not a valid
		// grouping shape) and a leading comma (",35"). The single-DOT
		// branch above intentionally KEEPS the fractional reading for
		// three trailing digits ("1.350" → 135): that is the documented
		// dollars-as-DOUBLE convention, and roundFloatToCents depends
		// on it (shortest float representations like "1.005" routinely
		// carry three or more fractional digits).
		if idx > 0 && len(s)-idx-1 == 3 {
			intPart = s[:idx] + s[idx+1:]
		} else {
			intPart, fracPart = s[:idx], s[idx+1:]
			fractional = true
		}
	case dotCount == 0 && commaCount > 1:
		// All commas as grouping separator.
		intPart = strings.ReplaceAll(s, ",", "")
	case dotCount > 1 && commaCount == 0:
		// All dots as grouping separator (Indonesian "1.350.000").
		intPart = strings.ReplaceAll(s, ".", "")
	default:
		// Mixed separators ("1,350.50" or "1.350,50") — too ambiguous
		// without a locale hint. Surface as a parse error so the
		// caller normalizes and re-tries.
		return 0, fmt.Errorf("sqlimport: parse money %q: mixed separators", original)
	}

	// Strip any leftover underscores ("1_350_000").
	intPart = strings.ReplaceAll(intPart, "_", "")

	if intPart == "" {
		intPart = "0"
	}
	// The sign was already consumed into neg above, so the integer part
	// must be pure digits. strconv.ParseInt would silently accept a stray
	// leading "-"/"+" (e.g. the second "-" of "--1.00"), flipping the sign
	// and returning a plausible-but-wrong value with nil error; validate
	// up front so double-sign / embedded-sign input errors cleanly.
	for i := 0; i < len(intPart); i++ {
		if intPart[i] < '0' || intPart[i] > '9' {
			return 0, fmt.Errorf("sqlimport: parse money %q: non-digit byte in integer part", original)
		}
	}
	intVal, err := strconv.ParseInt(intPart, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("sqlimport: parse money %q: %w", original, err)
	}

	// A decimal separator was present but with no fractional digits after
	// it ("1." / "1,") — this is a major-unit amount, so it must be scaled
	// by 100. Normalize the empty fraction to ".00" so it routes through
	// the *100 path below rather than the no-separator early return (which
	// interprets a bare integer as minor units).
	if fractional && fracPart == "" {
		fracPart = "00"
	}

	if fracPart == "" {
		// No decimal separator at all — the integer is already in minor
		// units (the documented IDR-vs-USD convention).
		if neg {
			intVal = -intVal
		}
		return intVal, nil
	}

	// Overflow guard for the major-unit × 100 multiplication that
	// follows. If intVal > MaxInt64/100 the multiplication wraps.
	// The safe absolute limit is math.MaxInt64/100 = 92_233_720_368_547_758.
	const maxIntValForCents = math.MaxInt64 / 100
	if intVal > maxIntValForCents || intVal < -maxIntValForCents {
		return 0, fmt.Errorf("%w: string %q integer part %d out of range", ErrMoneyOverflow, original, intVal)
	}

	// Validate ALL fractional bytes (every length) before any arithmetic.
	// Without this, a non-digit third byte (e.g. 'z', '$', ' ') wraps
	// under byte subtraction (`byte - '0'`) and forces a spurious
	// round-up, and for 1-2 byte fractions strconv.ParseInt below would
	// accept a stray sign ("12.-5" → frac -5 → 1195 minor units, "1.-"
	// pads to "-0") returning a plausible-but-wrong int64 with nil
	// error (#5453).
	for i, b := range []byte(fracPart) {
		if b < '0' || b > '9' {
			return 0, fmt.Errorf("sqlimport: parse money %q: non-digit byte at fractional position %d", original, i)
		}
	}
	// Pad / truncate fractional to exactly 2 digits.
	switch {
	case len(fracPart) == 1:
		fracPart += "0"
	case len(fracPart) > 2:
		// Round at the third digit, half-away-from-zero.
		thirdDigit := fracPart[2] - '0'
		fracPart = fracPart[:2]
		if thirdDigit >= 5 {
			fracVal, err := strconv.ParseInt(fracPart, 10, 64)
			if err != nil {
				return 0, fmt.Errorf("sqlimport: parse money %q: %w", original, err)
			}
			fracVal++
			if fracVal >= 100 {
				fracVal = 0
				// Guard: intVal++ at MaxInt64/100 boundary would overflow.
				if intVal == maxIntValForCents {
					return 0, fmt.Errorf("%w: string %q rounds up past int64 max", ErrMoneyOverflow, original)
				}
				intVal++
			}
			return composeMinorUnits(intVal, fracVal, neg, original)
		}
	}
	fracVal, err := strconv.ParseInt(fracPart, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("sqlimport: parse money %q: %w", original, err)
	}
	return composeMinorUnits(intVal, fracVal, neg, original)
}

// composeMinorUnits combines a major-unit value (intVal) and a two-digit
// minor-unit remainder (fracVal in [0,99]) into a signed minor-unit total —
// intVal*100 + fracVal with the sign applied. intVal is expected to already
// be bounded to [0, math.MaxInt64/100] by the caller, so intVal*100 cannot
// overflow; the only remaining risk is the final + fracVal at the very top
// of the range (e.g. "92233720368547758.08", where intVal*100 == MaxInt64-7
// but fracVal == 8 pushes one past MaxInt64 and silently wraps to MinInt64).
// Returns ErrMoneyOverflow (wrapping original) when the total exceeds the
// int64 range. The boundary magnitude 2^63 is rejected for both signs even
// though it equals MinInt64, because computing it would overflow the positive
// intermediate before negation.
func composeMinorUnits(intVal, fracVal int64, neg bool, original string) (int64, error) {
	base := intVal * 100 // safe: caller bounds intVal <= math.MaxInt64/100
	if fracVal > math.MaxInt64-base {
		return 0, fmt.Errorf("%w: string %q value out of int64 range", ErrMoneyOverflow, original)
	}
	result := base + fracVal
	if neg {
		result = -result
	}
	return result, nil
}
