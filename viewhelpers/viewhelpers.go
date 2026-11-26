// Package viewhelpers provides a default html/template FuncMap
// preconfigured with the helpers Hexago projects most commonly
// register: string predicates (hasPrefix, hasSuffix) plus the money
// formatters from money. It also exposes TailwindMergeClass,
// the deterministic Tailwind class-string composer the view-IR
// renderer uses to layer (renderer default) + (chrome-kit theme
// override) + (consumer `.Class` field) into a single deduped class
// attribute. [TailwindMergeClass] documents the conflict-resolution
// rules.
//
// Why a runtime package: stdlib html/template deliberately omits
// string ops like hasPrefix so consumers register them per-package.
// Every Hexago project that uses html/template (production commerce
// sites each independently re-registered hasPrefix + formatIDR +
// formatUSD) ends up duplicating the same FuncMap literal. Pulling
// it into viewhelpers lets consumers wire it as one line:
//
//	template.New(page).Funcs(viewhelpers.DefaultFuncMap()).ParseFS(fs, ...)
//
// instead of N lines of FuncMap literal.
//
// Hexagonal-architecture note: this is a substrate primitive
// (utility, not abstraction). Domain code never imports it (the
// view layer is by definition outside the hexagon). Inbound
// adapters that render html/template are the natural callers.
//
// Backwards-compatibility: zero. The DefaultFuncMap returns a fresh
// map on each call, so consumers can extend it with project-specific
// helpers via the standard map-literal merge pattern:
//
//	funcs := viewhelpers.DefaultFuncMap()
//	funcs["myCustomHelper"] = myFunc
//	template.New(page).Funcs(funcs).ParseFS(fs, ...)
package viewhelpers

import (
	"html/template"
	"strings"

	"github.com/inxpired/hexago-runtime/money"
)

// DefaultFuncMap returns a fresh template.FuncMap registering the
// helpers that every Hexago html/template-using project benefits
// from. Today's set:
//
//   - hasPrefix(s, prefix) bool — strings.HasPrefix
//   - hasSuffix(s, suffix) bool — strings.HasSuffix
//   - formatIDR(int64) string — money.FormatIDR
//   - formatUSD(int64 cents) string — money.FormatUSDCents
//   - formatMoney(int64, money.Currency) string — money.FormatTotal
//
// Each call returns a new map so consumers can mutate without
// affecting other consumers. Add new helpers as substrate-clean
// primitives surface — keep the set small and domain-neutral.
func DefaultFuncMap() template.FuncMap {
	return template.FuncMap{
		"hasPrefix":   strings.HasPrefix,
		"hasSuffix":   strings.HasSuffix,
		"formatIDR":   money.FormatIDR,
		"formatUSD":   money.FormatUSDCents,
		"formatMoney": money.FormatTotal,
	}
}

// TailwindMergeClass merges multiple Tailwind class strings into a
// single string with deterministic conflict resolution: when two
// utilities target the same Tailwind property group (e.g., `p-4`
// and `p-6` both set padding), the LATER class wins. Multiple
// non-conflicting classes coexist. Empty strings and pure-whitespace
// inputs are skipped.
//
// Example:
//
//	TailwindMergeClass("p-4 bg-blue-500", "p-6", "bg-emerald-600")
//	  → "p-6 bg-emerald-600"
//
// This is the composition primitive the renderer uses to layer
// (renderer default) + (chrome-kit theme override) + (consumer
// `.Class` field) without producing duplicate utilities.
//
// # Variant-aware merging
//
// Variant prefixes (responsive: `sm:`, `md:`, `lg:`, `xl:`, `2xl:`;
// state: `hover:`, `focus:`, `active:`, `disabled:`, `dark:`;
// arbitrary stacks of these joined by `:`) form part of the group
// key. So `hover:p-4` and `p-4` are independent groups (both keep
// their values), while `hover:p-4` and `hover:p-6` are the same
// group (the second wins).
//
// `!` important-prefix and `-` negative-value prefix are also
// part of the group key — `-mt-2` and `mt-2` are different groups
// (one negates, one doesn't); `!p-4` and `p-4` are different
// groups (one is `!important`, one isn't). This mirrors how the
// browser would resolve them.
//
// # Ordering
//
// The output preserves the position of each conflict group's
// FIRST occurrence — only the VALUE is replaced by the last
// occurrence. Non-grouped classes (arbitrary values like
// `p-[7px]`, unrecognized utilities) pass through in input order.
// This produces a stable, diff-friendly output that doesn't churn
// when layers reorder.
//
// # Supported property groups
//
// The conflict map covers the utilities Hexago renderers emit by
// default: padding (p/px/py/pt/pr/pb/pl with shorthand interactions),
// margin (same shape), width/height (w/h/min-/max-), display
// (block/inline/flex/grid/hidden/…), background color (bg-<color>),
// background opacity (bg-opacity-*), text color (text-<color>),
// text opacity (text-opacity-*), text size (text-xs…text-9xl and
// text-[arbitrary length]; arbitrary colours — text-[#hex], the CSS colour
// functions rgb/rgba/hsl/hsla/hwb/lab/lch/oklab/oklch/color()/color-mix()
// and the text-[color:..] hint — group as text color, while a bare
// text-[var(--x)] or text-[keyword] stays text size), font weight
// (font-thin…font-black), border radius (rounded/-l/-r/-t/-b/-tl/…),
// border width (border, border-2, border-{t,r,b,l}-*), border color
// (border-<color>, plus a separate group per side: border-{t,r,b,l,x,y}-<color>;
// the all-sides colour clears the side colours), shadow size (shadow-lg…)
// and shadow colour (shadow-<color>[/n]) as separate groups, text overflow
// (text-ellipsis/clip) and text wrap (text-wrap/nowrap/balance/pretty) apart
// from text color, gradient direction (bg-gradient-to-*, bg-linear-*) as
// background-image, gradient stops (from-/via-/to-), flex direction + alignment
// (flex-row/col, items-*, justify-*), position
// (static/relative/absolute/fixed/sticky), gap (gap/-x/-y), and
// space-between (space-x-*, space-y-*).
//
// Background non-color utilities (bg-cover, bg-contain, bg-auto,
// bg-center, bg-top, bg-no-repeat, bg-fixed, bg-clip-*, bg-origin-*)
// are intentionally NOT in a conflict group and pass through
// unchanged alongside bg-color tokens — they target different CSS
// properties and must coexist.
//
// Out of scope for v1 (documented for callers; these pass through
// unchanged):
//
//   - Arbitrary-value class detection beyond simple pass-through:
//     `p-[7px]` is treated as a padding utility for grouping, but
//     no value parsing is done.
//   - CSS-variable utilities (`bg-[--my-var]`): passed through.
//   - Custom prefix configurations (`tw-` etc.): not supported.
//   - Tailwind plugins / non-core utilities: passed through as-is.
//
// When in doubt the function favors safety: unknown utilities pass
// through in order with no grouping, never lost. The conflict map
// is intentionally narrow to avoid false-positive merges.
func TailwindMergeClass(parts ...string) string {
	// Order of group keys as they first appear in the input.
	groupOrder := make([]string, 0, 16)
	// groupKey -> last-seen token in that group.
	groupVal := make(map[string]string, 16)
	// Positions in groupOrder for fast lookup.
	groupSeen := make(map[string]struct{}, 16)
	// Sentinel for non-grouped tokens: each gets a unique key so
	// they pass through individually preserving input order.
	var passthroughCounter int

	for _, p := range parts {
		for tok := range strings.FieldsSeq(p) {
			if tok == "" {
				continue
			}
			key := tailwindGroupKey(tok)
			if key == "" {
				// Non-grouped token: unique key so it passes through.
				passthroughCounter++
				k := "\x00pt:" + itoa(passthroughCounter)
				groupOrder = append(groupOrder, k)
				groupSeen[k] = struct{}{}
				groupVal[k] = tok
				continue
			}
			if _, seen := groupSeen[key]; !seen {
				groupOrder = append(groupOrder, key)
				groupSeen[key] = struct{}{}
			}
			groupVal[key] = tok

			// Shorthand-clears-longhand: a later `p-4` clears any
			// earlier `px-2` / `py-3` / `pt-1` etc. by removing
			// them from the output set.
			for _, longhand := range tailwindShorthandFamily(key) {
				if _, present := groupSeen[longhand]; present {
					delete(groupSeen, longhand)
					delete(groupVal, longhand)
					// Remove from groupOrder.
					for i, k := range groupOrder {
						if k == longhand {
							groupOrder = append(groupOrder[:i], groupOrder[i+1:]...)
							break
						}
					}
				}
			}
		}
	}

	out := make([]string, 0, len(groupOrder))
	for _, k := range groupOrder {
		out = append(out, groupVal[k])
	}
	return strings.Join(out, " ")
}

// tailwindGroupKey returns the conflict-group key for a Tailwind
// utility token, or the empty string if the token is not in a
// recognized conflict group (in which case it passes through
// unchanged in input order).
//
// The key encodes:
//
//  1. The variant prefix stack (e.g. `hover:md:`) — variants
//     partition conflict groups.
//  2. The negative-value prefix `-` — `-mt-2` is a different
//     group from `mt-2`.
//  3. The `!`-important prefix — `!p-4` is a different group
//     from `p-4`.
//  4. A symbolic group name for the base utility
//     (e.g. `padding-x`, `bg-color`, `text-size`).
//
// Two tokens conflict (one wins, one loses) IFF their keys match
// exactly. The conflict relation is intentionally NOT made
// transitive across shorthand/longhand — `p-4` and `px-2` share a
// shorthand-aware "padding family" relationship that's modeled
// inside the function by emitting BOTH an `padding-all` key and
// the longhand keys it implies, so a later `px-2` correctly
// replaces only the x-axis component of an earlier `p-4`. To keep
// the implementation simple and the function side-effect-free
// against the caller's mental model, the function emits the
// SAME key for `p-4` and any of `px-/py-/pt-/pr-/pb-/pl-` only when
// the later utility is a shorthand `p-*` (which DOES override the
// directional siblings). The opposite direction is handled in the
// merge loop by tracking the implied-keys map below.
//
// The simpler-and-correct model implemented here: every utility
// maps to exactly one group key. `p-4` lives in group
// `padding-shorthand`; `px-4` lives in `padding-x`. The merge
// loop, when it sees a `padding-shorthand` write, clears all
// `padding-{x,y,t,r,b,l}` groups; when it sees a longhand write,
// it does NOT clear `padding-shorthand`. This mirrors Tailwind's
// own behavior: `p-4 px-2` keeps both (px-2 wins on x-axis); but
// `px-2 p-4` keeps only `p-4` (the shorthand later overrides).
//
// Implementation note: the second behavior (longhand clears
// nothing) is handled by tailwindGroupKey directly; the first
// (shorthand clears longhand siblings) is implemented in the
// merge function by inspecting tailwindShorthandFamily.
func tailwindGroupKey(tok string) string {
	// Strip variant stack: split on `:` from the left until we
	// reach the final segment. e.g. `hover:md:p-4` → variant
	// `hover:md:`, base `p-4`.
	variant := ""
	base := tok
	if i := lastVariantColon(tok); i >= 0 {
		variant = tok[:i+1]
		base = tok[i+1:]
	}
	// Strip `!` important prefix.
	important := ""
	if strings.HasPrefix(base, "!") {
		important = "!"
		base = base[1:]
	}
	// Strip `-` negative prefix.
	negative := ""
	if strings.HasPrefix(base, "-") {
		negative = "-"
		base = base[1:]
	}

	group := tailwindBaseGroup(base)
	if group == "" {
		return ""
	}
	return variant + important + negative + group
}

// lastVariantColon returns the index of the last `:` outside square
// brackets (the variant separator), or -1. A `:` inside an arbitrary
// value such as text-[color:var(--ink)] is not a variant separator.
func lastVariantColon(tok string) int {
	depth, last := 0, -1
	for i := 0; i < len(tok); i++ {
		switch tok[i] {
		case '[':
			depth++
		case ']':
			if depth > 0 {
				depth--
			}
		case ':':
			if depth == 0 {
				last = i
			}
		}
	}
	return last
}

// arbitraryTextColorPrefixes are the text-[...] value shapes that set
// `color` rather than `font-size`: a hex literal, every CSS colour
// function Tailwind passes through as a colour (rgb/rgba, hsl/hsla, hwb,
// lab/lch, oklab/oklch, color(), color-mix()), and the explicit `color:`
// type hint.
var arbitraryTextColorPrefixes = []string{
	"text-[#",
	"text-[rgb(", "text-[rgba(",
	"text-[hsl(", "text-[hsla(",
	"text-[hwb(",
	"text-[lab(", "text-[lch(",
	"text-[oklab(", "text-[oklch(",
	"text-[color(", "text-[color-mix(",
	"text-[color:",
}

// isArbitraryTextColor reports whether base is an arbitrary-value text
// utility that sets a colour (#4975).
func isArbitraryTextColor(base string) bool {
	for _, p := range arbitraryTextColorPrefixes {
		if strings.HasPrefix(base, p) {
			return true
		}
	}
	return false
}

// tailwindBaseGroup classifies a Tailwind utility (after variant /
// `!` / negative prefixes have been stripped) into a conflict
// group name. Returns "" for unrecognized utilities, which pass
// through unchanged.
//
// The classifier is deliberately scoped to the utilities Hexago
// renderers emit by default; broaden it as new view-IR primitives
// surface that need merge-aware compositing.
func tailwindBaseGroup(base string) string {
	// Exact-match keywords first (display, position, flex/items/
	// justify shorthands without a value suffix).
	switch base {
	case "border-solid", "border-dashed", "border-dotted", "border-double", "border-hidden", "border-none":
		return "border-style"
	case "block", "inline-block", "inline", "flex", "inline-flex", "grid", "inline-grid", "table", "inline-table", "flow-root", "contents", "list-item", "hidden":
		return "display"
	case "static", "fixed", "absolute", "relative", "sticky":
		return "position"
	case "flex-row", "flex-row-reverse", "flex-col", "flex-col-reverse":
		return "flex-direction"
	case "flex-wrap", "flex-wrap-reverse", "flex-nowrap":
		return "flex-wrap"
	case "items-start", "items-end", "items-center", "items-baseline", "items-stretch":
		return "align-items"
	case "justify-start", "justify-end", "justify-center", "justify-between", "justify-around", "justify-evenly", "justify-normal", "justify-stretch":
		return "justify-content"
	case "rounded", "rounded-none", "rounded-sm", "rounded-md", "rounded-lg", "rounded-xl", "rounded-2xl", "rounded-3xl", "rounded-full":
		return "rounded"
	case "border", "border-0", "border-2", "border-4", "border-8":
		return "border-width"
	case "shadow", "shadow-sm", "shadow-md", "shadow-lg", "shadow-xl", "shadow-2xl", "shadow-2xs", "shadow-xs", "shadow-inner", "shadow-none":
		return "shadow"
	}

	// Font-weight: `font-thin` ... `font-black`.
	switch base {
	case "font-thin", "font-extralight", "font-light", "font-normal", "font-medium", "font-semibold", "font-bold", "font-extrabold", "font-black":
		return "font-weight"
	}

	// Text size: `text-xs` ... `text-9xl` and `text-base`.
	if isTextSize(base) {
		return "text-size"
	}

	// Prefix-based families.
	switch {
	// Padding shorthand vs sides.
	case base == "p" || strings.HasPrefix(base, "p-"):
		return "padding-all"
	case strings.HasPrefix(base, "px-"):
		return "padding-x"
	case strings.HasPrefix(base, "py-"):
		return "padding-y"
	case strings.HasPrefix(base, "pt-"):
		return "padding-t"
	case strings.HasPrefix(base, "pr-"):
		return "padding-r"
	case strings.HasPrefix(base, "pb-"):
		return "padding-b"
	case strings.HasPrefix(base, "pl-"):
		return "padding-l"
	// Margin.
	case base == "m" || strings.HasPrefix(base, "m-"):
		return "margin-all"
	case strings.HasPrefix(base, "mx-"):
		return "margin-x"
	case strings.HasPrefix(base, "my-"):
		return "margin-y"
	case strings.HasPrefix(base, "mt-"):
		return "margin-t"
	case strings.HasPrefix(base, "mr-"):
		return "margin-r"
	case strings.HasPrefix(base, "mb-"):
		return "margin-b"
	case strings.HasPrefix(base, "ml-"):
		return "margin-l"
	// Gap. Bare `gap` is the shorthand (same conflict group as `gap-2`,
	// `gap-4`, etc.) and must map to "gap-all" so the shorthand-clears-
	// longhand logic in TailwindMergeClass can remove earlier `gap-x-*`
	// and `gap-y-*` entries when a later `gap` or `gap-N` appears.
	// BUG FIX: bare `gap` was previously mapped to "gap-x" (closes #589).
	case strings.HasPrefix(base, "gap-x-"):
		return "gap-x"
	case strings.HasPrefix(base, "gap-y-"):
		return "gap-y"
	case base == "gap" || strings.HasPrefix(base, "gap-"):
		return "gap-all"
	// Space-between (sibling margin utility; Tailwind has no
	// shorthand `space-N`, so no shorthand-clears-longhand wiring).
	case strings.HasPrefix(base, "space-x-"):
		return "space-x"
	case strings.HasPrefix(base, "space-y-"):
		return "space-y"
	// Width / height / min / max.
	case base == "w" || strings.HasPrefix(base, "w-"):
		return "width"
	case base == "h" || strings.HasPrefix(base, "h-"):
		return "height"
	case strings.HasPrefix(base, "min-w-"):
		return "min-width"
	case strings.HasPrefix(base, "min-h-"):
		return "min-height"
	case strings.HasPrefix(base, "max-w-"):
		return "max-width"
	case strings.HasPrefix(base, "max-h-"):
		return "max-height"
	// Background-size / background-position / background-repeat /
	// background-attachment / background-origin / background-clip
	// utilities are NOT color utilities and must NOT conflict with
	// bg-color tokens. Enumerate the known non-color bg-* keywords
	// and return "" (passthrough) for them so they coexist freely
	// alongside bg-red-500 etc.
	// BUG FIX: all bg-* were previously in "bg-color" group (closes #593).
	case base == "bg-cover", base == "bg-contain", base == "bg-auto":
		return "" // background-size
	case base == "bg-center", base == "bg-top", base == "bg-bottom",
		base == "bg-left", base == "bg-right",
		base == "bg-left-top", base == "bg-left-bottom",
		base == "bg-right-top", base == "bg-right-bottom":
		return "" // background-position
	case base == "bg-repeat", base == "bg-no-repeat",
		base == "bg-repeat-x", base == "bg-repeat-y",
		base == "bg-repeat-round", base == "bg-repeat-space":
		return "" // background-repeat
	case base == "bg-fixed", base == "bg-local", base == "bg-scroll":
		return "" // background-attachment
	case base == "bg-origin-border", base == "bg-origin-padding", base == "bg-origin-content":
		return "" // background-origin
	case base == "bg-clip-border", base == "bg-clip-padding", base == "bg-clip-content", base == "bg-clip-text":
		return "" // background-clip
	case strings.HasPrefix(base, "bg-opacity-"):
		return "bg-opacity" // background-opacity (own group, not color)
	// Gradient direction/definition utilities set background-image, not
	// background-color (#5467): bg-gradient-to-r, bg-linear-45, bg-radial,
	// bg-conic, bg-none. Stops (from-/via-/to-) are their own groups.
	case strings.HasPrefix(base, "bg-gradient-to-"), strings.HasPrefix(base, "bg-linear-"),
		strings.HasPrefix(base, "bg-radial"), strings.HasPrefix(base, "bg-conic"),
		base == "bg-none":
		return "bg-image"
	case strings.HasPrefix(base, "from-"):
		return "gradient-from"
	case strings.HasPrefix(base, "via-"):
		return "gradient-via"
	case strings.HasPrefix(base, "to-"):
		return "gradient-to"
	// Arbitrary background IMAGE — bg-[url(..)] sets background-image, not
	// background-color, so it coexists with a bg colour and conflicts only
	// with another url() (#4975 review: once lastVariantColon stopped
	// splitting at the `:` of https://, bg-[url(https://..)] reached the
	// bg-color catch-all below and dropped the caller's colour).
	case strings.HasPrefix(base, "bg-[url("):
		return "bg-image"
	// Background color — `bg-<color>` tokens: color name, numeric scale
	// (bg-red-500), white/black keywords, arbitrary value (bg-[#fff]).
	// Everything else that remains after the non-color exclusions above.
	case strings.HasPrefix(base, "bg-"):
		return "bg-color"
	// Border width by side.
	case strings.HasPrefix(base, "border-t-") && !isBorderColor(base):
		return "border-width-t"
	case strings.HasPrefix(base, "border-r-") && !isBorderColor(base):
		return "border-width-r"
	case strings.HasPrefix(base, "border-b-") && !isBorderColor(base):
		return "border-width-b"
	case strings.HasPrefix(base, "border-l-") && !isBorderColor(base):
		return "border-width-l"
	case strings.HasPrefix(base, "border-x-") && !isBorderColor(base):
		return "border-width-x"
	case strings.HasPrefix(base, "border-y-") && !isBorderColor(base):
		return "border-width-y"
	// Border color (must run AFTER border-side-width checks above).
	// Border colour per side (#5467): border-t-red-500 and border-b-blue-500
	// set different sides and must coexist; the all-sides border-red-500
	// clears them (see tailwindShorthandFamily).
	case strings.HasPrefix(base, "border-opacity-"):
		return "border-opacity"
	case strings.HasPrefix(base, "border-t-") && isBorderColor(base):
		return "border-color-t"
	case strings.HasPrefix(base, "border-r-") && isBorderColor(base):
		return "border-color-r"
	case strings.HasPrefix(base, "border-b-") && isBorderColor(base):
		return "border-color-b"
	case strings.HasPrefix(base, "border-l-") && isBorderColor(base):
		return "border-color-l"
	case strings.HasPrefix(base, "border-x-") && isBorderColor(base):
		return "border-color-x"
	case strings.HasPrefix(base, "border-y-") && isBorderColor(base):
		return "border-color-y"
	case strings.HasPrefix(base, "border-") && isBorderColor(base):
		return "border-color"
	// Rounded by side / corner.
	case strings.HasPrefix(base, "rounded-tl"):
		return "rounded-tl"
	case strings.HasPrefix(base, "rounded-tr"):
		return "rounded-tr"
	case strings.HasPrefix(base, "rounded-bl"):
		return "rounded-bl"
	case strings.HasPrefix(base, "rounded-br"):
		return "rounded-br"
	case strings.HasPrefix(base, "rounded-t"):
		return "rounded-t"
	case strings.HasPrefix(base, "rounded-r"):
		return "rounded-r"
	case strings.HasPrefix(base, "rounded-b"):
		return "rounded-b"
	case strings.HasPrefix(base, "rounded-l"):
		return "rounded-l"
	case strings.HasPrefix(base, "rounded-"):
		// Catches `rounded-<size>` not covered by exact-match above
		// (e.g., variants like `rounded-DEFAULT` in some configs).
		return "rounded"
	// Shadow with value (e.g. shadow-amber-500/50 — treat as shadow
	// for simplicity).
	// Shadow SIZE is the exact-match list above; everything else under
	// shadow- is a shadow colour (shadow-red-500, shadow-red-500/50,
	// shadow-[#fff]) and must coexist with a size (#5467). An arbitrary
	// shadow-[0_0_8px_..] value is a size/definition, not a colour.
	case strings.HasPrefix(base, "shadow-["):
		if isArbitraryShadowColor(base) {
			return "shadow-color"
		}
		return "shadow"
	case strings.HasPrefix(base, "shadow-"):
		return "shadow-color"
	// Text align.
	case base == "text-left", base == "text-center", base == "text-right", base == "text-justify", base == "text-start", base == "text-end":
		return "text-align"
	// Arbitrary-value font-size: `text-[14px]`, `text-[1rem]`, etc.
	// These are size utilities (like `text-sm`) and must conflict with
	// other text-size tokens, NOT with text-color tokens.
	// The bracket prefix `text-[` distinguishes them from color tokens
	// (which never start with `[`).
	// BUG FIX: previously fell through to "text-color" group (closes #594).
	//
	// Arbitrary COLOURS are the exception (#4975): a hex value, a CSS
	// colour function (see arbitraryTextColorPrefixes) or the explicit
	// text-[color:..] hint sets `color`, so it belongs to "text-color" and
	// must displace a default ink. A bare text-[var(--x)] is ambiguous
	// (colour or size), and so is a bare keyword like text-[red]; both stay
	// "text-size" — callers who mean a colour write text-[color:var(--x)].
	case isArbitraryTextColor(base):
		return "text-color"
	case strings.HasPrefix(base, "text-["):
		return "text-size"
	// Text opacity — `text-opacity-<n>` is its OWN group, not color.
	// Mirrors `bg-opacity-*` above: `text-red-500 text-opacity-50`
	// must coexist (the opacity modifies the color, it doesn't replace
	// it). Without this exclusion the token falls through to the
	// `text-` catch-all and silently drops the color class.
	// BUG FIX: previously grouped into "text-color" (closes #3351).
	case strings.HasPrefix(base, "text-opacity-"):
		return "text-opacity"
	// Non-colour text-* utilities (#5467): overflow and wrap keywords must
	// not collapse into the colour group (text-zinc-700 text-ellipsis).
	case base == "text-ellipsis", base == "text-clip":
		return "text-overflow"
	case base == "text-wrap", base == "text-nowrap", base == "text-balance", base == "text-pretty":
		return "text-wrap"
	// Text color — `text-<color>` (not text-size, not text-align).
	// text-size and text-align are handled above; everything else
	// (e.g. `text-red-500`, `text-emerald-600`, `text-white`) is color.
	case strings.HasPrefix(base, "text-"):
		return "text-color"
	}

	return ""
}

// tailwindShorthandFamily returns, for a "shorthand" group key
// (like `padding-all`), the longhand sibling group keys that the
// shorthand visually overrides (`padding-x`, `padding-y`,
// `padding-t`, …). The merge loop uses this to clear earlier
// longhand entries when a later shorthand appears.
//
// The keys returned must match the structure tailwindGroupKey
// produces (with the SAME variant/important/negative prefix as
// the shorthand it was called for).
func tailwindShorthandFamily(key string) []string {
	// Split key into prefix (variant + ! + -) and the group name.
	// The group name is the last "-"-or-longer segment that
	// matches one of the known shorthand families.
	// Strategy: try each known shorthand suffix.
	for _, sh := range []struct {
		shorthand string
		longhands []string
	}{
		{"padding-all", []string{"padding-x", "padding-y", "padding-t", "padding-r", "padding-b", "padding-l"}},
		{"margin-all", []string{"margin-x", "margin-y", "margin-t", "margin-r", "margin-b", "margin-l"}},
		{"gap-all", []string{"gap-x", "gap-y"}},
		// Border width shorthand `border` / `border-2` etc. clears side widths.
		// All-sides border colour clears per-side colours.
		{"border-color", []string{"border-color-t", "border-color-r", "border-color-b", "border-color-l", "border-color-x", "border-color-y"}},
		{"border-width", []string{"border-width-t", "border-width-r", "border-width-b", "border-width-l", "border-width-x", "border-width-y"}},
		// Rounded shorthand clears side+corner rounded.
		{"rounded", []string{"rounded-t", "rounded-r", "rounded-b", "rounded-l", "rounded-tl", "rounded-tr", "rounded-bl", "rounded-br"}},
	} {
		if prefix, ok := strings.CutSuffix(key, sh.shorthand); ok {
			out := make([]string, 0, len(sh.longhands))
			for _, lh := range sh.longhands {
				out = append(out, prefix+lh)
			}
			return out
		}
	}
	return nil
}

// isTextSize returns true if `base` is one of Tailwind's text-size
// utilities: text-xs, text-sm, text-base, text-lg, text-xl,
// text-2xl, …, text-9xl.
func isTextSize(base string) bool {
	switch base {
	case "text-xs", "text-sm", "text-base", "text-lg", "text-xl",
		"text-2xl", "text-3xl", "text-4xl", "text-5xl", "text-6xl",
		"text-7xl", "text-8xl", "text-9xl":
		return true
	}
	return false
}

// isBorderColor heuristically determines whether a `border-*` (or
// `border-{t,r,b,l,x,y}-*`) token is a COLOR utility rather than a
// WIDTH utility. Width tokens use numeric suffixes (`border-2`,
// `border-t-4`); color tokens use color names or arbitrary value
// syntax (`border-red-500`, `border-[#fff]`).
//
// The discriminator: after the side prefix (if any), look at the
// segment that follows the leading `border-`. If it parses as a
// non-negative integer or is empty, it's a width; otherwise it's a
// color. Arbitrary-value `[...]` is treated as color (the common
// case for inline hex / CSS-variable colors).
func isBorderColor(base string) bool {
	rest := strings.TrimPrefix(base, "border-")
	// Strip the optional side segment (`t-`, `r-`, `b-`, `l-`,
	// `x-`, `y-`) so we can inspect the value.
	if len(rest) >= 2 && (rest[0] == 't' || rest[0] == 'r' || rest[0] == 'b' || rest[0] == 'l' || rest[0] == 'x' || rest[0] == 'y') && rest[1] == '-' {
		rest = rest[2:]
	}
	// Bare side form (`border-t`, `border-r`, `border-b`, `border-l`,
	// `border-x`, `border-y` with nothing after the side letter): this
	// is a width/style utility (implicit 1px border on that side), not
	// a color. Without this branch, `rest` is a single-char side letter
	// (e.g. "t") — too short for the two-byte side-strip above to fire
	// — and it falls through to the digit-scan below, which sees the
	// non-digit letter and misclassifies it as a color (closes #4245).
	if len(rest) == 1 && (rest[0] == 't' || rest[0] == 'r' || rest[0] == 'b' || rest[0] == 'l' || rest[0] == 'x' || rest[0] == 'y') {
		return false
	}
	if rest == "" {
		return false
	}
	// Non-colour border utilities (#5467): border-collapse, border-separate,
	// border-spacing-*, border-opacity-*.
	if rest == "collapse" || rest == "separate" || strings.HasPrefix(rest, "spacing-") || strings.HasPrefix(rest, "opacity-") {
		return false
	}
	// Arbitrary-value brackets: treat as color.
	if rest[0] == '[' {
		return true
	}
	// All-digit suffix = width; presence of any non-digit byte
	// signals a color/keyword.
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		if c < '0' || c > '9' {
			// Not pure-digits: it's a color (e.g. "red-500", "white").
			return true
		}
	}
	return false
}

// isArbitraryShadowColor reports whether a shadow-[...] token carries a
// colour (hex, CSS colour function, or the color: hint) rather than a
// shadow definition (#5467).
func isArbitraryShadowColor(base string) bool {
	v := strings.TrimPrefix(base, "shadow-[")
	for _, p := range []string{"#", "rgb(", "rgba(", "hsl(", "hsla(", "hwb(", "lab(", "lch(", "oklab(", "oklch(", "color(", "color-mix(", "color:"} {
		if strings.HasPrefix(v, p) {
			return true
		}
	}
	return false
}

// itoa is a tiny integer-to-decimal-string helper used only inside
// TailwindMergeClass to build unique pass-through keys without
// importing strconv (keeps the dependency surface minimal — and
// strconv is already in transitive use elsewhere, this is purely
// stylistic). Inputs are always non-negative.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// (The shorthand-clearing behavior is implemented in
// TailwindMergeClass itself — see the loop that consults
// tailwindShorthandFamily when a shorthand key is written.)
