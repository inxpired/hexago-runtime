package sqlimport

import (
	"errors"
	"math"
	"testing"
	"time"
)

// TestCoerceMoney_SignBeforeCurrencyPrefix pins that a leading sign is
// detected before the currency label is stripped, so negative refunds parse.
func TestCoerceMoney_SignBeforeCurrencyPrefix(t *testing.T) {
	ok := map[string]int64{
		"-$12.50":        -1250,
		"-Rp 5.000.000":  -5000000,
		"-Rp5.000.000":   -5000000,
		"-USD 3.25":      -325,
		"-IDR 1.000.000": -1000000,
		"+$12.50":        1250,
		"$-12.50":        -1250, // sign after the label still honoured
		"Rp -5.000.000":  -5000000,
		"$12.50":         1250,
		"Rp 5.000.000":   5000000,
		" -$1.00 ":       -100,
		"-1.50":          -150,
	}
	for in, want := range ok {
		got, err := CoerceMoney(map[string]any{"v": in}, "v")
		if err != nil || got != want {
			t.Errorf("CoerceMoney(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	// A second sign is never double-consumed into a flipped value.
	for _, in := range []string{"-$-5.00", "--$5.00", "-$+5.00"} {
		if got, err := CoerceMoney(map[string]any{"v": in}, "v"); err == nil {
			t.Errorf("CoerceMoney(%q) = %d, nil; want error", in, got)
		}
	}
}

// TestCoerceMoney_RejectsSignedShortFraction pins that every fractional
// byte must be a digit regardless of length.
func TestCoerceMoney_RejectsSignedShortFraction(t *testing.T) {
	for _, in := range []string{"12.-5", "1.-", "1.+5", "1.5-", "1.a", "1.-5", "1,-5", "1.5z", "12.-50"} {
		if got, err := CoerceMoney(map[string]any{"v": in}, "v"); err == nil {
			t.Errorf("CoerceMoney(%q) = %d, nil; want error", in, got)
		}
	}
	for in, want := range map[string]int64{"12.5": 1250, "12.05": 1205, "12.99": 1299, "12.995": 1300, "1.": 100} {
		got, err := CoerceMoney(map[string]any{"v": in}, "v")
		if err != nil || got != want {
			t.Errorf("CoerceMoney(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
}

func TestCoerceTimestamp_PassesThroughTimeTime(t *testing.T) {
	want := time.Date(2026, 5, 10, 12, 30, 45, 0, time.UTC)
	row := map[string]any{"created_at": want}
	got, err := CoerceTimestamp(row, "created_at")
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if !got.Equal(want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestCoerceTimestamp_NilColumn_ReturnsZeroTime(t *testing.T) {
	row := map[string]any{"created_at": nil}
	got, err := CoerceTimestamp(row, "created_at")
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if !got.IsZero() {
		t.Errorf("got %v, want zero time", got)
	}
}

func TestCoerceTimestamp_StringWithDefaultLayouts(t *testing.T) {
	cases := map[string]time.Time{
		"2026-05-10T12:30:45Z": time.Date(2026, 5, 10, 12, 30, 45, 0, time.UTC),
		"2026-05-10 12:30:45":  time.Date(2026, 5, 10, 12, 30, 45, 0, time.UTC),
		"2026-05-10":           time.Date(2026, 5, 10, 0, 0, 0, 0, time.UTC),
	}
	for in, want := range cases {
		row := map[string]any{"col": in}
		got, err := CoerceTimestamp(row, "col")
		if err != nil {
			t.Errorf("CoerceTimestamp(%q): err %v", in, err)
			continue
		}
		if !got.Equal(want) {
			t.Errorf("CoerceTimestamp(%q): got %v, want %v", in, got, want)
		}
	}
}

func TestCoerceTimestamp_BytesWithDefaultLayouts(t *testing.T) {
	row := map[string]any{"col": []byte("2026-05-10 12:30:45")}
	got, err := CoerceTimestamp(row, "col")
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	want := time.Date(2026, 5, 10, 12, 30, 45, 0, time.UTC)
	if !got.Equal(want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestCoerceTimestamp_EmptyString_ReturnsZeroTime(t *testing.T) {
	row := map[string]any{"col": "  "}
	got, err := CoerceTimestamp(row, "col")
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if !got.IsZero() {
		t.Errorf("got %v, want zero", got)
	}
}

func TestCoerceTimestamp_CustomLayouts(t *testing.T) {
	row := map[string]any{"col": "10/05/2026"}
	got, err := CoerceTimestamp(row, "col", "02/01/2006")
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	want := time.Date(2026, 5, 10, 0, 0, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestCoerceTimestamp_ParseError_WrapsLast(t *testing.T) {
	row := map[string]any{"col": "definitely-not-a-date"}
	_, err := CoerceTimestamp(row, "col")
	if err == nil {
		t.Fatal("got nil err, want parse error")
	}
}

func TestCoerceTimestamp_MissingColumn(t *testing.T) {
	_, err := CoerceTimestamp(map[string]any{}, "col")
	if !errors.Is(err, ErrColumnMissing) {
		t.Errorf("got %v, want ErrColumnMissing", err)
	}
}

func TestCoerceTimestamp_WrongType(t *testing.T) {
	row := map[string]any{"col": 12345}
	_, err := CoerceTimestamp(row, "col")
	if !errors.Is(err, ErrColumnType) {
		t.Errorf("got %v, want ErrColumnType", err)
	}
}

func TestCoerceMoney_Int64_PassesThrough(t *testing.T) {
	row := map[string]any{"price": int64(1350000)}
	got, err := CoerceMoney(row, "price")
	if err != nil || got != 1350000 {
		t.Errorf("got (%d, %v), want (1350000, nil)", got, err)
	}
}

func TestCoerceMoney_IntVariants(t *testing.T) {
	for label, row := range map[string]map[string]any{
		"int":   {"v": 42},
		"int32": {"v": int32(42)},
	} {
		got, err := CoerceMoney(row, "v")
		if err != nil || got != 42 {
			t.Errorf("%s: got (%d, %v), want (42, nil)", label, got, err)
		}
	}
}

// TestCoerceMoney_AcceptedShapesGodocMatchesSwitch is the regression pin:
// CoerceMoney's "Accepted shapes" godoc previously
// listed only int64/float64/string/[]byte/nil, omitting int/int32/float32
// even though the type switch below has always handled all three. This
// test exercises exactly the three previously-undocumented shapes so a
// future edit that drops one of them from the switch (making the fixed
// godoc lie again) fails here, not just in TestCoerceMoney_IntVariants /
// TestCoerceMoney_Float32 individually.
func TestCoerceMoney_AcceptedShapesGodocMatchesSwitch(t *testing.T) {
	cases := []struct {
		label string
		v     any
		want  int64
	}{
		{"int", 42, 42},                   // minor units, passed through
		{"int32", int32(42), 42},          // minor units, passed through
		{"float32", float32(42.00), 4200}, // major units, ×100
	}
	for _, tc := range cases {
		row := map[string]any{"v": tc.v}
		got, err := CoerceMoney(row, "v")
		if err != nil {
			t.Errorf("#3930 %s: CoerceMoney(%v) returned %v, want nil error (this shape is documented as accepted)", tc.label, tc.v, err)
			continue
		}
		if got != tc.want {
			t.Errorf("#3930 %s: CoerceMoney(%v) = %d, want %d", tc.label, tc.v, got, tc.want)
		}
	}
}

func TestCoerceMoney_Float_RoundsToCents(t *testing.T) {
	cases := map[float64]int64{
		85.00:  8500,
		85.99:  8599,
		85.995: 8600, // rounds up
		85.994: 8599, // rounds down
		-85.50: -8550,
	}
	for in, want := range cases {
		row := map[string]any{"v": in}
		got, err := CoerceMoney(row, "v")
		if err != nil {
			t.Errorf("CoerceMoney(%v): err %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("CoerceMoney(%v): got %d, want %d", in, got, want)
		}
	}
}

func TestCoerceMoney_Float32(t *testing.T) {
	row := map[string]any{"v": float32(85.50)}
	got, err := CoerceMoney(row, "v")
	if err != nil || got != 8550 {
		t.Errorf("got (%d, %v), want (8550, nil)", got, err)
	}
}

func TestCoerceMoney_Nil_ReturnsZero(t *testing.T) {
	row := map[string]any{"v": nil}
	got, err := CoerceMoney(row, "v")
	if err != nil || got != 0 {
		t.Errorf("got (%d, %v), want (0, nil)", got, err)
	}
}

func TestCoerceMoney_EmptyString(t *testing.T) {
	row := map[string]any{"v": "   "}
	got, err := CoerceMoney(row, "v")
	if err != nil || got != 0 {
		t.Errorf("got (%d, %v), want (0, nil)", got, err)
	}
}

func TestCoerceMoney_StringInteger(t *testing.T) {
	row := map[string]any{"v": "1350000"}
	got, err := CoerceMoney(row, "v")
	if err != nil || got != 1350000 {
		t.Errorf("got (%d, %v), want (1350000, nil)", got, err)
	}
}

func TestCoerceMoney_StringWithDecimal(t *testing.T) {
	cases := map[string]int64{
		"1350.50": 135050,
		"85.99":   8599,
		"85.0":    8500,
		"85":      85, // integer; treated as minor units
		"0.05":    5,
		"-85.50":  -8550,
		"+85.50":  8550,
		"85.995":  8600, // half-away-from-zero rounding
		"85.994":  8599,
		"99.999":  10000, // carry into integer part
	}
	for in, want := range cases {
		row := map[string]any{"v": in}
		got, err := CoerceMoney(row, "v")
		if err != nil {
			t.Errorf("CoerceMoney(%q): err %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("CoerceMoney(%q): got %d, want %d", in, got, want)
		}
	}
}

func TestCoerceMoney_StringWithGrouping(t *testing.T) {
	cases := map[string]int64{
		"1,350,000": 1350000, // US grouping
		"1.350.000": 1350000, // Indonesian grouping
		"1_350_000": 1350000, // underscore grouping
	}
	for in, want := range cases {
		row := map[string]any{"v": in}
		got, err := CoerceMoney(row, "v")
		if err != nil {
			t.Errorf("CoerceMoney(%q): err %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("CoerceMoney(%q): got %d, want %d", in, got, want)
		}
	}
}

func TestCoerceMoney_StringWithCurrencyPrefix(t *testing.T) {
	cases := map[string]int64{
		"Rp 1.350.000": 1350000,
		"Rp1350000":    1350000,
		"$85.00":       8500,
		"USD 85.00":    8500,
		"IDR 1350000":  1350000,
	}
	for in, want := range cases {
		row := map[string]any{"v": in}
		got, err := CoerceMoney(row, "v")
		if err != nil {
			t.Errorf("CoerceMoney(%q): err %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("CoerceMoney(%q): got %d, want %d", in, got, want)
		}
	}
}

func TestCoerceMoney_StringMixedSeparators_Errors(t *testing.T) {
	cases := []string{"1.350,50", "1,350.50"}
	for _, in := range cases {
		row := map[string]any{"v": in}
		_, err := CoerceMoney(row, "v")
		if err == nil {
			t.Errorf("CoerceMoney(%q): got nil err, want mixed-separators error", in)
		}
	}
}

func TestCoerceMoney_StringInvalid(t *testing.T) {
	row := map[string]any{"v": "not-a-number"}
	_, err := CoerceMoney(row, "v")
	if err == nil {
		t.Error("got nil err, want parse error")
	}
}

func TestCoerceMoney_BytesParsedSameAsString(t *testing.T) {
	row := map[string]any{"v": []byte("1.350.000")}
	got, err := CoerceMoney(row, "v")
	if err != nil || got != 1350000 {
		t.Errorf("got (%d, %v), want (1350000, nil)", got, err)
	}
}

// TestCoerceMoney_StringFractionalAndEdges pins the fractional /
// sign / leading-separator / round-cascade / empty-after-prefix
// branches of parseMoneyString. Values are cents (int*100+frac when
// a fractional part exists; the bare integer otherwise — the
// documented IDR-vs-USD convention).
func TestCoerceMoney_StringFractionalAndEdges(t *testing.T) {
	cases := map[string]int64{
		"12.5":   1250,  // 1 frac digit → padded to "50"
		"1.50":   150,   // exact 2 frac
		".50":    50,    // leading separator → intPart "" → "0"
		"12.345": 1235,  // 3rd digit 5 → round half-up
		"1.999":  200,   // round cascade: frac 99→100 carries into int
		"-12.34": -1234, // negative sign
		"+1.000": 100,   // plus sign; single dot treated as fractional
		"Rp ":    0,     // empty after currency-prefix strip
		"$":      0,     // empty after symbol strip
	}
	for in, want := range cases {
		row := map[string]any{"v": in}
		got, err := CoerceMoney(row, "v")
		if err != nil {
			t.Errorf("CoerceMoney(%q): unexpected err %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("CoerceMoney(%q): got %d, want %d", in, got, want)
		}
	}
}

func TestCoerceMoney_MissingColumn(t *testing.T) {
	_, err := CoerceMoney(map[string]any{}, "v")
	if !errors.Is(err, ErrColumnMissing) {
		t.Errorf("got %v, want ErrColumnMissing", err)
	}
}

func TestCoerceMoney_WrongType(t *testing.T) {
	row := map[string]any{"v": struct{}{}}
	_, err := CoerceMoney(row, "v")
	if !errors.Is(err, ErrColumnType) {
		t.Errorf("got %v, want ErrColumnType", err)
	}
}

// TestCoerceMoney_NonDigitThirdFractionalByteIsError is the regression
// test for the bug where a 3rd fractional byte that is not '0'..'9'
// caused byte-arithmetic wrap/overflow, forced a round-up, and returned
// a plausible-but-wrong int64 with nil error. Legacy migration strings
// like '85.50z', '1.50$', '99.50 USD' silently loaded +1-cent corrupted
// amounts.
//
// After the fix, any non-digit in the fractional part must be rejected
// with an error. Valid 2-decimal strings must still parse correctly.
func TestCoerceMoney_NonDigitThirdFractionalByteIsError(t *testing.T) {
	invalid := []string{
		"85.50z",
		"1.50$",
		"99.50 USD",
		"10.50a",
		"10.50/",
		"85.50:",
	}
	for _, in := range invalid {
		row := map[string]any{"v": in}
		got, err := CoerceMoney(row, "v")
		if err == nil {
			t.Errorf("CoerceMoney(%q): got (%d, nil), want non-nil error (non-digit in fractional part)", in, got)
		}
	}

	// Valid cases must still parse correctly.
	valid := map[string]int64{
		"85.50":  8550,
		"1.50":   150,
		"99.50":  9950,
		"85.995": 8600, // 3rd digit is '5', a valid digit → rounds up
		"85.994": 8599, // 3rd digit is '4', a valid digit → rounds down
	}
	for in, want := range valid {
		row := map[string]any{"v": in}
		got, err := CoerceMoney(row, "v")
		if err != nil {
			t.Errorf("CoerceMoney(%q): unexpected err %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("CoerceMoney(%q): got %d, want %d", in, got, want)
		}
	}
}

// TestCoerceMoney_DoubleSignRejected is the regression test
// (first half): a string with a second sign after the one consumed into the
// sign flag — "--1.00", "-+1.00", "+-1.00", "++1" — must error rather than
// letting strconv.ParseInt silently accept the stray "-"/"+" in the integer
// part and flip the sign (which turned "--1.00" into +100 with nil error).
// Design property: the integer part is pure digits; anything else is invalid.
func TestCoerceMoney_DoubleSignRejected(t *testing.T) {
	invalid := []string{
		"--1.00", // double minus → previously parsed to +100
		"-+1.00", // minus then plus
		"+-1.00", // plus then minus
		"++1",    // double plus, no fraction
		"--1",    // double minus, no fraction
		"-1-2.00",
	}
	for _, in := range invalid {
		row := map[string]any{"v": in}
		got, err := CoerceMoney(row, "v")
		if err == nil {
			t.Errorf("CoerceMoney(%q): got (%d, nil), want non-nil error (stray sign in integer part)", in, got)
		}
	}
	// A single leading sign must still parse correctly.
	valid := map[string]int64{
		"-1.00": -100,
		"+1.00": 100,
		"-1":    -1,
	}
	for in, want := range valid {
		row := map[string]any{"v": in}
		got, err := CoerceMoney(row, "v")
		if err != nil {
			t.Errorf("CoerceMoney(%q): unexpected err %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("CoerceMoney(%q): got %d, want %d", in, got, want)
		}
	}
}

// TestCoerceMoney_TrailingSeparatorScalesToMajorUnits is the regression test
// for the second half: a trailing decimal separator with no digits
// after it ("1." / "1,") denotes a whole major-unit amount and must scale by
// 100. Previously the empty-fraction early return skipped the *100 conversion
// and returned the integer as minor units (so "1." wrongly gave 1). A bare
// integer with NO separator still means minor units — that distinction is the
// design property being pinned.
func TestCoerceMoney_TrailingSeparatorScalesToMajorUnits(t *testing.T) {
	cases := map[string]int64{
		"1.":   100,  // trailing dot → 1 major unit → 100 minor
		"1,":   100,  // trailing comma → same
		"85.":  8500, // larger integer part
		"0.":   0,    // zero major units
		"-5.":  -500, // negative major units
		"150":  150,  // NO separator → minor units, unchanged
		"-150": -150, // NO separator, negative → minor units
	}
	for in, want := range cases {
		row := map[string]any{"v": in}
		got, err := CoerceMoney(row, "v")
		if err != nil {
			t.Errorf("CoerceMoney(%q): unexpected err %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("CoerceMoney(%q): got %d, want %d", in, got, want)
		}
	}
}

// TestCoerceMoney_StringFractionalBoundaryOverflow is the regression test for
// at intVal == math.MaxInt64/100 the intVal*100 + fracVal
// composition can exceed MaxInt64 by way of the fractional addend, silently
// wrapping to MinInt64 with nil error. This covers BOTH the non-rounding path
// (2-digit fraction) and the rounding path (3+ digit fraction whose rounded
// value still overflows). The strict-`>` integer-part guard let the boundary
// integer through; the post-multiply guard is what must catch it.
func TestCoerceMoney_StringFractionalBoundaryOverflow(t *testing.T) {
	overflow := []string{
		"92233720368547758.08",  // non-rounding path: 100*int+8 > MaxInt64
		"92233720368547758.089", // rounding path: rounds to .09, still overflows
		"-92233720368547758.08", // negative counterpart (magnitude overflows first)
		"92233720368547758.10",  // clearly past the boundary
	}
	for _, s := range overflow {
		row := map[string]any{"v": s}
		got, err := CoerceMoney(row, "v")
		if err == nil {
			t.Errorf("CoerceMoney(%q): got (%d, nil), want ErrMoneyOverflow", s, got)
			continue
		}
		if !errors.Is(err, ErrMoneyOverflow) {
			t.Errorf("CoerceMoney(%q): got err=%v, want errors.Is(err, ErrMoneyOverflow)", s, err)
		}
	}
	// The largest value that fits exactly must still succeed:
	// 92233720368547758*100 + 7 == math.MaxInt64.
	safe := map[string]int64{
		"92233720368547758.07": math.MaxInt64,
		"92233720368547758.00": 9223372036854775800,
	}
	for s, want := range safe {
		row := map[string]any{"v": s}
		got, err := CoerceMoney(row, "v")
		if err != nil {
			t.Errorf("CoerceMoney(%q): unexpected err %v (expected safe)", s, err)
			continue
		}
		if got != want {
			t.Errorf("CoerceMoney(%q): got %d, want %d", s, got, want)
		}
	}
}

// TestRoundFloatToCents_MaxSafeBoundaryOverflow is the regression test for
// the old guard used maxSafe = float64(math.MaxInt64)/100, but
// float64(math.MaxInt64) rounds UP to 2^63, so f == maxSafe passed the strict
// `>` check and f*100 landed on 2^63 — one past int64's max — and int64(2^63)
// silently produced MinInt64 with nil error. The guard must reject it.
func TestRoundFloatToCents_MaxSafeBoundaryOverflow(t *testing.T) {
	maxSafe := float64(math.MaxInt64) / 100 // == 2^63/100 after IEEE-754 rounding
	got, err := roundFloatToCents(maxSafe)
	if err == nil {
		t.Errorf("roundFloatToCents(%v): got (%d, nil), want ErrMoneyOverflow", maxSafe, got)
	} else if !errors.Is(err, ErrMoneyOverflow) {
		t.Errorf("roundFloatToCents(%v): got err=%v, want ErrMoneyOverflow", maxSafe, err)
	}
	// The same value routed through CoerceMoney's float path must also error.
	row := map[string]any{"v": maxSafe}
	if _, err := CoerceMoney(row, "v"); !errors.Is(err, ErrMoneyOverflow) {
		t.Errorf("CoerceMoney(float=maxSafe): got err=%v, want ErrMoneyOverflow", err)
	}
	// A value comfortably inside the range must still round correctly.
	if got, err := roundFloatToCents(1e15); err != nil || got != 100000000000000000 {
		t.Errorf("roundFloatToCents(1e15): got (%d, %v), want (100000000000000000, nil)", got, err)
	}
}

func TestRoundFloatToCents(t *testing.T) {
	// Note: 1.005 isn't exactly representable in IEEE-754 (it's stored
	// slightly below 1.005), so ARITHMETIC rounding used to produce 100
	// while the string path gave 101. The float path now
	// rounds half-away-from-zero on the shortest decimal representation
	// — the same rule as the string path — so 1.005 → 101.
	cases := map[float64]int64{
		0:       0,
		1.25:    125,
		-1.25:   -125,
		0.001:   0,
		-0.001:  0,
		1.005:   101, // .xx5 boundary: must match CoerceMoney("1.005")
		100.006: 10001,
		100.004: 10000,
	}
	for in, want := range cases {
		got, err := roundFloatToCents(in)
		if err != nil {
			t.Errorf("roundFloatToCents(%v): unexpected err %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("roundFloatToCents(%v): got %d, want %d", in, got, want)
		}
	}
}

// TestCoerceMoney_FloatOverflow_ReturnsError is the FAILING-FIRST test for
// large float inputs that would wrap int64 must return
// ErrMoneyOverflow, not a large negative int64. Before the fix,
// int64(f*100+0.5) for f > ~9.22e16 yielded MinInt64 with nil error.
//
// Note on float64 precision: float64(math.MaxInt64)/100 rounds up to
// 9.2233720368547760e+16 in IEEE-754. Values close to but just above this
// boundary (e.g. maxSafe+1) may alias to the same float64 bit pattern. We
// test values that are unambiguously above the limit (9.3e16, 1e18, etc.)
// where the float64 representation is definitively > maxSafe.
func TestCoerceMoney_FloatOverflow_ReturnsError(t *testing.T) {
	overflow := []float64{
		9.3e16,       // above maxSafe (≈9.22e16) — unambiguous overflow
		1e17,         // 100 quadrillion
		1e18,         // 1 quintillion
		9.23e16,      // just over maxSafe in float64 representation
		-9.3e16,      // negative counterpart
		-1e18,        // large negative
		math.Inf(1),  // +Inf
		math.Inf(-1), // -Inf
		math.NaN(),   // NaN
	}
	for _, f := range overflow {
		row := map[string]any{"v": f}
		got, err := CoerceMoney(row, "v")
		if err == nil {
			t.Errorf("CoerceMoney(float64=%v): got (%d, nil), want ErrMoneyOverflow", f, got)
			continue
		}
		if !errors.Is(err, ErrMoneyOverflow) {
			t.Errorf("CoerceMoney(float64=%v): got err=%v, want errors.Is(err, ErrMoneyOverflow)", f, err)
		}
	}

	// Values inside the safe range must still succeed.
	safe := []float64{9.22e16, -9.22e16, 1e15, -1e15, 0, 85.99}
	for _, f := range safe {
		row := map[string]any{"v": f}
		_, err := CoerceMoney(row, "v")
		if err != nil {
			t.Errorf("CoerceMoney(float64=%v): unexpected err %v", f, err)
		}
	}
}

// TestCoerceMoney_Float32Overflow_ReturnsError ensures the float32 path
// also surfaces ErrMoneyOverflow for values outside the safe range.
// float32 max (~3.4e38) exceeds math.MaxInt64/100 so this path is reachable.
func TestCoerceMoney_Float32Overflow_ReturnsError(t *testing.T) {
	// float32(math.MaxFloat32) ≈ 3.4e38, far above the int64/100 limit.
	row := map[string]any{"v": float32(math.MaxFloat32)}
	got, err := CoerceMoney(row, "v")
	if err == nil {
		t.Errorf("CoerceMoney(float32=MaxFloat32): got (%d, nil), want ErrMoneyOverflow", got)
	} else if !errors.Is(err, ErrMoneyOverflow) {
		t.Errorf("CoerceMoney(float32=MaxFloat32): got err=%v, want ErrMoneyOverflow", err)
	}
}

// TestCoerceMoney_StringOverflow_ReturnsError is the FAILING-FIRST test for
// the string path: a near-MaxInt64 integer money string must
// return ErrMoneyOverflow, not a silently-wrapped negative. Specifically:
//   - A string like "92233720368547759.00" (intVal > MaxInt64/100) → overflow.
//   - A string like "92233720368547758.995" (intVal == MaxInt64/100, rounds up) → overflow.
//   - A plain integer string like "92233720368547759" (> MaxInt64) → parse error from strconv.
func TestCoerceMoney_StringOverflow_ReturnsError(t *testing.T) {
	// math.MaxInt64 / 100 = 92_233_720_368_547_758 (the max safe integer part).
	// One beyond that: 92_233_720_368_547_759
	overflow := []string{
		"92233720368547759.00",  // intVal > maxIntValForCents
		"92233720368547758.995", // intVal == maxIntValForCents, rounds up → overflow
		"-92233720368547759.00", // negative counterpart
	}
	for _, s := range overflow {
		row := map[string]any{"v": s}
		got, err := CoerceMoney(row, "v")
		if err == nil {
			t.Errorf("CoerceMoney(%q): got (%d, nil), want ErrMoneyOverflow", s, got)
			continue
		}
		if !errors.Is(err, ErrMoneyOverflow) {
			t.Errorf("CoerceMoney(%q): got err=%v, want errors.Is(err, ErrMoneyOverflow)", s, err)
		}
	}

	// Near-boundary values that ARE safe must still succeed.
	safe := []string{
		"92233720368547758.00", // exactly maxIntValForCents, no fractional overflow
		"92233720368547757.99", // one below, rounds down
	}
	for _, s := range safe {
		row := map[string]any{"v": s}
		_, err := CoerceMoney(row, "v")
		if err != nil {
			t.Errorf("CoerceMoney(%q): unexpected err %v (expected safe)", s, err)
		}
	}
}

// TestCoerceMoney_FloatAndStringPathsAgreeAtHalfCentBoundary is the
// regression test: CoerceMoney over float64 and over the
// equivalent decimal string must produce the SAME minor-unit result at the
// .xx5 rounding boundary. Before the fix the float path rounded the binary
// approximation arithmetically (float64 1.005 → 100, because IEEE-754
// stores 1.005 slightly below 1.005) while the string path rounded the
// decimal digits ("1.005" → 101) — mixed-source imports of the same
// conceptual value silently disagreed by one cent. Design property: ONE
// rounding rule — half-away-from-zero on the exact decimal digits — for
// both paths.
func TestCoerceMoney_FloatAndStringPathsAgreeAtHalfCentBoundary(t *testing.T) {
	cases := []struct {
		f    float64
		s    string
		want int64
	}{
		{1.005, "1.005", 101},       // the reported divergence: float path was 100
		{2.675, "2.675", 268},       // classic FP-below-.675 case; both round up
		{0.125, "0.125", 13},        // exactly representable half; rounds up
		{0.005, "0.005", 1},         // zero integer part at the boundary
		{1.015, "1.015", 102},       // FP stores it below .015; decimal digits win
		{1.025, "1.025", 103},       // FP stores it below .025; decimal digits win
		{85.995, "85.995", 8600},    // carry into the integer part
		{-1.005, "-1.005", -101},    // half-AWAY-from-zero on the negative side
		{100.004, "100.004", 10000}, // below the half boundary: no round-up
	}
	for _, tc := range cases {
		fGot, fErr := CoerceMoney(map[string]any{"v": tc.f}, "v")
		sGot, sErr := CoerceMoney(map[string]any{"v": tc.s}, "v")
		if fErr != nil || sErr != nil {
			t.Errorf("CoerceMoney(%v / %q): unexpected errs (%v, %v)", tc.f, tc.s, fErr, sErr)
			continue
		}
		if fGot != tc.want || sGot != tc.want {
			t.Errorf("CoerceMoney(float64 %v) = %d, CoerceMoney(%q) = %d, want both %d",
				tc.f, fGot, tc.s, sGot, tc.want)
		}
	}
}

// TestCoerceMoney_SingleCommaThousandsVsDecimal is the regression test for
// a single comma followed by exactly three digits is a
// US-style thousands group ("$1,350" = 1350 minor units — consistent with
// the multi-comma grouping convention "1,350,000" → 1_350_000), NOT a
// decimal separator; the old unconditional fractional reading silently
// shrank "$1,350" to 135 minor units (~1/1000 of the intent) with nil
// error. One or two digits after the comma keep the European decimal-comma
// reading ("1,35" → 135). Design property: the two readings are
// disambiguated by trailing-digit count, and the single-DOT path is
// intentionally UNCHANGED ("1.350" stays 135 — the documented
// dollars-as-DOUBLE convention that the float path depends on).
func TestCoerceMoney_SingleCommaThousandsVsDecimal(t *testing.T) {
	cases := map[string]int64{
		// Exactly three digits after a single comma → thousands group,
		// integer value, minor units (the documented integer convention).
		"$1,350":  1350,
		"1,350":   1350,
		"12,500":  12500,
		"-1,350":  -1350,
		"123,456": 123456, // digit-count heuristic; group shape not validated
		// One or two digits after the comma → decimal-comma (unchanged).
		"1,35": 135,
		"1,5":  150,
		"1,00": 100,
		// Leading comma → decimal reading (mirrors ".50" → 50).
		",350": 35,
		// Four digits → decimal reading with third-digit rounding (unchanged).
		"1,3505": 135,
		// Trailing comma → whole major-unit amount (pinned by the trailing-separator tests).
		"1,": 100,
		// Single DOT with three digits stays FRACTIONAL (documented convention).
		"1.350": 135,
	}
	for in, want := range cases {
		row := map[string]any{"v": in}
		got, err := CoerceMoney(row, "v")
		if err != nil {
			t.Errorf("CoerceMoney(%q): unexpected err %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("CoerceMoney(%q): got %d, want %d", in, got, want)
		}
	}
	// A non-digit inside a three-character comma group must still error —
	// the grouping reinterpretation must not weaken input validation.
	if got, err := CoerceMoney(map[string]any{"v": "1,35a"}, "v"); err == nil {
		t.Errorf(`CoerceMoney("1,35a"): got (%d, nil), want non-digit error`, got)
	}
}
