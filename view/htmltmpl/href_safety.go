package htmltmpl

// href_safety.go — protocol allow-list sanitiser for href attributes.
//
// The renderer calls safeHref before writing any href="..." attribute value
// that originates from caller-supplied data (view.Link.Href, etc.). The
// function blocks JavaScript/data/vbscript URIs that browsers execute when
// a user clicks the link — a classic XSS vector.
//
// Allow-list rationale:
//
//   - https  — standard secure web navigation
//   - http   — standard (plain) web navigation; most real-world CTA hrefs
//   - mailto — email deep-links (mailto:user@host)
//   - tel    — phone deep-links (tel:+1-800-555-0100)
//   - /      — absolute path (/page, /docs/)
//   - #      — in-page anchor (#section)
//   - .      — relative path (./page, ../up)
//
// Blocked (neutralised to "#"):
//
//   - javascript:  — executes JS in the page's context
//   - data:        — can encode and execute HTML/JS payloads in some browsers
//   - vbscript:    — VBScript (IE legacy; still blocked for defence-in-depth)
//
// Unknown schemes are allowed (e.g. "tel:", "sms:", "slack://") because the
// allow-list is anchored on prefix matching of the common-dangerous set; a
// full protocol enum would break legitimate deep-links. Unknown-scheme hrefs
// that aren't in the blocked set pass through unchanged. The renderer still
// HTML-escapes the value in writeAttr so attribute-injection attacks (e.g.
// href containing `"`) are always neutralised regardless of this function.
//
// Design: the sanitiser lives here (in the renderer package) not in the view/
// IR package because sanitisation is a rendering concern. The IR contract
// (view.Link.Href) carries the raw caller-supplied value; the renderer is
// responsible for deciding what bytes to emit. This keeps the IR types clean
// data-transfer shapes and concentrates the security logic at the single
// output chokepoint.

import (
	"net/url"
	"strings"

	"github.com/inxpired/hexago-runtime/view/urlsafe"
)

// safeHref returns href unchanged when its scheme is safe or unknown, and
// returns [urlsafe.Placeholder] ("#") when the scheme is known-dangerous (or
// when the input contains an ASCII control character — issue #1793 hardening).
//
// Delegates to [urlsafe.SanitizeHref], which also strips leading whitespace
// and rejects control characters before the scheme-prefix match.
//
// It is the caller's responsibility to HTML-escape the return value before
// writing it into an attribute; safeHref performs only scheme validation,
// not HTML escaping.
func safeHref(href string) string {
	return urlsafe.SanitizeHref(href)
}

// isAbsoluteURL reports whether raw parses as a URL carrying both a scheme
// and a host — the shape crawlers and social scrapers require for
// `<link rel="canonical">` and `og:url` (they resolve a relative value
// against whatever URL they happened to fetch, which is exactly the
// ambiguity these tags exist to remove). A bare scheme with no host (e.g.
// "javascript:alert(1)", "data:text/html,..."), a site-relative path
// ("/blog/post"), a protocol-relative URL ("//example.com/x"), and anything
// [url.Parse] cannot parse all report false.
//
// This is a local copy of the identical unexported predicate in
// seo (isAbsoluteURL) — that package already documents the
// absolute-or-nothing contract for CanonicalLink/OGMetaWithURL, which
// renderPageMeta's Canonical/og:url blocks mirror so a project's own HTML
// shell enforces the same policy as the seo package (issue #3934). Kept as
// a duplicate rather than an import so view/htmltmpl does not pick
// up a dependency edge on seo for one four-line predicate — the
// same "leaf package" rationale eventbus and intersvcauth
// already use for their own small duplicated helpers.
func isAbsoluteURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme != "" && u.Host != ""
}

// safeSrcset sanitises a srcset attribute value — a comma-separated list of
// image candidate descriptors of the form "<url> <descriptor>" (e.g.
// "/img/hero.webp 1x, /img/hero@2x.webp 2x"). Each candidate's URL is
// validated so that a javascript:/data:/vbscript: URL injected into any
// candidate is neutralised to "#".
//
// Delegates to [urlsafe.SanitizeSrcset], the single shared srcset sanitiser
// for every view builder (htmltmpl here, rotator's Section.Attrs
// loop). Consolidating the tokenise-and-scheme-block logic there keeps the two
// builders from drifting apart (issues #3182, #3243). The parsing rule and the
// #2949 always-tokenise design note live on urlsafe.SanitizeSrcset.
func safeSrcset(srcset string) string {
	return urlsafe.SanitizeSrcset(srcset)
}

// safeAttrName reports whether name is safe to emit verbatim into HTML
// attribute-name position. It is the second half of the writeAttr
// chokepoint (issue #1082): writeAttr HTML-escapes the attribute *value*,
// but the attribute *name* is written verbatim — a hostile Attrs map key
// like `onclick="alert(1)" data-x` or `x" onload="alert(1)` would break
// out of name-position into a live event handler (stored XSS) on every
// node exposing the caller-controlled Attrs escape hatch (Button, Section,
// FilterBar, Field, Link, Image, Accordion, …).
//
// This is a rejection-based validator, NOT a strict identifier allow-list.
// Attrs is a documented first-class escape hatch for framework directive
// attributes — Alpine `@click` / `@submit.prevent`, Vue `:class` /
// `v-on:click`, htmx `hx-get`, plus `data-*` / `aria-*` — whose names
// legitimately contain `@`, `:`, `.`, `-`. A strict XML-NCName allow-list
// would break those real callers (the conformance suite pins them). The
// security-relevant property is narrower: an attribute name must not
// contain a byte that lets it break out of name-position. Per the HTML5
// attribute-name production those bytes are ASCII whitespace, `"`, `'`,
// `>`, `/`, `=`, plus controls / NUL; `<` and `&` are added for
// defence-in-depth. Any name containing one of those — or that is empty —
// is rejected wholesale; the renderer (writeExtraAttrs) drops the key
// rather than partially rewriting it (a partial rewrite would mask the
// caller bug). Every breakout payload necessarily contains whitespace or
// a quote or `=`, so this neutralises the #1082 vector without false
// positives on the legitimate directive-attribute names.
//
// Additionally, attribute names matching the HTML intrinsic event-handler
// pattern — "on" followed by at least one ASCII letter (case-insensitive),
// e.g. onclick, onerror, onload, onmouseover — are rejected (issue #2971).
// These are syntactically valid attribute names (no breakout chars) but they
// execute JavaScript in the browser. Blocking them at the name-validation
// layer is the correct defence-in-depth: even if an attacker can supply a
// map key like "onclick" with no breakout characters, the value would execute
// as JS. Note that Alpine `@click` and `v-on:click` are unaffected — they
// begin with `@` / `v-on:`, not with `on`.
//
// The following attribute names are outright-blocked regardless of value
// (issue #3095):
//
//   - srcdoc    — raw-HTML injection sink for <iframe> elements; no
//     legitimate use exists through this Attrs path (the IR has no <iframe>
//     node type), so it is rejected as defence-in-depth.
//   - formaction — per-button form action override; allows a javascript:/
//     vbscript: URL on a <button> or <input type="submit">, bypassing the
//     Form.Action safeHref guard.
//
// Additionally, the hx-on family of attributes is blocked in the dynamic
// Attrs path (issue #3197). htmx evaluates hx-on:* / hx-on::* / hx-on-*
// values as JavaScript, making them an active XSS sink when set via a
// caller-controlled Attrs map. The only supported path for hx-on handlers
// is the typed HTMXBehavior.On field, which is framework / trusted-author-
// controlled and emitted by writeHTMXAttrs. Three forms are blocked:
//
//   - hx-on:<event>    — standard htmx 2.x colon form (e.g. hx-on:click)
//   - hx-on::<event>   — htmx shorthand double-colon form (e.g. hx-on::after-request)
//   - hx-on-<event>    — legacy dash form (e.g. hx-on-click), deprecated in htmx 2.x
//
// hx-vars / data-hx-vars is likewise blocked at the name layer (issue #3226).
// It is htmx's deprecated predecessor to hx-vals and evaluates its ENTIRE
// value as a JavaScript expression with no "js:" gate, so — unlike hx-vals,
// whose JSON value is merely neutralised — there is no safe value to emit and
// no framework-controlled typed path, and the key is dropped wholesale.
//
// URL-bearing attribute names (href, src, action) are allowed by this
// function but their values are sanitised by writeExtraAttrs via safeHref
// when they appear in the dynamic Attrs map — see writeExtraAttrs. The htmx
// JS-value sinks hx-vals / hx-headers / hx-request and the hx-trigger bracket
// filter are also allowed by name here and value-sanitised in writeExtraAttrs.
//
// The `style` attribute is explicitly allowed through this path. The value is
// HTML-escaped by writeAttr → writeAttrValue → template.HTMLEscapeString,
// which prevents markup injection. Modern browsers do not execute JavaScript
// via CSS url() values or CSS expressions. Internal Hexago components
// (bentogrid) legitimately pass inline grid-layout styles through Attrs, so
// blocking style here would break those first-party callers.
func safeAttrName(name string) bool {
	if name == "" {
		return false
	}
	// #2971: block intrinsic event-handler attribute names (on[a-zA-Z]+).
	// All HTML event handler content attributes start with the two-byte
	// prefix "on" followed by at least one ASCII letter. This covers every
	// current and future on* handler without an exhaustive list.
	if isEventHandlerAttrName(name) {
		return false
	}
	// #3095: block attribute names that are dangerous regardless of value.
	if isDangerousAttrName(name) {
		return false
	}
	// #3197: block the hx-on family — htmx evaluates these values as JS.
	// The only supported hx-on path is the typed HTMXBehavior.On field.
	if isHTMXOnAttrName(name) {
		return false
	}
	// #3226: block hx-vars / data-hx-vars — htmx's deprecated predecessor
	// to hx-vals evaluates its ENTIRE value as a JavaScript expression with
	// no "js:" gate, so no caller-supplied value is ever safe. Unlike hx-vals
	// (a JSON value neutralised to "{}") there is no legitimate typed path and
	// no non-JS value shape to preserve, so it is rejected at the name layer.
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
// onerror, ONCLICK, OnLoad. The check is prefix+suffix-letter only — it
// does not enumerate the ~100+ known handlers, so it covers both current
// and future on* attributes (issue #2971).
func isEventHandlerAttrName(name string) bool {
	if len(name) < 3 {
		return false
	}
	// Case-insensitive "on" prefix check (De Morgan: !(A&&B) → !A||!B).
	c0, c1 := name[0], name[1]
	if (c0 != 'o' && c0 != 'O') || (c1 != 'n' && c1 != 'N') {
		return false
	}
	// Third byte must be an ASCII letter (a–z or A–Z).
	c2 := name[2]
	return (c2 >= 'a' && c2 <= 'z') || (c2 >= 'A' && c2 <= 'Z')
}

// isDangerousAttrName reports whether name is an attribute that must be
// blocked in the dynamic Attrs path regardless of its value (issue #3095).
// The check is case-insensitive because HTML attribute names are
// case-insensitive.
//
// Blocked:
//
//   - srcdoc    — raw-HTML injection into <iframe> elements; the IR has no
//     <iframe> node so no legitimate caller needs this through Attrs.
//   - formaction — per-button form action override; a javascript:/vbscript:
//     value bypasses the Form.Action safeHref guard.
func isDangerousAttrName(name string) bool {
	lower := strings.ToLower(name)
	switch lower {
	case "srcdoc", "formaction":
		return true
	}
	return false
}

// isHTMXOnAttrName reports whether name belongs to the hx-on family of
// event-handler attributes that htmx evaluates as JavaScript (issue #3197).
// Three forms are matched (case-insensitive), optionally prefixed with "data-":
//
//   - "hx-on:"  prefix  — standard htmx 2.x colon form  (hx-on:click, hx-on:htmx:after-request)
//   - "hx-on::" prefix  — htmx shorthand double-colon   (hx-on::after-request)
//   - "hx-on-"  prefix  — legacy dash form               (hx-on-click, hx-on-htmx-after-request)
//
// htmx treats the "data-" prefix as transparent: "data-hx-on:click" and
// "data-hx-on-click" are equivalent to "hx-on:click" / "hx-on-click"
// respectively. The "data-" variant is therefore blocked here too.
//
// The check is prefix-only: any string that starts with one of these three
// 6-character prefixes (case-insensitively), with or without a leading
// "data-" (5 bytes), is treated as an hx-on variant.
//
// This function is called from safeAttrName before the general character-
// set check; the blocked names are syntactically valid attribute identifiers
// (they contain only alphanumeric / colon / hyphen bytes) and would otherwise
// pass through unchecked.
func isHTMXOnAttrName(name string) bool {
	// Need at least 6 bytes for "hx-on:" or "hx-on-".
	if len(name) < 6 {
		return false
	}
	lower := strings.ToLower(name)
	// Strip optional leading "data-" (case-insensitive, already lowered).
	// htmx treats data-hx-on:* / data-hx-on-* identically to hx-on:* / hx-on-*.
	s := lower
	if strings.HasPrefix(s, "data-") {
		s = s[5:]
		// After stripping "data-" we still need at least 6 bytes.
		if len(s) < 6 {
			return false
		}
	}
	// Check the common 5-byte root "hx-on" first; the sixth byte is the
	// separator that puts us in one of the three hx-on families.
	if s[:5] != "hx-on" {
		return false
	}
	sep := s[5]
	// "hx-on:<event>" or "hx-on::<event>" (both start with ':' at position 5).
	// "hx-on-<event>" (legacy dash form).
	return sep == ':' || sep == '-'
}

// isHTMXJSValSinkAttrName reports whether name is one of the htmx attributes
// whose value is evaluated as JavaScript when prefixed with "js:" (issue #3221).
//
// Affected attributes:
//
//   - hx-vals    — htmx evaluates a value beginning with "js:" as a JS expression
//     that produces the extra values to include in the request, e.g.
//     hx-vals='js:{myVal: computeMyVal()}'. A caller-supplied "js:..." value
//     in the Attrs map is therefore a JS-evaluation sink.
//   - hx-headers — the same "js:" prefix convention applies; htmx evaluates the
//     rest of the value as JS to compute the extra request headers.
//
// The check is case-insensitive. Data-prefixed variants (data-hx-vals,
// data-hx-headers) are treated identically to their unprefixed forms because
// htmx resolves data- attributes transparently.
func isHTMXJSValSinkAttrName(name string) bool {
	lower := strings.ToLower(name)
	// Strip optional "data-" prefix (htmx treats them as equivalent).
	s := strings.TrimPrefix(lower, "data-")
	return s == "hx-vals" || s == "hx-headers"
}

// isHTMXTriggerAttrName reports whether name is the hx-trigger attribute
// (or its data-hx-trigger variant). The hx-trigger value can contain
// bracketed filter expressions of the form "eventName[jsExpression]" where
// jsExpression is evaluated as JavaScript (issue #3221). This is a distinct
// JS sink from hx-vals/hx-headers (which use a "js:" prefix) — hx-trigger
// uses a "name[expr]" syntax.
//
// The check is case-insensitive.
func isHTMXTriggerAttrName(name string) bool {
	lower := strings.ToLower(name)
	s := strings.TrimPrefix(lower, "data-")
	return s == "hx-trigger"
}

// isHTMXVarsAttrName reports whether name is hx-vars (or its data-hx-vars
// variant), htmx's DEPRECATED predecessor to hx-vals (issue #3226). Unlike
// hx-vals — whose value is only JS-evaluated when it carries a "js:" prefix —
// hx-vars evaluates its ENTIRE value as a JavaScript expression with no prefix
// gate. Because no caller value is ever safe and there is no typed
// framework-controlled path for it, safeAttrName rejects it wholesale so the
// key is dropped from the dynamic Attrs escape hatch on every node.
//
// The check is case-insensitive; the data- variant is matched because htmx
// resolves data-hx-vars transparently to hx-vars.
func isHTMXVarsAttrName(name string) bool {
	lower := strings.ToLower(name)
	s := strings.TrimPrefix(lower, "data-")
	return s == "hx-vars"
}

// isHTMXRequestAttrName reports whether name is hx-request (or its
// data-hx-request variant). htmx evaluates an hx-request value that begins
// with a "js:" prefix as a JavaScript expression producing the per-request
// config object (issue #3226) — the same "js:" convention as hx-vals /
// hx-headers. A non-"js:" value is a plain JSON config object and is safe, so
// (unlike hx-vars) hx-request is value-sanitised through
// sanitiseHTMXJSValSinkValue rather than blocked at the name layer.
//
// The check is case-insensitive; the data- variant is matched because htmx
// resolves data-hx-request transparently to hx-request.
func isHTMXRequestAttrName(name string) bool {
	lower := strings.ToLower(name)
	s := strings.TrimPrefix(lower, "data-")
	return s == "hx-request"
}

// sanitiseHTMXJSValSinkValue neutralises a JS-prefixed value in an hx-vals or
// hx-headers attribute. htmx evaluates values beginning with either "js:" OR
// "javascript:" as JavaScript expressions — both are XSS sinks when the value
// is caller-controlled (issue #3221).
//
// Sanitisation rule:
//   - Trim leading ASCII whitespace.
//   - If the trimmed value has a "js:" prefix (case-insensitive, 3 bytes), return "{}".
//   - If the trimmed value has a "javascript:" prefix (case-insensitive, 11 bytes), return "{}".
//     "{}" is a safe empty-object literal that is valid JSON and produces no
//     side effects when evaluated by htmx as a JS expression.
//   - Otherwise return val unchanged (plain JSON objects pass through).
//
// Both "js:" and "javascript:" are separate evaluation branches in htmx's
// maybeEval function. The prior implementation only checked the 3-char "js:"
// prefix; a value beginning with "javascript:" (starts "jav") bypassed the
// guard and was emitted verbatim — a stored XSS vector via
// Attrs["hx-vals"]="javascript:alert(document.cookie)" (issue #3221 gap,
// adversarial verify 2026-06-25).
//
// The empty-object sentinel is chosen over "#" (the safeHref sentinel) because
// hx-vals / hx-headers expect a JSON / JS-object shape; "#" would produce a
// parse error at runtime and silently break the caller's request.
//
// #3295: the leading-edge trim strips Unicode whitespace AND Cf-category
// format/zero-width runes (U+FEFF BOM, U+200B ZWSP, …) via
// [urlsafe.StripSchemeBypassPrefix], not just the ASCII whitespace set. htmx's
// maybeEval calls value.trim() before the "js:" check and JavaScript's trim()
// strips U+FEFF, so a BOM-prefixed "js:alert(1)" reaches the JS sink; an
// ASCII-only strings.TrimLeft left the BOM in place, the prefix check missed
// (trimmed[:3] was the 3 raw BOM bytes), and the payload survived verbatim.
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

// sanitiseHTMXTriggerValue neutralises a bracketed JS-filter expression in an
// hx-trigger value. htmx supports the syntax "eventName[jsExpr]" where
// jsExpr is evaluated as JavaScript to conditionally gate the trigger — a JS
// evaluation sink when the value is caller-controlled (issue #3221).
//
// Sanitisation rule: strip every "[...]" segment from each comma-separated
// event specification in the value. The event name and modifier keywords
// (once, changed, delay:Nms, throttle:Nms, from:selector, target:selector,
// consume, queue:…) are preserved; only the bracketed filter expression is
// removed.
//
// Example:
//
//	"click[event.shiftKey]"   → "click"
//	"keyup[/^Enter$/]"        → "keyup"
//	"mouseenter[someJS()]"    → "mouseenter"
//	"click"                   → "click"   (unchanged — no brackets)
//	"click, keyup[...]"       → "click, keyup"
//	"click[fn('a,b')]"        → "click"   (comma inside bracket is NOT a split)
//
// The split is bracket-aware: commas inside a "[...]" are not treated as event
// separators. This prevents a comma inside a filter expression (e.g.
// click[fn('a,b')]) from being split mid-bracket and leaving a mangled stray
// "]" in the output (issue #3221 gap, adversarial verify 2026-06-25).
func sanitiseHTMXTriggerValue(val string) string {
	if !strings.ContainsRune(val, '[') {
		return val
	}
	// Split comma-separated event specs in a bracket-aware manner: a comma
	// inside a "[...]" expression is part of the JS filter, not a separator.
	parts := splitTriggerSpecsBracketAware(val)
	for i, part := range parts {
		parts[i] = stripTriggerFilterBrackets(part)
	}
	return strings.Join(parts, ",")
}

// splitTriggerSpecsBracketAware splits an hx-trigger value on commas that are
// NOT inside a "[...]" bracket expression. This prevents a comma inside a
// filter (e.g. click[fn('a,b')]) from being treated as an event separator,
// which would split the token mid-bracket and leave a malformed stray "]".
//
// Depth counting is used: commas at depth 0 (outside all brackets) are split
// points; commas at depth > 0 (inside brackets) are part of the JS expression.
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
// hx-trigger event spec (one comma-separated token). Leading/trailing
// whitespace and the surrounding text are preserved. Brackets are matched
// with depth counting so nested brackets like "[[expr]]" are consumed as
// one unit.
func stripTriggerFilterBrackets(spec string) string {
	for {
		open := strings.IndexRune(spec, '[')
		if open < 0 {
			break
		}
		// Find the matching ']' using depth counting so nested bracket
		// groups (e.g. "[[expr]]") are consumed as one unit.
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
			// No matching ']' — strip from '[' to end of spec.
			spec = spec[:open]
			break
		}
		// Remove "[...content...]" inclusive.
		spec = spec[:open] + spec[close+1:]
	}
	return spec
}

// isURLBearingAttrName reports whether name is an attribute whose value
// carries a URL and must therefore be routed through safeHref when it
// appears in a dynamic Attrs map (issues #3095, #3102). The check is
// case-insensitive (HTML attribute names are case-insensitive).
//
// These names pass safeAttrName (they are syntactically valid); instead
// writeExtraAttrs applies safeHref to the value before emission.
//
// The full set covered (issue #3102 broadening for defence-in-depth, issue
// #2836 htmx Attrs bypass vector):
//
//   - href         — standard hyperlink / anchor target
//   - src          — image / script / iframe / embed source
//   - action       — HTML form submission URL
//   - xlink:href   — SVG legacy href (deprecated but still parsed by browsers)
//   - ping          — anchor ping URL; browser fires a POST there on click
//   - poster       — video placeholder image URL
//   - cite         — blockquote/del/ins citation URL
//   - longdesc     — image long-description URL (HTML4 legacy)
//   - background   — body/table background image URL (HTML4 legacy)
//   - data         — object data source URL
//   - codebase     — applet/object base URL (HTML4 legacy)
//
// None of href/src/action/xlink:href/ping/poster/cite/longdesc/background/
// data/codebase are currently emitted by the Hexago IR's normal render path
// (the IR has no <video>, <object>, <applet>, or navigable-SVG node types).
// They are listed here so that a future node addition or caller-supplied Attrs
// use cannot silently open a javascript:/data: injection vector. Live XSS
// impact today is low (see issue #3102 adversarial-verify note), but
// completeness prevents future regressions.
//
// The htmx URL-bearing attributes (hx-get, hx-post, hx-put, hx-delete,
// hx-patch, hx-push-url, hx-replace-url) are included here because the
// generated-code path (inbound_htmx_views.go.tmpl) sets them via the Attrs
// escape hatch — e.g. Attrs["hx-get"] = prefix + ID on a view.Section — and
// the typed HTMXBehavior path (writeHTMXAttrs) already routes Get/Post/Put/
// Delete/PushURL through safeHref. The Attrs path must provide the same
// guarantee so that a javascript: value injected via Attrs["hx-get"] is
// neutralised rather than rendered verbatim (issue #2836 bypass vector).
// hx-patch is included for completeness even though HTMXBehavior has no Patch
// field — a caller can still supply it via Attrs.
//
// hx-replace-url (issue #3298) is the direct sibling of hx-push-url: htmx
// calls history.replaceState(null, "", url) after a successful swap when the
// value is a URL, so a caller-supplied "javascript:..." value via Attrs is a
// URL-injection sink symmetric to hx-push-url. HTMXBehavior has no ReplaceURL
// typed field, so the Attrs path is the only path — routing it through
// safeHref here is the sole guard.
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
