// Package testimonialspotlight provides a single large pull-quote with
// attribution, centered, max-width prose — the landing-page pattern
// where a featured customer or collaborator quote anchors a trust-signal
// section.
//
// # Anatomy
//
// The component renders a centered container carrying:
//
//   - A decorative opening-quotation mark (CSS ::before on the quote element).
//   - The pull-quote body — large display text, visually prominent.
//   - An attribution line: the person's name and optional role/organisation.
//   - An optional avatar image.
//
// # Accessibility
//
// The outer wrapper is a plain <div> (tag [view.SectionDiv]) with no
// ARIA role attribute — the IR does not model <blockquote> as a
// first-class [view.SectionTag], so no role is set on the wrapper. The
// pull-quote identity is expressed through the "testimonialspotlight-wrap"
// and "testimonialspotlight-quote" CSS class names; screen readers will
// not announce a landmark role for this component. Callers who require
// an explicit ARIA document-structure annotation can pass
//
//	Attrs: map[string]string{"aria-label": "Customer testimonial"}
//
// via a wrapping [view.Section] at the call site.
//
// # CSS scoping
//
// All emitted class names carry the "testimonialspotlight-" prefix so
// they never collide with the consuming project's own class namespace.
// The consumer's stylesheet must define:
//
//	.testimonialspotlight-wrap         – centered wrapper, max-width prose
//	.testimonialspotlight-quote        – large pull-quote text
//	.testimonialspotlight-quote::before – decorative opening-quote glyph
//	.testimonialspotlight-attr         – attribution block
//	.testimonialspotlight-name         – person name
//	.testimonialspotlight-role         – role/organisation label (optional)
//	.testimonialspotlight-avatar       – avatar image (optional)
//
// # Animation + motion preferences
//
// The package self-emits an inline <style> block (the first child of the
// outer wrapper) containing the reduced-motion guard. The block suppresses
// both animation and transition for users who prefer reduced motion and for
// callers who set [SpotlightOpts.NoAnim] true:
//
//	@media (prefers-reduced-motion: reduce) {
//	    .testimonialspotlight-wrap--anim {
//	        animation: none !important;
//	        transition: none !important;
//	    }
//	}
//	/* headless / SSR programmatic suppression */
//	.no-anim.testimonialspotlight-wrap,
//	.no-anim .testimonialspotlight-wrap {
//	    animation: none !important;
//	    transition: none !important;
//	}
//
// The wrapper receives the modifier class "testimonialspotlight-wrap--anim"
// when [SpotlightOpts.NoAnim] is false (the default). CSS consumers can
// bind fade-in / reveal animations to "testimonialspotlight-wrap--anim".
//
// When [SpotlightOpts.NoAnim] is true the modifier class is omitted and
// the ".no-anim" utility class is added to the wrapper instead, which
// allows headless / SSR callers to suppress animation without relying on
// a media query. The package's own <style> block wires the .no-anim rule
// so the modifier is not a no-op when consumer CSS is absent.
//
// # Mobile collapse (≤767.98 px)
//
// The mobile-collapse rule is explicitly NOT self-emitted by this package
// (for this component the consumer's stylesheet owns it). The self-emitted <style> block covers only the
// reduced-motion and .no-anim guards — its sole self-emitter duty for this component.
// Consumer CSS should define the mobile-collapse rule:
//
//	@media (max-width: 767.98px) {
//	    .testimonialspotlight-wrap { padding: 1.5rem; font-size: 1.125rem; }
//	    .testimonialspotlight-attr { flex-direction: column; gap: 0.5rem; }
//	}
//
// # Usage
//
//	node := testimonialspotlight.Spotlight(testimonialspotlight.SpotlightOpts{
//	    Quote:       "Hexago cut our service bootstrap from two weeks to a single afternoon.",
//	    Name:        "Maya Sutanto",
//	    Role:        "CTO, Arka Digital",
//	    AvatarSrc:   "/img/team/maya.webp",
//	    AvatarAlt:   "Portrait of Maya Sutanto",
//	})
//
// The helper returns a [view.Node] (backed by a [view.Section] tree with a
// self-emitted scoped <style> block as first child) that can be composed
// into any [view.Section].Children or [view.Page].Body slice.
//
// No new go.mod dependencies — the package builds entirely on the stdlib
// and the local view types.
package testimonialspotlight

import (
	"github.com/inxpired/hexago-runtime/view"
)

// SpotlightOpts configures the content and display behaviour of the
// testimonial spotlight component.
//
// Zero-value defaults:
//   - NoAnim defaults to false (animation modifier class is emitted).
//   - Role is optional — when empty the role/organisation line is omitted.
//   - AvatarSrc is optional — when empty no avatar image is emitted.
//   - AvatarAlt defaults to "" (decorative) when AvatarSrc is non-empty;
//     supply a non-empty AvatarAlt for photos of real people so screen
//     readers can announce who is depicted.
type SpotlightOpts struct {
	// Quote is the pull-quote body. Required — the component renders with
	// empty text when Quote is empty, which is valid for placeholder use
	// but is a call-site smell in production.
	Quote string

	// Name is the person's display name rendered in the attribution line.
	// Required for the component to make semantic sense; empty Name is
	// allowed but produces an attribution strip with no content.
	Name string

	// Role is the person's title, role, or organisation label (e.g.
	// "CTO, Arka Digital"). Omitted when empty.
	Role string

	// AvatarSrc is the URL (or path) for the person's avatar image. When
	// non-empty the renderer emits an <img> inside the attribution block.
	// Omitted when empty.
	AvatarSrc string

	// AvatarAlt is the alt text for the avatar image. Supply a descriptive
	// string when the image depicts a real person so screen readers can
	// announce who is shown. Pass AvatarAlt: "" for purely decorative
	// avatar images. Has no effect when AvatarSrc is empty.
	AvatarAlt string

	// NoAnim, when true, suppresses the animation modifier class
	// ("testimonialspotlight-wrap--anim") and adds the ".no-anim" utility
	// class to the wrapper instead. Use this for headless / SSR contexts
	// where CSS motion queries are not evaluated, or in tests where
	// deterministic output is required.
	NoAnim bool
}

// spotlightScopedCSS is the inline <style> block the package self-emits as
// the first child of the outer wrapper. It carries:
//
//   - A @media (prefers-reduced-motion: reduce) rule that suppresses both
//     animation and transition on .testimonialspotlight-wrap--anim elements.
//   - A .no-anim rule that provides the same suppression programmatically,
//     mirroring the media-query guard without requiring a media query (for
//     headless / SSR / opt-out UI toggle contexts).
//
// SpotlightScopedCSS exports the same string for callers who prefer to
// manage a single global stylesheet rather than per-instance injection.
const spotlightScopedCSS = `<style>
/* prefers-reduced-motion: suppress entrance animation and transition */
@media (prefers-reduced-motion: reduce) {
  .testimonialspotlight-wrap--anim {
    animation: none !important;
    transition: none !important;
  }
}
/* .no-anim: headless programmatic suppression (no media query required) */
.no-anim.testimonialspotlight-wrap,
.no-anim .testimonialspotlight-wrap {
  animation: none !important;
  transition: none !important;
}
</style>`

// SpotlightScopedCSS is the raw CSS text that [Spotlight] injects inline
// as a scoped <style> block. Callers who manage a single global stylesheet
// can extract this constant and include it in their CSS bundle instead of
// relying on the per-instance injection.
//
// The CSS covers:
//   - A @media (prefers-reduced-motion: reduce) rule that suppresses both
//     animation and transition on .testimonialspotlight-wrap--anim elements.
//   - A .no-anim rule that mirrors the media-query suppression
//     programmatically, allowing headless / SSR callers or opt-out UI
//     toggles to disable motion without a media query.
const SpotlightScopedCSS = spotlightScopedCSS

// wrapClass returns the CSS class string for the outer wrapper element,
// including the animation modifier (or .no-anim suppressor).
func wrapClass(noAnim bool) string {
	if noAnim {
		return "testimonialspotlight-wrap no-anim"
	}
	return "testimonialspotlight-wrap testimonialspotlight-wrap--anim"
}

// Spotlight returns a [view.Node] rendering the testimonial spotlight
// anatomy: pull-quote body → attribution line (avatar + name + role).
//
// The returned node is a [view.Section] with tag div and class
// "testimonialspotlight-wrap" (plus the animation modifier class — see
// [SpotlightOpts.NoAnim]) carrying:
//
//   - A [view.Paragraph] with class "testimonialspotlight-quote"
//     containing the pull-quote text as a [view.Text].
//   - A [view.Section] with class "testimonialspotlight-attr" containing:
//   - When [SpotlightOpts.AvatarSrc] is non-empty: a [view.Image]
//     with class "testimonialspotlight-avatar".
//   - A [view.Section] with class "testimonialspotlight-attr-text"
//     containing the name [view.Paragraph] and optional role paragraph.
//
// All class names carry the "testimonialspotlight-" prefix.
// Consumers must load matching CSS to achieve the visual treatment
// (centered layout, max-width prose, large pull-quote text, etc.).
func Spotlight(opts SpotlightOpts) view.Node {
	// Build attribution inner text block: name + optional role.
	var attrTextChildren []view.Node
	attrTextChildren = append(attrTextChildren, view.Paragraph{
		Class:    "testimonialspotlight-name",
		Children: []view.Node{view.Text{Value: opts.Name}},
	})
	if opts.Role != "" {
		attrTextChildren = append(attrTextChildren, view.Paragraph{
			Class:    "testimonialspotlight-role",
			Children: []view.Node{view.Text{Value: opts.Role}},
		})
	}

	attrTextBlock := view.Section{
		Tag:      view.SectionDiv,
		Class:    "testimonialspotlight-attr-text",
		Children: attrTextChildren,
	}

	// Build attribution block: optional avatar + text block.
	var attrChildren []view.Node
	if opts.AvatarSrc != "" {
		attrChildren = append(attrChildren, view.Image{
			Src:     opts.AvatarSrc,
			Alt:     opts.AvatarAlt,
			Class:   "testimonialspotlight-avatar",
			Loading: "lazy",
		})
	}
	attrChildren = append(attrChildren, attrTextBlock)

	attrBlock := view.Section{
		Tag:      view.SectionDiv,
		Class:    "testimonialspotlight-attr",
		Children: attrChildren,
	}

	// Outer wrapper. The scoped <style> block is emitted as the first child
	// so the component is self-contained — consumers do not need to load an
	// external stylesheet for the reduced-motion and .no-anim guards.
	return view.Section{
		Tag:   view.SectionDiv,
		Class: wrapClass(opts.NoAnim),
		Children: []view.Node{
			view.RawHTML{HTML: spotlightScopedCSS},
			view.Paragraph{
				Class:    "testimonialspotlight-quote",
				Children: []view.Node{view.Text{Value: opts.Quote}},
			},
			attrBlock,
		},
	}
}
