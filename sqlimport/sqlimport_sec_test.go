package sqlimport

import (
	"testing"
)

// TestQuoteIdent_EmbeddedBacktick pins that an identifier containing an
// embedded backtick is correctly MySQL-escaped by doubling it (“ ` “ → ` “ `).
// Before fix (#sec-C4), quoteIdent only guarded against a leading backtick,
// so "a`b" was incorrectly returned verbatim and would escape the backtick
// quoting in a generated SQL statement.
func TestQuoteIdent_EmbeddedBacktick(t *testing.T) {
	cases := []struct {
		input string
		want  string
	}{
		// Normal identifier — just wrapped.
		{"customers", "`customers`"},
		// Embedded backtick must be doubled: "`" + "a``b" + "`"
		{"a`b", "`a``b`"},
		// Multiple embedded backticks: "`" + "a``b``c" + "`"
		{"a`b`c", "`a``b``c`"},
		// Leading backtick — previously the pre-check returned input unchanged.
		// Now: "`" + "``already" + "`" = "```already`"
		{"`already", "```already`"},
		// Trailing backtick: "`" + "end``" + "`" = "`end```"
		{"end`", "`end```"},
		// Empty string is passed through unchanged.
		{"", ""},
	}

	for _, tc := range cases {
		t.Run(tc.input, func(t *testing.T) {
			got := quoteIdent(tc.input)
			if got != tc.want {
				t.Errorf("quoteIdent(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}
