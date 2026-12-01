package sqlimport

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/inxpired/hexago-runtime/money"
)

// CoerceMoneyCurrency parses the column at col into minor units of c, for a
// column whose currency is known. It reads what
// [github.com/inxpired/hexago-runtime/money.FormatTotal] writes for IDR and
// USD, which [CoerceMoney] does not (it reads "Rp 5.000" as 500 and rejects
// "$1,234.56"). The one amount that does not come back is math.MinInt64 in
// USD, which returns [ErrMoneyOverflow].
//
// Accepted shapes:
//
//   - int64 / int / int32 — minor units, passed through unchanged.
//   - nil, or a blank string — 0.
//   - string / []byte — one amount, in this order: an optional sign, an
//     optional symbol of c ("Rp" or "IDR"; "$" or "USD"), the digits. The
//     sign may instead follow the symbol; there is at most one. The integer
//     part is plain digits, or one to three digits followed by groups of
//     exactly three, separated by "." for IDR and "," for USD.
//
// A USD string is always in major units: "5" is 500 and "5.5" is 550, with
// "." as the decimal separator and further digits rounded half away from
// zero. That differs from the integer types above and from [CoerceMoney],
// where a bare integer is minor units.
//
// IDR has no minor unit: "," starts a fraction that is accepted only as one
// or two zeros ("5.000,00"). Three zeros are rejected, because "5,000" is
// more likely five thousand written with the other grouping separator.
//
// A float column is rejected with [ErrColumnType]: it does not say whether
// it holds major or minor units. [CoerceMoney] reads floats as major units
// and scales them by 100.
//
// Errors:
//
//   - an error naming c if c is not a currency this function reads (checked
//     first, whatever the row holds).
//   - [ErrColumnMissing] if col isn't in the row.
//   - [ErrColumnType] for any other Go type.
//   - [ErrMoneyOverflow] if the amount exceeds the int64 range.
//   - a parse error for a string outside the grammar above.
func CoerceMoneyCurrency(row map[string]any, col string, c money.Currency) (int64, error) {
	syntax, ok := moneySyntaxOf(c)
	if !ok {
		return 0, fmt.Errorf("sqlimport: coerce money: unsupported currency %q", c)
	}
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
	case string:
		return syntax.parse(x)
	case []byte:
		return syntax.parse(string(x))
	default:
		return 0, fmt.Errorf("%w: %q is %T", ErrColumnType, col, v)
	}
}

// moneySyntax is how amounts of one currency are written.
type moneySyntax struct {
	currency money.Currency
	symbols  [2]string
	group    string
	decimal  string
	hasMinor bool // false: the major unit is the minor unit
}

func moneySyntaxOf(c money.Currency) (moneySyntax, bool) {
	switch c {
	case money.IDR:
		return moneySyntax{currency: c, symbols: [2]string{"Rp", "IDR"}, group: ".", decimal: ","}, true
	case money.USD:
		return moneySyntax{currency: c, symbols: [2]string{"$", "USD"}, group: ",", decimal: ".", hasMinor: true}, true
	}
	return moneySyntax{}, false
}

// parse reads one amount string; see [CoerceMoneyCurrency] for the grammar.
func (m moneySyntax) parse(original string) (int64, error) {
	s := strings.TrimSpace(original)
	if s == "" {
		return 0, nil
	}
	invalid := func(reason string) (int64, error) {
		return 0, fmt.Errorf("sqlimport: parse %s money %q: %s", m.currency, original, reason)
	}

	sign, s := cutSign(s)
	s = strings.TrimSpace(s)
	for _, symbol := range m.symbols {
		if rest, found := strings.CutPrefix(s, symbol); found {
			s = strings.TrimSpace(rest)
			break
		}
	}
	if sign == "" {
		sign, s = cutSign(s)
	}

	whole, fraction, hasFraction := strings.Cut(s, m.decimal)
	digits, ok := ungroupDigits(whole, m.group)
	if !ok {
		return invalid("the integer part is not plain digits or groups of three")
	}
	if hasFraction && !isDigits(fraction) {
		return invalid("the fraction is not digits")
	}

	// Both parts are digits from here on, so a failed conversion can only be
	// a value out of range.
	overflow := func() (int64, error) {
		return 0, fmt.Errorf("%w: %s amount %q", ErrMoneyOverflow, m.currency, original)
	}
	if !m.hasMinor {
		if len(fraction) > 2 || strings.Trim(fraction, "0") != "" {
			return invalid("the currency has no minor unit; only a fraction of one or two zeros is accepted")
		}
		// ParseInt takes the sign, so math.MinInt64 is in range.
		n, err := strconv.ParseInt(sign+digits, 10, 64)
		if err != nil {
			return overflow()
		}
		return n, nil
	}
	if !hasFraction {
		fraction = "00"
	}
	// The shared decimal path rounds and guards the int64 range.
	n, err := parseMoneyString(digits + "." + fraction)
	if err != nil {
		return overflow()
	}
	if sign == "-" {
		n = -n
	}
	return n, nil
}

// cutSign splits one leading "+" or "-" off s.
func cutSign(s string) (sign, rest string) {
	if strings.HasPrefix(s, "-") || strings.HasPrefix(s, "+") {
		return s[:1], s[1:]
	}
	return "", s
}

// ungroupDigits returns the digits of s, which must be plain digits, or one to
// three digits followed by groups of sep and exactly three digits.
func ungroupDigits(s, sep string) (string, bool) {
	groups := strings.Split(s, sep)
	for i, g := range groups {
		if !isDigits(g) {
			return "", false
		}
		if i == 0 && len(groups) > 1 && len(g) > 3 {
			return "", false
		}
		if i > 0 && len(g) != 3 {
			return "", false
		}
	}
	return strings.Join(groups, ""), true
}

// isDigits reports whether s is one or more ASCII digits.
func isDigits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}
