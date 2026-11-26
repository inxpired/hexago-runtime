// Package iconcard provides an icon-card layout primitive: an icon slot
// (rendered from a project-registered SVG glyph), a title, an optional
// tagline, and an optional call-to-action link.
//
// Anatomy:
//
//   - Icon slot: a 24×24 viewBox SVG rendered via the [GlyphRegistry]
//     slug→SVG mapping. When the slug is not registered, the registry
//     returns the built-in fallback glyph (a simple diamond outline).
//   - Title: a display heading rendered as an <h3> by default (configurable
//     via TitleAs).
//   - Tagline: an optional short body paragraph beneath the title.
//   - CTA: an optional call-to-action [view.Link] anchored to the card foot.
//
// Style baseline for every glyph registered in or served by this package:
//
//   - viewBox="0 0 24 24"
//   - fill="none"
//   - stroke="currentColor"
//   - stroke-width="2"
//   - vector-effect: non-scaling-stroke (CSS, not an SVG attribute)
//
// Projects register their own slug→SVG mappings via [Register]; Hexago ships
// only the registry mechanism, the style baseline, and the fallback glyph.
//
// CSS class names use the "iconcard-" prefix to avoid leaking generic names
// into the consuming project's CSS namespace.
//
// Mobile collapse: the card switches to a single-column layout at ≤767.98 px.
// The consumer must load the matching CSS (or inline equivalent) — the
// package emits the class names; styling is the consumer's responsibility.
//
// Animation: the card carries the "iconcard-animated" class. Projects may
// disable animation by adding the "no-anim" class to the wrapping element or
// any ancestor; under prefers-reduced-motion: reduce, animations are
// suppressed by scoping the keyframes to a matching media query.
//
// Build IR via [github.com/inxpired/hexago-runtime/view] node types
// only — no raw-HTML string concatenation.
package iconcard

import (
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/inxpired/hexago-runtime/view"
)

// svgOuterTag matches a leading <svg …> opening tag so we can detect and strip
// full <svg>…</svg> wrappers passed to Register.  The pattern is intentionally
// simple: it fires only when the string starts with an <svg (case-insensitive)
// tag, which is the class of mistake the preview gallery made (#825).  It does
// NOT attempt to match embedded <svg> elements that are valid inner markup (e.g.
// a nested symbol definition); those would be unusual but legal in a glyph.
var svgOuterTagRe = regexp.MustCompile(`(?i)^\s*<svg(\s[^>]*)?>`)

// svgClosingTagRe matches the trailing </svg> so we can strip it together with
// the opening tag when normalising a full wrapper to inner markup.
var svgClosingTagRe = regexp.MustCompile(`(?i)</svg\s*>\s*$`)

// fallbackGlyphMarkup is the built-in fallback glyph rendered when a slug is
// not found in the registry. It is a simple 24×24 diamond outline that
// satisfies the style baseline (no fill, currentColor stroke, stroke-width 2).
const fallbackGlyphMarkup = `<path d="M12 2 L22 12 L12 22 L2 12 Z" stroke="currentColor" stroke-width="2" fill="none" stroke-linejoin="round" vector-effect="non-scaling-stroke"/>`

// registry is the process-wide slug→SVG-inner-markup table.
var registry = &GlyphRegistry{
	glyphs: make(map[string]string),
}

// GlyphRegistry is a concurrency-safe slug→SVG-inner-markup table. Projects
// call [Register] (or [GlyphRegistry.Register] on a custom registry) to
// associate a URL-safe slug with the inner markup of an SVG glyph that
// satisfies the Hexago style baseline:
//
//   - viewBox="0 0 24 24" (emitted by [IconCard] around the markup)
//   - fill="none"
//   - stroke="currentColor"
//   - stroke-width="2"
//   - vector-effect: non-scaling-stroke (applied via inline style by the renderer)
//
// The registry ships no built-in glyphs beyond the fallback; every project is
// responsible for registering the slugs it uses. The fallback glyph
// (a diamond outline) is returned automatically by [Lookup] for any unknown
// slug so a mis-registered card never crashes the page.
type GlyphRegistry struct {
	mu     sync.RWMutex
	glyphs map[string]string
}

// Register associates slug with the inner SVG markup string. slug must be a
// non-empty string; calling Register with an empty slug is a no-op. The markup
// must contain only the path/shape elements that appear inside an <svg> element
// — the <svg> wrapper itself is emitted by [IconCard]. If markup begins with a
// full <svg …>…</svg> wrapper, Register automatically strips the outer wrapper
// and stores only the inner markup, preventing the invalid nested-SVG output
// that a raw <svg>…</svg> argument would otherwise produce (#825).
//
// Callers may overwrite an existing registration by calling Register again with
// the same slug.
//
// Register is safe for concurrent use and is typically called once at program
// startup (init functions or main before the HTTP server starts).
//
// SECURITY: markup is stored verbatim (after outer-SVG stripping) and rendered
// as raw HTML inside the icon-slot SVG element. Hexago trusts the caller to
// supply markup that is safe for the target rendering context. Registering
// markup from untrusted user input (e.g. user-uploaded SVG assets) WITHOUT
// sanitising it first is a stored-XSS vector — <script> and event-handler
// attributes will execute in the browser. The registry is intended for
// project-controlled, developer-authored glyph assets only. For user-supplied
// SVG, sanitise with a dedicated SVG sanitiser (e.g. bluemonday with an SVG
// policy) before calling Register.
func (r *GlyphRegistry) Register(slug, markup string) {
	if slug == "" {
		return
	}
	// Strip a full <svg …>…</svg> outer wrapper if present (#825). The <svg>
	// wrapper is emitted by IconCard; registering one produces invalid nested
	// <svg class="iconcard-glyph"><svg …>…</svg></svg> output.
	inner := normaliseGlyphMarkup(markup)
	r.mu.Lock()
	r.glyphs[slug] = inner
	r.mu.Unlock()
}

// normaliseGlyphMarkup strips a leading <svg …> and trailing </svg> wrapper
// from markup, returning the inner content.  If no outer wrapper is found the
// input is returned unchanged.  Whitespace surrounding the inner content is
// preserved so the stored string matches caller expectations in tests.
func normaliseGlyphMarkup(markup string) string {
	loc := svgOuterTagRe.FindStringIndex(markup)
	if loc == nil {
		return markup
	}
	// Strip the opening tag.
	inner := markup[loc[1]:]
	// Strip the closing tag.
	inner = svgClosingTagRe.ReplaceAllString(inner, "")
	return inner
}

// Lookup returns the inner SVG markup string for slug. When slug is not
// registered, Lookup returns the built-in fallback glyph markup and false.
// The boolean return distinguishes a registered hit (true) from the fallback
// (false) so call sites that want to detect unknown slugs can do so without
// a second lookup.
func (r *GlyphRegistry) Lookup(slug string) (markup string, ok bool) {
	r.mu.RLock()
	markup, ok = r.glyphs[slug]
	r.mu.RUnlock()
	if !ok {
		return fallbackGlyphMarkup, false
	}
	return markup, true
}

// Register associates slug with inner SVG markup in the process-wide registry.
// It is a package-level convenience wrapper around the default [GlyphRegistry].
// See [GlyphRegistry.Register] for the full contract.
func Register(slug, markup string) {
	registry.Register(slug, markup)
}

// Lookup returns the inner SVG markup for slug from the process-wide registry.
// It is a package-level convenience wrapper around the default [GlyphRegistry].
// See [GlyphRegistry.Lookup] for the full contract.
func Lookup(slug string) (markup string, ok bool) {
	return registry.Lookup(slug)
}

// DefaultRegistry returns the process-wide [GlyphRegistry] instance. Projects
// that want to register glyphs in a batch (e.g. from a loop over a set of
// icon definitions) can call DefaultRegistry once and call Register on the
// returned pointer rather than calling the package-level Register function
// repeatedly.
func DefaultRegistry() *GlyphRegistry {
	return registry
}

// IconCardOpts configures the content and presentation of an icon card.
//
// Zero-value defaults:
//   - TitleAs defaults to 3 (renders the title as an <h3> element).
//   - GlyphSlug, when empty, renders the fallback glyph.
//   - Tagline, when empty, omits the tagline paragraph.
//   - CTALabel / CTAHref, when empty, omit the CTA link.
type IconCardOpts struct {
	// GlyphSlug is the registry key for the icon rendered in the card's
	// icon slot. When empty or not registered, the fallback glyph is used.
	GlyphSlug string

	// Title is the card's display heading text.
	Title string

	// TitleAs selects the heading level: 3 (default, zero value) renders
	// <h3>; 2 renders <h2>; 4–6 are accepted. Values outside [2,6] fall
	// back to 3 silently.
	TitleAs int

	// Tagline is a short body paragraph beneath the title. Omitted when empty.
	Tagline string

	// CTALabel is the visible text of the optional call-to-action link.
	// When CTALabel is empty the CTA slot is omitted entirely (CTAHref is
	// ignored too).
	CTALabel string

	// CTAHref is the destination URL of the optional call-to-action link.
	// Rendered only when CTALabel is non-empty.
	CTAHref string

	// Class is an optional extra CSS class appended to the outer card
	// wrapper. Use it to attach project-specific spacing or grid utilities.
	// The scoped "iconcard-" prefixed classes are always present; Class is
	// appended with a single space separator.
	Class string
}

// normalizedTitleAs returns a heading level in [2,6], defaulting to 3.
func normalizedTitleAs(level int) int {
	if level >= 2 && level <= 6 {
		return level
	}
	return 3
}

// glyphNode returns a view.SVG node for the icon slot of the card.
// It looks up the slug in the process-wide registry; unknown slugs fall back
// to the built-in fallback glyph. The SVG wrapper satisfies the Hexago style
// baseline: viewBox 0 0 24 24, fill none, stroke currentColor, stroke-width 2.
// The inline style carries vector-effect: non-scaling-stroke.
func glyphNode(slug string) view.Node {
	markup, _ := registry.Lookup(slug)
	return view.SVG{
		Class:  "iconcard-glyph",
		Markup: markup,
		Attrs: map[string]string{
			"viewBox":      "0 0 24 24",
			"fill":         "none",
			"stroke":       "currentColor",
			"stroke-width": "2",
			"style":        "vector-effect: non-scaling-stroke;",
			"aria-hidden":  "true",
		},
	}
}

// IconCard returns a [view.Node] rendering the full four-part icon-card
// anatomy: icon slot → title → optional tagline → optional CTA.
//
// The returned node is a [view.Section] with tag div and class
// "iconcard iconcard-animated {opts.Class}" (opts.Class is appended only when
// non-empty). Its children are:
//
//   - A [view.Section] with class "iconcard-icon" containing the SVG glyph
//     resolved from opts.GlyphSlug via the process-wide [GlyphRegistry]
//     (unknown slugs render the built-in fallback glyph).
//   - A [view.Section] with class "iconcard-body" containing:
//   - A [view.Heading] at level opts.TitleAs (default 3) with class
//     "iconcard-title".
//   - When opts.Tagline is non-empty: a [view.Paragraph] with class
//     "iconcard-tagline" containing a [view.Text].
//   - When opts.CTALabel is non-empty: a [view.Link] with class
//     "iconcard-cta" carrying opts.CTAHref and opts.CTALabel.
//
// All emitted class names carry the "iconcard-" prefix so they do not collide
// with application-level class names. Mobile collapse (≤767.98 px) and
// animation suppression (prefers-reduced-motion: reduce / .no-anim) are
// enforced by the consumer's CSS against the emitted classes.
func IconCard(opts IconCardOpts) view.Node {
	level := normalizedTitleAs(opts.TitleAs)

	// Outer wrapper class.
	wrapperClass := "iconcard iconcard-animated"
	if opts.Class != "" {
		wrapperClass = fmt.Sprintf("%s %s", wrapperClass, opts.Class)
	}

	// Body children: heading, optional tagline, optional CTA.
	bodyChildren := []view.Node{
		view.Heading{
			Level: level,
			Text:  opts.Title,
			Class: "iconcard-title",
		},
	}

	if opts.Tagline != "" {
		bodyChildren = append(bodyChildren, view.Paragraph{
			Class:    "iconcard-tagline",
			Children: []view.Node{view.Text{Value: opts.Tagline}},
		})
	}

	if opts.CTALabel != "" {
		bodyChildren = append(bodyChildren, view.Link{
			Href:  opts.CTAHref,
			Label: opts.CTALabel,
			Class: "iconcard-cta",
		})
	}

	return view.Section{
		Tag:   view.SectionDiv,
		Class: wrapperClass,
		Children: []view.Node{
			view.Section{
				Tag:      view.SectionDiv,
				Class:    "iconcard-icon",
				Children: []view.Node{glyphNode(opts.GlyphSlug)},
			},
			view.Section{
				Tag:      view.SectionDiv,
				Class:    "iconcard-body",
				Children: bodyChildren,
			},
		},
	}
}

// StyleBaselineCSS returns a view.Node containing an inline <style> block
// with the minimum CSS that implements the iconcard layout contract:
//
//   - .iconcard: flex row layout, gap, mobile collapse at ≤767.98 px.
//   - .iconcard-icon: fixed 24×24 icon slot with non-scaling-stroke.
//   - .iconcard-animated: no-op class (consumers animate against it).
//   - prefers-reduced-motion: reduce — disables all iconcard animations.
//   - .no-anim .iconcard-animated (and .no-anim.iconcard-animated): aliases
//     the reduced-motion suppression so operators can opt out without a media
//     query.
//
// This helper is optional — projects with a design system may apply equivalent
// CSS through their own stylesheet. StyleBaselineCSS exists as a convenience
// for projects that need a self-contained embed with no external CSS dependency.
func StyleBaselineCSS() view.Node {
	var b strings.Builder
	b.WriteString(`.iconcard{display:flex;flex-direction:row;align-items:flex-start;gap:1rem}`)
	b.WriteString(`.iconcard-icon{flex-shrink:0;width:24px;height:24px}`)
	b.WriteString(`.iconcard-icon svg{width:100%;height:100%;display:block;vector-effect:non-scaling-stroke}`)
	b.WriteString(`.iconcard-body{flex:1 1 0%}`)
	b.WriteString("@media(max-width:" + view.MobileCollapseMaxWidth + "){.iconcard{flex-direction:column}}")
	b.WriteString(`@media(prefers-reduced-motion:reduce){.iconcard-animated *{animation:none!important;transition:none!important}}`)
	b.WriteString(`.no-anim .iconcard-animated *,.no-anim.iconcard-animated *{animation:none!important;transition:none!important}`)
	return view.RawHTML{HTML: fmt.Sprintf("<style>%s</style>", b.String())}
}
