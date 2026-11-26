// Package stickyscroll provides a sticky aside navigation widget with
// scrollspy — the long-page pattern where a vertical nav rail sits
// alongside long-form content, highlights the active section as the user
// scrolls, and collapses to a horizontal chip strip on narrow viewports.
//
// # Usage
//
//	import "github.com/inxpired/hexago-runtime/view/stickyscroll"
//
//	node := stickyscroll.StickyScroll(stickyscroll.StickyScrollOpts{
//	    Items: []stickyscroll.NavItem{
//	        {Label: "Overview",    TargetID: "section-overview"},
//	        {Label: "Details",     TargetID: "section-details"},
//	        {Label: "Pricing",     TargetID: "section-pricing"},
//	    },
//	    ScrollMarginPx: 80, // offset for a sticky top-bar of 80 px
//	    AriaLabel:      "Page sections",
//	    NoAnim:         false, // set true for headless / SSR / screenshot contexts
//	})
//
// Wire StickyScrollScript() into the persistent layout shell's Body (or
// alongside the widget in Page.Body) so the IntersectionObserver and
// click-to-jump JS runs. Do NOT rely on Page.Head alone: htmx does not
// execute <script> tags in a swapped <head>, so a boosted navigation to a
// page with this widget would leave it inert (#5464). The script
// re-initialises on htmx:afterSwap, guarded by data-stickyscroll-init.
// Without StickyScrollScript the markup renders but active-link sync and
// smooth-scroll are inactive.
//
// # Layout model
//
// The widget is a <nav> element carrying data-stickyscroll plus optional
// data-stickyscroll-scroll-margin (pixel offset). Inside the <nav> lives
// a <ul role="list"> of <li> items, each containing an <a> with
// data-stickyscroll-link and data-stickyscroll-target pointing at the
// matching section's id attribute.
//
// The package self-emits an inline <style> block as the first child of the
// <nav>, covering:
//   - A @media (max-width: 767.98px) rule that unsticks the nav (position: static)
//     and reflows the link list into a horizontal chip strip.
//   - A @media (prefers-reduced-motion: reduce) rule that zeroes scroll-behavior
//     on the widget, disabling smooth-scroll motion for users who request it.
//   - A .no-anim / .stickyscroll--no-anim CSS rule that suppresses smooth-scroll
//     programmatically (without a media query), so headless callers, SSR
//     contexts, and opt-out UI toggles can disable motion reliably.
//
// Callers who prefer a single global stylesheet can extract the CSS from
// the package constant [StickyscrollScopedCSS] and manage injection
// themselves; self-emission still occurs per StickyScroll call unless the
// caller strips the first child.
//
// # Active-link sync (scrollspy)
//
// The JS initialiser watches sections via IntersectionObserver. When a
// section's top edge enters the top third of the viewport the matching
// nav link receives aria-current="page" and the class
// stickyscroll__link--active. The observer uses rootMargin "-10% 0px
// -60% 0px" so only one section is active at a time under normal
// scrolling speeds.
//
// # Click-to-jump
//
// Clicking a nav link smooth-scrolls to the target section. The scroll
// position is offset by ScrollMarginPx so the section heading is not
// obscured by any sticky top-bar. prefers-reduced-motion: reduce disables
// smooth behavior (instant jump); active-link sync still runs.
//
// # Mobile collapse (≤767.98px)
//
// At ≤767.98px the self-emitted CSS unsticks the nav (position: static)
// and reflows .stickyscroll__list into a horizontal flex chip strip with
// wrap. The stickyscroll__list and stickyscroll__item class names are
// intentionally scoped (stickyscroll- / stickyscroll__ prefix) so they do
// not collide with the consuming project's CSS namespace. The same
// active-link logic applies at all viewport widths.
//
// # Headless / no-animation variant
//
// Add class no-anim (or stickyscroll--no-anim) to the outer widget to
// suppress smooth-scroll motion (both the scroll-margin offset and the
// smooth behavior= flag). The self-emitted CSS wires both .no-anim and
// .stickyscroll--no-anim to scroll-behavior: auto so no JS is needed.
// prefers-reduced-motion: reduce has the same effect via the CSS media
// query. Active-link highlighting (aria-current + class toggle) is not
// suppressed by either mechanism.
//
// # JavaScript
//
// The companion JS is embedded in this package via embed.FS. Call
// StickyScrollScript() to get a view.Node <script> tag; place it at the end
// of Page.Body (or in the persistent layout shell), not only in Page.Head
// (#5464). The script is safe to call once
// per page even when multiple StickyScroll widgets appear on the same
// page — the initialiser finds every [data-stickyscroll] element.
//
// See: issues #736, #829, #820.
package stickyscroll

import (
	_ "embed"
	"fmt"
	"strings"

	"github.com/inxpired/hexago-runtime/view"
)

//go:embed stickyscroll.js
var stickyScrollJS string

// stickyscrollScopedCSS is the inline <style> block self-emitted by
// StickyScroll as the first child of the outer <nav>. It covers:
//
//   - @media (max-width: 767.98px): unsticks the nav (position: static)
//     and reflows .stickyscroll__list into a horizontal flex chip strip.
//   - @media (prefers-reduced-motion: reduce): zeroes scroll-behavior on
//     the widget so users who request reduced motion get instant jumps even
//     when the JS is not loaded.
//   - .no-anim / .stickyscroll--no-anim: programmatic suppression of
//     smooth-scroll (scroll-behavior: auto) without a media query, for
//     headless callers, SSR contexts, and opt-out UI toggles.
//
// The breakpoint value is sourced from [view.MobileCollapseMaxWidth].
const stickyscrollScopedCSS = "<style>\n" +
	"/* mobile collapse: unstick and reflow to horizontal chip strip at ≤" + view.MobileCollapseMaxWidth + " */\n" +
	"@media (max-width: " + view.MobileCollapseMaxWidth + ") {\n" +
	"  .stickyscroll {\n" +
	"    position: static !important;\n" +
	"  }\n" +
	"  .stickyscroll__list {\n" +
	"    display: flex;\n" +
	"    flex-wrap: wrap;\n" +
	"    gap: 8px;\n" +
	"  }\n" +
	"  .stickyscroll__item {\n" +
	"    display: inline-flex;\n" +
	"  }\n" +
	"}\n" +
	"/* prefers-reduced-motion: zero scroll-behavior so instant jump is guaranteed */\n" +
	"@media (prefers-reduced-motion: reduce) {\n" +
	"  .stickyscroll {\n" +
	"    scroll-behavior: auto !important;\n" +
	"  }\n" +
	"}\n" +
	"/* .no-anim / .stickyscroll--no-anim: programmatic suppression without media query */\n" +
	".no-anim .stickyscroll,\n" +
	".no-anim.stickyscroll,\n" +
	".stickyscroll--no-anim .stickyscroll,\n" +
	".stickyscroll--no-anim.stickyscroll {\n" +
	"  scroll-behavior: auto !important;\n" +
	"}\n" +
	"</style>"

// StickyscrollScopedCSS is the raw CSS text that StickyScroll injects inline
// via the scoped <style> block. It covers the mobile-collapse rule
// (position: static + horizontal chip strip at ≤767.98px), the
// prefers-reduced-motion guard (zeroes scroll-behavior for instant jump),
// and the .no-anim / .stickyscroll--no-anim programmatic suppression rule.
//
// Callers who prefer a single global stylesheet can use this constant and
// include it in their own CSS bundle. The per-instance <style> injection
// still occurs unless the caller post-processes the returned node tree.
const StickyscrollScopedCSS = stickyscrollScopedCSS

// NavItem configures one entry in the sticky nav.
//
// Label is the visible link text rendered inside the <a> element.
// TargetID is the id attribute of the page section this item points to;
// it is emitted as both the href ("#<TargetID>") and the
// data-stickyscroll-target attribute used by the JS scrollspy.
// AriaLabel, when non-empty, overrides the link's accessible name — useful
// when the visible Label is too terse for screen readers.
type NavItem struct {
	// Label is the visible text rendered inside the nav link.
	Label string

	// TargetID is the id attribute of the target section. The link's href
	// is set to "#<TargetID>". The JS uses data-stickyscroll-target (set
	// to the same value) for IntersectionObserver mapping and
	// click-to-jump.
	TargetID string

	// AriaLabel, when non-empty, emits aria-label on the <a> element,
	// overriding the visible Label as the accessible name. Useful when
	// Label is an icon or an abbreviation.
	AriaLabel string
}

// StickyScrollOpts configures the StickyScroll widget.
//
// All fields have documented zero-value defaults. A minimal call with
// only Items set is valid and renders a working widget.
type StickyScrollOpts struct {
	// Items is the ordered list of nav item definitions. An empty Items
	// list returns view.RawHTML{} (nothing rendered) so callers can wire
	// StickyScroll unconditionally and toggle content by providing a
	// non-empty Items list.
	Items []NavItem

	// ScrollMarginPx is the pixel offset subtracted from the target
	// section's top position on click-to-jump, so the section heading
	// is not obscured by a sticky top-bar. Zero means no offset.
	// Negative values are treated as 0.
	ScrollMarginPx int

	// AriaLabel is the accessible label for the outer <nav> element.
	// Screen readers announce this when focus enters the widget. Defaults
	// to "Page sections" when empty.
	AriaLabel string

	// Class is an optional additional CSS class string applied to the
	// outer <nav> element alongside the base "stickyscroll" class. Empty
	// Class emits only the base class.
	Class string

	// ID is an optional id attribute on the outer <nav> element. Empty
	// ID emits no id attribute.
	ID string

	// NoAnim, when true, adds the "stickyscroll--no-anim" modifier class
	// to the outer <nav> element. The self-emitted CSS wires
	// .stickyscroll--no-anim to scroll-behavior: auto so smooth-scroll
	// motion is suppressed declaratively — suitable for headless rendering,
	// SSR contexts, and opt-out UI toggles. The JS initialiser also gates
	// behavior:'smooth' on the absence of this modifier class so both CSS
	// and JS paths are neutralised. Active-link highlighting
	// (aria-current + class toggle) is unaffected.
	//
	// When false (the default) no modifier class is added and the
	// prefers-reduced-motion media-query in the self-emitted CSS still
	// suppresses smooth-scroll for users who request reduced motion via
	// their OS or browser settings.
	NoAnim bool
}

// StickyScroll returns the sticky aside nav widget as a view.Node tree.
//
// The widget renders as:
//
//	<nav class="stickyscroll[ stickyscroll--no-anim][ …Class]" [id="…"]
//	     aria-label="…"
//	     data-stickyscroll
//	     data-stickyscroll-scroll-margin="N">
//	  <ul class="stickyscroll__list" role="list">
//	    <li class="stickyscroll__item">
//	      <a href="#target-id"
//	         class="stickyscroll__link"
//	         data-stickyscroll-link
//	         data-stickyscroll-target="target-id"
//	         aria-current="false"
//	         [aria-label="…"]>
//	        Label text
//	      </a>
//	    </li>
//	    …
//	  </ul>
//	</nav>
//
// When Items is empty, StickyScroll returns view.RawHTML{} (nothing rendered).
// When AriaLabel is empty it defaults to "Page sections".
// When ScrollMarginPx is negative it is treated as 0.
// When NoAnim is true, "stickyscroll--no-anim" is appended to the nav class
// before any caller-supplied Class tokens.
func StickyScroll(opts StickyScrollOpts) view.Node {
	if len(opts.Items) == 0 {
		return view.RawHTML{}
	}

	ariaLabel := opts.AriaLabel
	if ariaLabel == "" {
		ariaLabel = "Page sections"
	}

	margin := max(opts.ScrollMarginPx, 0)

	// Build nav class: always "stickyscroll", then "stickyscroll--no-anim"
	// when NoAnim is true, then optional extra class from opts.Class.
	navClass := "stickyscroll"
	if opts.NoAnim {
		navClass += " stickyscroll--no-anim"
	}
	if opts.Class != "" {
		navClass += " " + opts.Class
	}

	// Build the list items — each is an <li> containing an <a>.
	// The <a> element needs data-stickyscroll-link and data-stickyscroll-target
	// which are not natively modelled by view.Link (which only exposes Href,
	// Label, Class, Attrs). We use view.Section{SectionSpan} via RawHTML for the
	// anchor to keep correct HTML semantics.
	items := make([]view.Node, 0, len(opts.Items))
	for _, item := range opts.Items {
		items = append(items, view.Section{
			Tag:   view.SectionLi,
			Class: "stickyscroll__item",
			Children: []view.Node{
				buildAnchor(item),
			},
		})
	}

	return view.Section{
		Tag:   view.SectionNav,
		Class: navClass,
		ID:    opts.ID,
		Attrs: map[string]string{
			"aria-label":                      ariaLabel,
			"data-stickyscroll":               "",
			"data-stickyscroll-scroll-margin": fmt.Sprintf("%d", margin),
		},
		Children: []view.Node{
			// Scoped <style> block — first child, consistent with bentogrid /
			// sectionhero pattern. Covers mobile unstick, prefers-reduced-motion
			// guard, and .no-anim programmatic suppression.
			view.RawHTML{HTML: stickyscrollScopedCSS},
			view.Section{
				Tag:      view.SectionUl,
				Class:    "stickyscroll__list",
				Attrs:    map[string]string{"role": "list"},
				Children: items,
			},
		},
	}
}

// buildAnchor returns a view.RawHTML node for the <a> element inside a
// nav item. view.Link does not expose data-* attributes so we use a
// targeted RawHTML construct to keep correct anchor semantics while
// emitting the scrollspy data attributes the JS needs.
func buildAnchor(item NavItem) view.Node {
	var sb strings.Builder
	sb.WriteString(`<a href="#`)
	sb.WriteString(attrEscape(item.TargetID))
	sb.WriteString(`" class="stickyscroll__link"`)
	sb.WriteString(` data-stickyscroll-link`)
	sb.WriteString(` data-stickyscroll-target="`)
	sb.WriteString(attrEscape(item.TargetID))
	sb.WriteString(`" aria-current="false"`)
	if item.AriaLabel != "" {
		sb.WriteString(` aria-label="`)
		sb.WriteString(attrEscape(item.AriaLabel))
		sb.WriteString(`"`)
	}
	sb.WriteString(`>`)
	sb.WriteString(htmlEscape(item.Label))
	sb.WriteString(`</a>`)
	return view.RawHTML{HTML: sb.String()}
}

// StickyScrollScript returns a view.Node inline <script> element containing
// the stickyscroll initialiser. Place this at the end of Page.Body (or in the
// persistent layout shell), not only in Page.Head: htmx boosted swaps do not
// execute head scripts (#5464).
//
// The script uses IntersectionObserver for active-link sync and
// window.scrollTo for click-to-jump. It respects prefers-reduced-motion:
// reduce (instant jump instead of smooth). It is safe to call
// StickyScrollScript() once per page even when multiple StickyScroll
// widgets appear — the initialiser finds every [data-stickyscroll] element.
//
// The body is the verbatim JS source; it does not contain "</script>" so the
// renderer invariant (Body must not close the script element) is satisfied.
func StickyScrollScript() view.Node {
	return view.Script{Body: stickyScrollJS}
}

// attrEscape escapes a string for a double-quoted HTML attribute value.
func attrEscape(s string) string {
	r := strings.NewReplacer(
		`"`, "&quot;",
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
	)
	return r.Replace(s)
}

// htmlEscape escapes the five HTML-special characters in a text context.
func htmlEscape(s string) string {
	r := strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		`"`, "&#34;",
		"'", "&#39;",
	)
	return r.Replace(s)
}
