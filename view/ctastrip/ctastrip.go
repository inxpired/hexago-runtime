// Package ctastrip provides a full-width call-to-action band primitive that
// sits between page sections. The strip displays a short heading, optional
// supporting body copy, and a primary CTA link or button — all inside a
// visually distinct full-bleed background band.
//
// Anatomy:
//
//   - Band wrapper: a full-width <section> with class "ctastrip" (and
//     optional modifier classes for animation variants). The band is
//     designed to span the full viewport width so the consuming project's
//     CSS must pair it with a layout that removes the container's
//     horizontal padding on this element.
//   - Heading: the primary CTA headline rendered as an <hN> element
//     (level controlled by HeadingAs; default 2).
//   - Body: optional supporting paragraph displayed beneath the heading.
//     Omitted when Body is empty.
//   - Primary CTA: a [view.Link] styled with the primary CTA variant
//     class ("ctastrip-cta ctastrip-cta--primary"). The CTA is always
//     rendered — call sites must supply a non-empty Label and Href.
//
// Animation discipline:
//
//   - The band does not itself emit animation CSS; that is the consumer
//     stylesheet's responsibility.
//
//   - The class "ctastrip--no-anim" is added to the band wrapper when
//     [CTAStripOpts.NoAnim] is true, providing a headless hook for
//     disabling transitions (useful in tests, print stylesheets, and
//     user-controlled "reduced motion" mode).
//
//   - Consumer stylesheets should also add:
//
//     @media (prefers-reduced-motion: reduce) {
//     .ctastrip { /* disable transitions here */ }
//     }
//     .ctastrip.ctastrip--no-anim { /* same rules */ }
//
// Mobile collapse (≤767.98px):
//
//   - Regardless of [CTAStripOpts.MobileStack], [Strip] always emits a
//     defensive inline <style> block that prevents horizontal overflow at
//     ≤767.98px by enforcing flex-wrap: wrap and overflow-x: hidden on
//     the .ctastrip-inner element. This ensures a consumer who forgets to
//     set MobileStack: true never gets a broken horizontal-scroll layout
//     on narrow viewports.
//   - Setting [CTAStripOpts.MobileStack] true additionally adds the class
//     "ctastrip--mobile-stack" to the band wrapper so consumer CSS can
//     apply a full flex-direction: column stack at ≤767.98px.
//
// Section landmark labeling (WCAG 1.3.1):
//
//   - The band wrapper is a <section> landmark. A <section> is exposed
//     as a "region" by assistive technology ONLY when it has an
//     accessible name; without one it is a generic container invisible
//     to landmark navigation. [Strip] gives its wrapper an accessible
//     name via aria-label set to the Heading text, so every strip is a
//     navigable, distinctly-named region even when several are composed
//     into one document. (aria-label rather than aria-labelledby
//     because a CTA strip is composed many times per page — a static
//     heading id would produce duplicate-id defects; an aria-label
//     carrying the heading is an equivalent, collision-free accessible
//     name.) The sibling-sink gap this closed was issue #1111.
//
// Build IR via [github.com/inxpired/hexago-runtime/view] node types
// only — no raw-HTML string concatenation. Scoped class names use the
// "ctastrip-" prefix to avoid leaking generic names into the consuming
// project's CSS namespace.
package ctastrip

import (
	"strings"

	"github.com/inxpired/hexago-runtime/view"
)

// CTAStripOpts configures the content and layout of a CTA strip band.
//
// Zero-value defaults:
//   - HeadingAs defaults to 2 (renders as an <h2> element).
//   - MobileStack defaults to false (horizontal layout at all breakpoints).
//   - NoAnim defaults to false (animation classes are not suppressed).
type CTAStripOpts struct {
	// Heading is the primary CTA headline text. Rendered as an <hN>
	// element where N is controlled by HeadingAs.
	Heading string

	// Body is the optional supporting paragraph displayed beneath the
	// heading. Omitted entirely when empty.
	Body string

	// CTALabel is the visible text of the primary CTA link.
	CTALabel string

	// CTAHref is the destination URL of the primary CTA link.
	CTAHref string

	// HeadingAs selects the heading level: 2 (default) renders <h2>,
	// 3 renders <h3>. Values outside [2,6] fall back to 2 silently
	// so a misconfigured call site doesn't produce invalid HTML.
	HeadingAs int

	// MobileStack, when true, adds the "ctastrip--mobile-stack" modifier
	// class to the band wrapper. Consumer CSS should use this class to
	// switch from a horizontal layout to a vertical stack at ≤767.98px.
	//
	// Note: even when MobileStack is false, [Strip] emits a defensive
	// @media (max-width: 767.98px) rule that prevents horizontal overflow
	// on the inner wrapper (flex-wrap: wrap; overflow-x: hidden). Setting
	// MobileStack: true adds the modifier class for consumer-controlled
	// column stacking on top of that baseline protection.
	MobileStack bool

	// NoAnim, when true, adds the "ctastrip--no-anim" modifier class to
	// the band wrapper. Consumer CSS (and the @prefers-reduced-motion
	// media query) should use this class to disable entrance transitions
	// and any other CSS animations on the strip.
	NoAnim bool

	// Class is an optional additional CSS class appended to the band
	// wrapper after the scoped ctastrip class set. Use this for
	// one-off layout overrides (e.g. margin spacing tokens) without
	// polluting the scoped namespace.
	Class string
}

// normalizedHeadingAs returns a heading level in [2,6], defaulting to 2.
func normalizedHeadingAs(level int) int {
	if level >= 2 && level <= 6 {
		return level
	}
	return 2
}

// wrapperClass constructs the full class string for the band wrapper.
// It always starts with "ctastrip" and appends modifier classes
// ("ctastrip--mobile-stack", "ctastrip--no-anim") and an optional
// caller-supplied Class suffix.
func wrapperClass(opts CTAStripOpts) string {
	parts := []string{"ctastrip"}
	if opts.MobileStack {
		parts = append(parts, "ctastrip--mobile-stack")
	}
	if opts.NoAnim {
		parts = append(parts, "ctastrip--no-anim")
	}
	if opts.Class != "" {
		parts = append(parts, opts.Class)
	}
	return strings.Join(parts, " ")
}

// mobileOverflowStyle is the defensive inline <style> block emitted by
// every [Strip] call. It ensures that even when [CTAStripOpts.MobileStack]
// is false (horizontal layout), the inner wrapper cannot produce horizontal
// scroll at ≤767.98px: flex-wrap: wrap allows items to reflow and
// overflow-x: hidden prevents a fixed-row layout from escaping the viewport.
// The breakpoint value is sourced from [view.MobileCollapseMaxWidth].
const mobileOverflowStyle = "<style>" +
	"@media (max-width:" + view.MobileCollapseMaxWidth + "){" +
	".ctastrip-inner{flex-wrap:wrap;overflow-x:hidden}" +
	"}</style>"

// Strip returns a [view.Node] rendering a full-width CTA band with a
// primary headline, optional supporting body copy, and a primary CTA link.
//
// The returned node is a [view.Section] with tag [view.SectionSection]
// and class "ctastrip" (plus optional modifier classes — see
// [CTAStripOpts]). When Heading is non-empty the section also carries
// aria-label=Heading so it is exposed as a named region landmark
// (WCAG 1.3.1, issue #1111). It contains:
//
//   - A defensive inline <style> block that prevents horizontal overflow
//     on the inner wrapper at ≤767.98px (flex-wrap: wrap; overflow-x: hidden).
//     This is always emitted regardless of [CTAStripOpts.MobileStack].
//   - An inner wrapper [view.Section] with tag div and class
//     "ctastrip-inner" that groups the text + CTA for layout control.
//   - A [view.Heading] at level HeadingAs (default 2) with class
//     "ctastrip-heading".
//   - When Body is non-empty: a [view.Paragraph] with class
//     "ctastrip-body" containing a [view.Text].
//   - A [view.Link] with class "ctastrip-cta ctastrip-cta--primary"
//     carrying CTALabel and CTAHref.
//
// All emitted class names carry the "ctastrip-" prefix to avoid
// leaking generic names into the consuming project's CSS namespace.
//
// Animation: when [CTAStripOpts.NoAnim] is true (or consumer CSS applies
// the @prefers-reduced-motion media query), transitions on the band
// should be suppressed. The "ctastrip--no-anim" modifier class is the
// headless hook for that suppression. See package-level documentation
// for the recommended CSS patterns.
//
// Mobile: a defensive @media (max-width: 767.98px) rule is always
// emitted so the strip never produces horizontal scroll regardless of
// [CTAStripOpts.MobileStack]. When MobileStack is true, the modifier
// class "ctastrip--mobile-stack" is additionally added so consumer CSS
// can apply a full flex-direction: column stack.
func Strip(opts CTAStripOpts) view.Node {
	level := normalizedHeadingAs(opts.HeadingAs)

	// Build the text+CTA cluster inside an inner wrapper.
	inner := buildInner(opts, level)

	// mobileGuard is an always-emitted defensive style block that
	// prevents horizontal overflow on .ctastrip-inner at ≤767.98px.
	// It makes the horizontal layout safe even when MobileStack is false.
	mobileGuard := view.RawHTML{HTML: mobileOverflowStyle}

	// aria-label gives the self-emitted <section> an accessible name so
	// it is exposed as a navigable region landmark (WCAG 1.3.1, #1111).
	// Use the Heading text; when empty, no label is emitted (an unnamed
	// region beats a blank-named one).
	var attrs map[string]string
	if opts.Heading != "" {
		attrs = map[string]string{"aria-label": opts.Heading}
	}

	return view.Section{
		Tag:      view.SectionSection,
		Class:    wrapperClass(opts),
		Attrs:    attrs,
		Children: []view.Node{mobileGuard, inner},
	}
}

// buildInner constructs the inner wrapper div containing the heading,
// optional body paragraph, and primary CTA link.
func buildInner(opts CTAStripOpts, level int) view.Node {
	var children []view.Node

	// Heading is always emitted.
	children = append(children, view.Heading{
		Level: level,
		Text:  opts.Heading,
		Class: "ctastrip-heading",
	})

	// Body paragraph is emitted only when non-empty.
	if opts.Body != "" {
		children = append(children, view.Paragraph{
			Class:    "ctastrip-body",
			Children: []view.Node{view.Text{Value: opts.Body}},
		})
	}

	// Primary CTA link is always emitted.
	children = append(children, view.Link{
		Href:  opts.CTAHref,
		Label: opts.CTALabel,
		Class: "ctastrip-cta ctastrip-cta--primary",
	})

	return view.Section{
		Tag:      view.SectionDiv,
		Class:    "ctastrip-inner",
		Children: children,
	}
}

// HeadingClass returns the canonical CSS class for the CTA strip heading.
// Callers that need to style the heading independently (e.g. in a custom
// template) should use this constant rather than hard-coding the class name.
func HeadingClass() string {
	return "ctastrip-heading"
}

// CTAClass returns the canonical CSS class string for the primary CTA link.
// Callers that need to compose the CTA link outside of [Strip] (e.g.
// to override the href at render time via a template) should use this
// helper so the scoped class name stays at a single definition point.
func CTAClass() string {
	return "ctastrip-cta ctastrip-cta--primary"
}
