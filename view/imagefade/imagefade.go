// Package imagefade provides a mask-image gradient primitive for the
// "image dissolves into body copy" pattern: a photograph or illustration
// fades from one edge toward the opposite edge using CSS mask-image with
// a linear-gradient, so the image blends seamlessly into the surrounding
// background without a hard border.
//
// The pattern appears in editorial layouts where a full-bleed hero image
// meets a text column: the image occupies the left (or right) half of a
// two-column grid and the mask causes the photograph to dissolve into the
// white (or dark-mode) background that the copy sits on.
//
// Usage:
//
//	node := imagefade.ImageFade("/img/hero.webp", "Hero portrait", imagefade.ImageFadeOpts{
//	    Side:   "left",
//	    Width:  "45%",
//	    StopAt: "60%",
//	})
//
// The helper returns a view.Node (backed by view.RawHTML) that can be
// composed into any view.Section.Children or Page.Body slice.
//
// Mobile width behaviour (≤767.98px):
//
// When [ImageFadeOpts.Width] is set, the width is NOT emitted as an inline
// style attribute. Inline styles have higher CSS specificity than media
// queries, so a raw style="width:NN%" would pin the element width on mobile
// and break single-column layouts at ≤767.98px. Instead, [ImageFade] emits
// a scoped class name (imagefade-w-<sanitized-value>) and a paired <style>
// block that sets the width normally and resets it to 100% at ≤767.98px.
// This means @media rules from the consuming stylesheet can override the
// width at mobile breakpoints without requiring !important. Consumers who
// need a different mobile reset should target the scoped class directly.
//
// No new go.mod dependencies — the package builds entirely on the stdlib
// and the local view types.
package imagefade

import (
	"fmt"
	"strings"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/urlsafe"
)

// Side names the edge from which the fade originates. The gradient
// runs from the named edge toward the opposite edge so the image
// dissolves from that direction into the background.
//
// Canonical values are "left", "right", "top", and "bottom". Zero
// value is treated as "right" (the most common editorial layout where
// the image is on the right half and fades leftward into the body
// copy column).
type Side string

const (
	// SideLeft fades from the left edge rightward.
	SideLeft Side = "left"
	// SideRight fades from the right edge leftward.
	SideRight Side = "right"
	// SideTop fades from the top edge downward.
	SideTop Side = "top"
	// SideBottom fades from the bottom edge upward.
	SideBottom Side = "bottom"
)

// ImageFadeOpts configures the dissolve behaviour. Every field has a
// sane zero-value default so callers may supply only the fields that
// differ from the canonical layout.
type ImageFadeOpts struct {
	// Side is the edge from which the fade originates.
	// Default: "right" (image on the right, fades leftward).
	Side Side

	// Width is the CSS width of the wrapping element (e.g. "45%",
	// "300px", "50vw"). When empty the wrapper has no explicit width
	// and inherits from its grid / flex container — appropriate when
	// the parent already constrains the column size.
	//
	// When Width is set, [ImageFade] emits a scoped CSS class + inline
	// <style> block instead of a raw inline style attribute. This
	// preserves normal CSS cascade order so @media rules in the
	// consuming stylesheet can override the width at ≤767.98px without
	// requiring !important. The emitted style block automatically resets
	// the width to 100% at ≤767.98px so the element fills its container
	// in single-column mobile layouts.
	//
	// CSS-safety: Width is validated before embedding in the <style>
	// block. Only values matching <number><unit> (where unit is one of
	// %, px, em, rem, vw, vh, vmin, vmax, ch, fr, svh, svw, dvh, dvw,
	// cqw, cqh) are accepted. Values that do not match are silently
	// rejected — no style block or class is emitted for the width.
	// This prevents CSS injection via metacharacters like "{" and "}"
	// which would not be escaped by an HTML-attribute escaper operating
	// in the wrong context.
	Width string

	// Anchor is an optional CSS class applied to the wrapping
	// element. Use this to attach Tailwind positioning utilities
	// (e.g. "relative overflow-hidden") or design-system tokens.
	// Empty Anchor emits no class attribute on the wrapper.
	Anchor string

	// StopAt is the gradient stop where the image becomes fully
	// transparent (CSS percentage, e.g. "40%", "60%"). The gradient
	// runs from fully-opaque at the source edge to fully-transparent
	// at StopAt. Default: "40%".
	StopAt string

	// Picture, when true, wraps the <img> in a <picture> element
	// and adds a <source> whose type attribute is derived from the
	// file extension of src (e.g. "image/webp" for .webp, "image/jpeg"
	// for .jpg/.jpeg, "image/png" for .png, "image/gif" for .gif,
	// "image/avif" for .avif). Extensions not in this list emit no
	// type attribute so the browser infers the format. When false (the
	// default) only a plain <img> is emitted.
	//
	// Note: when Picture is true the src is used for both the
	// <source srcset> and the <img> fallback src so no additional
	// paths are needed; callers who want separate WebP and JPEG
	// paths should compose with images.Picture instead.
	Picture bool
}

// defaults normalises zero-value fields on opts and validates CSS-safety.
func (o *ImageFadeOpts) defaults() {
	if o.Side == "" {
		o.Side = SideRight
	}
	// safeCSSStop validates and sanitises StopAt: values that don't match
	// <number><unit> fall back to "40%" so CSS metacharacters like ")" and ";"
	// cannot inject into the inline style="..." context.
	o.StopAt = safeCSSStop(o.StopAt)
}

// gradientCSS returns the CSS linear-gradient value for the given
// side and stop. The gradient is from transparent at the near edge
// to opaque at the far side so the image dissolves from the
// specified direction.
func gradientCSS(side Side, stopAt string) string {
	var dir string
	switch side {
	case SideLeft:
		dir = "to right"
	case SideTop:
		dir = "to bottom"
	case SideBottom:
		dir = "to top"
	default: // SideRight + unknown values
		dir = "to left"
	}
	// The gradient goes from black (fully opaque in mask context) to
	// transparent: the image is visible at the "far" end and fades
	// toward the named side edge.
	return fmt.Sprintf("linear-gradient(%s, black %s, transparent)", dir, stopAt)
}

// maskStyle returns the inline style string carrying both the
// vendor-prefixed and standard mask-image declarations so the effect
// works in all browsers that support mask-image.
func maskStyle(side Side, stopAt string) string {
	g := gradientCSS(side, stopAt)
	return fmt.Sprintf("-webkit-mask-image: %s; mask-image: %s;", g, g)
}

// imgTag returns the HTML for the <img> element (without a <picture>
// wrapper). src is filtered through safeURL to block javascript:/data:/
// vbscript: schemes (mirrors htmltmpl's safeHref, issues #824/#940), then
// HTML-attribute-escaped by htmlAttrEscape.
func imgTag(src, alt string) string {
	return fmt.Sprintf(
		`<img src="%s" alt="%s" loading="lazy" decoding="async">`,
		htmlAttrEscape(safeURL(src)),
		htmlAttrEscape(alt),
	)
}

// sourceMIMEType returns the MIME type string for the given src URL based on
// its file extension (case-insensitive). It handles the most common web image
// formats: .webp → "image/webp", .jpg/.jpeg → "image/jpeg", .png → "image/png",
// .gif → "image/gif", .avif → "image/avif". Any unrecognised extension returns
// an empty string so the caller can omit the type attribute and let the browser
// infer the format.
func sourceMIMEType(src string) string {
	// Find the last dot after the last slash to isolate the extension.
	base := src
	if i := strings.LastIndexByte(src, '/'); i >= 0 {
		base = src[i+1:]
	}
	if i := strings.LastIndexByte(base, '.'); i >= 0 {
		ext := strings.ToLower(base[i:])
		switch ext {
		case ".webp":
			return "image/webp"
		case ".jpg", ".jpeg":
			return "image/jpeg"
		case ".png":
			return "image/png"
		case ".gif":
			return "image/gif"
		case ".avif":
			return "image/avif"
		}
	}
	return ""
}

// pictureTag returns the HTML for a <picture><source …><img …></picture>
// block. The <source> type attribute is derived from the file extension of src
// (see sourceMIMEType) so the MIME label matches the actual format instead of
// always advertising WebP. When the extension is unrecognised the type
// attribute is omitted and the browser infers the format. src is filtered
// through safeURL to block dangerous schemes.
func pictureTag(src, alt string) string {
	var b strings.Builder
	b.WriteString(`<picture>`)
	// safeURL blocks javascript:/data:/vbscript: in the srcset candidate URL.
	mime := sourceMIMEType(src)
	if mime != "" {
		fmt.Fprintf(&b, `<source type="%s" srcset="%s">`, mime, htmlAttrEscape(safeURL(src)))
	} else {
		fmt.Fprintf(&b, `<source srcset="%s">`, htmlAttrEscape(safeURL(src)))
	}
	b.WriteString(imgTag(src, alt))
	b.WriteString(`</picture>`)
	return b.String()
}

// widthClass converts a CSS width value into a safe CSS class-name suffix.
// Characters not in [a-zA-Z0-9-] are replaced with "-" so the generated
// class names are valid identifiers. For example "45%" → "45pct",
// "300px" → "300px", "50vw" → "50vw".
func widthClass(w string) string {
	var b strings.Builder
	b.Grow(len(w))
	for _, r := range w {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-':
			b.WriteRune(r)
		case r == '%':
			b.WriteString("pct")
		default:
			b.WriteRune('-')
		}
	}
	return b.String()
}

// safeCSSStop validates that stopAt is a safe CSS length/percentage for
// embedding inside an inline style="..." CSS value. Only values matching
// the pattern <number>[.<number>]?<unit> (e.g. "40%", "60%", "12px") are
// accepted. Any value that does not match is rejected and the caller
// receives the safe default "40%". This prevents CSS injection via a value
// like "40%);x:y" — the parenthesis and semicolon are CSS metacharacters
// that htmlAttrEscape does NOT escape (it targets HTML-attribute context,
// not CSS context).
func safeCSSStop(s string) string {
	if s == "" {
		return "40%"
	}
	var digits, seenDot bool
	i := 0
	for i < len(s) {
		c := s[i]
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
	if !digits || i == 0 || i >= len(s) {
		return "40%"
	}
	unit := s[i:]
	switch unit {
	case "%", "px", "em", "rem", "vw", "vh", "vmin", "vmax", "ch", "fr",
		"svh", "svw", "dvh", "dvw", "cqw", "cqh":
		return s
	}
	return "40%"
}

// safeCSSWidth validates that width is a safe CSS length value for
// embedding inside a <style> block. Only values matching the pattern
// <number>[.<number>]?<unit> (e.g. "45%", "300px", "50vw") are accepted.
// Any value that does not match is rejected and the caller receives an
// empty string, which suppresses width emission. This prevents CSS
// injection via a value like "45%}body{color:red" — the curly-brace
// characters are CSS metacharacters that htmlAttrEscape does NOT escape
// (it targets HTML-attribute context, not CSS context).
func safeCSSWidth(w string) string {
	if w == "" {
		return ""
	}
	// Allowed pattern: an optional leading digit sequence (integer or
	// decimal) followed by a recognised CSS length or percentage unit.
	// Units are the set commonly set on flex/grid column elements.
	var digits, seenDot bool
	i := 0
	for i < len(w) {
		c := w[i]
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
	if !digits || i == 0 || i >= len(w) {
		return ""
	}
	unit := w[i:]
	switch unit {
	case "%", "px", "em", "rem", "vw", "vh", "vmin", "vmax", "ch", "fr",
		"svh", "svw", "dvh", "dvw", "cqw", "cqh":
		return w
	}
	return ""
}

// widthStyleBlock returns an inline <style> block that sets the scoped width
// class to opts.Width at normal breakpoints and resets to 100% at ≤767.98px.
// The block is always prepended to the wrapper div so @media rules in the
// consuming stylesheet can override the width without requiring !important.
//
// width is validated by safeCSSWidth before insertion. Values that do not
// match the numeric+unit pattern are rejected and an empty string is returned
// so no style block is emitted — this guards against CSS injection via
// metacharacters like "{" and "}" which htmlAttrEscape does not escape.
func widthStyleBlock(className, width string) string {
	safe := safeCSSWidth(width)
	if safe == "" {
		return ""
	}
	return fmt.Sprintf(
		"<style>.%s{width:%s}@media (max-width:"+view.MobileCollapseMaxWidth+"){.%s{width:100%%}}</style>",
		className, safe, className,
	)
}

// ImageFade returns a view.Node that renders a wrapper <div> carrying
// an inline mask-image CSS gradient so the image at src dissolves from
// opts.Side toward the opposite edge. The helper emits both the
// -webkit-mask-image and the standard mask-image declarations for full
// browser compatibility.
//
// src is the URL (or path) of the image. alt is the accessibility
// alternative text; pass alt="" for purely decorative images. opts
// configures the fade geometry; see ImageFadeOpts for field-level
// semantics.
//
// When [ImageFadeOpts.Width] is set, the width is expressed via a scoped
// CSS class (imagefade-w-<sanitized>) + an inline <style> block that
// includes a ≤767.98px reset to 100%. This avoids the inline-style
// specificity trap where a raw style="width:NN%" beats @media rules and
// pins the element width on mobile (see package documentation and #836).
//
// The returned node is a view.RawHTML — it is safe to embed in any
// Section.Children or Fragment.Children slice.
func ImageFade(src, alt string, opts ImageFadeOpts) view.Node {
	opts.defaults()

	var b strings.Builder

	// When Width is set, emit a scoped <style> block BEFORE the wrapper
	// div so it is parsed before the element is rendered. Using a class
	// instead of an inline style preserves normal CSS specificity order
	// and lets @media rules in the consuming stylesheet override the
	// width at mobile breakpoints without !important.
	//
	// Width is validated by safeCSSWidth inside widthStyleBlock — values
	// that do not match the numeric+unit pattern are rejected and no
	// style block or width class is emitted (silent sanitisation).
	var widthClassName string
	if opts.Width != "" {
		candidate := "imagefade-w-" + widthClass(opts.Width)
		styleBlock := widthStyleBlock(candidate, opts.Width)
		if styleBlock != "" {
			// Width passed validation: emit the style block and record
			// the class name so the wrapper div carries it.
			b.WriteString(styleBlock)
			widthClassName = candidate
		}
		// If styleBlock is empty the Width value failed the CSS-safety
		// check — suppress both the style block and the class silently.
	}

	// Build wrapper div opening tag.
	b.WriteString(`<div`)

	// class attribute: Anchor + optional width class.
	var classes []string
	if opts.Anchor != "" {
		classes = append(classes, opts.Anchor)
	}
	if widthClassName != "" {
		classes = append(classes, widthClassName)
	}
	if len(classes) > 0 {
		fmt.Fprintf(&b, ` class="%s"`, htmlAttrEscape(strings.Join(classes, " ")))
	}

	// Inline style: mask-image only (width is now a class).
	style := maskStyle(opts.Side, opts.StopAt)
	fmt.Fprintf(&b, ` style="%s"`, style)
	b.WriteString(`>`)

	// Inner image element.
	if opts.Picture {
		b.WriteString(pictureTag(src, alt))
	} else {
		b.WriteString(imgTag(src, alt))
	}

	b.WriteString(`</div>`)
	return view.RawHTML{HTML: b.String()}
}

// safeURL returns url unchanged when its scheme is safe or unknown, and
// returns "#" when the scheme is known-dangerous (or when the input contains
// an ASCII control character — issue #1793 hardening).
// Delegates to [urlsafe.SanitizeURL] — the single hardened sanitiser for
// all view builder packages.
func safeURL(url string) string {
	return urlsafe.SanitizeURL(url)
}

// htmlAttrEscape minimally escapes characters dangerous in a
// double-quoted HTML attribute context. Mirrors the same helper in
// images; kept local to avoid a cross-package dependency on an
// unexported function.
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
