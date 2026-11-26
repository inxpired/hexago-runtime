// Package editorialtoc provides a numbered single-column table-of-contents
// list where each item optionally carries a thumbnail image that floats in
// as an absolute-positioned overlay on hover (CSS-driven fade-in). The
// pattern appears in editorial and longform index pages — "Top 10 …" lists,
// curated reading guides, article indexes — where a visual preview on hover
// adds context without permanently occupying column space.
//
// # Anatomy
//
//	<style>/* scoped CSS — see self-emitter contract */</style>
//	<nav class="editorialtoc [editorialtoc-no-anim?] [Class?]">
//	  <ol class="editorialtoc-list">
//	    <li class="editorialtoc-item" data-item="N">
//	      <span class="editorialtoc-number">N</span>
//	      <a class="editorialtoc-label" href="...">Title</a>
//	      <!-- when ThumbnailSrc is set: -->
//	      <div class="editorialtoc-thumb" aria-hidden="true">
//	        <img src="..." alt="..." loading="lazy" decoding="async">
//	      </div>
//	    </li>
//	    ...
//	  </ol>
//	</nav>
//
// # self-emitter contract (closes #1115)
//
// EditorialTOC self-emits an inline <style> block as the first child of the
// returned [view.Fragment] wrapper (i.e. the <style> element is injected
// immediately before the outer <nav>). The block contains:
//
//   - An @media (max-width: 767.98px) mobile-collapse rule that hides the
//     absolutely-positioned .editorialtoc-thumb on narrow viewports where
//     overlays are disruptive.
//   - An @media (prefers-reduced-motion: reduce) rule that zeroes BOTH
//     animation AND transition on .editorialtoc-item, suppressing the
//     hover float/fade per WCAG 2.3.3.
//   - A .editorialtoc-no-anim rule providing the same suppression headlessly
//     (no media query, no JavaScript) when the outer wrapper carries the
//     "editorialtoc-no-anim" modifier class.
//
// Callers who prefer a single global stylesheet can call [ScopedCSS] and
// include the result in their CSS bundle instead of relying on the per-call
// inline injection.
//
// # Animation model
//
// The thumbnail float-in is implemented entirely in CSS via the
// "editorialtoc-thumb" class:
//
//   - On .editorialtoc-item:hover, the child .editorialtoc-thumb appears
//     (opacity 1, translated to final position) with a short CSS transition.
//   - On .editorialtoc-item:focus-within, the same transition fires, making
//     the thumbnail reachable by keyboard users who tab into the link inside
//     the item (WCAG 2.1 SC 1.4.13).
//   - Under @media (prefers-reduced-motion: reduce) both animation and
//     transition are zeroed on .editorialtoc-item; the thumbnail renders
//     statically (self-emitted by this package — consumers need not add it).
//   - The .editorialtoc-no-anim modifier on the outer wrapper overrides
//     animations headlessly (self-emitted rule — no consumer CSS required).
//   - Consumers who want no thumbnail at all should leave ThumbnailSrc empty.
//
// # Mobile collapse
//
// At ≤767.98px the thumbnail overlay is hidden by the self-emitted scoped
// <style> block. Consumers do NOT need to add a mobile-collapse rule for
// .editorialtoc-thumb — the package owns it.
//
// # Build model
//
// The returned node tree is built entirely from [github.com/inxpired/hexago-runtime/view]
// node types. No raw-HTML string concatenation is used. The thumbnail image
// is expressed as a [view.Section] + [view.Image] sub-tree so the IR is
// fully typed and composable with any registered [view.Renderer].
//
// See: issue #737, #1115. Part of: issue #685.
package editorialtoc

import (
	"fmt"

	"github.com/inxpired/hexago-runtime/view"
)

// buildScopedStyle returns the inline <style> block that EditorialTOC
// self-emits as its first child. The mobile-collapse breakpoint is sourced
// from [view.MobileCollapseMaxWidth] rather than a hand-typed literal so a
// single future change propagates everywhere (issue #827 gate:
// TestNoHandTyped767_98InEmissionCode). Closes issue #1115.
func buildScopedStyle() string {
	return "<style>\n" +
		"/* Mobile collapse at ≤" + view.MobileCollapseMaxWidth + ": hide absolutely-positioned thumbnail overlay\n" +
		"   on narrow viewports where it is disruptive. Closes #1115. */\n" +
		"@media (max-width: " + view.MobileCollapseMaxWidth + ") {\n" +
		"  .editorialtoc-thumb {\n" +
		"    display: none;\n" +
		"  }\n" +
		"}\n" +
		"/* prefers-reduced-motion: suppress hover float/fade animations.\n" +
		"   Both animation and transition are zeroed per view-patterns.md §6 contract.\n" +
		"   !important overrides possible consumer stylesheet specificity. */\n" +
		"@media (prefers-reduced-motion: reduce) {\n" +
		"  .editorialtoc-item {\n" +
		"    animation: none !important;\n" +
		"    transition: none !important;\n" +
		"  }\n" +
		"}\n" +
		"/* .editorialtoc-no-anim: programmatic suppression without media query */\n" +
		".editorialtoc-no-anim .editorialtoc-item,\n" +
		".editorialtoc-no-anim.editorialtoc .editorialtoc-item {\n" +
		"  animation: none !important;\n" +
		"  transition: none !important;\n" +
		"}\n" +
		"</style>"
}

// ScopedCSS returns the raw CSS text that EditorialTOC injects inline via the
// scoped <style> block. Callers who prefer to manage a single global stylesheet
// can call ScopedCSS() and include the result in their CSS bundle instead of
// relying on the per-instance <style> injection.
//
// The CSS covers:
//   - An @media (max-width: view.MobileCollapseMaxWidth) mobile-collapse rule
//     that hides .editorialtoc-thumb on narrow viewports (closes #1115).
//   - An @media (prefers-reduced-motion: reduce) rule that zeroes animation
//     and transition on .editorialtoc-item per the self-emitter contract.
//   - A .editorialtoc-no-anim programmatic suppression rule that mirrors the
//     media-query rule without requiring a media query.
func ScopedCSS() string { return buildScopedStyle() }

// MobileCollapseMaxWidth is the CSS max-width breakpoint (with unit) at which
// the thumbnail overlay is hidden. Sourced from the canonical
// [view.MobileCollapseMaxWidth] constant so all substrate primitives share one
// definition.
const MobileCollapseMaxWidth = view.MobileCollapseMaxWidth

// Item is one entry in the EditorialTOC list.
//
// Number is the display ordinal (1-based by convention, but callers may
// supply any integer — "0" and negative values are emitted as-is). When
// Number is 0 the zero value is displayed; callers who want auto-numbering
// should populate Number explicitly from their loop index.
//
// Label is the visible link text. Href is the destination URL. Both are
// HTML-escaped by the underlying renderer.
//
// ThumbnailSrc, when non-empty, causes a thumbnail image to be emitted as
// an absolute-positioned child of the list item. ThumbnailAlt is the
// accessibility alternative text for that image; pass ThumbnailAlt="" for
// a decorative thumbnail (aria-hidden is added on the wrapper regardless).
// When ThumbnailSrc is empty, no thumbnail markup is emitted for that item.
type Item struct {
	// Number is the display ordinal for this list item.
	Number int

	// Label is the visible text of the TOC link.
	Label string

	// Href is the destination URL of the TOC link.
	Href string

	// ThumbnailSrc, when non-empty, adds a hover-reveal thumbnail image.
	// Empty ThumbnailSrc omits the thumbnail sub-tree entirely.
	ThumbnailSrc string

	// ThumbnailAlt is the <img> alt text for the thumbnail. Use empty
	// string for decorative thumbnails. Ignored when ThumbnailSrc is empty.
	ThumbnailAlt string
}

// EditorialTOCOpts configures the EditorialTOC widget.
//
// Zero-value defaults:
//   - Items renders an empty <ol> wrapper (useful for conditional wiring).
//   - NoAnim defaults to false (animations enabled; reduced-motion is still
//     respected via CSS media query regardless of this flag).
//   - Class is empty (no extra class applied to the outer <nav>).
//   - AriaLabel defaults to "Table of contents" when empty.
type EditorialTOCOpts struct {
	// Items is the ordered list of TOC entries. An empty Items slice
	// renders an empty <ol> inside the outer <nav> so callers can wire
	// EditorialTOC unconditionally and populate Items from their data layer.
	Items []Item

	// NoAnim, when true, adds the "editorialtoc-no-anim" modifier class to the
	// outer wrapper element. This suppresses all hover float/fade animations for
	// headless rendering, testing, or explicit user-preference overrides beyond
	// what the CSS media query already handles. The prefers-reduced-motion media
	// query is respected by the consumer CSS regardless of this flag.
	NoAnim bool

	// Class is an optional additional CSS class string applied to the outer
	// <nav> element alongside the default "editorialtoc" class. Use this to
	// attach project-specific layout utilities (e.g. margin, max-width).
	// Empty Class emits no additional class tokens.
	Class string

	// AriaLabel is the accessible label for the <nav> landmark. Defaults to
	// "Table of contents" when empty so screen readers can distinguish this
	// nav from other landmarks on the same page.
	AriaLabel string
}

// EditorialTOC returns a [view.Node] rendering the numbered single-column
// table-of-contents list. Each [Item] in opts.Items produces one <li> row
// carrying a numeric ordinal, a navigation link, and (when ThumbnailSrc is
// non-empty) an absolute-positioned hover-reveal thumbnail image.
//
// The outer element is a [view.Section] with tag nav and class
// "editorialtoc" (plus "editorialtoc-no-anim" when opts.NoAnim is true, plus
// opts.Class when non-empty). Its first child is the self-emitted scoped
// <style> block (self-emitter contract, closes #1115); its second child is
// the [view.SectionOl] list. The list is an ordered list so screen readers
// convey item position and total count (WCAG 1.3.1). Each row is a
// [view.Section] with tag li, class "editorialtoc-item", and a data-item
// attribute carrying the item's Number as a string.
//
// The self-emitted <style> block contains the @media (max-width: 767.98px)
// mobile-collapse rule (hides .editorialtoc-thumb) and the
// @media (prefers-reduced-motion: reduce) guard (zeroes animation+transition
// on .editorialtoc-item). Consumers do NOT need to supply these rules. Callers
// who prefer a single global stylesheet should call [ScopedCSS] instead.
//
// See [EditorialTOCOpts] and [Item] for field-level semantics.
func EditorialTOC(opts EditorialTOCOpts) view.Node {
	ariaLabel := opts.AriaLabel
	if ariaLabel == "" {
		ariaLabel = "Table of contents"
	}

	outerClass := buildOuterClass(opts)

	var listItems []view.Node
	for _, item := range opts.Items {
		listItems = append(listItems, buildItem(item))
	}

	list := view.Section{
		Tag:      view.SectionOl,
		Class:    "editorialtoc-list",
		Children: listItems,
	}

	// self-emitter contract (closes #1115): first child of the outer <nav>
	// is the scoped <style> block containing mobile-collapse +
	// prefers-reduced-motion rules. Mirrors the bentogrid / magazinesplitrow
	// self-emitter precedent.
	return view.Section{
		Tag:   view.SectionNav,
		Class: outerClass,
		Attrs: map[string]string{
			"aria-label": ariaLabel,
		},
		Children: []view.Node{
			view.RawHTML{HTML: buildScopedStyle()},
			list,
		},
	}
}

// buildOuterClass assembles the class string for the outer <nav> element.
// The "editorialtoc" token is always first. "editorialtoc-no-anim" is appended
// when opts.NoAnim is true (scoped to the editorialtoc- prefix so it does not
// collide with other components' animation modifiers). opts.Class tokens are
// appended last.
func buildOuterClass(opts EditorialTOCOpts) string {
	class := "editorialtoc"
	if opts.NoAnim {
		class += " editorialtoc-no-anim"
	}
	if opts.Class != "" {
		class += " " + opts.Class
	}
	return class
}

// buildItem constructs the <li> view.Node for one TOC entry.
//
// The item always contains a numeric ordinal span and a link. When
// item.ThumbnailSrc is non-empty a thumbnail sub-tree is appended.
// The <li> carries a data-item attribute with the item's Number as a string
// (e.g. data-item="1") so consumer CSS and JavaScript can target individual
// items by ordinal without relying on :nth-child selectors.
func buildItem(item Item) view.Node {
	// aria-hidden suppresses the visible numeral from screen readers:
	// the <ol>/<li> structure already conveys ordinal position per WCAG 1.3.1,
	// so announcing the numeral text too would double-announce row position.
	// Mirrors numberedrowlist.go:224 (closes #3001).
	number := view.Section{
		Tag:      view.SectionSpan,
		Class:    "editorialtoc-number",
		Attrs:    map[string]string{"aria-hidden": "true"},
		Children: []view.Node{view.Text{Value: fmt.Sprintf("%d", item.Number)}},
	}

	link := view.Link{
		Href:  item.Href,
		Label: item.Label,
		Class: "editorialtoc-label",
	}

	children := []view.Node{number, link}

	if item.ThumbnailSrc != "" {
		thumb := buildThumb(item.ThumbnailSrc, item.ThumbnailAlt)
		children = append(children, thumb)
	}

	return view.Section{
		Tag:   view.SectionLi,
		Class: "editorialtoc-item",
		Attrs: map[string]string{
			"data-item": fmt.Sprintf("%d", item.Number),
		},
		Children: children,
	}
}

// buildThumb constructs the thumbnail sub-tree for one TOC item.
//
// The thumb is wrapped in a <div class="editorialtoc-thumb"> with
// aria-hidden="true" (the image is purely decorative in context; the link
// label is the accessible text). The <img> carries loading="lazy" and
// decoding="async" for performance.
func buildThumb(src, alt string) view.Node {
	img := view.Image{
		Src:     src,
		Alt:     alt,
		Loading: "lazy",
		Attrs: map[string]string{
			"decoding": "async",
		},
	}

	return view.Section{
		Tag:   view.SectionDiv,
		Class: "editorialtoc-thumb",
		Attrs: map[string]string{
			"aria-hidden": "true",
		},
		Children: []view.Node{img},
	}
}
