package slugify_test

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/inxpired/hexago-runtime/slugify"
)

// TestSlug_Cases pins the transformation contract: ASCII-lowercase,
// non-alphanumeric collapsed to single hyphen, leading/trailing
// hyphens stripped. Each row is a (input, want) tuple — the named
// case helps any later regression message identify which property
// drifted.
func TestSlug_Cases(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", ""},
		{"plain-lower", "hello", "hello"},
		{"plain-mixed-case", "HelloWorld", "helloworld"},
		{"with-spaces", "hello world", "hello-world"},
		{"punctuation", "Hello, World!", "hello-world"},
		{"underscore-collapsed", "foo___bar", "foo-bar"},
		{"leading-trim", "   foo", "foo"},
		{"trailing-trim", "foo   ", "foo"},
		{"both-trim", "  foo bar  ", "foo-bar"},
		{"non-ascii-dropped", "naïve résumé", "na-ve-r-sum"},
		{"all-non-alpha", "!!!@@@", ""},
		{"digits-preserved", "abc123 def 4", "abc123-def-4"},
		{"already-kebab", "abc-def-ghi", "abc-def-ghi"},
		{"hyphen-runs-collapsed", "abc---def", "abc-def"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := slugify.Slug(tc.in); got != tc.want {
				t.Errorf("Slug(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestSlugMax pins the #4983 bounded variant: SlugMax(s, n) is Slug(s) cut to
// at most n runes with any hyphen the cut exposes trimmed, and n <= 0 means
// unbounded (identical to Slug). The generated slug-from fill calls it with
// the target column's width, so a long source can never produce a slug the
// store rejects (MySQL Error 1406 on a VARCHAR(255) slug column).
func TestSlugMax(t *testing.T) {
	long := strings.Repeat("a", 300)
	cases := []struct {
		name string
		in   string
		n    int
		want string
	}{
		{"under-limit", "Hello World", 255, "hello-world"},
		{"exactly-at-limit", "abcde", 5, "abcde"},
		{"over-limit", long, 255, strings.Repeat("a", 255)},
		// Slug("hello world") = "hello-world"; a cut at 6 lands on the
		// hyphen, which must be trimmed so the slug never ends in "-".
		{"cut-on-hyphen", "hello world", 6, "hello"},
		{"cut-keeps-inner-hyphen", "a b c", 3, "a-b"},
		{"zero-is-unbounded", long, 0, long},
		{"negative-is-unbounded", "Hello World", -1, "hello-world"},
		// Slug("naïve résumé") = "na-ve-r-sum": non-ASCII input still
		// yields an ASCII slug, so the cut counts its runes exactly.
		{"non-ascii", "naïve résumé", 4, "na-v"},
		{"non-ascii-cut-on-hyphen", "naïve résumé", 3, "na"},
		{"empty", "", 10, ""},
		{"all-non-alpha", "!!!", 2, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := slugify.SlugMax(tc.in, tc.n); got != tc.want {
				t.Errorf("SlugMax(%q, %d) = %q, want %q", tc.in, tc.n, got, tc.want)
			}
		})
	}
}

// TestSlugMax_Properties checks the design properties over a spread of
// inputs and every limit around each slug's length, not only the
// hand-picked rows: the result is a prefix of Slug(s), it has at most n
// runes when n > 0, it never ends in "-", n <= 0 returns Slug(s), and a
// slug that already fits is returned untouched.
func TestSlugMax_Properties(t *testing.T) {
	inputs := []string{
		"", "a", "Hello World", "  foo___bar  ", "naïve / résumé",
		strings.Repeat("ab-", 120), strings.Repeat("Word ", 80), strings.Repeat("é", 300),
		"x" + strings.Repeat(" ", 10) + "y", strings.Repeat("Ünïcödé Title ", 30),
	}
	checked := 0
	for _, in := range inputs {
		full := slugify.Slug(in)
		for n := -2; n <= len(full)+2; n++ {
			got := slugify.SlugMax(in, n)
			checked++
			if !strings.HasPrefix(full, got) {
				t.Fatalf("SlugMax(%q, %d) = %q is not a prefix of Slug = %q", in, n, got, full)
			}
			if strings.HasSuffix(got, "-") {
				t.Fatalf("SlugMax(%q, %d) = %q ends in a hyphen", in, n, got)
			}
			if n > 0 && utf8.RuneCountInString(got) > n {
				t.Fatalf("SlugMax(%q, %d) has %d runes, want <= %d", in, n, utf8.RuneCountInString(got), n)
			}
			if (n <= 0 || n >= utf8.RuneCountInString(full)) && got != full {
				t.Fatalf("SlugMax(%q, %d) = %q, want the untouched slug %q", in, n, got, full)
			}
		}
	}
	if checked < 500 { // positive control: the sweep really ran
		t.Fatalf("only %d (input, n) pairs checked", checked)
	}
}
