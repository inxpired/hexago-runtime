// Package loadingstate is the Tier-2 builder for the LoadingState skeleton
// primitive — Phase 1 of the IR-tier tidy-up (issue #1031).
//
// The package provides [LoadingState], a self-contained builder function
// that accepts [LoadingStateOpts] and returns a [view.Node] ready for
// embedding in any IR tree. Internally the builder pre-renders the full
// HTML string (shimmer <style> block + skeleton <div> element(s)) and
// returns it wrapped in a [view.RawHTML] node.
//
// LoadingState is a Tier-2 builder: a skeleton `<div>` plus a self-scoped
// shimmer `<style>` — no native browser semantics, so per the tier
// principle (see the [github.com/inxpired/hexago-runtime/view] package
// doc) it belongs in a Tier-2 builder, not the IR. The historical view.LoadingState
// IR type was removed in Phase 2 of the IR-tier tidy-up; this package is now
// the sole LoadingState abstraction.
//
// # Width / Height CSS-length validation (issue #1085)
//
// [LoadingStateOpts.Width] and [LoadingStateOpts.Height] are concatenated
// into an inline style="…" attribute. HTML-escaping the attribute value
// gives NO protection against CSS injection inside the value — a value
// like `1px;background:url(javascript:alert(1))` would survive verbatim
// as a live CSS declaration. The package therefore validates each dimension
// using the same strict CSS-length grammar that the htmltmpl renderer
// applies (issue #1085): a single number (optionally signed / fractional)
// immediately followed by one of the allow-listed units (px % rem em vh vw
// vmin vmax ch pt), or a bare unitless "0". Any value that does not match
// is dropped; the element falls back to its container's dimensions (the
// documented empty-value behaviour).
//
// # Scoped CSS (issue #1069 / #1077)
//
// The builder self-emits a <style> block (as the first bytes of the
// returned [view.RawHTML]) carrying:
//   - A @media (prefers-reduced-motion: reduce) rule that freezes
//     animate-pulse, satisfying WCAG 2.3.3.
//   - A .no-anim programmatic suppression hook.
//   - A @media (prefers-color-scheme: dark) rule that swaps the
//     near-white bg-zinc-200 placeholder fill for bg-zinc-700, preventing
//     a glaring bright slab on dark pages.
//   - A [data-theme="dark"] override covering token-driven dark-mode
//     consumers (studio scaffold and similar).
//
// # Exported constant
//
// [ScopedCSS] is the raw CSS text injected inline by [LoadingState]. Callers
// who prefer to manage a single global stylesheet can extract this constant
// and include it in their own CSS bundle.
//
// # Byte-identity guarantee
//
// The output of [LoadingState] rendered via the htmltmpl renderer is
// byte-identical to the output the historical view.LoadingState IR renderer
// produced. This contract is verified by the golden tests in
// loadingstate_test.go; a divergence will fail CI immediately.
package loadingstate

import (
	"html/template"
	"slices"
	"strings"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/viewhelpers"
)

// defaultClass is the animated shimmer background common to all
// LoadingState shapes. Matches view/htmltmpl.defaultLoadingStateClass
// byte-for-byte; kept in sync by the golden tests in loadingstate_test.go.
const defaultClass = "animate-pulse bg-zinc-200 rounded"

// ScopedCSS is the inline <style> block that [LoadingState] self-emits as
// the leading bytes of its output. It provides:
//   - A @media (prefers-reduced-motion: reduce) rule that stops animate-pulse
//     (WCAG 2.3.3, issue #1069). Tailwind does NOT auto-disable animate-pulse
//     under reduced-motion without consumer opt-in; this guard handles it inline.
//   - A .no-anim programmatic suppression hook mirroring the media-query rule
//     so headless callers and opt-out UI toggles can disable motion reliably.
//   - A @media (prefers-color-scheme: dark) rule that swaps bg-zinc-200 for
//     bg-zinc-700, preventing the skeleton from being a glaring bright slab
//     on dark pages (issue #1077).
//   - A [data-theme="dark"] override for token-driven dark-mode consumers
//     (studio scaffold, design-token-driven projects).
//
// Callers who prefer a single global stylesheet may extract this constant and
// omit the per-call inline emission by managing the CSS themselves. The value
// is byte-identical to the private loadingStateScopedCSS constant in
// view/htmltmpl/defaults.go; the golden tests in loadingstate_test.go
// verify this invariant automatically.
const ScopedCSS = `<style>
/* LoadingState skeleton: prefers-reduced-motion guard (issue #1069, WCAG 2.3.3).
   animate-pulse does not auto-disable under reduced-motion — freeze it here. */
@media (prefers-reduced-motion: reduce) {
  .animate-pulse {
    animation: none !important;
  }
}
/* LoadingState .no-anim hook: programmatic suppression without media query. */
.no-anim .animate-pulse {
  animation: none !important;
}
/* LoadingState dark-mode surface (issue #1077): swap near-white zinc-200
   for a dark-surface zinc-700 so the skeleton reads as a subtle placeholder
   rather than a bright slab on dark pages. Covers both prefers-color-scheme
   and [data-theme="dark"] (token-driven consumers). */
@media (prefers-color-scheme: dark) {
  .bg-zinc-200 {
    background-color: rgb(63 63 70) !important; /* zinc-700 */
  }
}
[data-theme="dark"] .bg-zinc-200 {
  background-color: rgb(63 63 70) !important; /* zinc-700 */
}
</style>`

// cssLengthUnits is the allow-list of CSS length / percentage units accepted
// by [safeCSSLength]. Intentionally narrow — the dimensions a skeleton
// placeholder legitimately needs — and excludes anything that could carry
// a function call or expression. Matches the allow-list in
// view/htmltmpl/href_safety.go byte-for-byte.
var cssLengthUnits = []string{"px", "%", "rem", "em", "vh", "vw", "vmin", "vmax", "ch", "pt"}

// safeCSSLength reports whether v is a single, syntactically valid CSS length
// or percentage token — a number (optionally signed, optionally fractional)
// immediately followed by one unit from [cssLengthUnits], OR a bare unitless
// "0". This is the CSS-injection guard for [LoadingStateOpts.Width] and
// [LoadingStateOpts.Height] (issue #1085): those values are concatenated into
// an inline style="…" attribute, where HTML-escaping gives NO defence against
// CSS injection inside the value.
//
// The grammar deliberately rejects the CSS-injection toolbox: `;` (extra
// declarations), `:` (property:value pairs), `(` `)` (url(), calc(),
// expression()), whitespace, and `{` `}` (rule breakout).
func safeCSSLength(v string) bool {
	if v == "" {
		return false
	}
	// Strip a single leading sign.
	body := v
	if body[0] == '+' || body[0] == '-' {
		body = body[1:]
	}
	// Split the numeric prefix from the trailing unit.
	i := 0
	sawDigit := false
	sawDot := false
	for i < len(body) {
		c := body[i]
		if c >= '0' && c <= '9' {
			sawDigit = true
			i++
			continue
		}
		if c == '.' && !sawDot {
			sawDot = true
			i++
			continue
		}
		break
	}
	if !sawDigit {
		return false
	}
	num, unit := body[:i], body[i:]
	// A fractional value must have at least one digit after the dot
	// (".px" / "1.px" are malformed).
	if strings.HasSuffix(num, ".") {
		return false
	}
	if unit == "" {
		// Unitless is valid only for zero (CSS allows a bare 0).
		return strings.Trim(num, "0.") == ""
	}
	return slices.Contains(cssLengthUnits, unit)
}

// LoadingShape is the bounded set of skeleton rendering shapes accepted by
// [LoadingStateOpts.Shape]. It is a self-contained type owned by this
// Tier-2 builder package — the historical view.LoadingShape IR type was
// removed in Phase 2 of the IR-tier tidy-up.
type LoadingShape string

const (
	// LoadingRect renders a rectangular skeleton block.
	// Suitable for card bodies, table rows, image slots. Zero value.
	LoadingRect LoadingShape = "rect"

	// LoadingLine renders a narrow full-width text-line shimmer bar.
	// Suitable for paragraph lines, label placeholders.
	LoadingLine LoadingShape = "line"

	// LoadingCircle renders a circular skeleton element.
	// Suitable for avatar / profile-image placeholders.
	LoadingCircle LoadingShape = "circle"
)

// LoadingStateOpts configures the content and appearance of the LoadingState
// skeleton primitive.
//
// Zero-value defaults:
//   - Shape defaults to [LoadingRect] (rectangular block).
//   - Width and Height default to empty (inherits container dimensions).
//   - Count defaults to 0/1 (single element, no outer wrapper).
//   - Class defaults to empty (uses the renderer's default shimmer class set).
//   - LoadingLabel defaults to empty (no aria-label emitted; the status region
//     remains unlabelled per the standard skeleton pattern).
type LoadingStateOpts struct {
	// Shape selects the skeleton variant: [LoadingRect] (default),
	// [LoadingLine], or [LoadingCircle].
	Shape LoadingShape

	// Class is an optional additional CSS class string appended to the
	// renderer's default shimmer class set (via TailwindMergeClass so later
	// tokens override earlier conflicting ones). Empty uses the default.
	Class string

	// Width sets the element's width as an inline CSS style when non-empty.
	// Must be a strict CSS length token (number+unit, or bare "0") — see
	// package doc (issue #1085). Non-conforming values are silently dropped.
	// Example: "200px", "100%", "12rem". Empty omits the style dimension.
	Width string

	// Height sets the element's height as an inline CSS style when non-empty.
	// Must be a strict CSS length token (number+unit, or bare "0") — see
	// package doc (issue #1085). Non-conforming values are silently dropped.
	// Example: "40px", "1.5rem". Empty omits the style dimension.
	Height string

	// Count, when > 1, repeats the skeleton element Count times inside a
	// wrapper <div class="space-y-2" role="status" aria-busy="true">. Zero
	// and one both emit a single element with the ARIA attributes directly
	// on that element.
	Count int

	// LoadingLabel, when non-empty, is emitted as aria-label="..." on the
	// role="status" element (or wrapper for Count > 1), giving the live
	// region an accessible name so screen readers can announce what is
	// loading. Example: "Loading comments", "Loading search results".
	// When empty no aria-label is emitted — the standard skeleton pattern
	// (avoids 'loading loading loading' announcement for decorative shimmers).
	// Issue #2680.
	LoadingLabel string
}

// LoadingState returns a [view.Node] that, when rendered by the htmltmpl
// renderer, emits byte-identical HTML to the output the historical
// view.LoadingState IR renderer produced.
//
// The returned node is a [view.RawHTML] whose HTML field contains:
//
//  1. A scoped <style> block ([ScopedCSS]) carrying the reduced-motion
//     guard, the .no-anim hook, and the dark-mode bg-zinc-200 override.
//  2. For Count ≤ 1: a single <div> carrying the composed shimmer class
//     string, an optional inline style (Width/Height when valid), and
//     role="status" aria-busy="true".
//  3. For Count > 1: a <div class="space-y-2" role="status" aria-busy="true">
//     wrapper containing Count × bare <div> elements (the ARIA attributes
//     live on the wrapper, not the inner elements).
//
// Width and Height are validated as strict CSS length tokens (issue #1085);
// invalid values are silently dropped — the element falls back to its
// container's dimensions, which is the documented empty-value behaviour.
func LoadingState(opts LoadingStateOpts) view.Node {
	shapeClass := "loading-rect"
	switch opts.Shape {
	case LoadingLine:
		shapeClass = "loading-line"
	case LoadingCircle:
		shapeClass = "loading-circle"
	}
	class := viewhelpers.TailwindMergeClass(defaultClass+" "+shapeClass, opts.Class)

	// Build inline style when Width or Height are set and pass validation.
	styleAttr := ""
	if opts.Width != "" || opts.Height != "" {
		var sb strings.Builder
		if opts.Width != "" && safeCSSLength(opts.Width) {
			sb.WriteString("width:")
			sb.WriteString(opts.Width)
			sb.WriteString(";")
		}
		if opts.Height != "" && safeCSSLength(opts.Height) {
			sb.WriteString("height:")
			sb.WriteString(opts.Height)
			sb.WriteString(";")
		}
		styleAttr = sb.String()
	}

	count := max(opts.Count, 1)

	// #2680: build optional aria-label fragment for the role=status element.
	// When LoadingLabel is non-empty it gives the live region an accessible
	// name so screen readers can announce what is loading. When empty, no
	// aria-label is emitted — the standard skeleton/shimmer pattern that
	// avoids spamming SR with 'loading loading loading' for decorative shimmers.
	ariaLabelAttr := ""
	if opts.LoadingLabel != "" {
		ariaLabelAttr = ` aria-label="` + template.HTMLEscapeString(opts.LoadingLabel) + `"`
	}

	var b strings.Builder
	b.WriteString(ScopedCSS)

	// #2999: HTML-escape the composed class string at the sink — opts.Class is
	// user-controlled and TailwindMergeClass does not sanitize HTML special
	// characters. An unescaped class attribute value lets an attacker inject
	// extra HTML attributes (e.g. onmouseover="…") by embedding quotes in the
	// Class field. Escaping at the write site is the correct defence.
	escapedClass := template.HTMLEscapeString(class)

	if count == 1 {
		// Single element: role+aria on the element itself.
		b.WriteString(`<div class="`)
		b.WriteString(escapedClass)
		b.WriteString(`"`)
		if styleAttr != "" {
			b.WriteString(` style="`)
			b.WriteString(styleAttr)
			b.WriteString(`"`)
		}
		b.WriteString(` role="status" aria-busy="true"`)
		b.WriteString(ariaLabelAttr)
		b.WriteString(`></div>`)
	} else {
		// Multiple elements: outer wrapper carries role+aria.
		b.WriteString(`<div class="space-y-2" role="status" aria-busy="true"`)
		b.WriteString(ariaLabelAttr)
		b.WriteString(`>`)
		for range count {
			b.WriteString(`<div class="`)
			b.WriteString(escapedClass)
			b.WriteString(`"`)
			if styleAttr != "" {
				b.WriteString(` style="`)
				b.WriteString(styleAttr)
				b.WriteString(`"`)
			}
			b.WriteString(`></div>`)
		}
		b.WriteString(`</div>`)
	}

	return view.RawHTML{HTML: b.String()}
}
