package sqlimport

import (
	"errors"
	"math"
	"testing"

	"github.com/inxpired/hexago-runtime/money"
)

// CoerceMoneyCurrency reads amounts of a known currency, including what
// money.FormatTotal writes (issue #5923).

func coerceCurrency(v any, c money.Currency) (int64, error) {
	return CoerceMoneyCurrency(map[string]any{"v": v}, "v", c)
}

func TestCoerceMoneyCurrency_RoundTripsFormatTotal(t *testing.T) {
	amounts := []int64{0, 5, 99, 100, 5000, 1234567, 100000000, math.MaxInt64}
	for _, c := range []money.Currency{money.IDR, money.USD} {
		for _, amount := range amounts {
			for _, want := range []int64{amount, -amount} {
				text := money.FormatTotal(want, c)
				for _, in := range []any{text, []byte(text)} {
					if got, err := coerceCurrency(in, c); err != nil || got != want {
						t.Errorf("%s %T %q = %d, %v; want %d", c, in, text, got, err, want)
					}
				}
			}
		}
	}
}

func TestCoerceMoneyCurrency_Accepts(t *testing.T) {
	for c, cases := range map[money.Currency]map[string]int64{
		money.IDR: {
			"":                           0,
			"   ":                        0,
			"5":                          5,
			"1350000":                    1350000,
			"IDR 1.350.000":              1350000,
			"-Rp5.000":                   -5000,
			"+Rp 7":                      7,
			" Rp 5.000 ":                 5000,
			"- Rp 5":                     -5,
			"Rp 5.000,00":                5000,
			"Rp 5,0":                     5,
			"-9.223.372.036.854.775.808": math.MinInt64,
		},
		money.USD: {
			"":            0,
			"5":           500,
			"$5":          500,
			"USD 5.5":     550,
			"-$12.50":     -1250,
			"$-12.50":     -1250,
			"+USD 1,234":  123400,
			" $1.00 ":     100,
			"1234567.005": 123456701,
			"0.995":       100,
			"-0.005":      -1,
			"0.0049":      0,
		},
	} {
		for in, want := range cases {
			if got, err := coerceCurrency(in, c); err != nil || got != want {
				t.Errorf("%s %q = %d, %v; want %d", c, in, got, err, want)
			}
		}
	}
}

func TestCoerceMoneyCurrency_RejectsOutsideTheGrammar(t *testing.T) {
	for c, inputs := range map[money.Currency][]string{
		money.IDR: {
			"$5", "USD 5", "Rp. 5", "Rp Rp 5", "Rp", "-", "--5", "-Rp -5", "Rp - 5",
			"1.23.456", "1234.567", "1.50", "5..000", "5 000", "1_000", "1,000,000",
			"Rp 1,50", "Rp 5,000", "5.000,", ",50", "5.000 IDR",
		},
		money.USD: {
			"Rp 5", "IDR 5", "US$5", "$", "-$-5", "1,23,456", "1234,567", "12,50",
			"1.234,56", "5.", ".50", "$1.2.3", "$12.-5", "12.5z", "1e3",
		},
	} {
		for _, in := range inputs {
			got, err := coerceCurrency(in, c)
			if err == nil || got != 0 {
				t.Errorf("%s %q = %d, %v; want a parse error", c, in, got, err)
			}
			if errors.Is(err, ErrMoneyOverflow) || errors.Is(err, ErrColumnType) {
				t.Errorf("%s %q: %v; want a parse error, not a sentinel of another failure", c, in, err)
			}
		}
	}
}

func TestCoerceMoneyCurrency_Overflow(t *testing.T) {
	for c, inputs := range map[money.Currency][]string{
		money.IDR: {"9.223.372.036.854.775.808", "-9.223.372.036.854.775.809"},
		money.USD: {
			"$92,233,720,368,547,758.08",
			// math.MinInt64 cents: the shared decimal path rejects 2^63.
			money.FormatTotal(math.MinInt64, money.USD),
			"$92,233,720,368,547,759",
			"92233720368547758.075",
			"99999999999999999999",
		},
	} {
		for _, in := range inputs {
			if got, err := coerceCurrency(in, c); !errors.Is(err, ErrMoneyOverflow) || got != 0 {
				t.Errorf("%s %q = %d, %v; want ErrMoneyOverflow", c, in, got, err)
			}
		}
	}
}

func TestCoerceMoneyCurrency_ColumnShapes(t *testing.T) {
	for _, c := range []money.Currency{money.IDR, money.USD} {
		// Integer columns hold minor units whatever the currency.
		for _, in := range []any{int64(5), int(5), int32(5)} {
			if got, err := coerceCurrency(in, c); err != nil || got != 5 {
				t.Errorf("%s %T(5) = %d, %v; want 5", c, in, got, err)
			}
		}
		if got, err := coerceCurrency(nil, c); err != nil || got != 0 {
			t.Errorf("%s nil = %d, %v; want 0", c, got, err)
		}
		for _, in := range []any{float64(1.5), float32(1), uint(1), true} {
			if _, err := coerceCurrency(in, c); !errors.Is(err, ErrColumnType) {
				t.Errorf("%s %T: err = %v, want ErrColumnType", c, in, err)
			}
		}
		if _, err := CoerceMoneyCurrency(map[string]any{}, "v", c); !errors.Is(err, ErrColumnMissing) {
			t.Errorf("%s missing column: err = %v, want ErrColumnMissing", c, err)
		}
	}
	for _, c := range []money.Currency{"", "MYR", "usd"} {
		if got, err := coerceCurrency(nil, c); err == nil || got != 0 {
			t.Errorf("currency %q = %d, %v; want an error", c, got, err)
		}
	}
}

// CoerceMoney keeps its separator-guessing rules for existing callers.
func TestCoerceMoney_SingleDotStaysFractional_5923(t *testing.T) {
	got, err := CoerceMoney(map[string]any{"v": "Rp 5.000"}, "v")
	if err != nil || got != 500 {
		t.Errorf("CoerceMoney(%q) = %d, %v; want 500", "Rp 5.000", got, err)
	}
}
