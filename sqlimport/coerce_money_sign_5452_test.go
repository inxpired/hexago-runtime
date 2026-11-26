package sqlimport

import "testing"

// TestCoerceMoney_SignBeforeCurrencyPrefix_5452 pins that a leading sign is
// detected before the currency label is stripped, so negative refunds parse.
func TestCoerceMoney_SignBeforeCurrencyPrefix_5452(t *testing.T) {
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

// TestCoerceMoney_RejectsSignedShortFraction_5453 pins that every fractional
// byte must be a digit regardless of length.
func TestCoerceMoney_RejectsSignedShortFraction_5453(t *testing.T) {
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
