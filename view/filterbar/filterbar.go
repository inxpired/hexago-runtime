// Package filterbar provides a Tier-2 builder for the FilterBar component.
//
// # Overview
//
// [FilterBar] accepts a typed [FilterBarOpts] value and returns a [view.Node]
// whose rendered HTML is byte-identical to the output the built-in IR renderer
// produced for the historical view.FilterBar IR type (removed in Phase 2 of
// the IR-tier tidy-up).
//
// FilterBar is a Tier-2 builder: a `<form>` strip composed entirely of
// Tier-1-shaped atomics (`<input>`, `<select>`, `<fieldset>`, `<button>`).
// Per the tier principle (see the
// [github.com/inxpired/hexago-runtime/view] package doc), anything
// expressible as a composition of Tier-1
// atomics belongs in a Tier-2 builder, not the IR. The builder pre-renders
// the full HTML string and returns it wrapped in a [view.RawHTML] node —
// the same self-rendering pattern as view/pagination and
// view/loadingstate.
//
// # Usage
//
//	node := filterbar.FilterBar(filterbar.FilterBarOpts{
//	    Action: "/projects",
//	    Fields: []filterbar.FilterField{
//	        {Name: "q", Label: "Search", Type: view.FieldText, Placeholder: "Search…"},
//	        {Name: "status", Label: "Status", Type: view.FieldSelect,
//	            Options: []view.SelectOption{
//	                {Value: "active", Label: "Active"},
//	                {Value: "inactive", Label: "Inactive"},
//	            },
//	        },
//	    },
//	})
//
// # Field types
//
// [FilterField.Type] reuses the [view.FieldType] constants:
//
//   - [view.FieldText] — free-text search input (Placeholder honored).
//   - [view.FieldSearch] — like FieldText but with browser-native clear
//     button and search-intent semantics for screen readers.
//   - [view.FieldDate] — HTML5 date picker.
//   - [view.FieldNumber] — numeric input.
//   - [view.FieldSelect] — dropdown driven by Options. When Multiple is
//     true a multi-select is emitted (no placeholder option).
//   - [view.FieldRadio] — horizontal radio group driven by Options.
//   - [view.FieldCheckbox] — boolean toggle (submits value="true" when
//     checked; absent when unchecked). Set Value="true" to pre-check.
//   - [view.FieldRange] — slider rendered inline.
//
// Other [view.FieldType] values fall back to a plain text input (the
// builder is forgiving — better than a render-time error for a freshly
// added input shape).
//
// # Sticky bar
//
// When [FilterBarOpts.Sticky] is true, an inline scoped `<style>` block is
// self-emitted as the first child of the form, making the bar sticky at the
// top of its scroll container with a mobile-unstick guard
// (≤[view.MobileCollapseMaxWidth] → position:static). This follows the
// post-#829/#858 self-emitting-CSS precedent and avoids the #829 anti-pattern
// of bare position:sticky without a mobile guard.
//
// # Security
//
// [FilterBarOpts.Action] is routed through the protocol allow-list (issue
// #1086): a javascript: / data: / vbscript: action is neutralised to "#".
// [FilterBarOpts.Attrs] keys are validated by [safeAttrName] (issue #1082) —
// a key carrying an attribute-name-breakout byte is dropped, not emitted.
// Every emitted attribute value is HTML-escaped.
package filterbar

import (
	"context"
	"fmt"
	"html/template"
	"sort"
	"strings"

	"github.com/inxpired/hexago-runtime/i18n"
	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/urlsafe"
	"github.com/inxpired/hexago-runtime/viewhelpers"
)

// Tier-2 default class strings. These mirror the constants in
// view/htmltmpl/defaults.go byte-for-byte; the golden tests in
// filterbar_test.go pin the byte-identity invariant.
const (
	// defaultFilterBarClass is the horizontal filter-strip layout on a
	// neutral background. Mirrors htmltmpl.defaultFilterBarClass.
	// `dark:*` partners (#4964): the bg utility wins over the chrome fence's
	// .filter-bar surface-card rule, so without dark:bg-zinc-800 the light
	// bg-zinc-50 slab stayed in dark mode and the fence's dark radio labels
	// sat at 1.7:1 on it. The dark ground and border match the fence's
	// .filter-bar (surface-card, dark:border-zinc-700).
	defaultFilterBarClass = "flex flex-wrap items-center gap-3 p-4 rounded-lg bg-zinc-50 dark:bg-zinc-800 border border-zinc-200 dark:border-zinc-700"

	// defaultFilterBarInputClass is the inline filter input style.
	// Mirrors htmltmpl.defaultFilterBarInputClass.
	// `dark:*` variants (#2927): the #2665/#2725 dark sweep added dark:
	// variants to the htmltmpl renderer's field defaults but missed this
	// package's own inline constants. FilterBar emits raw HTML via its own
	// Tier-2 builder and does NOT route through the renderer defaults, so
	// it must carry its own dark: variants. These match the dark: tokens on
	// defaultFieldInputClass in view/htmltmpl/defaults.go.
	// The border (zinc-500 / dark zinc-400) and the opaque primary-500 focus
	// ring match it too (#4963, WCAG 1.4.11's 3:1): the dark zinc-600 border
	// measured 1.8-2.7:1 and the 30% ring 1.4-1.6:1.
	defaultFilterBarInputClass = "rounded-lg border border-zinc-500 dark:border-zinc-400 bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 placeholder:text-zinc-500 dark:placeholder:text-zinc-400 px-3 py-2 text-sm shadow-sm focus-visible:border-primary-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 transition-colors duration-150"

	// buttonDisabledSuffix and defaultFilterBarSubmitClass mirror the
	// htmltmpl button defaults' SHAPE (padding, radius, focus ring,
	// transition, disabled state). The COLOR treatment is the neutral/
	// secondary palette (mirrors htmltmpl.defaultButtonActionClass), not
	// primary — action hierarchy: a low-stakes list-page filter submit was rendering as a
	// solid primary CTA, competing with (and outranking, since it renders
	// first) the page's actual primary action, "+ New". dark:/hover:/focus:
	// parity is kept — only the emphasis swaps from primary to secondary.
	buttonDisabledSuffix        = " disabled:bg-zinc-200 disabled:text-zinc-400 disabled:shadow-none disabled:cursor-not-allowed disabled:hover:bg-zinc-200"
	defaultFilterBarSubmitClass = "inline-flex items-center justify-center px-4 py-2 text-sm font-medium rounded-lg bg-zinc-100 text-zinc-900 dark:bg-zinc-700 dark:text-zinc-100 shadow-sm hover:bg-zinc-200 dark:hover:bg-zinc-600 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 focus-visible:ring-offset-2 transition-colors duration-150" + buttonDisabledSuffix

	// defaultFilterBarClearClass styles the reset link that appears beside the
	// submit button while a filter is active (without it an applied filter has NO way
	// back to the unfiltered list short of hand-editing the URL). It reuses the
	// submit button's exact secondary utility set (minus the disabled states —
	// links have none) plus no-underline, so it needs no Tailwind tokens beyond
	// what the submit button already proves present in a consumer's compiled
	// CSS, and reads as the submit's quieter sibling.
	defaultFilterBarClearClass = "inline-flex items-center justify-center px-4 py-2 text-sm font-medium rounded-lg bg-zinc-100 text-zinc-900 dark:bg-zinc-700 dark:text-zinc-100 shadow-sm hover:bg-zinc-200 dark:hover:bg-zinc-600 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 focus-visible:ring-offset-2 transition-colors duration-150 no-underline"
)

// StickyScopedCSS is the inline <style> block self-emitted as the leading
// child of a FilterBar when [FilterBarOpts.Sticky] is true. It makes the form
// sticky at the top of its scroll container, with a mobile-unstick guard at
// ≤[view.MobileCollapseMaxWidth] (the post-#829/#858 precedent: bare
// position:sticky without the mobile-unstick is the #829 anti-pattern this
// avoids). The selector targets `.filterbar-sticky` so it does not interfere
// with other sticky elements.
//
// #1096: the background is an explicit OPAQUE token, never `background:inherit`
// (which resolves to `transparent` when the ancestor has no explicit
// background, letting page content scroll visibly through the bar). The
// background is a CSS custom property (--filterbar-sticky-bg) so consumers can
// override it.
//
// #2675: dark-mode background is declared via BOTH @media(prefers-color-scheme:dark)
// AND [data-theme="dark"] so that the sticky bar stays opaque and surface-
// appropriate regardless of whether dark mode is driven by OS preference or by
// the studio scaffold's [data-theme="dark"] attribute on <html>. A light-OS user
// who picks dark in the studio gets [data-theme=dark] (dark page) AND a dark
// sticky bar; the media-query-only approach produced a mismatched light bar.
const StickyScopedCSS = "<style>" +
	".filterbar-sticky{position:sticky;top:0;z-index:10;" +
	"background:var(--filterbar-sticky-bg,#fafafa);}" +
	"@media(prefers-color-scheme:dark){" +
	".filterbar-sticky{background:var(--filterbar-sticky-bg,#18181b);}" +
	"}" +
	"[data-theme=\"dark\"] .filterbar-sticky{background:var(--filterbar-sticky-bg,#18181b);}" +
	"@media(max-width:" + view.MobileCollapseMaxWidth + "){" +
	".filterbar-sticky{position:static;}" +
	"}" +
	"</style>"

// safeHref returns href unchanged when its scheme is safe or unknown, and
// returns [urlsafe.Placeholder] ("#") when the scheme is known-dangerous (or
// when the input contains an ASCII control character — issue #1793 hardening).
// Delegates to [urlsafe.SanitizeHref] — the single hardened sanitiser for
// all view builder packages.
func safeHref(href string) string {
	return urlsafe.SanitizeHref(href)
}

// safeAttrName reports whether name is safe to emit verbatim into HTML
// attribute-name position. Mirrors safeAttrName in view/htmltmpl
// (issue #1082): a name carrying an attribute-name-breakout byte (ASCII
// whitespace, quote, `=`, `>`, `<`, `/`, `&`, control) — or an empty name —
// is rejected, so a hostile Attrs map key cannot break out into a live
// event handler. Legitimate directive names (`@click`, `hx-get`, `data-*`)
// are unaffected.
//
// Additionally, attribute names matching the HTML intrinsic event-handler
// pattern (on[a-zA-Z]+, e.g. onclick, onerror, onload) are rejected
// (issue #2971). See isEventHandlerAttrName.
//
// The hx-on family (hx-on:*, hx-on::*, hx-on-*, and their data- prefixed
// variants data-hx-on:*, data-hx-on-*) is also blocked (issue #3197).
// htmx evaluates hx-on attribute values as JavaScript — they are an XSS
// sink in caller-controlled Attrs. See isHTMXOnAttrName.
//
// The value-dangerous names srcdoc and formaction are blocked (issue #3245,
// mirroring htmltmpl issue #3095): see isDangerousAttrName. hx-vars /
// data-hx-vars is blocked because htmx evaluates its entire value as
// JavaScript with no "js:" gate (issue #3226): see isHTMXVarsAttrName.
func safeAttrName(name string) bool {
	if name == "" {
		return false
	}
	// #2971: block intrinsic event-handler attribute names (on[a-zA-Z]+).
	if isEventHandlerAttrName(name) {
		return false
	}
	// #3245: block attribute names dangerous regardless of value (srcdoc,
	// formaction) — mirrors htmltmpl.safeAttrName (issue #3095).
	if isDangerousAttrName(name) {
		return false
	}
	// #3197: block the hx-on family — htmx evaluates these values as JS.
	if isHTMXOnAttrName(name) {
		return false
	}
	// #3226: block hx-vars / data-hx-vars — htmx evaluates its ENTIRE value
	// as a JavaScript expression with no "js:" gate, so no caller value is
	// safe and there is no framework-controlled typed path.
	if isHTMXVarsAttrName(name) {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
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

// isDangerousAttrName reports whether name must be blocked in the dynamic
// Attrs path regardless of its value (issue #3245). Mirrors
// isDangerousAttrName in view/htmltmpl/href_safety.go (issue #3095).
// The check is case-insensitive (HTML attribute names are case-insensitive).
//
// Blocked:
//
//   - srcdoc     — raw-HTML injection sink for <iframe> elements.
//   - formaction — per-button/submit form-action override; a javascript:
//     value would bypass the FilterBarOpts.Action safeHref guard.
//
// On the <form> element FilterBar renders, formaction/srcdoc are inert in
// browsers (formaction is honoured only on submit buttons/inputs, srcdoc only
// on <iframe>), but the name-validation drift from the hardened sibling is
// closed for defence-in-depth and cross-renderer consistency.
func isDangerousAttrName(name string) bool {
	lower := strings.ToLower(name)
	switch lower {
	case "srcdoc", "formaction":
		return true
	}
	return false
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
// writeExtraAttrs value-sanitises it through sanitiseHTMXJSValSinkValue rather
// than blocking it by name (a non-"js:" JSON config value is safe). Mirrors
// isHTMXRequestAttrName in view/htmltmpl/href_safety.go (issue #3226).
func isHTMXRequestAttrName(name string) bool {
	lower := strings.ToLower(name)
	s := strings.TrimPrefix(lower, "data-")
	return s == "hx-request"
}

// safeSrcset sanitises a srcset attribute value — a comma-separated list of
// image candidate descriptors ("<url> <descriptor>, …") — by routing each
// candidate's URL through safeHref so a javascript:/data:/vbscript: candidate
// is neutralised to "#" (issue #3247). Mirrors safeSrcset in
// view/htmltmpl/href_safety.go: it always tokenises and validates every
// candidate (no substring fast-path) because a control-char-obfuscated scheme
// defeats a literal-scheme scan but is still rejected by safeHref (#2949).
func safeSrcset(srcset string) string {
	if srcset == "" {
		return srcset
	}
	candidates := strings.Split(srcset, ",")
	for i, candidate := range candidates {
		trimmed := strings.TrimSpace(candidate)
		spaceIdx := strings.IndexByte(trimmed, ' ')
		var rawURL, descriptor string
		if spaceIdx < 0 {
			rawURL = trimmed
			descriptor = ""
		} else {
			rawURL = trimmed[:spaceIdx]
			descriptor = trimmed[spaceIdx:]
		}
		safe := safeHref(rawURL)
		if descriptor != "" {
			candidates[i] = safe + descriptor
		} else {
			candidates[i] = safe
		}
	}
	return strings.Join(candidates, ",")
}

// attr returns the ` key="value"` fragment with an HTML-escaped value.
// Mirrors the writeAttr helper in htmltmpl/renderer.go.
func attr(key, value string) string {
	return fmt.Sprintf(` %s="%s"`, key, template.HTMLEscapeString(value))
}

// esc HTML-escapes s for element-text / attribute-value context.
func esc(s string) string {
	return template.HTMLEscapeString(s)
}

// FilterField is one input on a FilterBar.
//
// [Type] reuses [view.FieldType] constants. See the package-level doc for the
// supported set and their inline rendering shapes.
//
// [Value] is the current selected/typed value, populated by the handler from
// the URL query string to keep the form "sticky" across submissions. For a
// [view.FieldSelect] with [Multiple] true, use [Values] (a slice) instead of
// Value to restore all the selected options — a browser multi-select submits
// repeated query params (name=a&name=b&name=c) so a single string cannot
// represent more than one selection (#2663).
//
// [Values] is the multi-value companion to Value for multi-select fields
// (Multiple: true on FieldSelect). Populate it from the repeated URL query
// params (r.URL.Query()[name]) so all pre-selected options are marked on
// re-render. When Values is non-empty it takes precedence over Value for
// option matching. Values has no effect on non-Multiple fields.
//
// [Multiple], when true, emits `multiple` on a [view.FieldSelect] input.
// Ignored on all other field types.
//
// [Min], [Max], [Step] set the bounds/step for [view.FieldRange] (and are
// honored by [view.FieldNumber] when provided). Each is emitted as a string
// attribute when non-empty.
type FilterField struct {
	// Name is the form-field name; becomes the URL query-string key on submit.
	Name string
	// Label is the human-readable field label emitted as aria-label (or as the
	// <legend> text for FieldRadio). Required for screen-reader accessibility.
	Label string
	// Type selects the input shape. See the package doc for the supported set.
	Type view.FieldType
	// Options is the list of <option> entries for FieldSelect and FieldRadio.
	Options []view.SelectOption
	// Value is the pre-selected/pre-typed value, sourced from the URL query
	// string so the form stays sticky after submission. For a Multiple FieldSelect
	// use Values ([]string) to preserve all selected values across re-renders.
	Value string
	// Values holds pre-selected values for a Multiple FieldSelect (issue #2663).
	// Populate from r.URL.Query()[ff.Name] so every selected option is marked
	// `selected` on re-render. When non-empty, Values takes precedence over Value
	// for option matching on Multiple selects. Ignored on non-Multiple fields.
	Values []string
	// Placeholder is the visible hint text emitted on text/search/date/number
	// inputs and as the placeholder <option> on FieldSelect (default "All").
	Placeholder string
	// Multiple, when true, emits the `multiple` attribute on FieldSelect inputs,
	// enabling multi-value selection. No-op on other field types.
	Multiple bool
	// Min, Max, Step bound the range/number input. Each is emitted as a string
	// attribute when non-empty.
	Min  string
	Max  string
	Step string
}

// FilterBarOpts configures the content and behavior of a FilterBar.
//
// [Action] is the form's `action` attribute — typically the current list-page
// URL path so submission re-loads the same page with the new filter values as
// query params. Empty Action omits the attribute (browser posts to current URL).
// Action is sanitised through the protocol allow-list (issue #1086): a
// javascript: action is neutralised to "#" so it cannot execute JS on submit.
//
// [Class] is appended to the default class set
// (`filter-bar filterbar flex flex-wrap items-center gap-3 p-4 rounded-lg bg-zinc-50 dark:bg-zinc-800 border border-zinc-200 dark:border-zinc-700`).
// Use Class to override spacing, layout direction, or background.
//
// [Submit] is the visible label of the submit button. Defaults to "Filter"
// when empty.
//
// [AriaLabel] and [AriaLabelledBy] give the underlying <form method="get">
// an accessible name so it becomes a "form" landmark (WCAG 1.3.1 / ARIA APG).
// AriaLabel emits aria-label="...". AriaLabelledBy emits aria-labelledby="..."
// (an id-reference to a visible heading). AriaLabel takes precedence when both
// are set. Both empty → unlabelled form (backward compatible).
//
// [Attrs] is the arbitrary-attribute escape hatch on the <form> element — use
// it for hx-get / hx-trigger / hx-target for live-filter, Alpine x-data, etc.
// Keys are validated by [safeAttrName] (issue #1082).
//
// [Behavior] is the transport-level interactivity for the filter form. Use
// [view.HTMXBehavior]{Get: "/list", Target: "#results", Trigger: "change"}
// to make the filter live. Leave nil (or [view.PlainHTMLBehavior]{}) for the
// default submit-button flow.
//
// [Sticky], when true, self-emits an inline scoped <style> block as the first
// child of the form making the FilterBar sticky at the top of its scroll
// container. See [StickyScopedCSS] and the package doc for the full CSS contract.
type FilterBarOpts struct {
	// Action is the form's action attribute (URL). Empty omits the attribute.
	Action string
	// Fields is the ordered list of filter inputs.
	Fields []FilterField
	// Class is appended to the default Tier-2 class chain.
	Class string
	// Submit is the visible label of the submit button ("Filter" when empty).
	Submit string
	// Clear is the visible label of the filter-reset link ("Clear" when
	// empty). The link itself needs no opt-in: whenever Action is non-empty
	// AND at least one field carries an active value (Value/Values populated
	// from the current URL), FilterBar renders a plain
	// `<a href="<Action>" class="… filterbar-clear">` after the submit button
	// — a no-JS-friendly way back to the unfiltered list (without it an
	// applied filter has no reset short of hand-editing the URL). With no
	// active value — or no Action to link to — nothing is emitted, so
	// unfiltered renders are byte-identical to before.
	Clear string
	// AriaLabel gives the form an accessible name via aria-label="...".
	// AriaLabel wins over AriaLabelledBy when both are set.
	AriaLabel string
	// AriaLabelledBy gives the form an accessible name via aria-labelledby="..."
	// (an id-reference to a visible heading element).
	AriaLabelledBy string
	// Attrs is the arbitrary-attribute escape hatch on the <form> element.
	Attrs map[string]string
	// Behavior is the transport-level interactivity (htmx / plain HTML).
	Behavior view.Behavior
	// Sticky, when true, self-emits a scoped inline <style> block making the
	// FilterBar sticky at the top of its scroll container with a mobile-unstick
	// guard (≤[view.MobileCollapseMaxWidth] → position:static).
	Sticky bool
}

// FilterBarCtx is the context-aware variant of [FilterBar]. It behaves
// identically to FilterBar except that the two hard-coded default strings are
// resolved through the request locale so projects that wire a translator (via
// [i18n.SetTranslator]) get localised UI text without a hand-edit:
//
//   - The submit-button default is looked up as "filterbar.submit", falling
//     back to the English literal "Filter".
//   - The clear-link default (filter reset) is looked up as
//     "filterbar.clear", falling back to the English literal "Clear".
//   - The FieldSelect placeholder default is looked up as
//     "filterbar.placeholder.all", falling back to the English literal "All".
//
// # English-literal fallback
//
// The lookups go through tcDefault, not a bare [i18n.TC]. When the translator
// leaves the key unresolved — the default identity translator returns the key
// verbatim, and a wired catalog returns "" or echoes the key for a missing
// entry — the English literal ("Filter" / "All") is rendered instead of the raw
// key. This is what makes a freshly-scaffolded app (no catalog wired) show
// "Filter" / "All" rather than the literal "filterbar.submit" /
// "filterbar.placeholder.all" in its UI (the raw-key output looks broken). It mirrors the tc(ctx, key, fallback) helper the
// generated htmx handler/views already use for the same raw-key-passthrough
// guard (#2695 / #1864).
//
// A catalog that DOES resolve the key wins: its translation differs from the
// key, so it is used. An explicit non-empty opts.Submit / Placeholder always
// wins — the lookup only fires for the zero-value cases, so existing callers
// that supply explicit values are unaffected.
//
// A nil ctx is treated as [context.Background] and is safe: with no translator
// wired it yields the English fallbacks "Filter" / "All". Projects that have
// not wired a catalog yet can call FilterBarCtx and get a correct-looking,
// English UI out of the box.
//
// The generated views template uses FilterBarCtx (passing r.Context()) so the
// submit label and "All" placeholder are automatically localised for every
// request locale set by the middleware.LocaleResolver (issue #1918).
func FilterBarCtx(ctx context.Context, opts FilterBarOpts) view.Node {
	if opts.Submit == "" {
		opts.Submit = tcDefault(ctx, "filterbar.submit", "Filter")
	}
	// The filter-reset link's label rides the same i18n convention:
	// "filterbar.clear" with the English literal "Clear" as the
	// raw-key-passthrough fallback. Only the LABEL is resolved here — whether
	// the link renders at all stays [FilterBar]'s active-filter + Action rule.
	if opts.Clear == "" {
		opts.Clear = tcDefault(ctx, "filterbar.clear", "Clear")
	}
	// Walk fields: for FieldSelect without an explicit placeholder, substitute
	// the i18n-resolved "All" default (English-literal fallback) so the
	// placeholder option is localised where a catalog is wired and readable
	// where one is not.
	for idx := range opts.Fields {
		f := &opts.Fields[idx]
		if f.Type == view.FieldSelect && !f.Multiple && f.Placeholder == "" {
			f.Placeholder = tcDefault(ctx, "filterbar.placeholder.all", "All")
		}
	}
	return FilterBar(opts)
}

// tcDefault resolves an i18n key for the request locale carried by ctx,
// falling back to the English default string when the translator leaves the
// key unresolved. It delegates to [i18n.TCF] — the raw-key-passthrough guard
// promoted into i18n as the single shared implementation of the
// pattern this helper (and the generated auth/htmx tc(ctx, key, fallback))
// pioneered: an unwired identity translator or a catalog-missing entry
// renders the readable English default ("Filter" / "All"), never the raw key.
// Output-identical to the pre-delegation body; kept as a named wrapper so
// call sites stay short.
func tcDefault(ctx context.Context, key, fallback string) string {
	return i18n.TCF(ctx, key, fallback)
}

// FilterBar returns a [view.Node] representing a filter-bar form strip.
// The returned node is a [view.RawHTML] whose HTML is byte-identical to the
// output the historical view.FilterBar IR renderer produced.
//
// The form is `<form method="get">` so the resulting URL is bookmarkable /
// shareable — the load-bearing list-page UX. Each field carries `name="..."`
// so the browser composes the URL query string on submit.
//
// # Security
//
// [FilterBarOpts.Action] is routed through the protocol allow-list (a
// javascript: action is neutralised to "#"). [FilterBarOpts.Attrs] keys are
// validated; a key carrying an attribute-name-breakout byte is dropped. Every
// attribute value is HTML-escaped.
func FilterBar(opts FilterBarOpts) view.Node {
	// Semantic-class vocabulary (issue #1478): the `filter-bar` hook LEADS
	// so the no-build studio scaffold styles the bar by a stable selector;
	// the legacy `filterbar` hook is retained for back-compat with any
	// pre-#1478 consumer CSS, and the Tier-2 Tailwind default + caller Class
	// follow so the chrome scaffold renders unchanged. When Sticky is set,
	// `filterbar-sticky` is appended for the scoped CSS selector.
	baseClass := "filter-bar filterbar " + defaultFilterBarClass
	if opts.Sticky {
		baseClass += " filterbar-sticky"
	}
	class := viewhelpers.TailwindMergeClass(baseClass, opts.Class)

	var b strings.Builder
	b.WriteString("<form")
	b.WriteString(attr("method", "get"))
	if opts.Action != "" {
		// #1086: a javascript: form action executes JS on submit. Route
		// through the same protocol allow-list as Link.Href / Image.Src.
		b.WriteString(attr("action", safeHref(opts.Action)))
	}
	b.WriteString(attr("class", class))
	// Accessible name for the filter form landmark (WCAG 1.3.1 / ARIA APG).
	// AriaLabel wins over AriaLabelledBy when both are set.
	if opts.AriaLabel != "" {
		b.WriteString(attr("aria-label", opts.AriaLabel))
	} else if opts.AriaLabelledBy != "" {
		b.WriteString(attr("aria-labelledby", opts.AriaLabelledBy))
	}
	// Behavior wires HTMX live-filter attributes on the <form> element.
	writeBehavior(&b, opts.Behavior)
	// Attrs is the arbitrary-attribute escape hatch, emitted in alphabetical
	// key order after all standard attributes.
	writeExtraAttrs(&b, opts.Attrs)
	b.WriteString(">")
	// Self-emit the scoped sticky CSS as the first child when requested,
	// following the bentogrid / stickyscroll precedent.
	if opts.Sticky {
		b.WriteString(StickyScopedCSS)
	}
	for _, ff := range opts.Fields {
		writeFilterField(&b, ff)
	}
	submitLabel := opts.Submit
	if submitLabel == "" {
		submitLabel = "Filter"
	}
	fmt.Fprintf(&b, `<button type="submit" class="%s filterbar-submit">%s</button>`,
		defaultFilterBarSubmitClass, esc(submitLabel))
	// Filter reset: while a filter is active (a field carries a sticky
	// Value/Values from the current URL) and there is a base path to return
	// to, render a plain Clear link back to the unfiltered list. A plain <a>
	// keeps it no-JS friendly; Action rides the same safeHref allow-list as
	// the form action. Nothing is emitted otherwise, keeping unfiltered
	// renders byte-identical.
	if opts.Action != "" && filterActive(opts.Fields) {
		clearLabel := opts.Clear
		if clearLabel == "" {
			clearLabel = "Clear"
		}
		b.WriteString("<a")
		b.WriteString(attr("href", safeHref(opts.Action)))
		b.WriteString(attr("class", defaultFilterBarClearClass+" filterbar-clear"))
		b.WriteString(">")
		b.WriteString(esc(clearLabel))
		b.WriteString("</a>")
	}
	b.WriteString("</form>")

	return view.RawHTML{HTML: b.String()}
}

// filterActive reports whether any field carries an active (sticky) value —
// the handler populates Value/Values from the current URL's query string, so
// a non-empty entry means a filter is applied and the Clear link has work to
// do. An all-empty field set is the unfiltered baseline: no link.
func filterActive(fields []FilterField) bool {
	for _, ff := range fields {
		if ff.Value != "" || len(ff.Values) > 0 {
			return true
		}
	}
	return false
}

// writeFilterField emits one inline filter input. Dispatch is on
// FilterField.Type; out-of-scope FieldType values fall back to a plain text
// input. The visible label becomes the input's aria-label so screen readers
// can name the control without the visual <label> stack.
func writeFilterField(b *strings.Builder, ff FilterField) {
	switch ff.Type {
	case view.FieldSelect:
		b.WriteString("<select")
		b.WriteString(attr("name", ff.Name))
		if ff.Label != "" {
			b.WriteString(attr("aria-label", ff.Label))
		}
		if ff.Multiple {
			b.WriteString(" multiple")
		}
		// `pr-9` reserves room for the chevron painted by the global
		// `select { ... }` CSS rule.
		b.WriteString(attr("class", defaultFilterBarInputClass+" pr-9 filterbar-select"))
		b.WriteString(">")
		// Always emit a placeholder option so the empty state is explicit;
		// skip it for Multiple (multi-select has no meaningful "all" option).
		if !ff.Multiple {
			placeholder := ff.Placeholder
			if placeholder == "" {
				placeholder = "All"
			}
			fmt.Fprintf(b, `<option value="">%s</option>`, esc(placeholder))
		}
		// #2663: for Multiple selects, prefer the Values slice (populated
		// from repeated URL params: r.URL.Query()[name]) so all pre-selected
		// options are marked on re-render. Fall back to a single-element
		// slice from Value when Values is empty (backward-compat). For
		// non-Multiple selects, always use only Value to preserve single-
		// select semantics regardless of what Values contains.
		var selectedValues []string
		if ff.Multiple {
			selectedValues = ff.Values
			if len(selectedValues) == 0 && ff.Value != "" {
				selectedValues = []string{ff.Value}
			}
		} else if ff.Value != "" {
			selectedValues = []string{ff.Value}
		}
		writeSelectOptions(b, ff.Options, selectedValues)
		b.WriteString("</select>")
		return

	case view.FieldDate, view.FieldNumber:
		b.WriteString("<input")
		b.WriteString(attr("type", string(ff.Type)))
		b.WriteString(attr("name", ff.Name))
		if ff.Value != "" {
			b.WriteString(attr("value", ff.Value))
		}
		if ff.Placeholder != "" {
			b.WriteString(attr("placeholder", ff.Placeholder))
		}
		if ff.Label != "" {
			b.WriteString(attr("aria-label", ff.Label))
		}
		if ff.Min != "" {
			b.WriteString(attr("min", ff.Min))
		}
		if ff.Max != "" {
			b.WriteString(attr("max", ff.Max))
		}
		if ff.Step != "" {
			b.WriteString(attr("step", ff.Step))
		}
		b.WriteString(attr("class", defaultFilterBarInputClass+" filterbar-input"))
		b.WriteString(">")
		return

	case view.FieldRange:
		// Range slider: <input type="range" name="..." value="..."
		//   [min] [max] [step] aria-label="..." class="filterbar-range">
		b.WriteString("<input")
		b.WriteString(` type="range"`)
		b.WriteString(attr("name", ff.Name))
		if ff.Value != "" {
			b.WriteString(attr("value", ff.Value))
		}
		if ff.Min != "" {
			b.WriteString(attr("min", ff.Min))
		}
		if ff.Max != "" {
			b.WriteString(attr("max", ff.Max))
		}
		if ff.Step != "" {
			b.WriteString(attr("step", ff.Step))
		}
		if ff.Label != "" {
			b.WriteString(attr("aria-label", ff.Label))
		}
		b.WriteString(attr("class", "filterbar-range"))
		b.WriteString(">")
		return

	case view.FieldRadio:
		// Radio group: a <fieldset> wrapping one <label><input type="radio"></label>
		// per option. The legend is visually hidden (sr-only) but present for
		// screen readers.
		b.WriteString(`<fieldset class="filterbar-radio-group inline-flex flex-wrap gap-2">`)
		if ff.Label != "" {
			fmt.Fprintf(b, `<legend class="sr-only">%s</legend>`, esc(ff.Label))
		}
		for _, opt := range ff.Options {
			checked := ""
			if opt.Value == ff.Value {
				checked = " checked"
			}
			fmt.Fprintf(b,
				`<label class="filterbar-radio-item inline-flex items-center gap-1 cursor-pointer text-sm"><input type="radio" name="%s" value="%s"%s class="filterbar-radio-input"> %s</label>`,
				esc(ff.Name), esc(opt.Value), checked, esc(opt.Label),
			)
		}
		b.WriteString("</fieldset>")
		return

	case view.FieldCheckbox:
		// Bool filter: a label+checkbox pair. The checkbox submits value="true"
		// when checked; absent (unchecked) means false.
		b.WriteString(`<label class="filterbar-bool flex items-center gap-2 cursor-pointer">`)
		b.WriteString("<input")
		b.WriteString(` type="checkbox"`)
		b.WriteString(attr("name", ff.Name))
		b.WriteString(` value="true"`)
		// Mark checked when the current filter value equals "true".
		if ff.Value == "true" {
			b.WriteString(" checked")
		}
		b.WriteString(` class="filterbar-bool-input">`)
		label := ff.Label
		if label == "" {
			label = ff.Name
		}
		// dark:text-zinc-300 (#4964): the span's own ink overrides the
		// fence's .filterbar-bool dark ink, so it carries the dark partner
		// itself (zinc-700 on the dark bar is 1.5:1).
		fmt.Fprintf(b, `<span class="text-sm text-zinc-700 dark:text-zinc-300">%s</span>`, esc(label))
		b.WriteString("</label>")
		return
	}

	// Default text-shaped path (FieldText, FieldSearch, and any out-of-scope Type).
	inputType := "text"
	if ff.Type == view.FieldSearch {
		inputType = "search"
	}
	fmt.Fprintf(b, `<input type="%s"`, inputType)
	b.WriteString(attr("name", ff.Name))
	if ff.Value != "" {
		b.WriteString(attr("value", ff.Value))
	}
	if ff.Placeholder != "" {
		b.WriteString(attr("placeholder", ff.Placeholder))
	}
	if ff.Label != "" {
		b.WriteString(attr("aria-label", ff.Label))
	}
	b.WriteString(attr("class", defaultFilterBarInputClass+" filterbar-input"))
	b.WriteString(">")
}

// writeSelectOptions emits one <option> per entry, marking every option whose
// Value appears in selectedValues with the `selected` attribute. Accepts a
// []string so that multi-select (Multiple: true) fields can pre-select all
// chosen values — a single-value string representation loses selections #2663.
// For single-select callers, pass a one-element slice.
func writeSelectOptions(b *strings.Builder, opts []view.SelectOption, selectedValues []string) {
	// Build a fast O(1) lookup for the selected set.
	selectedSet := make(map[string]struct{}, len(selectedValues))
	for _, v := range selectedValues {
		selectedSet[v] = struct{}{}
	}
	for _, o := range opts {
		b.WriteString("<option")
		b.WriteString(attr("value", o.Value))
		if _, ok := selectedSet[o.Value]; ok {
			b.WriteString(" selected")
		}
		fmt.Fprintf(b, ">%s</option>", esc(o.Label))
	}
}

// order. Keys carrying an attribute-name-breakout byte — or a name-blocked
// sink (event handlers, hx-on:*, hx-vars, srcdoc, formaction) — are dropped via
// [safeAttrName] (issues #1082, #3245, #3226). Values are then sanitised by
// attribute class, mirroring writeExtraAttrs in htmltmpl/renderer.go:
//
//   - srcset                      → safeSrcset (per-candidate safeHref)  (#3247)
//   - URL-bearing (hx-get/href/…, → safeHref                        (#3244/#3298)
//     incl. hx-push-url/hx-replace-url)
//   - hx-vals / hx-headers        → sanitiseHTMXJSValSinkValue ("js:")   (#3221)
//   - hx-request                  → sanitiseHTMXJSValSinkValue ("js:")   (#3226)
//   - hx-trigger                  → sanitiseHTMXTriggerValue ("[expr]")  (#3221)
//
// Mirrors writeExtraAttrs in htmltmpl/renderer.go.
func writeExtraAttrs(b *strings.Builder, attrs map[string]string) {
	if len(attrs) == 0 {
		return
	}
	keys := make([]string, 0, len(attrs))
	for k := range attrs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !safeAttrName(k) {
			continue
		}
		val := attrs[k]
		lower := strings.ToLower(k)
		if lower == "srcset" {
			// #3247: srcset is a comma-separated candidate list, not a single
			// URL — route each candidate's URL through safeHref via safeSrcset.
			val = safeSrcset(val)
		} else if isURLBearingAttrName(k) {
			// #3244 / #2836 / #3095 / #3298: URL-bearing attrs (hx-get/hx-post/
			// href/src/action/…/hx-push-url/hx-replace-url) must have their value
			// scheme-checked so a javascript: value on the <form> live-filter
			// wire point is neutralised to "#".
			val = safeHref(val)
		} else if isHTMXJSValSinkAttrName(k) {
			// #3221: hx-vals / hx-headers with a "js:" prefix are evaluated
			// as JavaScript by htmx — neutralise to a safe empty object.
			val = sanitiseHTMXJSValSinkValue(val)
		} else if isHTMXRequestAttrName(k) {
			// #3226: hx-request with a "js:" prefix is evaluated as JavaScript
			// (request-config object). Same "js:" convention as hx-vals; a
			// plain JSON config value passes through unchanged.
			val = sanitiseHTMXJSValSinkValue(val)
		} else if isHTMXTriggerAttrName(k) {
			// #3221: hx-trigger "[jsFilter]" expressions are evaluated as
			// JavaScript by htmx — strip the bracketed filter.
			val = sanitiseHTMXTriggerValue(val)
		}
		b.WriteString(attr(k, val))
	}
}

// isURLBearingAttrName reports whether name is an attribute whose value carries
// a URL and must therefore be routed through [safeHref] when it appears in a
// caller-supplied Attrs map (issues #2836 / #3095 / #3102 / #3298). The check
// is case-insensitive (HTML attribute names are case-insensitive).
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
// view/htmltmpl/href_safety.go.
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
// view/htmltmpl/href_safety.go.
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

// htmxAttrOrder mirrors the field order of [view.HTMXBehavior] so emitted
// hx-* attributes are byte-stable. Boost is handled separately (it is a bool).
var htmxAttrOrder = []string{
	"hx-get", "hx-post", "hx-put", "hx-delete", "hx-target", "hx-swap",
	"hx-trigger", "hx-push-url", "hx-confirm", "hx-vals", "hx-indicator",
	"hx-encoding", "hx-sync", "hx-disinherit",
}

// writeBehavior emits transport-attribute markup for the supplied Behavior.
// Nil and PlainHTMLBehavior produce no output; HTMXBehavior emits hx-*
// attributes in the same stable order as writeHTMXAttrs in htmltmpl/renderer.go.
// An unknown Behavior implementation is silently skipped — the sealed-interface
// contract makes that arm unreachable from outside the view package.
//
// Security parity with htmltmpl.writeHTMXAttrs (so a given HTMXBehavior renders
// byte-identically on both surfaces):
//
//   - #3246: URL-bearing fields (Get/Post/Put/Delete/PushURL) route through
//     safeHref so a javascript: value on the <form> live-filter sink is
//     neutralised to "#".
//   - #3251: the typed JS-eval sinks Vals ("js:"/"javascript:") and Trigger
//     ("[jsExpr]" filter) route through the same sanitisers the Attrs-map path
//     uses, so the typed field cannot bypass them.
//   - #3302: the typed On map — the only sanctioned hx-on route — is emitted as
//     sorted hx-on:<event> pairs (previously dropped silently).
func writeBehavior(b *strings.Builder, behavior view.Behavior) {
	hx, ok := behavior.(view.HTMXBehavior)
	if !ok || hx.IsZero() {
		return
	}
	values := []string{
		safeHref(hx.Get), safeHref(hx.Post), safeHref(hx.Put), safeHref(hx.Delete),
		hx.Target, hx.Swap,
		sanitiseHTMXTriggerValue(hx.Trigger), safeHref(hx.PushURL),
		hx.Confirm, sanitiseHTMXJSValSinkValue(hx.Vals), hx.Indicator,
		hx.Encoding, hx.Sync, hx.Disinherit,
	}
	for i, name := range htmxAttrOrder {
		if values[i] == "" {
			continue
		}
		b.WriteString(attr(name, values[i]))
	}
	if hx.Boost {
		b.WriteString(attr("hx-boost", "true"))
	}
	// #3302: emit hx-on:<event> for each typed On entry (sorted for byte-stable
	// output), mirroring writeHTMXAttrs. Attrs-map hx-on:* is name-blocked
	// (#3197); the typed On map is the only supported hx-on path, and it was
	// previously dropped here entirely. Values are author-controlled per the
	// HTMXBehavior.On godoc security contract.
	if len(hx.On) > 0 {
		onKeys := make([]string, 0, len(hx.On))
		for k := range hx.On {
			onKeys = append(onKeys, k)
		}
		sort.Strings(onKeys)
		for _, k := range onKeys {
			b.WriteString(attr("hx-on:"+k, hx.On[k]))
		}
	}
}
