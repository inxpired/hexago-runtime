// Package pagination provides the Tier-2 builder for paginated list strips.
//
// # Why a Tier-2 builder
//
// A pagination strip is a `<nav>` of `<a>` links with window math — pure
// composition of Tier-1 atomics, no native browser semantics. Per the tier
// principle (see the [github.com/inxpired/hexago-runtime/view] package
// doc), it belongs in a Tier-2 builder, not the IR. The historical view.Pagination IR
// type was removed in Phase 2 of the IR-tier tidy-up; this package is now the
// sole pagination abstraction.
//
// The pagination package lets callers construct pagination strips in terms of
// high-level options (current page, total, href prefix, style) without
// spelling out raw markup. The returned node is always [view.RawHTML] — the
// builder pre-renders the HTML string, guaranteeing a byte-stable wire shape.
// See the comment on [Pagination] for the security contract.
//
// # Styles
//
// Two shapes are supported:
//
//   - [StyleFlat] (zero value) emits a flat strip: `1 2 3 … N` anchors. Above
//     [FlatMaxPages] pages it renders the windowed shape instead so the strip
//     stays bounded (#5466).
//   - [StyleWindowed] emits a DataTables-style strip:
//     `Prev | 1 | … | active | … | N | Next`.
//
// Both styles apply the same Tier-2 default classes as the htmltmpl renderer
// (Nocturne tint on the active page, zinc neutrals). The [StyleFlat] nav carries the
// legacy `pagination` CSS hook so existing consumer selectors continue to
// match.
//
// # BaseHref XSS guard
//
// [PaginationOpts.BaseHref] is routed through the protocol allow-list before
// being emitted into each page's href attribute. A `javascript:` BaseHref is
// neutralised to `#` rather than emitted as a clickable JS link. This mirrors
// the safeHref guard in the htmltmpl renderer (issue #1086) and is required to
// maintain byte-identical output.
//
// # Zero-output contract
//
// When [PaginationOpts.Total] is ≤ 1, [Pagination] returns an empty
// [view.RawHTML] node — rendering the node emits nothing. Callers can wire
// Pagination unconditionally; the builder handles the zero-output case.
package pagination

import (
	"fmt"
	"html/template"
	"strings"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/urlsafe"
)

// Style selects the rendered pagination shape. It is a self-contained type
// owned by this Tier-2 builder package.
type Style string

const (
	// StyleFlat is the zero-value style that renders a back-compat flat 1..N
	// page strip wrapped in a <nav> element. Suitable for short page counts
	// (≤ 10 pages). The nav carries the legacy `pagination` CSS hook so
	// existing consumer selectors keep matching.
	StyleFlat Style = "flat"

	// StyleWindowed renders a DataTables-style Prev | 1 | … | active | … | N | Next
	// strip. Prev/Next render as a disabled <span> on the boundaries; the window
	// of [PaginationOpts.Window] numbers slides around Current. First-page +
	// leading ellipsis appear when the window doesn't reach page 1; trailing
	// ellipsis + last-page when it doesn't reach page Total. The active page is
	// a <span> (not <a>) with strong-fill styling.
	StyleWindowed Style = "windowed"
)

// PaginationOpts configures a pagination strip.
//
// Zero-value defaults:
//   - Style defaults to [StyleFlat].
//   - Window defaults to 5 when Style == [StyleWindowed] and Window is 0 or
//     even. With Window=5 and Current=10/Total=20 the window covers pages 8..12.
//   - AriaLabel defaults to "Pagination" (the WCAG 1.3.1 back-compat default).
type PaginationOpts struct {
	// Current is the 1-based current-page number.
	Current int

	// Total is the total page count. When Total <= 1 the builder emits
	// nothing (no pagination needed).
	Total int

	// BaseHref is the URL prefix the builder appends each page number to.
	// For example, "/projects?page=" produces "/projects?page=2", etc.
	// Routed through the protocol allow-list — a javascript: BaseHref is
	// neutralised to "#" (issue #1086).
	BaseHref string

	// Class is an optional CSS class on the wrapping <nav>. For both
	// StyleFlat and StyleWindowed it is appended to the Tier-2 default with
	// a space separator (verbatim, no Tailwind conflict-resolution) — a
	// Class utility that targets the same Tailwind group as a Tier-2
	// default class (e.g. "gap-4" alongside the default "gap-1") appears in
	// the output alongside the default, with the visual winner determined
	// by compiled CSS source order rather than caller intent (issue #4391).
	Class string

	// Style selects the rendered pagination shape. Defaults to [StyleFlat]
	// (zero value "").
	Style Style

	// Window is the window-width when Style == [StyleWindowed]. Defaults to 5
	// when zero. Must be a positive odd number for symmetric centering — even
	// or non-positive values are normalized to the default 5.
	Window int

	// AriaLabel is the accessible name for the wrapping <nav> landmark.
	// When empty the builder falls back to "Pagination" (back-compat). On a
	// page with multiple paginated sections supply a distinct AriaLabel per
	// instance so AT users navigating by landmark can tell them apart
	// (WCAG 1.3.1, issue #1036).
	AriaLabel string

	// PrevLabel and NextLabel are the visible text of the windowed strip's
	// Prev / Next controls. They default to "Prev" and "Next" when empty;
	// supply localized copy (e.g. "Sebelumnya" / "Berikutnya") for non-English
	// pages (issue #5466). The text is HTML-escaped.
	PrevLabel string
	NextLabel string
}

// FlatMaxPages is the largest page count [StyleFlat] renders as one anchor
// per page. Beyond it the flat style renders the windowed shape instead, so
// a Total of 50000 emits a bounded strip rather than 50000 anchors
// (issue #5466).
const FlatMaxPages = 50

// Tier-2 default class strings — copied verbatim from
// view/htmltmpl/defaults.go to guarantee byte-identical output.
// These are literal strings (no concatenation at scan time) so the Tailwind
// JIT compiler picks them up via the `view/**` content glob.
const (
	// flex-wrap allows the strip to wrap on narrow viewports (issue #2643).
	defaultPaginationFlatNavClass = "inline-flex flex-wrap items-center gap-1"
	// Dark partners (#4964): without them the light inks rode into dark
	// mode — the link label at 1.4-1.8:1 on the dark grounds, its hover a
	// light zinc-100 slab, the ellipsis at 2.2-3.7:1. Measured through the
	// chrome tokens (Nocturne and the stock-zinc fallback) over the dark
	// page / card / overlay: the zinc-200 label holds 9.5:1 or better at
	// rest and 6.7:1 on the zinc-700 hover; the windowed border, zinc-400,
	// holds 4.9:1 (WCAG 1.4.11's 3:1 — zinc-500/600 fall to 2.2:1 on the
	// Nocturne ramp); the ellipsis, zinc-400, 4.9:1. A disabled Prev / Next
	// keeps its zinc-400 label (4.9:1 in dark) and dims its border to
	// zinc-700 so it still reads as disabled (WCAG exempts inactive
	// controls from 1.4.11). In light mode the windowed link's border is
	// zinc-500, the control pair the field inputs use (#4963): zinc-300 sat
	// under 3:1. The code generator's compiled Tailwind class list carries
	// every token, so a non-vendored app's compiled CSS keeps them.
	defaultPaginationFlatLinkClass = "px-3 py-1 rounded-lg text-sm text-zinc-700 dark:text-zinc-200 hover:bg-zinc-100 dark:hover:bg-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150"
	// Active page is the Nocturne TINT, not a flood: primary-800 text on the
	// 55% primary-300 tint (light, 7.9:1 over the card, 7.5:1 over the
	// page) and primary-300 text on primary-900 (dark, 9.5:1). All clear
	// WCAG 1.4.3. The label is one step deeper than the accent-strong
	// primary-700 — the active locale pill's label — because the tint
	// darkens its ground: primary-700 cleared AA on the Nocturne ramp only,
	// and on a re-branded ramp it fell to 3.89:1 (orange, against 5.18:1
	// for the pre-Nocturne white on primary-700). primary-800 holds AA on
	// the tint for every Tailwind ramp whose primary-700 is itself an AA
	// text colour on that surface.
	defaultPaginationFlatActiveClass = "px-3 py-1 rounded-lg text-sm font-semibold bg-primary-300/[.55] text-primary-800 dark:bg-primary-900 dark:text-primary-300"
	// flex-wrap allows the strip to wrap on narrow viewports (issue #2643).
	defaultPaginationWindowedNavClass  = "inline-flex flex-wrap items-center gap-1"
	defaultPaginationWindowedLinkClass = "px-3 py-1 rounded-lg border border-zinc-500 dark:border-zinc-400 text-sm text-zinc-700 dark:text-zinc-200 hover:bg-zinc-100 dark:hover:bg-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150"
	// Same tint and contrast as the flat style (primary-800 on the 55%
	// primary-300 tint light, primary-300 on primary-900 dark); the
	// primary-700 / dark primary-400 border OUTLINES the tint rather than
	// matching a fill.
	defaultPaginationWindowedActiveClass   = "px-3 py-1 rounded-lg border border-primary-700 bg-primary-300/[.55] text-sm text-primary-800 font-semibold dark:border-primary-400 dark:bg-primary-900 dark:text-primary-300"
	defaultPaginationWindowedDisableClass  = "px-3 py-1 rounded-lg border border-zinc-200 dark:border-zinc-700 text-sm text-zinc-400 cursor-not-allowed"
	defaultPaginationWindowedEllipsisClass = "px-2 py-1 text-sm text-zinc-500 dark:text-zinc-400"
)

// safeHref returns href unchanged when its scheme is safe or unknown, and
// returns [urlsafe.Placeholder] ("#") when the scheme is known-dangerous (or
// when the input contains an ASCII control character — issue #1793 hardening).
// Delegates to [urlsafe.SanitizeHref] — the single hardened sanitiser for
// all view builder packages.
func safeHref(href string) string {
	return urlsafe.SanitizeHref(href)
}

// attr returns the ` key="value"` fragment with HTML-escaped value.
// Mirrors the writeAttr helper in htmltmpl/renderer.go.
func attr(key, value string) string {
	return fmt.Sprintf(` %s="%s"`, key, template.HTMLEscapeString(value))
}

// pageHref constructs the href for a given page number, applying safeHref
// to the BaseHref + page concatenation. Mirrors the pattern in
// the flat and windowed builders below.
func pageHref(baseHref string, page int) string {
	return safeHref(fmt.Sprintf("%s%d", baseHref, page))
}

// resolvedAriaLabel returns the aria-label value: the caller-supplied string
// when non-empty, else the back-compat default "Pagination".
func resolvedAriaLabel(opts PaginationOpts) string {
	if opts.AriaLabel != "" {
		return opts.AriaLabel
	}
	return "Pagination"
}

// resolvedLabel returns label, or def when label is empty.
func resolvedLabel(label, def string) string {
	if label == "" {
		return def
	}
	return label
}

// tailwindMergeSimple is a minimal class-merge for the flat nav class: when
// base and extra are both non-empty, joins with a space; when extra is
// empty returns base. This is a verbatim append, not conflict-resolved —
// callers who pass a Class utility targeting the same Tailwind group as a
// Tier-2 default (e.g. "gap-4" alongside the default "gap-1") get BOTH
// classes in the output, not a merged/deduped result (issue #4391).
//
// NOTE: viewhelpers.TailwindMergeClass is intentionally not used here even
// though it is in the same module and has no extra
// dependency — real conflict-resolution is unnecessary complexity for
// this call site, since most Class overrides target non-overlapping
// Tailwind groups from the Tier-2 defaults. Callers relying on
// last-class-wins semantics for an overlapping group must resolve the
// conflict themselves before passing Class.
func tailwindMergeSimple(base, extra string) string {
	if extra == "" {
		return base
	}
	return base + " " + extra
}

// buildFlat builds the HTML string for StyleFlat pagination.
// Produces the byte-stable flat-pagination wire shape.
func buildFlat(opts PaginationOpts) string {
	if opts.Total > FlatMaxPages {
		return buildWindowed(opts)
	}
	navClass := tailwindMergeSimple("pagination "+defaultPaginationFlatNavClass, opts.Class)

	var b strings.Builder
	b.WriteString("<nav")
	b.WriteString(attr("class", navClass))
	b.WriteString(attr("aria-label", resolvedAriaLabel(opts)))
	b.WriteString(">")

	for n := 1; n <= opts.Total; n++ {
		b.WriteString("<a")
		b.WriteString(attr("href", pageHref(opts.BaseHref, n)))
		if n == opts.Current {
			b.WriteString(attr("class", defaultPaginationFlatActiveClass))
			// aria-current="page" on the active link — WCAG 2.4.3 / APG (issue #2642).
			b.WriteString(attr("aria-current", "page"))
		} else {
			b.WriteString(attr("class", defaultPaginationFlatLinkClass))
		}
		fmt.Fprintf(&b, ">%d</a>", n)
	}

	b.WriteString("</nav>")
	return b.String()
}

// buildWindowed builds the HTML string for StyleWindowed pagination.
// Produces the byte-stable windowed-pagination wire shape.
func buildWindowed(opts PaginationOpts) string {
	// Normalize the window — even / non-positive values coerce to the default 5.
	window := opts.Window
	if window <= 0 || window%2 == 0 {
		window = 5
	}
	// Clamp Current to [1, Total].
	current := max(min(opts.Current, opts.Total), 1)
	half := window / 2
	start := current - half
	end := current + half
	if start < 1 {
		end += 1 - start
		start = 1
	}
	if end > opts.Total {
		start -= end - opts.Total
		end = opts.Total
	}
	if start < 1 {
		start = 1
	}

	navClass := defaultPaginationWindowedNavClass
	if opts.Class != "" {
		navClass = navClass + " " + opts.Class
	}

	var b strings.Builder
	b.WriteString("<nav")
	b.WriteString(attr("class", navClass))
	b.WriteString(attr("aria-label", resolvedAriaLabel(opts)))
	b.WriteString(">")

	// Prev — disabled <span> on page 1, otherwise <a> to current-1.
	// aria-disabled="true" on the disabled span signals the control is
	// unavailable to assistive technology (issue #2673).
	if current <= 1 {
		b.WriteString("<span")
		b.WriteString(attr("class", defaultPaginationWindowedDisableClass))
		b.WriteString(attr("aria-disabled", "true"))
		b.WriteString(">" + template.HTMLEscapeString(resolvedLabel(opts.PrevLabel, "Prev")) + "</span>")
	} else {
		b.WriteString(windowedLink(opts.BaseHref, current-1, resolvedLabel(opts.PrevLabel, "Prev")))
	}

	// First-page + leading ellipsis when window doesn't reach page 1.
	if start > 1 {
		b.WriteString(windowedNumberLink(opts.BaseHref, 1))
		if start > 2 {
			b.WriteString(windowedEllipsis())
		}
	}

	// Window pages — active rendered as <span>, others as <a>.
	for n := start; n <= end; n++ {
		if n == current {
			b.WriteString("<span")
			b.WriteString(attr("class", defaultPaginationWindowedActiveClass))
			b.WriteString(attr("aria-current", "page"))
			fmt.Fprintf(&b, ">%d</span>", n)
			continue
		}
		b.WriteString(windowedNumberLink(opts.BaseHref, n))
	}

	// Trailing ellipsis + last-page when window doesn't reach Total.
	if end < opts.Total {
		if end < opts.Total-1 {
			b.WriteString(windowedEllipsis())
		}
		b.WriteString(windowedNumberLink(opts.BaseHref, opts.Total))
	}

	// Next — disabled <span> on last page, otherwise <a> to current+1.
	// aria-disabled="true" on the disabled span signals the control is
	// unavailable to assistive technology (issue #2673).
	if current >= opts.Total {
		b.WriteString("<span")
		b.WriteString(attr("class", defaultPaginationWindowedDisableClass))
		b.WriteString(attr("aria-disabled", "true"))
		b.WriteString(">" + template.HTMLEscapeString(resolvedLabel(opts.NextLabel, "Next")) + "</span>")
	} else {
		b.WriteString(windowedLink(opts.BaseHref, current+1, resolvedLabel(opts.NextLabel, "Next")))
	}

	b.WriteString("</nav>")
	return b.String()
}

// windowedLink builds an <a> element for the windowed pager (Prev/Next labels).
func windowedLink(baseHref string, page int, label string) string {
	return "<a" +
		attr("href", pageHref(baseHref, page)) +
		attr("class", defaultPaginationWindowedLinkClass) +
		">" + template.HTMLEscapeString(label) + "</a>"
}

// windowedNumberLink builds an <a> element for a numeric page link in the
// windowed pager.
func windowedNumberLink(baseHref string, n int) string {
	return "<a" +
		attr("href", pageHref(baseHref, n)) +
		attr("class", defaultPaginationWindowedLinkClass) +
		fmt.Sprintf(">%d</a>", n)
}

// windowedEllipsis builds the ellipsis <span> element for the windowed pager.
// aria-hidden="true" prevents screen readers from announcing U+2026 HORIZONTAL
// ELLIPSIS verbatim inside the pagination nav (issue #2682).
func windowedEllipsis() string {
	return "<span" +
		attr("class", defaultPaginationWindowedEllipsisClass) +
		attr("aria-hidden", "true") +
		">…</span>"
}

// Pagination returns a [view.Node] rendering a pagination strip. The returned
// node is a [view.RawHTML] whose HTML is byte-identical to the historical
// view.Pagination IR wire shape.
//
// When [PaginationOpts.Total] is ≤ 1 the returned node is an empty
// [view.RawHTML] — rendering it emits nothing (no pagination needed).
//
// The returned node is always [view.RawHTML]; callers do not need to know the
// internal representation. Compose into Page.Body, Fragment.Children, or
// Section.Children as with any other [view.Node].
//
// # Security
//
// [PaginationOpts.BaseHref] is routed through the protocol allow-list before
// being emitted into href attributes. A `javascript:` / `data:` / `vbscript:`
// BaseHref is neutralised to "#". This mirrors the safeHref guard in the
// htmltmpl renderer (issue #1086) and is part of the byte-identity contract.
func Pagination(opts PaginationOpts) view.Node {
	// Total <= 1 means there's nothing to paginate — emit nothing.
	// This is the documented contract; callers can wire Pagination
	// unconditionally and rely on the builder to skip the markup
	// when the page count makes pagination meaningless.
	if opts.Total <= 1 {
		return view.RawHTML{HTML: ""}
	}

	var html string
	switch opts.Style {
	case StyleWindowed:
		html = buildWindowed(opts)
	default:
		// StyleFlat (the zero value "" or "flat") — back-compat default.
		html = buildFlat(opts)
	}
	return view.RawHTML{HTML: html}
}
