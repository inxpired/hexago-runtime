// Package urlsafe is the single hardened URL-scheme sanitiser for all
// view Tier-2 builder packages.
//
// # Motivation
//
// Before this package, each of the six view builder packages that needed to
// sanitise href or URL values maintained its own copy of the scheme-block
// predicate (#1793):
//
//   - view/htmltmpl   (safeHref — two callers: renderLink, renderImage)
//   - view/filterbar  (safeHref)
//   - view/pagination (safeHref)
//   - view/contact    (safeURL)
//   - view/rotator    (safeURL)
//   - view/imagefade  (safeURL)
//
// All six copies performed only a lower-case HasPrefix check on the raw
// caller-supplied string. That check is bypassable: a browser silently strips
// ASCII control characters and whitespace when it normalises a URL scheme, so
// "java\tscript:" and "\x00javascript:" both parse to "javascript:" after
// browser normalisation — the HasPrefix check fires on the un-normalised
// string and the dangerous scheme survives into the attribute value.
//
// A second class of bypass (issue #3196) uses Unicode format characters
// (unicode.Cf) such as U+FEFF BOM and U+200B ZWSP. These are invisible to
// [strings.TrimSpace] (they are not "space" in the Unicode sense) yet browsers
// strip them from scheme prefixes during URL normalisation.  Prepending
// a U+FEFF BOM to "javascript:" yields a string that passes both TrimSpace and the
// HasPrefix check on the trimmed string — the dangerous scheme reaches the DOM.
//
// # Fix strategy
//
// This package provides two exported sanitisers — [SanitizeHref] (href / src
// / action attributes) and [SanitizeURL] (src-only URL contexts) — that share
// one hardened body:
//
//  1. Reject outright if the string contains any ASCII C0 control character
//     (byte < 0x20) or DEL (0x7F) — a legitimate http(s)/mailto/tel/path/
//     anchor URL never contains a C0 byte.
//  2. Left-trim Unicode whitespace (via [strings.TrimSpace]) and leading
//     Unicode format/zero-width runes (unicode.Cf category, including U+FEFF
//     BOM and U+200B ZWSP) from the scheme prefix so both "  javascript:" and
//     a BOM-prefixed "javascript:" are caught.
//  3. Case-insensitive HasPrefix match on the three blocked schemes
//     (javascript:, data:, vbscript:) returns the safe placeholder "#".
//
// Both functions are semantically identical; the name distinction preserves the
// call-site vocabulary that already existed across the six packages.
//
// # Design
//
// Sanitisation is a rendering concern: the IR types (view.Link.Href etc.) carry
// the raw caller-supplied value; the renderer (or Tier-2 builder) decides what
// bytes to emit. This package concentrates the sanitisation logic so a future
// ban-gate can forbid re-introducing a hand-rolled sanitiser anywhere in the
// view tree.
package urlsafe

import (
	"strings"
	"unicode"
)

// Placeholder is the safe fallback emitted when a dangerous URL is detected.
// Both sanitisers return this value for blocked inputs.
const Placeholder = "#"

// blockedSchemes is the set of URI scheme prefixes that browsers execute or
// that can carry executable payloads. Comparisons are performed after
// left-trimming whitespace and converting to lower-case.
var blockedSchemes = []string{
	"javascript:",
	"data:",
	"vbscript:",
}

// hasControlChar reports whether s contains any ASCII C0 control character
// (byte value < 0x20) or DEL (0x7F). Such bytes are stripped by browsers
// during URL normalisation and can be used to defeat a prefix-only scheme
// check — "java\tscript:" normalises to "javascript:" in the browser but
// a naive HasPrefix check on the un-normalised string misses the match.
func hasControlChar(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c == 0x7f {
			return true
		}
	}
	return false
}

// isSchemeBypassRune reports whether r should be stripped from the leading
// edge of a URL before the scheme-prefix check.  Two categories of rune are
// stripped because browsers normalise both away during URL processing:
//
//   - Unicode whitespace (unicode.IsSpace) — already handled by
//     [strings.TrimSpace], but included here so a single pass covers both.
//   - Unicode format characters (General Category Cf, e.g. U+FEFF BOM,
//     U+200B ZWSP, U+200D ZWJ, U+00AD soft hyphen).  These are NOT covered
//     by IsSpace, making them an evasion vector (issue #3196).
//
// A legitimate URL never begins with either class of rune.
func isSchemeBypassRune(r rune) bool {
	return unicode.IsSpace(r) || unicode.Is(unicode.Cf, r)
}

// stripSchemeBypassPrefix removes leading Unicode whitespace and format/
// zero-width runes from s so the subsequent scheme-prefix check operates
// on the normalised string that a browser would produce.
//
// Unlike [strings.TrimSpace] alone, this also strips Cf-category runes such
// as U+FEFF BOM and U+200B ZWSP that TrimSpace leaves untouched (issue #3196).
func stripSchemeBypassPrefix(s string) string {
	return strings.TrimLeftFunc(s, isSchemeBypassRune)
}

// StripSchemeBypassPrefix removes leading Unicode whitespace and format/
// zero-width runes (Cf category: U+FEFF BOM, U+200B ZWSP, U+200D ZWJ,
// U+00AD soft hyphen, etc.) from s, returning the trimmed remainder.
//
// It is the exported form of the leading-edge normalisation the scheme-prefix
// check performs internally. The view builder packages (htmltmpl,
// filterbar, rotator) call it from their sanitiseHTMXJSValSinkValue helpers so
// a "js:" / "javascript:" prefix hidden behind a BOM or zero-width rune is
// caught before the htmx JS-eval prefix check — mirroring the Cf-stripping
// browsers (and htmx's own value.trim()) apply, which a strings.TrimLeft over
// an ASCII-only whitespace set misses (issue #3295). A legitimate value never
// begins with either class of rune, so stripping them for the check is safe;
// callers that decide the value is benign still emit the original bytes.
func StripSchemeBypassPrefix(s string) string {
	return stripSchemeBypassPrefix(s)
}

// sanitize is the shared hardened body used by both [SanitizeHref] and
// [SanitizeURL].
func sanitize(u string) string {
	if u == "" {
		return u
	}
	// Step 1 — reject any input containing an ASCII control character or DEL.
	// A legitimate URL (https://, /path, #anchor, mailto:, tel:, etc.) never
	// needs a C0 control byte; their presence is unambiguous evidence of a
	// bypass attempt (java<TAB>script:, \x00javascript:, java\x00script:, …).
	if hasControlChar(u) {
		return Placeholder
	}
	// Step 2 — strip any leading Unicode whitespace (unicode.IsSpace) or
	// Unicode format/zero-width runes (Cf category: U+FEFF BOM, U+200B ZWSP,
	// U+200D ZWJ, U+00AD soft hyphen, etc.) from the scheme prefix.  Both
	// classes are stripped by browsers during URL normalisation so both can be
	// used to bypass a raw-string HasPrefix check (issue #1793/#3196).
	// Note: strings.TrimSpace does NOT cover Cf — stripSchemeBypassPrefix
	// handles both in a single pass.
	trimmed := stripSchemeBypassPrefix(u)
	// Step 3 — case-insensitive scheme-prefix match.
	lower := strings.ToLower(trimmed)
	for _, blocked := range blockedSchemes {
		if strings.HasPrefix(lower, blocked) {
			return Placeholder
		}
	}
	return u
}

// SanitizeHref returns href unchanged when its scheme is safe or unknown, and
// returns [Placeholder] ("#") when the scheme is known-dangerous or when the
// input contains an ASCII control character.
//
// "Safe or unknown" means anything that is NOT javascript:, data:, or
// vbscript: — including https://, http://, mailto:, tel:, absolute paths
// (/path), relative paths (./x, ../up), anchors (#section), and any
// application-specific deep-link scheme (slack://, custom-app://).
//
// The check is case-insensitive on the scheme prefix. Leading Unicode
// whitespace and format/zero-width runes (Cf category, e.g. U+FEFF BOM and
// U+200B ZWSP) are stripped before the check; browsers strip both classes
// during URL normalisation (issue #3196).
// Any ASCII C0 control character (< 0x20) or DEL (0x7F) anywhere in the
// input is treated as a bypass attempt and returns [Placeholder] immediately.
//
// It is the caller's responsibility to HTML-escape the returned value before
// writing it into an attribute; SanitizeHref performs only scheme validation.
func SanitizeHref(href string) string {
	return sanitize(href)
}

// SanitizeURL returns url unchanged when its scheme is safe or unknown, and
// returns [Placeholder] ("#") when the scheme is known-dangerous or when the
// input contains an ASCII control character.
//
// Semantically identical to [SanitizeHref]; the distinct name preserves the
// vocabulary that existed in the safeURL callers (contact, rotator, imagefade)
// where "URL" rather than "href" was the natural term (src=, form action=).
func SanitizeURL(url string) string {
	return sanitize(url)
}

// SanitizeSrcset sanitises a srcset attribute value — a comma-separated list of
// image candidate descriptors of the form "<url> <descriptor>" (e.g.
// "/img/hero.webp 1x, /img/hero@2x.webp 2x"). Each candidate's URL is validated
// through the shared [sanitize] body (the same hardened scheme-block used by
// [SanitizeHref] / [SanitizeURL]) so that a javascript:/data:/vbscript: URL —
// including a control-char-obfuscated one such as "java\tscript:alert(1) 1x" —
// injected into any candidate is neutralised to [Placeholder] ("#").
//
// This is the single shared srcset sanitiser for every view builder
// that emits a caller-supplied "srcset" attribute (htmltmpl's writeExtraAttrs
// and rotator's Section.Attrs loop). Consolidating it here prevents the
// scheme-block from drifting between builders (issues #3182, #3243).
//
// Parsing rule: the first unquoted space in each comma-separated token is the
// URL/descriptor boundary. Everything before that space is the URL; everything
// at and after it is the descriptor (width "Nw" or pixel density "Nx"). This
// matches the srcset tokenisation in HTML Living Standard §4.8.4.2 for the
// common case — it does not handle quoted URLs with spaces, which are extremely
// rare and not produced by any Hexago code path. Only the URL half of each
// token is filtered; the descriptor is preserved verbatim.
//
// Design note (issue #2949): the function always tokenises and validates every
// candidate URL — there is no fast-path early return that scans the raw string
// for literal scheme substrings. A substring scan (e.g. Contains(lower,
// "javascript:")) was the #2949 bypass root cause: control-char-obfuscated
// candidates such as "java\tscript:alert(1) 1x" do not contain the literal
// "javascript:" string yet the browser normalises them to "javascript:". Since
// [sanitize] rejects any input carrying an ASCII control character, the only
// correct defence is to run every candidate through it regardless of what a
// whole-string substring scan reports.
//
// It is the caller's responsibility to HTML-escape the returned value before
// writing it into an attribute; SanitizeSrcset performs only scheme validation.
func SanitizeSrcset(srcset string) string {
	if srcset == "" {
		return srcset
	}
	candidates := strings.Split(srcset, ",")
	for i, candidate := range candidates {
		trimmed := strings.TrimSpace(candidate)
		// Split at the first space to separate URL from optional descriptor.
		spaceIdx := strings.IndexByte(trimmed, ' ')
		var rawURL, descriptor string
		if spaceIdx < 0 {
			rawURL = trimmed
			descriptor = ""
		} else {
			rawURL = trimmed[:spaceIdx]
			descriptor = trimmed[spaceIdx:]
		}
		safe := sanitize(rawURL)
		if descriptor != "" {
			candidates[i] = safe + descriptor
		} else {
			candidates[i] = safe
		}
	}
	return strings.Join(candidates, ",")
}
