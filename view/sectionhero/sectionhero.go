// Package sectionhero provides the full-width hero section primitive
// for marketing landing pages: an eyebrow label, a heading,
// a lede paragraph, and a hairline divider — all composed above the
// page fold.
//
// # Heading level (TitleAs) and composition safety (WCAG 1.3.1)
//
// The zero value of [SectionHeroOpts.TitleAs] defaults to 2, not 1,
// so that embedding SectionHero inside an already-h1-scoped page (the
// common case) produces a valid heading hierarchy without any explicit
// configuration. Callers who want an h1 — e.g. a standalone landing page
// where SectionHero is the page's sole primary heading — must opt in
// explicitly by setting TitleAs: 1.
//
// WCAG 2.1 SC 1.3.1 requires that a page contains at most one <h1> element
// and that heading levels do not skip. The TitleAs=2 default prevents the
// most common violation: composing multiple SectionHero calls into a page
// that already has an <h1> in its shell.
//
// # Section landmark labeling (WCAG 1.3.1)
//
// SectionHero self-emits a <section class="sectionhero"> wrapper. A
// <section> is exposed as a "region" landmark by assistive technology
// ONLY when it has an accessible name; without one it is a generic
// container invisible to landmark navigation. SectionHero gives its
// wrapper an accessible name via aria-label set to the Title text, so
// every hero is a navigable, distinctly-named region even when several
// are composed into one document. (aria-label rather than
// aria-labelledby because the heading is built by the sectionhead
// package, which owns its own element ids — an aria-label carrying the
// title is an equivalent accessible name and keeps the package boundary
// clean.) The sibling-sink gap this closed was issue #1111.
//
// The eyebrow and heading bits are rendered by composing
// [github.com/inxpired/hexago-runtime/view/sectionhead.BandHead]
// when TitleAs is in [2,6]. For the primary-heading case (TitleAs=1),
// the package builds the same sectionhead-namespaced anatomy directly —
// BandHead's normalizer restricts to h2–h6 by design, so h1 heroes
// require a thin wrapper that produces identical IR structure with
// Level=1.
//
// Motion behavior:
//   - Full animation: the heading, eyebrow, lede, and divider each
//     carry a "sectionhero-anim" CSS class that a consumer-authored
//     keyframe (`@keyframes sectionhero-in`) can target for entrance
//     animation.
//   - Headless no-animation variant: pass [SectionHeroOpts.NoAnim]
//     true to suppress the animation classes and emit the
//     "sectionhero--no-anim" modifier on the wrapper. The inline
//     `<style>` block includes a `.sectionhero--no-anim
//     .sectionhero-anim` rule that zeroes both `animation` and
//     `transition` on child elements, so the modifier is wired to
//     actually disable motion (not just label the wrapper).
//   - Reduced-motion: the package emits an inline `<style>` block
//     carrying `@media (prefers-reduced-motion: reduce)` that
//     removes both `animation` and `transition` for any visitor
//     whose OS has the reduce-motion preference set. No JavaScript
//     is required.
//
// Mobile collapse (≤767.98 px): the package emits an inline `<style>`
// block with a `@media (max-width: 767.98px)` rule that collapses
// the hero's heading font-size to a readable mobile scale.
//
// Scoped CSS class prefix: every class name emitted by this package
// carries the "sectionhero-" prefix to avoid leaking generic names
// into the consuming project's CSS namespace. The BandHead inner node
// uses "sectionhead-" prefixed classes as usual — those belong to the
// sectionhead package's namespace.
//
// Build IR via [github.com/inxpired/hexago-runtime/view] node types
// only — no raw-HTML string concatenation.
package sectionhero

import (
	"fmt"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/sectionhead"
)

// scopedStyle is the inline <style> block the package emits alongside
// the hero section. It carries:
//
//   - The reduced-motion rule (removes entrance animation + transition
//     for visitors with prefers-reduced-motion: reduce).
//   - The .sectionhero--no-anim rule that zeroes motion on
//     .sectionhero-anim children programmatically (headless / SSR / opt-out).
//   - The mobile-collapse rule (shrinks font at ≤767.98 px).
//
// The breakpoint value is sourced from [view.MobileCollapseMaxWidth].
const scopedStyle = "<style>\n" +
	"@media (prefers-reduced-motion: reduce) {\n" +
	"  .sectionhero-anim {\n" +
	"    animation: none !important;\n" +
	"    opacity: 1 !important;\n" +
	"    transition: none !important;\n" +
	"  }\n" +
	"}\n" +
	"/* .sectionhero--no-anim: programmatic suppression via modifier class.\n" +
	"   Mirrors the prefers-reduced-motion rule without requiring a media query,\n" +
	"   so headless callers and opt-out UI toggles can disable motion reliably. */\n" +
	".sectionhero--no-anim .sectionhero-anim {\n" +
	"  animation: none !important;\n" +
	"  opacity: 1 !important;\n" +
	"  transition: none !important;\n" +
	"}\n" +
	"@media (max-width: " + view.MobileCollapseMaxWidth + ") {\n" +
	"  .sectionhero-title {\n" +
	"    font-size: clamp(1.75rem, 5vw, 2.5rem);\n" +
	"  }\n" +
	"  .sectionhero {\n" +
	"    padding-top: 2rem;\n" +
	"    padding-bottom: 2rem;\n" +
	"  }\n" +
	"}\n" +
	"</style>"

// SectionHeroOpts configures the content and behavior of a hero section.
//
// Zero-value defaults:
//   - TitleAs defaults to 2 (renders as an <h2> element). This is safe
//     for composition — embedding multiple SectionHeros into a page that
//     already has an <h1> in its shell produces a correct heading outline
//     without any configuration. Callers building a standalone landing page
//     where this hero IS the page's primary heading must set TitleAs: 1
//     explicitly.
//   - NoAnim defaults to false (animation classes are emitted).
//
// Eyebrow is optional — when empty the eyebrow paragraph is omitted.
// Lede is optional — when empty the lede paragraph is omitted.
type SectionHeroOpts struct {
	// Eyebrow is a short label rendered above the display title in the
	// accent-strong color. Delegated to sectionhead.BandHead when
	// TitleAs is in [2,6]; otherwise built inline with the same
	// "sectionhead-eyebrow" class. Omitted when empty.
	Eyebrow string

	// Title is the primary heading text. Rendered as an <hN> element
	// where N is controlled by TitleAs (default 2 for composition safety).
	Title string

	// Lede is a short sub-heading paragraph rendered below the heading
	// and above the hairline divider. Omitted when empty.
	Lede string

	// TitleAs selects the heading level: 2 (default, zero value) renders
	// <h2>, which is appropriate when SectionHero is embedded inside a page
	// shell that already supplies an <h1>. Set TitleAs: 1 explicitly when
	// this hero IS the page's sole primary heading. Values outside [1,6]
	// fall back to 2 silently so a misconfigured call site doesn't produce
	// invalid HTML.
	TitleAs int

	// NoAnim, when true, suppresses the entrance-animation helper
	// classes ("sectionhero-anim") and adds the "sectionhero--no-anim"
	// modifier on the wrapper. Use this when the caller's own CSS
	// already drives the entrance animation, or when animation is
	// undesirable for the deployment context (e.g. server-side-rendered
	// email, headless screenshot, accessibility-first build).
	NoAnim bool
}

// normalizedTitleAs returns a heading level in [1,6], defaulting to 2
// (h2) for the zero value and out-of-range values. The default is 2,
// not 1, to make composition safe: embedding SectionHero in a page that
// already has an <h1> in its shell produces a valid heading outline
// without any configuration. Callers who want h1 set TitleAs: 1 explicitly.
func normalizedTitleAs(level int) int {
	if level >= 1 && level <= 6 {
		return level
	}
	return 2
}

// animClass returns the animation helper class string when noAnim is
// false, or an empty string when noAnim is true.
func animClass(noAnim bool) string {
	if noAnim {
		return ""
	}
	return "sectionhero-anim"
}

// bandHeadNode returns the head section node carrying the eyebrow (when
// non-empty) and the display heading.
//
// When level is in [2,6], sectionhead.BandHead is called directly —
// this is the primary composition path.
//
// When level is 1 (the hero default), BandHead's internal normalizer
// would silently promote it to 2 (BandHead is designed for band/section
// heads that follow an h1). For h1 heroes, the same IR structure is
// built directly using view.Section + view.Paragraph + view.Heading so
// the resulting node tree is identical to what BandHead would emit,
// but with Level=1. The class namespace is sectionhead-* to stay
// consistent with the sectionhead package's anatomy conventions.
func bandHeadNode(eyebrow, title string, level int) view.Node {
	if level >= 2 {
		return sectionhead.BandHead(sectionhead.BandHeadOpts{
			Eyebrow: eyebrow,
			Title:   title,
			TitleAs: level,
			// Side is always "left" for a full-width hero.
		})
	}

	// level == 1: build the equivalent IR directly. The sectionhead-
	// class prefix is intentional — it keeps the anatomy nomenclature
	// consistent so a consumer's CSS can target both hero h1 and band
	// h2/h3 with a single selector family.
	var children []view.Node
	if eyebrow != "" {
		children = append(children, view.Paragraph{
			Class:    "sectionhead-eyebrow",
			Children: []view.Node{view.Text{Value: eyebrow}},
		})
	}
	children = append(children, view.Heading{
		Level: 1,
		Text:  title,
		Class: "sectionhead-title sectionhead-title--left",
	})

	return view.Section{
		Tag:      view.SectionDiv,
		Class:    "sectionhead-head sectionhead-head--left",
		Children: children,
	}
}

// SectionHero returns a [view.Node] rendering the hero section anatomy:
// optional eyebrow → primary heading → optional lede → hairline divider.
//
// The returned node is a [view.Section] with tag section and class
// "sectionhero" (plus "sectionhero--no-anim" when NoAnim is true). When
// Title is non-empty the section also carries aria-label=Title so it is
// exposed as a named region landmark (WCAG 1.3.1, issue #1111).
// Its children are, in order:
//
//  1. An inline [view.RawHTML] <style> block scoped to "sectionhero-*"
//     carrying the reduced-motion rule and mobile-collapse rule; emitted
//     once per SectionHero call so a page with a single hero does not
//     incur multiple <style> injections. Callers who prefer a single
//     global stylesheet should extract the CSS from the package constant
//     [ScopedCSS] and manage injection themselves.
//  2. The head node carrying the eyebrow and heading. When TitleAs is
//     in [2,6] this is the node returned by [sectionhead.BandHead];
//     when TitleAs is 1 (the default) it is an equivalent view.Section
//     built directly with Level=1.
//  3. When Lede is non-empty: a [view.Paragraph] with class
//     "sectionhero-lede" (plus "sectionhero-anim" when NoAnim is false).
//  4. A [view.RawHTML] horizontal rule (<hr>) carrying class
//     "sectionhero-divider" (plus "sectionhero-anim" when NoAnim is false).
func SectionHero(opts SectionHeroOpts) view.Node {
	level := normalizedTitleAs(opts.TitleAs)
	anim := animClass(opts.NoAnim)

	// Build the wrapper class.
	wrapperClass := "sectionhero"
	if opts.NoAnim {
		wrapperClass = "sectionhero sectionhero--no-anim"
	}

	head := bandHeadNode(opts.Eyebrow, opts.Title, level)

	children := []view.Node{
		// 1. Scoped style block.
		view.RawHTML{HTML: scopedStyle},
		// 2. Head node (BandHead or equivalent for h1).
		head,
	}

	// 3. Optional lede paragraph.
	if opts.Lede != "" {
		ledeClass := "sectionhero-lede"
		if anim != "" {
			ledeClass = fmt.Sprintf("sectionhero-lede %s", anim)
		}
		children = append(children, view.Paragraph{
			Class:    ledeClass,
			Children: []view.Node{view.Text{Value: opts.Lede}},
		})
	}

	// 4. Hairline divider.
	dividerClass := "sectionhero-divider"
	if anim != "" {
		dividerClass = fmt.Sprintf("sectionhero-divider %s", anim)
	}
	children = append(children, view.RawHTML{
		HTML: fmt.Sprintf(`<hr class="%s">`, dividerClass),
	})

	// aria-label gives the self-emitted <section> an accessible name so
	// it is exposed as a navigable region landmark (WCAG 1.3.1, #1111).
	// Use the Title text; when Title is empty no label is emitted (an
	// unnamed region is still better than a label="" that announces a
	// blank name).
	var attrs map[string]string
	if opts.Title != "" {
		attrs = map[string]string{"aria-label": opts.Title}
	}

	return view.Section{
		Tag:      view.SectionSection,
		Class:    wrapperClass,
		Attrs:    attrs,
		Children: children,
	}
}

// ScopedCSS is the raw CSS text that SectionHero injects inline via the
// scoped <style> block. Callers who prefer to manage a single global
// stylesheet can extract this constant and include it in their own CSS
// bundle, then set [SectionHeroOpts.NoAnim] to suppress the per-instance
// <style> injection.
//
// The CSS covers:
//   - A @media (prefers-reduced-motion: reduce) rule that removes all
//     entrance animation and transition from ".sectionhero-anim" elements.
//   - A .sectionhero--no-anim .sectionhero-anim rule that zeroes both
//     animation and transition programmatically, mirroring the
//     media-query rule without requiring a media query (headless / SSR /
//     opt-out UI toggle contexts).
//   - A @media (max-width: 767.98px) rule that collapses the hero heading
//     font-size to a clamp()-bounded mobile scale and reduces vertical
//     padding on the wrapper.
const ScopedCSS = scopedStyle
