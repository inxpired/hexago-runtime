// Package magazinesplitrow provides the 50/50 magazine-split row primitive:
// a circular or rounded media column alongside a bio/prose column, generalised
// from the team-row pattern. It suits team sections,
// editorial profiles, and any two-column layout where a photograph or
// illustration sits at equal visual weight to a block of prose.
//
// # Layout model
//
// The widget renders a two-column container where each column occupies exactly
// half the available width. The media column holds an image that is either
// circular (aspect-ratio 1/1, border-radius 50%) or rounded (configurable
// border-radius). The prose column holds an optional heading plus arbitrary
// [view.Node] body content.
//
// Media and prose columns swap sides via the [Side] field — "left" puts the
// media on the left (default), "right" puts it on the right.
//
// # Mobile collapse (≤767.98px)
//
// At ≤767.98px the two columns stack vertically with media on top.
// [MagazineSplitRow] self-emits the `@media (max-width: 767.98px)` rule in
// its inline `<style>` block — consumers do NOT need to add it manually.
// This follows the bentogrid / iconcard / stickyscroll self-emitter precedent
// and closes the #829-class consistency gap (issue #1075):
//
//	@media (max-width: 767.98px) {
//	    .magazinesplitrow { flex-direction: column; }
//	    .magazinesplitrow__media { width: 100%; max-width: 320px; margin: 0 auto; }
//	    .magazinesplitrow__prose { width: 100%; }
//	}
//
// # Motion accessibility — reduced-motion and no-anim
//
// [MagazineSplitRow] self-emits an inline `<style>` block as its first child
// containing:
//
//   - An `@media (max-width: 767.98px)` mobile-collapse rule (see above).
//   - An `@media (prefers-reduced-motion: reduce)` rule that zeroes both
//     `animation` and `transition` on the outer row container. This protects
//     consumers who layer entry animations: the OS-level preference is respected
//     automatically without any extra wiring from the caller.
//   - A `.no-anim .magazinesplitrow` rule that provides the same suppression
//     headlessly (no media query, no JavaScript) when the outer element carries
//     the "no-anim" class.
//
// Callers can opt out of entry animations by setting [MagazineSplitRowOpts.NoAnim]
// to true, which emits the "no-anim" class on the outer wrapper and lets the
// self-emitted CSS rule zero any consumer-added animation or transition.
//
// The full self-emitted CSS contract — both mobile-collapse AND reduced-motion
// are owned by this package. Consumer CSS only needs to add layout/color rules:
//
//	/* If layering an entry animation, just add: */
//	@keyframes magazinesplitrow-in { from { opacity: 0; } to { opacity: 1; } }
//	.magazinesplitrow { animation: magazinesplitrow-in 0.3s ease; }
//	/* The self-emitted <style> block already guards prefers-reduced-motion,
//	   .no-anim, and the ≤767.98px mobile-collapse — no extra rules needed. */
//
// # Scoped class names
//
// Every emitted CSS class carries the "magazinesplitrow-" prefix to prevent
// leaking generic names into the consuming project's CSS namespace:
//
//   - magazinesplitrow — the outer flex row container
//   - magazinesplitrow--media-left / magazinesplitrow--media-right — side modifier
//   - magazinesplitrow--no-anim — emitted when [MagazineSplitRowOpts.NoAnim] is true
//   - magazinesplitrow__media — the image column wrapper
//   - magazinesplitrow__media--circle — circular crop modifier
//   - magazinesplitrow__media--rounded — rounded-corner modifier
//   - magazinesplitrow__prose — the text column wrapper
//   - magazinesplitrow__heading — the optional heading element
//
// # Build IR via view node types
//
// The package builds its output from [view.Section], [view.Heading], [view.Image],
// and [view.RawHTML] nodes exclusively — no raw HTML string concatenation.
//
// See: issue #740, issue #1027.
package magazinesplitrow

import (
	"fmt"

	"github.com/inxpired/hexago-runtime/view"
)

// buildScopedStyle returns the inline <style> block that MagazineSplitRow
// emits as its first child. It is a function (not a const) so the mobile-
// collapse breakpoint is sourced from [view.MobileCollapseMaxWidth] rather
// than a hand-typed literal — keeps the single canonical definition in sync
// (issue #827 gate: TestNoHandTyped767_98InEmissionCode).
func buildScopedStyle() string {
	return "<style>\n" +
		"/* Mobile collapse at ≤" + view.MobileCollapseMaxWidth + ": stack columns vertically, media on top.\n" +
		"   Mirrors bentogrid / iconcard / stickyscroll self-emitter contract (issue #1075). */\n" +
		"@media (max-width: " + view.MobileCollapseMaxWidth + ") {\n" +
		"  .magazinesplitrow {\n" +
		"    flex-direction: column;\n" +
		"  }\n" +
		"  .magazinesplitrow__media {\n" +
		"    width: 100%;\n" +
		"    max-width: 320px;\n" +
		"    margin: 0 auto;\n" +
		"  }\n" +
		"  .magazinesplitrow__prose {\n" +
		"    width: 100%;\n" +
		"  }\n" +
		"}\n" +
		"/* prefers-reduced-motion: suppress any consumer-layered entry animation.\n" +
		"   Both animation and transition are zeroed per view-patterns.md §6 contract.\n" +
		"   !important overrides possible consumer stylesheet specificity (issue #1027). */\n" +
		"@media (prefers-reduced-motion: reduce) {\n" +
		"  .magazinesplitrow {\n" +
		"    animation: none !important;\n" +
		"    transition: none !important;\n" +
		"  }\n" +
		"}\n" +
		"/* .no-anim / .magazinesplitrow--no-anim: programmatic suppression without media query */\n" +
		".no-anim .magazinesplitrow,\n" +
		".no-anim.magazinesplitrow,\n" +
		".magazinesplitrow--no-anim .magazinesplitrow,\n" +
		".magazinesplitrow--no-anim.magazinesplitrow {\n" +
		"  animation: none !important;\n" +
		"  transition: none !important;\n" +
		"}\n" +
		"</style>"
}

// MediaShape is the bounded set of image crop shapes for the media column.
// Using a typed constant prevents stringly-typed call sites and makes the
// set of valid shapes visible at compile time.
type MediaShape string

const (
	// MediaShapeCircle crops the image to a circle (aspect-ratio 1/1,
	// border-radius 50%). The canonical shape for team-member portrait
	// photography and avatar-style layouts.
	MediaShapeCircle MediaShape = "circle"

	// MediaShapeRounded crops the image with a configurable border-radius
	// (the default is a comfortable 1rem / 16px which consumer CSS supplies
	// via the magazinesplitrow__media--rounded class). Use this for landscape
	// or taller portrait photographs where a full circle crop would hide
	// too much of the subject.
	MediaShapeRounded MediaShape = "rounded"
)

// scopedStyleNote: the scoped <style> block is built by [buildScopedStyle] so
// the mobile-collapse breakpoint is sourced from [view.MobileCollapseMaxWidth]
// rather than a hand-typed literal (issue #827 gate). See [MagazineSplitRow] for
// the full contract of the emitted CSS:
//
//   - @media (max-width: MobileCollapseMaxWidth): stacks columns vertically on mobile.
//   - @media (prefers-reduced-motion: reduce): zeroes animation + transition.
//   - .no-anim / .magazinesplitrow--no-anim: programmatic suppression rule.

// MagazineSplitRowOpts configures one magazine-split row.
//
// Zero-value defaults:
//   - MediaSide defaults to "left" (media on the left column, prose on the right).
//   - MediaShape defaults to [MediaShapeCircle].
//   - HeadingLevel defaults to 3 (renders as an <h3> element).
//   - HeadingLevel values outside [1,6] fall back to 3 silently.
//   - NoAnim defaults to false (the "no-anim" modifier is not emitted).
//
// MediaSrc and MediaAlt are the load-bearing fields — an empty MediaSrc
// still emits the media column wrapper (preserving the 50/50 layout) but
// renders no <img> element; an empty MediaAlt is allowed for decorative
// images.
type MagazineSplitRowOpts struct {
	// MediaSrc is the URL (or path) of the portrait or media image.
	// When empty, the media column wrapper is still emitted but contains
	// no <img> element — preserving the two-column layout skeleton.
	MediaSrc string

	// MediaAlt is the accessibility alternative text for the image.
	// Pass MediaAlt="" for purely decorative images that convey no
	// information beyond what the prose column already says.
	MediaAlt string

	// MediaShape selects the image crop geometry. Defaults to
	// [MediaShapeCircle] when the zero value is supplied.
	MediaShape MediaShape

	// MediaSide places the media column on the "left" (default, zero value)
	// or "right" of the prose column.
	MediaSide string

	// Heading is the optional display name or title rendered above the
	// prose body as an <hN> element. Omitted when empty.
	Heading string

	// HeadingLevel selects the heading element level: 1–6. Values outside
	// [1,6] fall back to 3 silently. Zero value produces level 3 (h3),
	// which is the appropriate subordinate heading level for a team member
	// inside a section headed by an <h2>.
	HeadingLevel int

	// Body is the prose content rendered in the text column. Accepts any
	// [view.Node] — typically a [view.Paragraph] or a [view.Section]
	// wrapping multiple paragraphs. When nil, only the heading (if set)
	// appears in the prose column.
	Body view.Node

	// Class is an optional additional CSS class string appended to the
	// outer row container alongside the base "magazinesplitrow" class.
	// Empty Class emits only the base class.
	Class string

	// ID is an optional id attribute on the outer row container. Empty
	// ID emits no id attribute.
	ID string

	// NoAnim, when true, adds the "magazinesplitrow--no-anim" modifier to
	// the outer wrapper class. The self-emitted <style> block wires this
	// modifier to zero both animation and transition on the outer element,
	// suppressing any consumer-layered entry animation without JavaScript.
	// Equivalent to passing Class: "magazinesplitrow--no-anim" but is the
	// typed, idiomatic form — consistent with peer packages (bentogrid,
	// balancedcardgrid, sectionhero, stickyscroll). Closes issue #1027.
	NoAnim bool
}

// normalizedMediaShape returns [MediaShapeCircle] for the zero value and
// for any unrecognised string, and [MediaShapeRounded] when the caller
// explicitly requests it. This is the single normalization point.
func normalizedMediaShape(s MediaShape) MediaShape {
	if s == MediaShapeRounded {
		return MediaShapeRounded
	}
	return MediaShapeCircle
}

// normalizedMediaSide returns "left" or "right", defaulting to "left" for
// any unrecognised value including the zero value. This is the single
// normalization point used by both the outer container modifier and the
// child ordering logic.
func normalizedMediaSide(side string) string {
	if side == "right" {
		return "right"
	}
	return "left"
}

// normalizedHeadingLevel returns a heading level in [1,6], defaulting to 3
// for zero and out-of-range values.
func normalizedHeadingLevel(level int) int {
	if level >= 1 && level <= 6 {
		return level
	}
	return 3
}

// buildMediaColumn returns the media column wrapper [view.Section] containing
// either a [view.Image] node (when src is non-empty) or an empty column
// (when src is empty). The shape modifier class is always applied so
// consumer CSS can target the shape even when the image is absent.
func buildMediaColumn(src, alt string, shape MediaShape) view.Node {
	shapeClass := fmt.Sprintf("magazinesplitrow__media magazinesplitrow__media--%s", string(shape))

	var children []view.Node
	if src != "" {
		children = []view.Node{
			view.Image{
				Src:     src,
				Alt:     alt,
				Loading: "lazy",
				Class:   "magazinesplitrow__img",
			},
		}
	}

	return view.Section{
		Tag:      view.SectionDiv,
		Class:    shapeClass,
		Children: children,
	}
}

// buildProseColumn returns the prose column wrapper [view.Section] containing
// an optional heading and the body node.
func buildProseColumn(heading string, headingLevel int, body view.Node) view.Node {
	var children []view.Node

	if heading != "" {
		children = append(children, view.Heading{
			Level: headingLevel,
			Text:  heading,
			Class: "magazinesplitrow__heading",
		})
	}

	if body != nil {
		children = append(children, body)
	}

	return view.Section{
		Tag:      view.SectionDiv,
		Class:    "magazinesplitrow__prose",
		Children: children,
	}
}

// MagazineSplitRow returns a [view.Node] rendering the 50/50 magazine-split
// row anatomy: a media column (circular or rounded image) beside a prose
// column (optional heading + body content).
//
// The returned node is a [view.Section] with tag div and class
// "magazinesplitrow magazinesplitrow--media-{side}[ magazinesplitrow--no-anim][ Class]"
// carrying:
//
//  1. A [view.RawHTML] inline <style> block scoped to "magazinesplitrow"
//     classes, carrying a @media (prefers-reduced-motion: reduce) guard and
//     a .no-anim / .magazinesplitrow--no-anim programmatic suppression rule.
//     Emitted once per MagazineSplitRow call so a page with multiple rows
//     incurs multiple <style> injections — callers who prefer a single global
//     stylesheet can extract the CSS from [ScopedCSS] and manage injection
//     themselves.
//  2. The media column (first in DOM for left-media, second for right-media).
//  3. The prose column (second in DOM for left-media, first for right-media).
//
// Tab order matches visual order — children are ordered so that keyboard
// focus traversal follows the visual left-to-right arrangement.
//
// Consumer CSS is responsible for the 50/50 column layout and the image
// crop geometry. The ≤767.98px mobile-collapse rule is self-emitted by this
// package (closes issue #1075). The scoped class names (all prefixed with
// "magazinesplitrow") are the stable contract between this builder and the
// CSS layer.
//
// To suppress entry animations programmatically, set [MagazineSplitRowOpts.NoAnim]
// to true — this emits the "magazinesplitrow--no-anim" modifier, which the
// self-emitted <style> block wires to zero animation and transition.
func MagazineSplitRow(opts MagazineSplitRowOpts) view.Node {
	shape := normalizedMediaShape(opts.MediaShape)
	side := normalizedMediaSide(opts.MediaSide)
	level := normalizedHeadingLevel(opts.HeadingLevel)

	// Outer class: always "magazinesplitrow magazinesplitrow--media-{side}",
	// with optional no-anim modifier and extra class appended.
	outerClass := fmt.Sprintf("magazinesplitrow magazinesplitrow--media-%s", side)
	if opts.NoAnim {
		outerClass = outerClass + " magazinesplitrow--no-anim"
	}
	if opts.Class != "" {
		outerClass = outerClass + " " + opts.Class
	}

	mediaCol := buildMediaColumn(opts.MediaSrc, opts.MediaAlt, shape)
	proseCol := buildProseColumn(opts.Heading, level, opts.Body)

	// Tab order matches visual order: for left-media the media column comes
	// first in the DOM; for right-media the prose column comes first.
	var columns []view.Node
	if side == "left" {
		columns = []view.Node{mediaCol, proseCol}
	} else {
		columns = []view.Node{proseCol, mediaCol}
	}

	// Prepend the scoped style block (first child, per self-emitter convention).
	children := make([]view.Node, 0, len(columns)+1)
	children = append(children, view.RawHTML{HTML: buildScopedStyle()})
	children = append(children, columns...)

	return view.Section{
		Tag:      view.SectionDiv,
		Class:    outerClass,
		ID:       opts.ID,
		Children: children,
	}
}

// NoAnimClass is the headless variant class name that suppresses consumer
// entry animations. Consumers check for this class to decide whether to
// skip CSS transitions on the outer row container.
//
// The preferred way to apply this is via [MagazineSplitRowOpts.NoAnim], which
// emits the typed "magazinesplitrow--no-anim" modifier. NoAnimClass ("no-anim")
// is the generic utility class that the self-emitted <style> block also targets.
//
// Usage: pass it via [MagazineSplitRowOpts.Class]:
//
//	MagazineSplitRow(MagazineSplitRowOpts{
//	    Class: magazinesplitrow.NoAnimClass,
//	    ...
//	})
const NoAnimClass = "no-anim"

// ReducedMotionQuery is the CSS media query string that governs animation
// suppression per the "prefers-reduced-motion: reduce" OS-level setting.
// Exported so consumers building companion CSS can reference the exact
// media-query string:
//
//	@media (prefers-reduced-motion: reduce) {
//	    .magazinesplitrow { animation: none !important; transition: none !important; }
//	}
//
// The self-emitted <style> block from [MagazineSplitRow] already includes this
// rule — consumers only need to add it if they manage a global stylesheet
// instead of relying on the inline block.
const ReducedMotionQuery = "(prefers-reduced-motion: reduce)"

// ScopedCSS returns the raw CSS text that MagazineSplitRow injects inline via
// the scoped <style> block. Callers who prefer to manage a single global
// stylesheet can call ScopedCSS() and include the result in their CSS bundle
// instead of relying on the per-instance <style> injection.
//
// The CSS covers:
//   - An @media (max-width: view.MobileCollapseMaxWidth) mobile-collapse rule
//     that stacks the two columns vertically (media on top) on narrow viewports
//     (closes issue #1075).
//   - A @media (prefers-reduced-motion: reduce) rule that zeroes animation and
//     transition on .magazinesplitrow elements.
//   - A .no-anim / .magazinesplitrow--no-anim programmatic suppression rule that
//     mirrors the media-query rule without requiring a media query.
func ScopedCSS() string { return buildScopedStyle() }

// MobileCollapseMaxWidth is the CSS max-width breakpoint (with unit) at which
// the two-column layout collapses to a single stacked column with media on top.
// Consumer CSS targets this breakpoint:
//
//	@media (max-width: 767.98px) { ... }
//
// The value is sourced from the canonical [view.MobileCollapseMaxWidth]
// constant so that all substrate primitives share a single definition.
const MobileCollapseMaxWidth = view.MobileCollapseMaxWidth
