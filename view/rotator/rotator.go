// Package rotator provides an auto-advancing cross-fade slide stack with dot
// pagination and SVG progress-ring animation: a featured-work or testimonial
// rotator as a reusable primitive.
//
// # Usage
//
//	import "github.com/inxpired/hexago-runtime/view/rotator"
//
//	node := rotator.Rotator(rotator.RotatorOpts{
//	    Slides: []rotator.SlideOpts{
//	        {Content: view.Text{Value: "Slide 1"}},
//	        {Content: view.Text{Value: "Slide 2"}},
//	    },
//	    DurationMs:    5000,
//	    AriaLabel:     "Featured work",
//	    PauseSelector: ".hero-section",
//	})
//
// Wire RotatorScript() into Page.Head (or alongside the rotator in Page.Body)
// so the JS initialiser runs. Without RotatorScript the markup renders but
// the auto-advance and ring animation are inactive.
//
// # Layout model
//
// Slides are stacked in a display:grid single-cell area
// ("grid-template-areas:stack") so all occupy the same cell and cross-fade
// via opacity transitions. The JS sets opacity+z-index; the CSS must set
// grid-area:stack on each slide item and hide non-active ones initially
// (opacity:0). Consumer CSS must supply:
//
//	.rotator { display: grid; grid-template-areas: "stack"; }
//	.rotator-slide { grid-area: stack; transition: opacity 0.4s; }
//
// Each slide is emitted with BOTH class="rotator-slide" AND the
// data-rotator-slide attribute. The class is required so the self-emitted
// @media (prefers-reduced-motion: reduce) and .no-anim CSS selectors
// actually match slide elements — these selectors target .rotator-slide,
// not [data-rotator-slide]. The data-* attribute is retained for JS
// querySelectorAll compatibility (closes #1165).
//
// # Accessibility
//
// The dot group carries role="group" (NOT role="tablist") per the #690
// convention: slides are not tab panels; they are decorative presentation
// items. Each dot button carries aria-current="true" on the active slide and
// is keyboard-navigable (Enter / Space activates). The slide container
// carries the supplied AriaLabel as aria-label.
//
// # Animation + motion preferences
//
// The package self-emits an inline <style> block as the first element
// inside the [data-rotator] container. The block contains:
//
//   - A @media (prefers-reduced-motion: reduce) rule that suppresses both
//     animation and transition on .rotator-slide and .rotator-ring-fill
//     elements, so the CSS opacity cross-fade is disabled alongside the JS
//     auto-advance guard.
//   - A .no-anim rule that provides the same suppression programmatically,
//     mirroring the media-query guard for headless / SSR / opt-out contexts.
//
// The companion JS guard (disabling auto-advance and ring animation) is
// complementary — both layers must be present for full reduced-motion
// compliance. Callers who manage a single global stylesheet can use
// [RotatorScopedCSS] and suppress the per-instance injection by passing
// [RotatorOpts.NoInlineCSS] true.
//
// # JavaScript
//
// The companion JS is embedded in this package via embed.FS. Call
// RotatorScript() to get a view.Node <script> tag; place it in Page.Head or
// at the end of Page.Body. The script uses WAAPI element.animate() for the
// ring fill (no setTimeout drift), respects prefers-reduced-motion (disables
// auto-advance and ring animation), and pauses on PauseSelector element hover.
//
// See: issue #686, #815.
package rotator

import (
	_ "embed"
	"fmt"
	"strings"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/urlsafe"
)

//go:embed rotator.js
var rotatorJS string

// rotatorScopedCSS is the inline <style> block the Rotator function emits
// as the first element inside the [data-rotator] container. It carries:
//
//   - A @media (prefers-reduced-motion: reduce) rule that zeroes both
//     animation and transition on .rotator-slide and .rotator-ring-fill
//     elements, complementing the JS guard (which disables auto-advance
//     and ring fill animation).
//   - A .no-anim rule that provides the same suppression programmatically,
//     mirroring the media-query guard for headless / SSR / opt-out contexts.
const rotatorScopedCSS = `<style>
/* prefers-reduced-motion: suppress CSS opacity cross-fade and ring animation.
   opacity:1 !important ensures all slides are revealed as a static list —
   the JS layer mirrors this by calling showAll() on init and on MQL change
   (WCAG 2.3.3 / issue #948). */
@media (prefers-reduced-motion: reduce) {
  .rotator-slide {
    animation: none !important;
    transition: none !important;
    opacity: 1 !important;
  }
  .rotator-ring-fill {
    animation: none !important;
    transition: none !important;
  }
}
/* .no-anim: headless programmatic suppression (no media query required) */
.no-anim .rotator-slide,
.no-anim.rotator-slide {
  animation: none !important;
  transition: none !important;
  opacity: 1 !important;
}
.no-anim .rotator-ring-fill,
.no-anim.rotator-ring-fill {
  animation: none !important;
  transition: none !important;
}
/* WCAG 2.5.5 tap-target size — dot buttons wrap a 24x24 SVG which is below
   the 44x44 minimum touch target. Ensure every dot button meets the minimum
   by setting min-width/min-height:44px and centering the SVG inside it.
   inline-flex + center keeps the visual ring centered while expanding the
   hit area (closes #2655). */
[data-rotator-dot] {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-width: 44px;
  min-height: 44px;
}
</style>`

// RotatorScopedCSS is the raw CSS text that [Rotator] injects inline as a
// scoped <style> block inside the [data-rotator] container. Callers who
// manage a single global stylesheet can extract this constant and include it
// in their own CSS bundle, then pass [RotatorOpts.NoInlineCSS] true to
// suppress the per-instance injection.
//
// The CSS covers:
//   - A @media (prefers-reduced-motion: reduce) rule that zeroes both
//     animation and transition on .rotator-slide and .rotator-ring-fill,
//     and forces opacity:1 !important on .rotator-slide so all slides are
//     visible as a static stacked list under reduced-motion (WCAG 2.3.3 /
//     issue #948). The JS layer mirrors this by calling showAll() on init
//     and on an mql 'change' event (issue #954).
//   - A .no-anim rule that mirrors the media-query suppression
//     programmatically, enabling headless / SSR / opt-out UI toggles.
//     Also forces opacity:1 !important on .rotator-slide.
const RotatorScopedCSS = rotatorScopedCSS

// SlideOpts configures one slide in the rotator.
//
// Content is the view.Node rendered inside the slide cell. It may be any
// valid body-level node — Section, Image, RawHTML, etc.
//
// AriaLabel, when non-empty, annotates the individual slide element with
// aria-label (useful for screen readers when multiple slides have otherwise
// indistinguishable visual content). Empty AriaLabel omits the attribute.
type SlideOpts struct {
	// Content is the body-level view.Node rendered inside the slide.
	Content view.Node
	// AriaLabel, when non-empty, emits aria-label on the slide wrapper.
	// Useful for screen-reader users when slide content doesn't carry its
	// own distinct accessible label.
	AriaLabel string
}

// Orientation is the bounded set of slide-stacking orientations.
// Both values produce the same grid-area:stack layout; Orientation is
// forwarded as a data-rotator-orientation attribute so consumer CSS can
// apply direction-specific transitions (slide-in-from-right vs slide-up).
type Orientation string

const (
	// OrientationHorizontal is the default; slides are conceptually laid out
	// left-to-right. This is the standard cross-fade carousel orientation.
	OrientationHorizontal Orientation = "horizontal"
	// OrientationVertical stacks slides conceptually top-to-bottom.
	// Consumer CSS can use this to drive vertical slide transitions.
	OrientationVertical Orientation = "vertical"
)

// RotatorOpts configures the Rotator widget.
//
// All fields are optional with documented defaults. An opts value with only
// Slides set is a valid and useful call.
type RotatorOpts struct {
	// Slides is the ordered list of slide definitions. An empty Slides list
	// returns view.RawHTML{} (nothing rendered) so callers can wire
	// Rotator unconditionally and toggle content by providing a non-empty
	// Slides list.
	Slides []SlideOpts

	// DurationMs is the number of milliseconds each slide is shown before
	// auto-advancing to the next. Defaults to 8000 (8 seconds) when zero.
	// Values below 100 are normalised to 8000.
	DurationMs int

	// Orientation selects the conceptual stack axis. Defaults to
	// OrientationHorizontal when empty.
	Orientation Orientation

	// PauseSelector, when non-empty, is a CSS selector identifying DOM
	// elements whose mouseenter event pauses auto-advance. Use this to
	// pause the rotator when the user hovers the slide region or a sibling
	// overlay. Empty PauseSelector disables hover-pause.
	PauseSelector string

	// AriaLabel is the accessible label for the outer rotator container.
	// Screen readers announce this when focus enters the widget. When empty,
	// no aria-label attribute is emitted (the rotator is still navigable but
	// lacks a named region label).
	AriaLabel string

	// Class is an optional CSS class string applied to the outer container.
	// Empty Class emits no class attribute.
	Class string

	// ID is an optional id attribute on the outer container. Empty ID emits
	// no id attribute.
	ID string

	// NoInlineCSS, when true, suppresses the per-instance <style> injection.
	// Use this when [RotatorScopedCSS] is already included in a global
	// stylesheet managed by the caller, to avoid duplicate <style> tags when
	// multiple Rotator instances appear on the same page.
	NoInlineCSS bool
}

// ringCircumference returns the circumference of the SVG progress ring
// for a given radius. Used as the initial strokeDasharray / strokeDashoffset
// so the WAAPI animation starts empty and fills to full.
func ringCircumference(r float64) float64 {
	return 2 * 3.14159265358979 * r
}

// Rotator returns the complete cross-fade rotator widget as a view.Node tree.
//
// The widget renders as:
//
//	<div data-rotator data-rotator-duration="…" data-rotator-orientation="…"
//	     data-rotator-pause-selector="…" [aria-label="…"] [class="…"] [id="…"]>
//	  <!-- slide stack -->
//	  <div class="rotator-slides">
//	    <div class="rotator-slide" data-rotator-slide aria-hidden="false|true" [aria-label="…"]>
//	      {Content}
//	    </div>
//	    …
//	  </div>
//	  <!-- dot pagination -->
//	  <div role="group" aria-label="Slide controls" class="rotator-dots">
//	    <button type="button" data-rotator-dot aria-current="true|false"
//	            aria-label="Slide N">
//	      <svg …><circle data-rotator-ring data-circumference="…" …/></svg>
//	    </button>
//	    …
//	  </div>
//	</div>
//
// When Slides is empty, Rotator returns view.RawHTML{} (nothing rendered).
// When DurationMs is zero it defaults to 8000.
// When Orientation is empty it defaults to OrientationHorizontal.
// When Slides has exactly one entry the dot-pagination group is suppressed —
// a single dot's goTo(0) is a no-op and the role="group" container would be
// a pointless control for screen-reader users (issue #952).
func Rotator(opts RotatorOpts) view.Node {
	if len(opts.Slides) == 0 {
		return view.RawHTML{}
	}

	dur := opts.DurationMs
	if dur <= 0 || dur < 100 {
		dur = 8000
	}

	orient := opts.Orientation
	if orient == "" {
		orient = OrientationHorizontal
	}

	// Build slide children as RawHTML — the grid-area:stack stacking model
	// requires all slides to be siblings in the same grid container.
	// We build the full DOM via RawHTML to keep the grid semantics intact
	// without requiring new IR primitives.
	var sb strings.Builder

	// Outer container attrs.
	sb.WriteString(`<div data-rotator`)
	sb.WriteString(` data-rotator-duration="`)
	sb.WriteString(attrEscape(fmt.Sprintf("%d", dur)))
	sb.WriteString(`"`)
	sb.WriteString(` data-rotator-orientation="`)
	sb.WriteString(attrEscape(string(orient)))
	sb.WriteString(`"`)
	if opts.PauseSelector != "" {
		sb.WriteString(` data-rotator-pause-selector="`)
		sb.WriteString(attrEscape(opts.PauseSelector))
		sb.WriteString(`"`)
	}
	if opts.AriaLabel != "" {
		sb.WriteString(` aria-label="`)
		sb.WriteString(attrEscape(opts.AriaLabel))
		sb.WriteString(`"`)
		sb.WriteString(` role="region" aria-roledescription="carousel"`)
	}
	if opts.Class != "" {
		sb.WriteString(` class="`)
		sb.WriteString(attrEscape(opts.Class))
		sb.WriteString(`"`)
	}
	if opts.ID != "" {
		sb.WriteString(` id="`)
		sb.WriteString(attrEscape(opts.ID))
		sb.WriteString(`"`)
	}
	sb.WriteString(`>`)

	// Emit the scoped <style> block as the first element inside the container
	// so the component is self-contained for motion accessibility. Callers who
	// manage a single global stylesheet can suppress this via NoInlineCSS.
	if !opts.NoInlineCSS {
		sb.WriteString(rotatorScopedCSS)
	}

	// Slide stack container. aria-live="polite" notifies screen readers when
	// auto-advance fires (WCAG 4.1.3 / issue #1883). aria-atomic="false" lets the
	// AT announce only the newly-visible slide rather than the entire container.
	// Under reduced-motion the JS layer sets aria-live="off" on this element so
	// all slides are not announced at once when showAll() makes them all visible.
	sb.WriteString(`<div class="rotator-slides" aria-live="polite" aria-atomic="false">`)
	for i, s := range opts.Slides {
		hidden := "true"
		if i == 0 {
			hidden = "false"
		}
		sb.WriteString(`<div class="rotator-slide" data-rotator-slide`)
		sb.WriteString(` aria-hidden="`)
		sb.WriteString(hidden)
		sb.WriteString(`"`)
		// Emit exactly one aria-label per slide (HTML5 forbids duplicate attributes).
		// When a custom SlideOpts.AriaLabel is provided it is combined with the
		// positional context ("Slide N of M") so screen readers get both the caller's
		// semantic name and the carousel position. When AriaLabel is empty, the
		// positional string alone is emitted. Either way there is exactly one
		// aria-label attribute on the slide element (closes #2639).
		positional := fmt.Sprintf("Slide %d of %d", i+1, len(opts.Slides))
		slideLabel := positional
		if s.AriaLabel != "" {
			slideLabel = s.AriaLabel + " (" + positional + ")"
		}
		sb.WriteString(` role="group" aria-roledescription="slide"`)
		sb.WriteString(` aria-label="`)
		sb.WriteString(attrEscape(slideLabel))
		sb.WriteString(`"`)
		sb.WriteString(`>`)
		// Render the slide content via the view node's string representation.
		// Since we're building RawHTML we use a secondary builder for each
		// slide content node converted through renderNode.
		sb.WriteString(renderNode(s.Content))
		sb.WriteString(`</div>`)
	}
	sb.WriteString(`</div>`) // .rotator-slides

	// Dot pagination group — only emitted when there are 2+ slides. A single-
	// slide rotator has no meaningful navigation target: the only dot's goTo(0)
	// is a no-op and its role="group" container is pointless for screen readers
	// (issue #952).
	if len(opts.Slides) > 1 {
		sb.WriteString(`<div role="group" aria-label="Slide controls" class="rotator-dots">`)
		const ringR = 10.0
		circ := ringCircumference(ringR)
		circStr := fmt.Sprintf("%.4f", circ)
		for i := range opts.Slides {
			current := "false"
			if i == 0 {
				current = "true"
			}
			sb.WriteString(`<button type="button" data-rotator-dot`)
			sb.WriteString(` aria-current="`)
			sb.WriteString(current)
			sb.WriteString(`"`)
			sb.WriteString(` aria-label="`)
			sb.WriteString(attrEscape(fmt.Sprintf("Slide %d", i+1)))
			sb.WriteString(`"`)
			sb.WriteString(`>`)
			// SVG progress ring.
			sb.WriteString(`<svg width="24" height="24" viewBox="0 0 24 24" aria-hidden="true">`)
			// Background track circle.
			sb.WriteString(`<circle cx="12" cy="12" r="10" fill="none" stroke-width="2"`)
			sb.WriteString(` class="rotator-ring-track"/>`)
			// Animated fill circle.
			sb.WriteString(`<circle cx="12" cy="12" r="10" fill="none" stroke-width="2"`)
			sb.WriteString(` stroke-dasharray="`)
			sb.WriteString(circStr)
			sb.WriteString(`" stroke-dashoffset="`)
			sb.WriteString(circStr)
			sb.WriteString(`"`)
			sb.WriteString(` data-rotator-ring data-circumference="`)
			sb.WriteString(circStr)
			sb.WriteString(`" class="rotator-ring-fill"/>`)
			sb.WriteString(`</svg>`)
			sb.WriteString(`</button>`)
		}
		// Pause/play button — WCAG 2.2.2 requires a keyboard-operable mechanism
		// to pause auto-advancing content (issue #1884). Emitted as the last child
		// of the dot group so it is tab-reachable and grouped with slide controls.
		sb.WriteString(`<button type="button" class="rotator-pause" aria-label="Pause automatic slide advance" aria-pressed="false" data-rotator-pause>` + "⏸" + `</button>`)
		sb.WriteString(`</div>`) // .rotator-dots
	}

	sb.WriteString(`</div>`) // [data-rotator]

	return view.RawHTML{HTML: sb.String()}
}

// RotatorScript returns a view.Node inline <script> element containing the
// rotator initialiser. Place this in Page.Head or at the end of Page.Body.
//
// The script is inlined from the embedded rotator.js file. It is safe to
// call RotatorScript() multiple times per page — consumer templates that
// compose multiple rotators should call it once and share the single tag.
//
// The body is the verbatim JS source; it does not contain "</script>" so the
// renderer invariant (Body must not close the script element) is satisfied.
func RotatorScript() view.Node {
	return view.Script{Body: rotatorJS}
}

// allowedRotatorSectionTag reports whether tag is in the closed vocabulary
// of section tags the rotator renderer accepts — identical to the whitelist
// in the main htmltmpl renderer (allowedSectionTag in renderer.go) so the
// two renderers agree on the section-tag contract (issue #2918).
func allowedRotatorSectionTag(t view.SectionTag) bool {
	switch t {
	case view.SectionDiv, view.SectionSection, view.SectionArticle,
		view.SectionAside, view.SectionNav, view.SectionMain,
		view.SectionHeader, view.SectionFooter,
		view.SectionUl, view.SectionOl, view.SectionLi, view.SectionTable,
		view.SectionTr, view.SectionTd, view.SectionTh,
		view.SectionTbody, view.SectionThead, view.SectionTfoot,
		view.SectionSpan, view.SectionButton,
		view.SectionFigure, view.SectionFigcaption:
		return true
	}
	return false
}

// renderNode converts a view.Node to a raw HTML string for embedding in the
// RawHTML output. Only the common body-level primitives are handled; unknown
// node types fall through to an empty string (the rotator content should
// always be one of the handled types).
//
// This is an intentionally narrow renderer — it covers the patterns callers
// actually use for slide content (Text, RawHTML, Section, Heading, Image,
// Paragraph, Link, Button, Alert, List). Complex trees that need the full
// htmltmpl renderer should be pre-rendered by the caller and passed as
// RawHTML.
func renderNode(n view.Node) string {
	if n == nil {
		return ""
	}
	switch v := n.(type) {
	case view.RawHTML:
		return v.HTML
	case view.Text:
		return htmlEscape(v.Value)
	case view.Heading:
		// Guard Level to the valid HTML heading range 1–6, mirroring the main
		// htmltmpl renderer which rejects Level<1||Level>6 with ErrUnsupportedNode.
		// A zero-value Heading (Level==0, the Go zero value) would otherwise emit
		// the non-existent <h0> element, which browsers parse as an unknown inline
		// element with no heading role, no document-outline entry, and no AT
		// announcement. Clamp to the safe range (closes #2661).
		if v.Level < 1 || v.Level > 6 {
			return ""
		}
		tag := fmt.Sprintf("h%d", v.Level)
		var s strings.Builder
		s.WriteString("<")
		s.WriteString(tag)
		if v.Class != "" {
			s.WriteString(` class="`)
			s.WriteString(attrEscape(v.Class))
			s.WriteString(`"`)
		}
		s.WriteString(">")
		if len(v.Children) > 0 {
			for _, c := range v.Children {
				s.WriteString(renderNode(c))
			}
		} else {
			s.WriteString(htmlEscape(v.Text))
		}
		s.WriteString("</")
		s.WriteString(tag)
		s.WriteString(">")
		return s.String()
	case view.Paragraph:
		var s strings.Builder
		s.WriteString("<p")
		if v.Class != "" {
			s.WriteString(` class="`)
			s.WriteString(attrEscape(v.Class))
			s.WriteString(`"`)
		}
		s.WriteString(">")
		for _, c := range v.Children {
			s.WriteString(renderNode(c))
		}
		s.WriteString("</p>")
		return s.String()
	case view.Section:
		// Guard Tag against the same closed vocabulary as the main htmltmpl
		// renderer's allowedSectionTag — an out-of-vocabulary tag (e.g.
		// SectionTag("iframe")) must be rejected, not emitted verbatim
		// (issue #2918). An empty Tag is the zero value; treat it as the
		// default div (same as before).
		if v.Tag == "" {
			v.Tag = view.SectionDiv
		}
		if !allowedRotatorSectionTag(v.Tag) {
			return ""
		}
		tag := string(v.Tag)
		var s strings.Builder
		s.WriteString("<")
		s.WriteString(tag)
		if v.Class != "" {
			s.WriteString(` class="`)
			s.WriteString(attrEscape(v.Class))
			s.WriteString(`"`)
		}
		if v.ID != "" {
			s.WriteString(` id="`)
			s.WriteString(attrEscape(v.ID))
			s.WriteString(`"`)
		}
		if v.Role != "" {
			s.WriteString(` role="`)
			s.WriteString(attrEscape(string(v.Role)))
			s.WriteString(`"`)
		}
		for _, k := range sortedKeys(v.Attrs) {
			if !safeAttrName(k) {
				continue
			}
			val := v.Attrs[k]
			lower := strings.ToLower(k)
			if lower == "srcset" {
				// #3243: a srcset value is a comma-separated list of image
				// candidate descriptors ("<url> <descriptor>, ..."), NOT a
				// single URL. Route each candidate's URL through the shared
				// scheme-block so a javascript:/data: candidate is neutralised
				// — mirrors htmltmpl.writeExtraAttrs's srcset special case.
				val = urlsafe.SanitizeSrcset(val)
			} else if isURLBearingAttrName(k) {
				// #3241 / #2836 / #3095 / #3298: URL-bearing attribute names
				// (href/src/action/hx-get/hx-post/…/hx-push-url/hx-replace-url)
				// must have their values routed through safeURL to block
				// javascript:/data:/vbscript: schemes, consistent with the
				// chokepoint applied to Link.Href / Image.Src and with
				// htmltmpl.writeExtraAttrs's isURLBearingAttrName branch.
				val = safeURL(val)
			} else if isHTMXJSValSinkAttrName(k) {
				// #3221: hx-vals / hx-headers with a "js:" prefix are evaluated
				// as JavaScript by htmx — neutralise to a safe empty object.
				val = sanitiseHTMXJSValSinkValue(val)
			} else if isHTMXRequestAttrName(k) {
				// #3226: hx-request with a "js:" prefix is evaluated as
				// JavaScript (request-config object). Same "js:" convention as
				// hx-vals; a plain JSON config value passes through unchanged.
				// hx-vars needs no branch here — it has no safe value and is
				// dropped by safeAttrName (#3226).
				val = sanitiseHTMXJSValSinkValue(val)
			} else if isHTMXTriggerAttrName(k) {
				// #3221: hx-trigger "[jsFilter]" expressions are evaluated as
				// JavaScript by htmx — strip the bracketed filter.
				val = sanitiseHTMXTriggerValue(val)
			}
			s.WriteString(` `)
			s.WriteString(k)
			s.WriteString(`="`)
			s.WriteString(attrEscape(val))
			s.WriteString(`"`)
		}
		s.WriteString(">")
		for _, c := range v.Children {
			s.WriteString(renderNode(c))
		}
		s.WriteString("</")
		s.WriteString(tag)
		s.WriteString(">")
		return s.String()
	case view.Image:
		var s strings.Builder
		s.WriteString(`<img src="`)
		// safeURL blocks javascript:/data:/vbscript: schemes (mirrors
		// htmltmpl's safeHref chokepoint for Image.Src, issue #940).
		s.WriteString(attrEscape(safeURL(v.Src)))
		s.WriteString(`" alt="`)
		s.WriteString(attrEscape(v.Alt))
		s.WriteString(`"`)
		if v.Class != "" {
			s.WriteString(` class="`)
			s.WriteString(attrEscape(v.Class))
			s.WriteString(`"`)
		}
		if v.Loading != "" {
			s.WriteString(` loading="`)
			s.WriteString(attrEscape(v.Loading))
			s.WriteString(`"`)
		}
		s.WriteString(`>`)
		return s.String()
	case view.Link:
		// Link renders as a plain <a> hyperlink. Href is routed through the
		// same protocol allow-list as the main htmltmpl renderer (issue #824)
		// to block javascript:/data:/vbscript: schemes. Behavior (HTMX) and
		// extra Attrs are NOT emitted — the rotator is a structural renderer,
		// not a full HTMX-aware renderer; callers needing HTMX wiring should
		// pre-render as RawHTML (issue #2882).
		var s strings.Builder
		s.WriteString("<a")
		if v.Href != "" {
			s.WriteString(` href="`)
			s.WriteString(attrEscape(safeURL(v.Href)))
			s.WriteString(`"`)
		}
		if v.Class != "" {
			s.WriteString(` class="`)
			s.WriteString(attrEscape(v.Class))
			s.WriteString(`"`)
		}
		if v.AriaLabel != "" {
			s.WriteString(` aria-label="`)
			s.WriteString(attrEscape(v.AriaLabel))
			s.WriteString(`"`)
		}
		s.WriteString(">")
		if len(v.Children) > 0 {
			for _, c := range v.Children {
				s.WriteString(renderNode(c))
			}
		} else {
			s.WriteString(htmlEscape(v.Label))
		}
		s.WriteString("</a>")
		return s.String()
	case view.Button:
		// Button renders a <button> element. Kind maps to the HTML type
		// attribute; an unknown Kind is treated as "button" (safe default).
		// Behavior (HTMX) and extra Attrs are NOT emitted — callers needing
		// them should pre-render as RawHTML (issue #2882).
		btype := "button"
		if v.Kind == view.ButtonSubmit {
			btype = "submit"
		}
		var s strings.Builder
		s.WriteString("<button")
		s.WriteString(` type="`)
		s.WriteString(btype)
		s.WriteString(`"`)
		if v.Class != "" {
			s.WriteString(` class="`)
			s.WriteString(attrEscape(v.Class))
			s.WriteString(`"`)
		}
		if v.AriaLabel != "" {
			s.WriteString(` aria-label="`)
			s.WriteString(attrEscape(v.AriaLabel))
			s.WriteString(`"`)
		}
		s.WriteString(">")
		if len(v.Children) > 0 {
			for _, c := range v.Children {
				s.WriteString(renderNode(c))
			}
		} else {
			s.WriteString(htmlEscape(v.Label))
		}
		s.WriteString("</button>")
		return s.String()
	case view.Alert:
		// Alert renders as a plain <div role="alert"> without the full
		// Tier-2 Tailwind class decoration the main renderer adds — the
		// rotator emits structural HTML only; consumer CSS handles styling.
		// An unknown alert level produces an empty string (issue #2882).
		switch v.Level {
		case view.AlertInfo, view.AlertSuccess, view.AlertWarn, view.AlertError:
		default:
			return ""
		}
		var s strings.Builder
		s.WriteString(`<div class="alert alert-`)
		s.WriteString(string(v.Level))
		s.WriteString(`" role="alert">`)
		s.WriteString(htmlEscape(v.Message))
		s.WriteString("</div>")
		return s.String()
	case view.List:
		// List renders as <ul> or <ol> with <li> wrappers for each item.
		// Items are rendered recursively so nested nodes are handled
		// (issue #2882).
		tag := "ul"
		if v.Ordered {
			tag = "ol"
		}
		var s strings.Builder
		s.WriteString("<")
		s.WriteString(tag)
		if v.Class != "" {
			s.WriteString(` class="`)
			s.WriteString(attrEscape(v.Class))
			s.WriteString(`"`)
		}
		s.WriteString(">")
		for _, it := range v.Items {
			s.WriteString("<li>")
			s.WriteString(renderNode(it))
			s.WriteString("</li>")
		}
		s.WriteString("</")
		s.WriteString(tag)
		s.WriteString(">")
		return s.String()
	default:
		return ""
	}
}

// safeURL returns url unchanged when its scheme is safe or unknown, and
// returns "#" when the scheme is known-dangerous (or when the input contains
// an ASCII control character — issue #1793 hardening).
// Delegates to [urlsafe.SanitizeURL] — the single hardened sanitiser for
// all view builder packages.
func safeURL(url string) string {
	return urlsafe.SanitizeURL(url)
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

// safeAttrName reports whether name is safe to emit verbatim into an HTML
// attribute-name position. Mirrors the same helper in view/htmltmpl
// and view/filterbar (issue #1082): a hostile Attrs map key like
// `onclick="alert(1)" data-x` would break out of name-position into a live
// event handler. Any name that is empty or contains ASCII whitespace, quotes,
// `>`, `/`, `=`, `<`, or `&` — bytes that can break out of name-position per
// the HTML5 attribute-name production — is rejected wholesale.
//
// Additionally, attribute names matching the HTML intrinsic event-handler
// pattern (on[a-zA-Z]+, e.g. onclick, onerror, onload) are rejected
// (issue #2971). See isEventHandlerAttrName.
//
// The following attribute names are outright-blocked regardless of value
// (issue #3242, mirroring htmltmpl.safeAttrName): formaction (per-button form
// action override that bypasses the Form.Action safeURL guard with a
// javascript:/vbscript: URL) and srcdoc (raw-HTML injection into an <iframe>).
// See isDangerousAttrName.
//
// The hx-on family (hx-on:*, hx-on::*, hx-on-*, and their data- prefixed
// variants data-hx-on:*, data-hx-on-*) is also blocked (issue #3197).
// htmx evaluates hx-on attribute values as JavaScript — they are an XSS
// sink in caller-controlled Attrs. See isHTMXOnAttrName.
//
// hx-vars / data-hx-vars is likewise blocked (issue #3226): htmx evaluates its
// entire value as a JavaScript expression with no "js:" gate, so no caller
// value is safe. See isHTMXVarsAttrName.
func safeAttrName(name string) bool {
	if name == "" {
		return false
	}
	// #2971: block intrinsic event-handler attribute names (on[a-zA-Z]+).
	if isEventHandlerAttrName(name) {
		return false
	}
	// #3242: block attribute names that are dangerous regardless of value
	// (formaction, srcdoc) — mirrors htmltmpl.safeAttrName.
	if isDangerousAttrName(name) {
		return false
	}
	// #3197: block the hx-on family — htmx evaluates these values as JS.
	if isHTMXOnAttrName(name) {
		return false
	}
	// #3226: block hx-vars / data-hx-vars — htmx evaluates its ENTIRE value
	// as a JavaScript expression with no "js:" gate, so no caller value is safe.
	if isHTMXVarsAttrName(name) {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		// Control characters (incl. NUL, tab, LF, CR, FF) and DEL.
		if c < 0x20 || c == 0x7f {
			return false
		}
		switch c {
		case ' ', '"', '\'', '>', '/', '=', '<', '&':
			return false
		}
	}
	return true
}

// isEventHandlerAttrName reports whether name matches the HTML intrinsic
// event-handler attribute pattern: the two-byte ASCII prefix "on" (case-
// insensitive) followed by at least one ASCII letter. Examples: onclick,
// onerror, ONCLICK, OnLoad (issue #2971).
func isEventHandlerAttrName(name string) bool {
	if len(name) < 3 {
		return false
	}
	c0, c1 := name[0], name[1]
	if (c0 != 'o' && c0 != 'O') || (c1 != 'n' && c1 != 'N') {
		return false
	}
	c2 := name[2]
	return (c2 >= 'a' && c2 <= 'z') || (c2 >= 'A' && c2 <= 'Z')
}

// isDangerousAttrName reports whether name is an attribute that must be blocked
// in the Section.Attrs escape hatch regardless of its value (issue #3242).
// Mirrors isDangerousAttrName in view/htmltmpl/href_safety.go. The
// check is case-insensitive because HTML attribute names are case-insensitive.
//
// Blocked:
//
//   - srcdoc     — raw-HTML injection into <iframe> elements; the view IR has
//     no <iframe> node so no legitimate caller needs this through Attrs.
//   - formaction — per-button form action override; a javascript:/vbscript:
//     value executes on submit-button click, bypassing any Form.Action guard.
func isDangerousAttrName(name string) bool {
	switch strings.ToLower(name) {
	case "srcdoc", "formaction":
		return true
	}
	return false
}

// isHTMXOnAttrName reports whether name belongs to the hx-on family of
// event-handler attributes that htmx evaluates as JavaScript (issue #3197).
// Mirrors isHTMXOnAttrName in view/htmltmpl/href_safety.go.
//
// Blocked forms (case-insensitive, with or without a leading "data-" prefix):
//
//   - "hx-on:"  — standard htmx 2.x colon form  (hx-on:click, data-hx-on:click)
//   - "hx-on::" — htmx shorthand double-colon   (hx-on::after-request)
//   - "hx-on-"  — legacy dash form               (hx-on-click, data-hx-on-click)
//
// htmx treats "data-hx-on:*" / "data-hx-on-*" identically to their
// non-prefixed counterparts, so the data- variant is blocked here too.
func isHTMXOnAttrName(name string) bool {
	if len(name) < 6 {
		return false
	}
	s := strings.ToLower(name)
	// Strip optional leading "data-".
	if strings.HasPrefix(s, "data-") {
		s = s[5:]
		if len(s) < 6 {
			return false
		}
	}
	if s[:5] != "hx-on" {
		return false
	}
	sep := s[5]
	return sep == ':' || sep == '-'
}

// isURLBearingAttrName reports whether name is an attribute whose value carries
// a URL and must therefore be routed through [safeURL] when it appears in a
// caller-supplied Section.Attrs map (issues #2836 / #3095 / #3102 / #3298). The
// check is case-insensitive (HTML attribute names are case-insensitive).
// Mirrors isURLBearingAttrName in view/htmltmpl/href_safety.go.
//
// hx-replace-url (issue #3298) is the history.replaceState sibling of
// hx-push-url; htmx sets the browser URL to the value after a swap, so a
// caller-supplied "javascript:..." value is a URL-injection sink symmetric to
// hx-push-url.
func isURLBearingAttrName(name string) bool {
	lower := strings.ToLower(name)
	switch lower {
	case "href", "src", "action",
		"xlink:href",
		"ping",
		"poster",
		"cite",
		"longdesc",
		"background",
		"data",
		"codebase",
		"hx-get", "hx-post", "hx-put", "hx-delete", "hx-patch",
		"hx-push-url", "hx-replace-url":
		return true
	}
	return false
}

// isHTMXJSValSinkAttrName reports whether name is hx-vals or hx-headers
// (case-insensitive, with or without a leading "data-" prefix). These
// attributes evaluate a "js:"-prefixed value as JavaScript (issue #3221).
// Mirrors isHTMXJSValSinkAttrName in view/htmltmpl/href_safety.go.
func isHTMXJSValSinkAttrName(name string) bool {
	lower := strings.ToLower(name)
	s := strings.TrimPrefix(lower, "data-")
	return s == "hx-vals" || s == "hx-headers"
}

// isHTMXTriggerAttrName reports whether name is hx-trigger (case-insensitive,
// with or without a leading "data-" prefix). hx-trigger values can contain
// bracketed JS filter expressions (issue #3221).
// Mirrors isHTMXTriggerAttrName in view/htmltmpl/href_safety.go.
func isHTMXTriggerAttrName(name string) bool {
	lower := strings.ToLower(name)
	s := strings.TrimPrefix(lower, "data-")
	return s == "hx-trigger"
}

// isHTMXVarsAttrName reports whether name is hx-vars / data-hx-vars — htmx's
// deprecated predecessor to hx-vals, which evaluates its ENTIRE value as a
// JavaScript expression with no "js:" gate (issue #3226). No caller value is
// safe, so safeAttrName drops it. Mirrors isHTMXVarsAttrName in
// view/htmltmpl/href_safety.go.
func isHTMXVarsAttrName(name string) bool {
	lower := strings.ToLower(name)
	s := strings.TrimPrefix(lower, "data-")
	return s == "hx-vars"
}

// isHTMXRequestAttrName reports whether name is hx-request / data-hx-request.
// htmx evaluates an hx-request value that begins with a "js:" prefix as
// JavaScript (the request-config object) — the same convention as hx-vals, so
// it is value-sanitised through sanitiseHTMXJSValSinkValue rather than blocked
// by name (a non-"js:" JSON config value is safe). Mirrors
// isHTMXRequestAttrName in view/htmltmpl/href_safety.go (issue #3226).
func isHTMXRequestAttrName(name string) bool {
	lower := strings.ToLower(name)
	s := strings.TrimPrefix(lower, "data-")
	return s == "hx-request"
}

// sanitiseHTMXJSValSinkValue neutralises a JS-prefixed value in hx-vals or
// hx-headers. htmx evaluates values beginning with "js:" OR "javascript:" as
// JavaScript (issue #3221). The leading edge is trimmed of Unicode whitespace
// AND Cf-category format/zero-width runes (U+FEFF BOM, U+200B ZWSP, …) via
// [urlsafe.StripSchemeBypassPrefix] before the prefix check — an ASCII-only
// strings.TrimLeft left a BOM-prefixed "js:…" intact and let it survive into
// the DOM, where htmx's value.trim() strips the BOM and evaluates it (#3295).
// Either prefix → replaced with "{}" (safe empty object); other values pass
// through unchanged.
// Mirrors sanitiseHTMXJSValSinkValue in view/htmltmpl/href_safety.go.
func sanitiseHTMXJSValSinkValue(val string) string {
	trimmed := urlsafe.StripSchemeBypassPrefix(val)
	if len(trimmed) >= 3 && strings.EqualFold(trimmed[:3], "js:") {
		return "{}"
	}
	if len(trimmed) >= 11 && strings.EqualFold(trimmed[:11], "javascript:") {
		return "{}"
	}
	return val
}

// sanitiseHTMXTriggerValue strips bracketed JS-filter expressions from an
// hx-trigger value. htmx evaluates "eventName[jsExpr]" filter expressions as
// JavaScript (issue #3221). This removes "[...]" from each comma-separated
// event spec while preserving the event name and modifier keywords.
// The split is bracket-aware: commas inside "[...]" are not treated as event
// separators (issue #3221 gap, adversarial verify 2026-06-25).
// Mirrors sanitiseHTMXTriggerValue in view/htmltmpl/href_safety.go.
func sanitiseHTMXTriggerValue(val string) string {
	if !strings.ContainsRune(val, '[') {
		return val
	}
	parts := splitTriggerSpecsBracketAware(val)
	for i, part := range parts {
		parts[i] = stripTriggerFilterBrackets(part)
	}
	return strings.Join(parts, ",")
}

// splitTriggerSpecsBracketAware splits an hx-trigger value on commas that are
// NOT inside a "[...]" bracket expression. Mirrors the same helper in
// view/htmltmpl/href_safety.go and view/filterbar/filterbar.go.
func splitTriggerSpecsBracketAware(val string) []string {
	var parts []string
	depth := 0
	start := 0
	for i := 0; i < len(val); i++ {
		switch val[i] {
		case '[':
			depth++
		case ']':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				parts = append(parts, val[start:i])
				start = i + 1
			}
		}
	}
	parts = append(parts, val[start:])
	return parts
}

// stripTriggerFilterBrackets removes all "[...]" substrings from a single
// hx-trigger event spec token. Brackets are matched with depth counting so
// nested bracket groups are consumed as one unit. Mirrors the same helper in
// view/htmltmpl/href_safety.go and view/filterbar/filterbar.go.
func stripTriggerFilterBrackets(spec string) string {
	for {
		open := strings.IndexRune(spec, '[')
		if open < 0 {
			break
		}
		depth := 0
		close := -1
		for i := open; i < len(spec); i++ {
			switch spec[i] {
			case '[':
				depth++
			case ']':
				depth--
				if depth == 0 {
					close = i
				}
			}
			if close >= 0 {
				break
			}
		}
		if close < 0 {
			spec = spec[:open]
			break
		}
		spec = spec[:open] + spec[close+1:]
	}
	return spec
}

// sortedKeys returns map keys in sorted order for deterministic attribute output.
func sortedKeys(m map[string]string) []string {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	// Inline sort to avoid importing "sort" for a trivial N.
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return keys
}
