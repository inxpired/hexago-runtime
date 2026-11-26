// Package slugify produces URL-safe lowercase slugs from arbitrary
// strings. Used by the codegen `auto_fill: slug-from(<field>)` strategy
// (#442) and available for any user code that needs the same shape.
//
// The transformation is deliberately conservative — ASCII only, no
// Unicode-NFKC normalization, no transliteration. Inputs with extended
// characters lose them entirely (replaced with the separator); pages
// that need transliteration should pre-process with a dedicated
// library and pass the ASCII result to [Slug].
//
// Examples:
//
//	Slug("Hello World!")     == "hello-world"
//	Slug("  foo___bar  ")    == "foo-bar"
//	Slug("naïve / résumé")   == "na-ve-r-sum"
//	Slug("")                 == ""
//
// Empty input and input that contains no slug-safe characters both
// produce "" — callers that need a fallback (e.g. a random ID when
// slug() comes back empty) should layer that themselves.
//
// [SlugMax] is the bounded variant: the same slug cut to at most n
// runes. The generated `auto_fill: slug-from` fill calls it with the
// target field's `max_length` (or 255, the default MySQL key-column
// width), so a long source can never derive a slug the domain or the
// store rejects (#4983):
//
//	SlugMax("Hello World", 6)  == "hello"
//	SlugMax("Hello World", 0)  == "hello-world"
package slugify

import "strings"

// Slug returns the slugified form of s — ASCII lowercase, with runs of
// non-[a-z0-9] collapsed into single hyphens and leading/trailing
// hyphens trimmed.
func Slug(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	prevHyphen := true // suppress leading hyphens
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z':
			b.WriteRune(r)
			prevHyphen = false
		case r >= '0' && r <= '9':
			b.WriteRune(r)
			prevHyphen = false
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r + ('a' - 'A'))
			prevHyphen = false
		default:
			// Non-alphanumeric (whitespace, punctuation, non-ASCII):
			// emit a single hyphen, but only if the previous emitted
			// rune wasn't already a hyphen (collapse runs).
			if !prevHyphen {
				b.WriteByte('-')
				prevHyphen = true
			}
		}
	}
	out := b.String()
	// Strip a trailing hyphen — the loop's collapse logic only
	// suppresses leading hyphens; trailing accumulates one if the
	// input ends with a non-alphanumeric character.
	return strings.TrimRight(out, "-")
}

// SlugMax returns [Slug](s) cut to at most maxRunes runes, with any
// trailing hyphen the cut exposes trimmed, so the result is always a
// prefix of Slug(s) and never ends in "-". maxRunes <= 0 means
// unbounded: the result is exactly Slug(s). Slug output is ASCII, so
// runes and bytes coincide and the cut never splits a character.
//
// Two inputs whose slugs share their first maxRunes runes produce the
// same result; a caller that keys on the slug (a UNIQUE index) sees
// that as a duplicate.
func SlugMax(s string, maxRunes int) string {
	out := Slug(s)
	if maxRunes <= 0 || len(out) <= maxRunes {
		return out
	}
	return strings.TrimRight(out[:maxRunes], "-")
}
