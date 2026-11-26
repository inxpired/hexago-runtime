// Package bentogrid provides a variable-span tile mosaic component for the
// "bento box" editorial layout: a CSS grid where each tile can span
// multiple columns and rows, with optional image-as-background and a
// bottom-gradient overlay for legibility. The gradient overlay is
// composing [github.com/inxpired/hexago-runtime/view/imagefade]'s
// bottom-fade mask so the gradient is never reinvented in-package.
//
// The pattern appears on portfolio-style home pages and editorial landing
// pages where a photo-rich mosaic communicates the range of a service or
// product portfolio at a glance, for example in "work" and "capabilities"
// sections.
//
// Usage:
//
//	grid := bentogrid.BentoGrid([]bentogrid.Tile{
//	    {
//	        ColSpan: 2, RowSpan: 2,
//	        ImageSrc: "/img/hero.webp", ImageAlt: "Main project",
//	        Overlay: true,
//	        Content: view.Heading{Level: 2, Text: "Featured Work", Class: "bentogrid-tile-title"},
//	    },
//	    {
//	        ColSpan: 1, RowSpan: 1,
//	        ImageSrc: "/img/b.webp", ImageAlt: "Side project",
//	    },
//	}, bentogrid.BentoGridOpts{Columns: 3})
//
// The helper returns a [view.Node] (a [view.Section] backed by
// structured sub-sections and scoped CSS) that can be composed into any
// [view.Section].Children or Page.Body slice.
//
// Accessibility: tiles carrying an image that acts as the sole content
// identifier must supply a non-empty [Tile.ImageAlt]. Decorative tiles
// (ImageAlt == "") still render a valid img element with an empty alt
// attribute as required by WCAG.
//
// Animation: the hover-lift animation is suppressed when the user agent
// reports prefers-reduced-motion: reduce. Callers may also apply the
// CSS class "no-anim" to the outer grid node to disable all tile
// animations programmatically (e.g. during server-side rendering tests
// or for users who opt out via a preference toggle in the UI). The
// "no-anim" class is headless — no JavaScript is required.
//
// Mobile: at ≤767.98 px all tiles collapse to a single-column layout
// (ColSpan and RowSpan are reset) so the mosaic degrades gracefully on
// narrow viewports.
//
// Theming: the tile background is expressed as var(--surface-overlay, #f3f4f6)
// so it adapts to both light and dark themes via the host page's CSS custom
// property. The fallback #f3f4f6 (neutral-100) preserves light-mode equivalence
// when the custom property is absent.
//
// Span safety: Tile.ColSpan values that exceed BentoGridOpts.Columns are
// silently clamped to Columns before rendering. This prevents a tile from
// spilling into implicit grid columns and breaking the mosaic layout.
// Valid (non-overflowing) ColSpan inputs produce byte-stable output.
//
// Security: Tile.ImageSrc is routed through [urlsafe.SanitizeURL] before HTML
// attribute escaping for both the overlay path (imagefade.ImageFade) and the
// plain-image path, blocking javascript:, data:, and vbscript: scheme injection
// into img src attributes and ensuring consistent sanitization across both tile
// variants.
//
// No new go.mod dependencies — the package builds entirely on the stdlib,
// the local view types, view/imagefade, and view/urlsafe.
package bentogrid

import (
	"fmt"
	"strings"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/imagefade"
	"github.com/inxpired/hexago-runtime/view/urlsafe"
)

// Tile is one cell in the bento grid. A tile may span multiple columns
// and rows. When ImageSrc is non-empty the tile renders the image as a
// CSS background-style cover using an <img> with object-fit: cover; when
// Overlay is also true the bottom-gradient fade from
// view/imagefade is applied as a mask-image overlay on top of
// the image so text placed in Content remains legible.
//
// ColSpan and RowSpan control the CSS grid-column-span and grid-row-span
// respectively. Zero or negative values default to 1 so a zeroed Tile is
// always well-formed. At ≤767.98 px the browser resets both to 1 (single
// column).
//
// Content is the optional Node that renders inside the tile overlay
// area. It appears in a flex column anchored to the bottom of the tile
// when Overlay is true, and centred vertically when Overlay is false. A
// nil Content renders an empty tile body (image-only tile).
//
// Class is appended to the tile wrapper's default class set
// (bentogrid-tile) with a space separator. Use it to apply additional
// Tailwind utilities or project-specific design tokens.
type Tile struct {
	// ColSpan is the CSS grid column span (≥1; zero defaults to 1).
	// Values greater than BentoGridOpts.Columns are clamped to Columns so
	// that the emitted grid-column span never exceeds the grid width —
	// an unclamped span would extend the tile into implicit columns and
	// break the mosaic layout.
	ColSpan int
	// RowSpan is the CSS grid row span (≥1; zero defaults to 1). Grid rows
	// are implicit (no fixed row count), so no upper-bound clamping is
	// applied; very large RowSpan values will simply grow the row track.
	RowSpan int

	// ImageSrc is the URL of the background image. When non-empty the
	// tile renders as an image tile (img with object-fit: cover). When
	// empty the tile renders as a plain content tile (no image).
	ImageSrc string
	// ImageAlt is the accessibility alternative text for the tile
	// image. Pass ImageAlt="" for purely decorative tiles whose sole
	// meaning is communicated by Content.
	ImageAlt string

	// Overlay, when true and ImageSrc is non-empty, applies a
	// bottom-gradient overlay via the imagefade mask-image technique so
	// content placed at the bottom of the tile remains readable against
	// the photograph. Overlay has no effect when ImageSrc is empty.
	Overlay bool
	// OverlayStop is the imagefade StopAt percentage for the gradient
	// overlay (e.g. "60%"). Defaults to "50%" when empty. Only
	// consulted when both ImageSrc and Overlay are set.
	OverlayStop string

	// Content is the optional Node rendered inside the tile. When nil
	// the tile body is empty (image-only). When non-nil and Overlay is
	// true, Content is anchored to the tile's bottom edge; when Overlay
	// is false it is centred vertically and horizontally.
	Content view.Node

	// Class is appended to the tile's default class list with a space
	// separator. Leave empty to use the default class only.
	Class string
}

// BentoGridOpts configures the overall grid container.
//
// Zero-value defaults:
//   - Columns defaults to 3 (three-column mosaic).
//   - Gap defaults to "1rem" (gap between tiles).
//
// Class is appended to the outer grid wrapper's default class set
// (bentogrid) with a space separator. Apply "no-anim" here to suppress
// all tile hover animations programmatically.
//
// ID sets an optional id attribute on the outer grid element.
//
// MinTileHeight is the minimum CSS height for every tile (e.g. "200px",
// "15rem"). Defaults to "200px" when empty.
type BentoGridOpts struct {
	// Columns is the number of equal-width columns in the grid. Zero or
	// negative values default to 3.
	Columns int

	// Gap is the CSS gap value between tiles (e.g. "1rem", "16px").
	// Defaults to "1rem" when empty.
	Gap string

	// MinTileHeight is the minimum height of each tile row track
	// (e.g. "200px", "15rem"). Defaults to "200px" when empty.
	MinTileHeight string

	// Class is appended to the outer grid wrapper's class list.
	// Pass "no-anim" to disable all hover animations without JavaScript.
	Class string

	// ID sets the id attribute on the outer grid element. Empty
	// ID emits no id attribute (back-compat).
	ID string
}

// normalizeOpts fills zero-value fields on opts with their defaults.
func normalizeOpts(opts *BentoGridOpts) {
	if opts.Columns <= 0 {
		opts.Columns = 3
	}
	if opts.Gap == "" {
		opts.Gap = "1rem"
	}
	if opts.MinTileHeight == "" {
		opts.MinTileHeight = "200px"
	}
}

// normalizeTile fills zero-value ColSpan/RowSpan on t with 1.
func normalizeTile(t *Tile) {
	if t.ColSpan <= 0 {
		t.ColSpan = 1
	}
	if t.RowSpan <= 0 {
		t.RowSpan = 1
	}
	if t.OverlayStop == "" {
		t.OverlayStop = "50%"
	}
}

// clampTileSpans enforces grid-safety constraints on a tile after
// normalizeTile has been applied.
//
// ColSpan is clamped to [1, columns]: a tile declaring a span wider than
// the grid's column count would cause the browser to extend the tile into
// implicit columns, breaking the mosaic. The clamped value equals the
// declared value when ColSpan ≤ columns, so valid inputs are byte-stable.
//
// RowSpan has no fixed grid maximum (rows are implicit), so it is left
// unchanged; normalizeTile's ≤0 guard already prevents negative values.
func clampTileSpans(t *Tile, columns int) {
	if t.ColSpan > columns {
		t.ColSpan = columns
	}
}

// BentoGrid returns a [view.Node] rendering a CSS grid mosaic of variable-
// span tiles. Each tile in tiles is rendered as a grid cell; tiles with
// an image use that image as a cover-positioned background; tiles with
// Overlay: true apply the imagefade bottom-gradient mask for content
// legibility.
//
// The outer element is a <div> with class "bentogrid" (plus any
// opts.Class suffix). The CSS grid is expressed via an inline style
// carrying grid-template-columns and gap. Each tile wrapper carries an
// inline style with grid-column: span N and grid-row: span M.
//
// The returned node is a [view.Section] with tag div; embed it anywhere
// a [view.Node] is accepted.
func BentoGrid(tiles []Tile, opts BentoGridOpts) view.Node {
	normalizeOpts(&opts)

	// Scoped CSS block emitted as the first child so consumers don't
	// need to load an external stylesheet — the component is self-
	// contained. The style is scoped to the bentogrid- prefix.
	css := scopedCSS(opts)

	// Build tile nodes.
	tileNodes := make([]view.Node, 0, len(tiles)+1)
	tileNodes = append(tileNodes, view.RawHTML{HTML: css})

	for i := range tiles {
		t := tiles[i]
		normalizeTile(&t)
		clampTileSpans(&t, opts.Columns)
		tileNodes = append(tileNodes, renderTile(t))
	}

	// Outer wrapper class.
	outerClass := "bentogrid"
	if opts.Class != "" {
		outerClass = "bentogrid " + opts.Class
	}

	// Outer wrapper inline style: CSS grid columns + gap.
	// opts.Gap is embedded verbatim into the style attribute value — do NOT
	// pre-escape it with htmlAttrEscape here. The outer node is a structured
	// view.Section whose Attrs map is escaped by the renderer's writeAttrValue
	// (template.HTMLEscapeString). Pre-escaping would cause double-escaping:
	// & → &amp; → &amp;amp;. (#2861)
	gridStyle := fmt.Sprintf(
		"display: grid; grid-template-columns: repeat(%d, 1fr); gap: %s;",
		opts.Columns,
		opts.Gap,
	)

	// opts.ID is similarly passed raw into Attrs — the renderer escapes it.
	attrs := map[string]string{"style": gridStyle}
	if opts.ID != "" {
		attrs["id"] = opts.ID
	}

	return view.Section{
		Tag:      view.SectionDiv,
		Class:    outerClass,
		Attrs:    attrs,
		Children: tileNodes,
	}
}

// renderTile produces the view.Node for a single bento tile.
func renderTile(t Tile) view.Node {
	// Tile wrapper inline style: column span, row span, min-height via
	// the outer grid's row track (auto-rows carries the min-height).
	spanStyle := fmt.Sprintf(
		"grid-column: span %d; grid-row: span %d; position: relative; overflow: hidden;",
		t.ColSpan,
		t.RowSpan,
	)

	// Tile wrapper class.
	tileClass := "bentogrid-tile"
	if t.Class != "" {
		tileClass = "bentogrid-tile " + t.Class
	}

	children := buildTileChildren(t)

	return view.Section{
		Tag:      view.SectionDiv,
		Class:    tileClass,
		Attrs:    map[string]string{"style": spanStyle},
		Children: children,
	}
}

// buildTileChildren assembles the inner nodes for a tile.
//
// Structure per tile variant:
//
//   - Image tile with overlay:
//     <div class="bentogrid-tile-img-wrap"> [imagefade node] </div>
//     <div class="bentogrid-tile-body bentogrid-tile-body--overlay"> [Content] </div>
//
//   - Image tile without overlay:
//     <div class="bentogrid-tile-img-wrap"> [plain img] </div>
//     <div class="bentogrid-tile-body"> [Content] </div>  (omitted when nil)
//
//   - Plain tile (no image):
//     <div class="bentogrid-tile-body"> [Content] </div>  (omitted when nil)
func buildTileChildren(t Tile) []view.Node {
	var children []view.Node

	if t.ImageSrc != "" {
		if t.Overlay {
			// Use imagefade for the bottom-gradient mask. SideBottom
			// means the gradient originates from the bottom edge upward
			// so the bottom of the image fades into the text area.
			imgNode := imagefade.ImageFade(t.ImageSrc, t.ImageAlt, imagefade.ImageFadeOpts{
				Side:   imagefade.SideBottom,
				StopAt: t.OverlayStop,
				Anchor: "bentogrid-tile-img",
			})
			children = append(children, view.Section{
				Tag:      view.SectionDiv,
				Class:    "bentogrid-tile-img-wrap",
				Children: []view.Node{imgNode},
			})
		} else {
			// Plain image tile: <img> with object-fit:cover inside a
			// positioned wrapper. We use RawHTML for the <img> directly
			// (same approach as imagefade) to carry loading/decoding
			// attrs cleanly.
			// #2648: route ImageSrc through urlsafe.SanitizeURL before
			// htmlAttrEscape, mirroring the overlay path which routes
			// through imagefade → urlsafe.SanitizeURL. htmlAttrEscape
			// alone only escapes HTML metacharacters; it does NOT strip
			// dangerous schemes (javascript:, data:, vbscript:).
			imgHTML := fmt.Sprintf(
				`<img class="bentogrid-tile-img" src="%s" alt="%s" loading="lazy" decoding="async">`,
				htmlAttrEscape(urlsafe.SanitizeURL(t.ImageSrc)),
				htmlAttrEscape(t.ImageAlt),
			)
			children = append(children, view.Section{
				Tag:      view.SectionDiv,
				Class:    "bentogrid-tile-img-wrap",
				Children: []view.Node{view.RawHTML{HTML: imgHTML}},
			})
		}
	}

	if t.Content != nil {
		bodyClass := "bentogrid-tile-body"
		if t.Overlay && t.ImageSrc != "" {
			bodyClass = "bentogrid-tile-body bentogrid-tile-body--overlay"
		}
		children = append(children, view.Section{
			Tag:      view.SectionDiv,
			Class:    bodyClass,
			Children: []view.Node{t.Content},
		})
	}

	return children
}

// safeCSSLen validates that v is a safe CSS length value for embedding inside
// a <style> block. Only values matching the pattern <number>[.<number>]?<unit>
// (e.g. "200px", "15rem", "50%") are accepted; anything else falls back to
// defaultVal. This prevents CSS injection via metacharacters like "{" and "}"
// which htmlAttrEscape does NOT escape (it targets HTML-attribute context, not
// CSS context). Mirrors the safeCSSWidth validator in view/imagefade.
func safeCSSLen(v, defaultVal string) string {
	if v == "" {
		return defaultVal
	}
	// Scan a leading integer or decimal number.
	var digits, seenDot bool
	i := 0
	for i < len(v) {
		c := v[i]
		if c >= '0' && c <= '9' {
			digits = true
			i++
			continue
		}
		if c == '.' && !seenDot && digits {
			seenDot = true
			i++
			continue
		}
		break
	}
	if !digits || i == 0 || i >= len(v) {
		return defaultVal
	}
	unit := v[i:]
	switch unit {
	case "%", "px", "em", "rem", "vw", "vh", "vmin", "vmax", "ch", "fr",
		"svh", "svw", "dvh", "dvw", "cqw", "cqh":
		return v
	}
	return defaultVal
}

// scopedCSS returns the inline <style> block that styles the bentogrid
// component. All selectors are namespaced to the bentogrid- prefix.
//
// The block covers:
//   - .bentogrid-tile base styles (border-radius, overflow hidden,
//     background: var(--surface-overlay, #f3f4f6) for dark-mode adaptation)
//   - .bentogrid-tile-img-wrap (absolutely fills the tile)
//   - .bentogrid-tile-img (object-fit: cover, full-fill)
//   - .bentogrid-tile-body and .bentogrid-tile-body--overlay positioning
//   - Hover-lift animation (.bentogrid-tile:hover transform translate)
//   - prefers-reduced-motion: reduce suppresses the hover-lift
//   - .no-anim .bentogrid-tile suppresses the hover-lift programmatically
//   - @media (max-width: 767.98px) collapses every tile to full width
//
// opts.MinTileHeight is validated by safeCSSLen before insertion into the
// <style> block, preventing CSS injection via metacharacters (#sec-C3).
func scopedCSS(opts BentoGridOpts) string {
	var b strings.Builder

	// The format string is split so that the mobile-collapse breakpoint is
	// sourced from [view.MobileCollapseMaxWidth] rather than a hand-typed literal.
	// MinTileHeight is validated by safeCSSLen; malformed values fall back to
	// "200px" to prevent CSS injection (#sec-C3).
	safeMinHeight := safeCSSLen(opts.MinTileHeight, "200px")
	fmt.Fprintf(&b, `<style>
.bentogrid-tile {
  border-radius: 0.5rem;
  overflow: hidden;
  background: var(--surface-overlay, #f3f4f6);
  min-height: %s;
  transition: transform 0.22s ease, box-shadow 0.22s ease;
}
.bentogrid-tile:hover {
  transform: translateY(-4px);
  box-shadow: 0 8px 24px rgba(0,0,0,0.14);
}
.bentogrid-tile-img-wrap {
  position: absolute;
  inset: 0;
  width: 100%%;
  height: 100%%;
}
/* imagefade wrapper inside the tile: stretch to fill */
.bentogrid-tile-img-wrap > div {
  width: 100%%;
  height: 100%%;
}
.bentogrid-tile-img {
  width: 100%%;
  height: 100%%;
  object-fit: cover;
  display: block;
}
.bentogrid-tile-body {
  position: relative;
  z-index: 1;
  padding: 1rem;
  display: flex;
  flex-direction: column;
  justify-content: center;
  align-items: flex-start;
  height: 100%%;
}
.bentogrid-tile-body--overlay {
  position: absolute;
  bottom: 0;
  left: 0;
  right: 0;
  height: auto;
  justify-content: flex-end;
  background: transparent;
  z-index: 2;
}
/* prefers-reduced-motion: suppress hover lift.
   Both animation and transition are zeroed per view-patterns.md §6 contract.
   !important overrides possible consumer stylesheet specificity (issue #1023). */
@media (prefers-reduced-motion: reduce) {
  .bentogrid-tile {
    animation: none !important;
    transition: none !important;
  }
  .bentogrid-tile:hover {
    transform: none;
    box-shadow: none;
  }
}
/* .no-anim class: headless programmatic suppression.
   Mirrors the prefers-reduced-motion rule without requiring a media query.
   !important ensures the suppression wins over consumer stylesheet rules. */
.no-anim .bentogrid-tile,
.no-anim.bentogrid-tile {
  animation: none !important;
  transition: none !important;
}
.no-anim .bentogrid-tile:hover,
.no-anim.bentogrid-tile:hover {
  transform: none;
  box-shadow: none;
}
`, safeMinHeight)
	// Mobile-collapse block: breakpoint sourced from view.MobileCollapseMaxWidth.
	fmt.Fprintf(&b, "/* mobile collapse: single column at ≤%s */\n@media (max-width: %s) {\n  .bentogrid {\n    grid-template-columns: 1fr !important;\n  }\n  .bentogrid-tile {\n    grid-column: span 1 !important;\n    grid-row: span 1 !important;\n  }\n}\n</style>",
		view.MobileCollapseMaxWidth, view.MobileCollapseMaxWidth)

	return b.String()
}

// htmlAttrEscape minimally escapes characters dangerous in a
// double-quoted HTML attribute context. Mirrors the same helper in
// view/imagefade; kept local to avoid a cross-package dependency
// on an unexported function.
func htmlAttrEscape(s string) string {
	if !strings.ContainsAny(s, `"&<>`) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString("&quot;")
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
