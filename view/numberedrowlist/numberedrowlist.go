// Package numberedrowlist provides a compact hover-lift row primitive:
// a mono numeral on the left, a name + tagline in the center, and a
// right-aligned arrow indicator. The pattern is common in "ranked list"
// or "step-by-step" sections on marketing and portfolio pages.
//
// Anatomy of a single row:
//
//   - Number column: the row's position rendered in a monospace numeral
//     (1-based by default; callers can supply explicit numeral strings
//     via [RowOpts.Numeral] for custom labels like "01", "A", "→").
//     When no custom numeral is supplied the column carries
//     aria-hidden="true" — the sequential position is already announced
//     by the enclosing <ol>/<li> (WCAG 1.3.1) so the visible digit is
//     purely decorative; hiding it prevents screen readers from
//     double-announcing the ordinal. Custom numerals are left visible
//     because they may carry meaning beyond the plain position.
//   - Content column: a [Name] heading and an optional [Tagline]
//     sub-line stacked vertically. Tagline is omitted when empty.
//   - Arrow column: a right-aligned decorative arrow that shifts on
//     hover to reinforce the interactive affordance.
//
// # self-emitter contract (closes #1115, #1150)
//
// [List] self-emits an inline <style> block as the first child of the
// returned outer [view.SectionDiv] wrapper (NOT as a direct child of the
// <ol> — HTML5's <ol> content model permits only <li>/<script>/<template>,
// so <style> there is invalid markup; WCAG 4.1.2). The block contains:
//
//   - An @media (max-width: 767.98px) mobile-collapse rule that stacks
//     the three columns vertically (numeral above content, arrow hidden)
//     on narrow viewports.
//   - An @media (prefers-reduced-motion: reduce) rule that zeroes BOTH
//     animation AND transition on .numberedrowlist-row, suppressing the
//     hover-lift transform per WCAG 2.3.3.
//   - A .numberedrowlist-no-anim rule providing the same suppression
//     headlessly (no media query) when the outer wrapper carries
//     "numberedrowlist-no-anim".
//
// Callers who prefer a single global stylesheet can call [ScopedCSS] and
// include the result in their CSS bundle instead of relying on the per-call
// inline injection.
//
// Mobile collapse: rows reflow to a single-column stack at ≤767.98px
// via the self-emitted <style> block. Consumers do NOT need to supply
// a mobile-collapse rule. The "numberedrowlist-" prefix is applied to
// every emitted class name to prevent collisions with consumer CSS
// namespaces.
//
// Build IR via [github.com/inxpired/hexago-runtime/view] node types
// only — no raw-HTML string concatenation.
package numberedrowlist

import (
	"fmt"

	"github.com/inxpired/hexago-runtime/view"
)

// buildScopedStyle returns the inline <style> block that List self-emits
// as the first child of the returned [view.SectionOl] wrapper.
// The mobile-collapse breakpoint is sourced from [view.MobileCollapseMaxWidth]
// rather than a hand-typed literal (issue #827 gate:
// TestNoHandTyped767_98InEmissionCode). Closes issue #1115.
func buildScopedStyle() string {
	return "<style>\n" +
		"/* Mobile collapse at ≤" + view.MobileCollapseMaxWidth + ": stack columns vertically.\n" +
		"   Closes #1115. */\n" +
		"@media (max-width: " + view.MobileCollapseMaxWidth + ") {\n" +
		"  .numberedrowlist-row {\n" +
		"    flex-direction: column;\n" +
		"  }\n" +
		"  .numberedrowlist-arrow {\n" +
		"    display: none;\n" +
		"  }\n" +
		"}\n" +
		"/* prefers-reduced-motion: suppress hover-lift transform.\n" +
		"   Both animation and transition are zeroed per view-patterns.md §6 contract.\n" +
		"   !important overrides possible consumer stylesheet specificity. */\n" +
		"@media (prefers-reduced-motion: reduce) {\n" +
		"  .numberedrowlist-row {\n" +
		"    animation: none !important;\n" +
		"    transition: none !important;\n" +
		"  }\n" +
		"}\n" +
		"/* .numberedrowlist-no-anim: programmatic suppression without media query */\n" +
		".numberedrowlist-no-anim .numberedrowlist-row,\n" +
		".numberedrowlist-no-anim.numberedrowlist .numberedrowlist-row {\n" +
		"  animation: none !important;\n" +
		"  transition: none !important;\n" +
		"}\n" +
		"</style>"
}

// ScopedCSS returns the raw CSS text that List injects inline via the scoped
// <style> block. Callers who prefer to manage a single global stylesheet can
// call ScopedCSS() and include the result in their CSS bundle instead of
// relying on the per-instance <style> injection.
//
// The CSS covers:
//   - An @media (max-width: view.MobileCollapseMaxWidth) mobile-collapse rule
//     that stacks the three columns vertically on narrow viewports (closes #1115).
//   - An @media (prefers-reduced-motion: reduce) rule that zeroes animation and
//     transition on .numberedrowlist-row per the self-emitter contract.
//   - A .numberedrowlist-no-anim programmatic suppression rule that mirrors the
//     media-query rule without requiring a media query.
func ScopedCSS() string { return buildScopedStyle() }

// MobileCollapseMaxWidth is the CSS max-width breakpoint (with unit) at which
// the multi-column row collapses to a single stacked column. Sourced from the
// canonical [view.MobileCollapseMaxWidth] constant.
const MobileCollapseMaxWidth = view.MobileCollapseMaxWidth

// RowOpts configures a single numbered row inside the list.
//
// Zero-value defaults:
//   - Numeral defaults to the 1-based position of the row in the list
//     (rendered as a plain integer string: "1", "2", …). Supply a
//     non-empty Numeral to override — e.g. "01" for zero-padded labels
//     or "A" for letter labels.
//   - Tagline is optional; when empty the sub-line element is omitted.
//   - Href is optional; when empty no link wraps the row.
type RowOpts struct {
	// Numeral overrides the auto-generated position label. When empty
	// the row's 1-based index is used.
	Numeral string

	// Name is the primary label for the row. Rendered as a paragraph
	// with class "numberedrowlist-name".
	Name string

	// Tagline is the secondary sub-line. Omitted when empty.
	Tagline string

	// Href, when non-empty, wraps the row in a link so the entire
	// row area is clickable. When empty the row is a plain div.
	Href string
}

// ListOpts configures the numbered-row list wrapper.
//
// Zero-value defaults:
//   - Class is empty (no extra class applied to the wrapper).
//   - NoAnim false (hover-lift is active, suppressed only by the OS
//     prefers-reduced-motion preference).
type ListOpts struct {
	// Class is an additional CSS class appended to the wrapper element.
	// The fixed classes "numberedrowlist" (and optionally
	// "numberedrowlist-no-anim") are always present; Class adds to them.
	Class string

	// NoAnim, when true, adds "numberedrowlist-no-anim" to the wrapper
	// so the hover-lift transform is suppressed unconditionally — without
	// relying on the prefers-reduced-motion media query. Use this when
	// the surrounding layout explicitly calls for a static list.
	NoAnim bool
}

// numeralLabel returns the display label for a row at 1-based index idx.
// When override is non-empty it is returned as-is; otherwise the integer
// index is formatted as a plain decimal string.
func numeralLabel(idx int, override string) string {
	if override != "" {
		return override
	}
	return fmt.Sprintf("%d", idx)
}

// wrapperClass constructs the class string for the list wrapper.
func wrapperClass(opts ListOpts) string {
	base := "numberedrowlist"
	if opts.NoAnim {
		base += " numberedrowlist-no-anim"
	}
	if opts.Class != "" {
		base += " " + opts.Class
	}
	return base
}

// buildRow constructs the view.Node tree for a single list row at
// 1-based position idx using the provided RowOpts.
//
// Structure (when Href is empty):
//
//	<div class="numberedrowlist-row">
//	  <div class="numberedrowlist-numeral" [aria-hidden="true"]>N</div>
//	  <div class="numberedrowlist-content">
//	    <p class="numberedrowlist-name">Name</p>
//	    [<p class="numberedrowlist-tagline">Tagline</p>]
//	  </div>
//	  <div class="numberedrowlist-arrow" aria-hidden="true">→</div>
//	</div>
//
// When Href is non-empty, the outer div is replaced with an anchor
// ([view.Link] with Children) so the whole row is clickable.
//
// The numeral column carries aria-hidden="true" when the numeral is
// auto-generated (RowOpts.Numeral == ""), because the sequential position
// is already announced by the surrounding <ol>/<li> (WCAG 1.3.1) — the
// visible numeral is purely decorative in that case and would cause
// screen readers to double-announce the position. When a custom Numeral
// is supplied the aria-hidden is omitted, as the caller has indicated
// the label carries meaning beyond the ordinal position.
func buildRow(idx int, row RowOpts) view.Node {
	numeral := numeralLabel(idx, row.Numeral)

	// Number column. For auto-generated numerals (no custom override) the
	// visible digit is purely decorative — the <ol>/<li> already conveys
	// ordinal position to AT (WCAG 1.3.1). Suppress the duplicate
	// announcement with aria-hidden. Custom numerals (RowOpts.Numeral != "")
	// are left visible because the caller may encode meaningful content
	// (e.g. "A", "Step 1") that differs from the plain ordinal.
	numeralAttrs := map[string]string(nil)
	if row.Numeral == "" {
		numeralAttrs = map[string]string{"aria-hidden": "true"}
	}
	numeralCol := view.Section{
		Tag:      view.SectionDiv,
		Class:    "numberedrowlist-numeral",
		Attrs:    numeralAttrs,
		Children: []view.Node{view.Text{Value: numeral}},
	}

	// Content column: name + optional tagline.
	contentChildren := []view.Node{
		view.Paragraph{
			Class:    "numberedrowlist-name",
			Children: []view.Node{view.Text{Value: row.Name}},
		},
	}
	if row.Tagline != "" {
		contentChildren = append(contentChildren, view.Paragraph{
			Class:    "numberedrowlist-tagline",
			Children: []view.Node{view.Text{Value: row.Tagline}},
		})
	}

	contentCol := view.Section{
		Tag:      view.SectionDiv,
		Class:    "numberedrowlist-content",
		Children: contentChildren,
	}

	// Arrow column.
	arrowCol := view.Section{
		Tag:      view.SectionDiv,
		Class:    "numberedrowlist-arrow",
		Attrs:    map[string]string{"aria-hidden": "true"},
		Children: []view.Node{view.Text{Value: "→"}},
	}

	rowChildren := []view.Node{numeralCol, contentCol, arrowCol}

	if row.Href != "" {
		// Wrap entire row in a link.
		return view.Link{
			Href:     row.Href,
			Class:    "numberedrowlist-row numberedrowlist-row--linked",
			Children: rowChildren,
		}
	}

	return view.Section{
		Tag:      view.SectionDiv,
		Class:    "numberedrowlist-row",
		Children: rowChildren,
	}
}

// List returns a [view.Node] rendering the full numbered-row list.
//
// The returned node is a [view.Section] with tag div (the outer wrapper),
// whose children are:
//
//  1. The self-emitted scoped <style> block (self-emitter contract,
//     closes #1115) containing the @media (max-width: 767.98px)
//     mobile-collapse rule and the @media (prefers-reduced-motion: reduce)
//     guard (zeroes animation+transition on .numberedrowlist-row). Emitting
//     the <style> as the first child of a <div> — not of the <ol> — satisfies
//     the HTML5 content-model constraint: <ol> permits only <li>, <script>,
//     and <template> as children (WCAG 4.1.2; closes #1150).
//  2. The <ol> element with class "numberedrowlist" (plus
//     "numberedrowlist-no-anim" when [ListOpts.NoAnim] is true, plus
//     [ListOpts.Class] when non-empty). Numbered rows carry inherent
//     sequential meaning, so <ol>/<li> semantics let screen readers
//     announce item count and position per WCAG 1.3.1.
//
// Consumers do NOT need to supply mobile-collapse or prefers-reduced-motion
// rules. Callers who prefer a single global stylesheet should call [ScopedCSS].
//
// Each entry in rows produces one <li> child (a [view.Section] with tag li)
// wrapping the row content built by the internal buildRow helper.
//
// An empty rows slice returns the outer wrapper with the <style> child and an
// empty <ol> — callers can wire List unconditionally and rely on the empty
// wrapper to produce no visible row output.
//
// Row numbering is 1-based. Callers who want zero-padded or custom
// labels (e.g. "01", "A", "→") should set [RowOpts.Numeral] on the
// relevant rows.
func List(rows []RowOpts, opts ListOpts) view.Node {
	// Build <ol> children — each row is an <li> so the <ol> exposes list
	// semantics (item count + position) to assistive tech (WCAG 1.3.1).
	// The visual row (link or div, carrying all the numberedrowlist-* CSS
	// hooks) is the <li>'s sole child — no CSS change needed.
	olChildren := make([]view.Node, 0, len(rows))
	for i, row := range rows {
		olChildren = append(olChildren, view.Section{
			Tag:      view.SectionLi,
			Children: []view.Node{buildRow(i+1, row)},
		})
	}

	ol := view.Section{
		Tag:      view.SectionOl,
		Class:    wrapperClass(opts),
		Children: olChildren,
	}

	// self-emitter contract (closes #1115, #1150): the scoped <style> block
	// is emitted as the first child of the outer <div> wrapper, NOT as a direct
	// child of the <ol>. HTML5's <ol> content model permits only <li>, <script>,
	// and <template>; placing <style> directly inside <ol> is invalid markup
	// (WCAG 4.1.2). The outer <div> carries no meaningful class of its own —
	// its sole purpose is to provide a valid container for the <style> sibling.
	return view.Section{
		Tag:      view.SectionDiv,
		Children: []view.Node{view.RawHTML{HTML: buildScopedStyle()}, ol},
	}
}
