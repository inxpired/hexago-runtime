// Package alternatingrows provides an image | text row layout primitive
// for the L-R-L-R reading rhythm used in editorial and marketing
// sections (services, features, portfolio highlights, etc.).
//
// Each row pairs a media column (photograph, illustration, or any
// view.Node) with a text column (heading, body copy, optional CTA).
// Adjacent rows alternate which side the media appears on by default;
// the caller may override individual rows with the Flip field for
// explicit control.
//
// # self-emitter contract (closes #1115)
//
// [Row] and [Rows] self-emit an inline <style> block as the first child
// of the returned wrapper element. The block contains:
//
//   - An @media (max-width: 767.98px) mobile-collapse rule that collapses
//     the two-column layout to a single stacked column (media above text)
//     on narrow viewports.
//   - An @media (prefers-reduced-motion: reduce) rule that zeroes BOTH
//     animation AND transition on .alternatingrows-row, suppressing any
//     consumer-layered entry animations per WCAG 2.3.3.
//   - A .no-anim .alternatingrows-row rule providing the same suppression
//     headlessly (no media query) when the .no-anim class is present.
//
// Callers who prefer a single global stylesheet can call [ScopedCSS] and
// include the result in their CSS bundle instead of relying on the per-call
// inline injection.
//
// Mobile collapse: at or below 767.98px the two-column layout stacks
// to a single column (media above text). The self-emitted <style> block
// handles this — consumers do NOT need to supply a mobile-collapse rule.
// Class names are scoped to the "alternatingrows-" prefix to
// avoid leaking generic names into the consumer's CSS namespace.
//
// Reduced-motion: the self-emitted <style> block suppresses consumer-layered
// animations when prefers-reduced-motion: reduce is active. The ".no-anim"
// class is always present on each row wrapper for headless/programmatic
// suppression.
//
// Build IR via [github.com/inxpired/hexago-runtime/view] node types
// only — no raw-HTML string concatenation.
package alternatingrows

import (
	"fmt"

	"github.com/inxpired/hexago-runtime/view"
)

// buildScopedStyle returns the inline <style> block that Row and Rows
// self-emit as the first child of the returned wrapper element.
// The mobile-collapse breakpoint is sourced from [view.MobileCollapseMaxWidth]
// rather than a hand-typed literal (issue #827 gate:
// TestNoHandTyped767_98InEmissionCode). Closes issue #1115.
func buildScopedStyle() string {
	return "<style>\n" +
		"/* Mobile collapse at ≤" + view.MobileCollapseMaxWidth + ": stack media above text.\n" +
		"   Closes #1115. */\n" +
		"@media (max-width: " + view.MobileCollapseMaxWidth + ") {\n" +
		"  .alternatingrows-row {\n" +
		"    flex-direction: column;\n" +
		"  }\n" +
		"  .alternatingrows-media,\n" +
		"  .alternatingrows-text {\n" +
		"    width: 100%;\n" +
		"  }\n" +
		"}\n" +
		"/* prefers-reduced-motion: suppress consumer-layered entrance animations.\n" +
		"   Both animation and transition are zeroed per view-patterns.md §6 contract.\n" +
		"   !important overrides possible consumer stylesheet specificity. */\n" +
		"@media (prefers-reduced-motion: reduce) {\n" +
		"  .alternatingrows-row {\n" +
		"    animation: none !important;\n" +
		"    transition: none !important;\n" +
		"  }\n" +
		"}\n" +
		"/* .no-anim: programmatic suppression without media query */\n" +
		".no-anim .alternatingrows-row,\n" +
		".no-anim.alternatingrows-row {\n" +
		"  animation: none !important;\n" +
		"  transition: none !important;\n" +
		"}\n" +
		"</style>"
}

// ScopedCSS returns the raw CSS text that Row/Rows inject inline via the
// scoped <style> block. Callers who prefer to manage a single global stylesheet
// can call ScopedCSS() and include the result in their CSS bundle instead of
// relying on the per-instance <style> injection.
//
// The CSS covers:
//   - An @media (max-width: view.MobileCollapseMaxWidth) mobile-collapse rule
//     that stacks the two columns vertically (media above text) on narrow
//     viewports (closes #1115).
//   - An @media (prefers-reduced-motion: reduce) rule that zeroes animation and
//     transition on .alternatingrows-row per the self-emitter contract.
//   - A .no-anim programmatic suppression rule that mirrors the media-query
//     rule without requiring a media query.
func ScopedCSS() string { return buildScopedStyle() }

// MobileCollapseMaxWidth is the CSS max-width breakpoint (with unit) at which
// the two-column layout collapses to a single stacked column. Sourced from
// the canonical [view.MobileCollapseMaxWidth] constant.
const MobileCollapseMaxWidth = view.MobileCollapseMaxWidth

// RowOpts configures one alternating row (media + text pair).
//
// Zero-value defaults:
//   - Flip nil — media on the left, text on the right. When used inside
//     [Rows], nil defers to the automatic L-R-L-R rhythm (odd rows are
//     flipped automatically). Set to a non-nil value to override in either
//     direction: [FlipTrue] forces media-right, [FlipFalse] forces media-left
//     even on an odd-indexed row.
//   - TitleAs defaults to 2 (renders as an <h2> element).
//
// Media is required — a nil Media produces a row wrapper with only
// the text column. Callers typically supply a view.Image, an
// imagefade.ImageFade result, or any other view.Node.
type RowOpts struct {
	// Media is the image (or any view.Node) rendered in the media column.
	// Typically a view.Image, imagefade.ImageFade result, or view.RawHTML.
	// Nil emits an empty media column wrapper.
	Media view.Node

	// Title is the heading text for the text column.
	Title string

	// TitleAs selects the heading level: 2 (default) renders <h2>,
	// 3 renders <h3>. Values outside [2,6] fall back to 2 silently.
	TitleAs int

	// Body is the prose paragraph text rendered below the heading.
	// Omitted when empty.
	Body string

	// CTA, when non-nil, renders a ghost-styled CTA link below the
	// body text.
	CTA *CTAOpts

	// Flip, when non-nil and true, places the media on the right (text left).
	// When non-nil and false, keeps the media on the left regardless of row
	// position (overrides the automatic flip applied by [Rows] to odd-indexed
	// rows). When nil (the default for standalone [Row] calls), media appears
	// on the left. Inside [Rows], nil defers to the automatic L-R-L-R rhythm.
	//
	// Use FlipTrue / FlipFalse helper vars for concise struct literals:
	//
	//	RowOpts{Flip: alternatingrows.FlipTrue}   // force media-right
	//	RowOpts{Flip: alternatingrows.FlipFalse}  // force media-left on odd row
	Flip *bool

	// Class is an optional additional CSS class appended to the row
	// wrapper alongside the scoped alternatingrows-* classes.
	Class string
}

// CTAOpts configures the ghost CTA link rendered at the bottom of a
// row's text column.
type CTAOpts struct {
	// Label is the visible text of the CTA link.
	Label string

	// Href is the destination URL.
	Href string
}

// FlipTrue is a convenience *bool pointer for use in [RowOpts.Flip] to force
// media-right layout regardless of row index:
//
//	RowOpts{Flip: alternatingrows.FlipTrue}
var FlipTrue = func() *bool { b := true; return &b }()

// FlipFalse is a convenience *bool pointer for use in [RowOpts.Flip] to force
// media-left layout regardless of row index (including odd rows inside [Rows]
// that would otherwise be auto-flipped by the L-R-L-R rhythm):
//
//	RowOpts{Flip: alternatingrows.FlipFalse}
var FlipFalse = func() *bool { b := false; return &b }()

// normalizedTitleAs returns a heading level in [2,6], defaulting to 2.
func normalizedTitleAs(level int) int {
	if level >= 2 && level <= 6 {
		return level
	}
	return 2
}

// rowClass builds the CSS class string for a row wrapper.
// All class names carry the "alternatingrows-" prefix. The ".no-anim"
// class is always included so external CSS rules gated on
// `prefers-reduced-motion: no-preference` and `.no-anim` absence can
// target animated variants without breaking the headless contract.
// flip is nil (treated as false) or a pointer to the resolved flip value.
func rowClass(flip *bool, extra string) string {
	base := "alternatingrows-row no-anim"
	if flip != nil && *flip {
		base += " alternatingrows-row--flip"
	}
	if extra != "" {
		return base + " " + extra
	}
	return base
}

// Row returns a [view.Node] rendering one alternating image | text row.
//
// The returned node is a [view.Section] (tag div) whose first child is the
// self-emitted scoped <style> block (self-emitter contract, closes #1115),
// followed by the media column and text column sections. Their order is
// controlled by [RowOpts.Flip]:
//
//   - Flip nil (the zero-value default): media left ("alternatingrows-media"),
//     text right ("alternatingrows-text").
//   - Flip &true: the wrapper gains "alternatingrows-row--flip" and the
//     CSS (not the IR) is expected to swap the visual order — the DOM
//     order always keeps media before text for source-order accessibility.
//   - Flip &false: explicitly forces media-left regardless of context.
//     Useful inside [Rows] to pin a specific row to the left even when the
//     automatic L-R-L-R rhythm would flip it.
//
// The row wrapper always carries:
//
//   - "alternatingrows-row" — base class for the two-column grid.
//   - "alternatingrows-row--flip" — present when Flip is non-nil and true.
//   - "no-anim" — headless reduced-motion variant class; the self-emitted
//     CSS block wires .no-anim .alternatingrows-row to zero animation and
//     transition unconditionally.
//
// The self-emitted <style> block also contains the @media (max-width: 767.98px)
// mobile-collapse rule (stacks media above text). Consumers do NOT need to
// supply these rules.
//
// The text column contains:
//
//   - A [view.Heading] at level TitleAs (default 2) with class
//     "alternatingrows-title".
//   - When Body is non-empty: a [view.Paragraph] with class
//     "alternatingrows-body" containing a [view.Text].
//   - When CTA is non-nil: a [view.Link] with class
//     "alternatingrows-cta alternatingrows-cta--ghost".
func Row(opts RowOpts) view.Node {
	level := normalizedTitleAs(opts.TitleAs)

	// Media column.
	mediaChildren := []view.Node{}
	if opts.Media != nil {
		mediaChildren = append(mediaChildren, opts.Media)
	}
	mediaCol := view.Section{
		Tag:      view.SectionDiv,
		Class:    "alternatingrows-media",
		Children: mediaChildren,
	}

	// Text column.
	var textChildren []view.Node

	textChildren = append(textChildren, view.Heading{
		Level: level,
		Text:  opts.Title,
		Class: "alternatingrows-title",
	})

	if opts.Body != "" {
		textChildren = append(textChildren, view.Paragraph{
			Class:    "alternatingrows-body",
			Children: []view.Node{view.Text{Value: opts.Body}},
		})
	}

	if opts.CTA != nil {
		textChildren = append(textChildren, view.Link{
			Href:  opts.CTA.Href,
			Label: opts.CTA.Label,
			Class: "alternatingrows-cta alternatingrows-cta--ghost",
		})
	}

	textCol := view.Section{
		Tag:      view.SectionDiv,
		Class:    "alternatingrows-text",
		Children: textChildren,
	}

	// self-emitter contract (closes #1115): first child is the scoped
	// <style> block containing mobile-collapse + prefers-reduced-motion rules.
	return view.Section{
		Tag:   view.SectionDiv,
		Class: rowClass(opts.Flip, opts.Class),
		Children: []view.Node{
			view.RawHTML{HTML: buildScopedStyle()},
			mediaCol,
			textCol,
		},
	}
}

// Rows returns a [view.Node] rendering a sequence of alternating rows
// inside a wrapping section with class "alternatingrows-stack".
//
// Rows is the convenience constructor for the common case where the
// caller wants an automatic L-R-L-R rhythm: even-indexed rows (0, 2,
// 4, …) default to Flip nil (media left) and odd-indexed rows (1, 3,
// 5, …) default to Flip &true (media right). Individual row overrides
// take full precedence in both directions: a non-nil [RowOpts.Flip] is
// always respected regardless of the row's index:
//
//   - nil Flip: the automatic rhythm applies (even→left, odd→right).
//   - non-nil Flip &true: media-right on this row regardless of index.
//   - non-nil Flip &false: media-left on this row regardless of index
//     (use [FlipFalse] for concise struct literals).
//
// The outer wrapper carries class "alternatingrows-stack" and an
// optional additional Class when StackClass is non-empty. Each
// individual row produced by [Row] self-emits the scoped <style> block
// as its first child (self-emitter contract, closes #1115).
//
// Empty rows is valid — the wrapper is still emitted with no children.
func Rows(rows []RowOpts, stackClass string) view.Node {
	wrapperClass := "alternatingrows-stack"
	if stackClass != "" {
		wrapperClass = fmt.Sprintf("%s %s", wrapperClass, stackClass)
	}

	children := make([]view.Node, len(rows))
	for i, r := range rows {
		// Auto-flip odd rows for L-R-L-R rhythm only when the caller has
		// not provided an explicit Flip value (nil = "use default rhythm").
		// A non-nil Flip is always honored, in either direction (fixes #2948).
		if r.Flip == nil && i%2 == 1 {
			r.Flip = FlipTrue
		}
		children[i] = Row(r)
	}

	return view.Section{
		Tag:      view.SectionDiv,
		Class:    wrapperClass,
		Children: children,
	}
}
