package seo

import (
	"encoding/json"

	"github.com/inxpired/hexago-runtime/view"
)

// ─────────────────────────── Speculation Rules ───────────────────────────
//
// Speculation Rules let the page tell the browser which navigations are
// likely next, so the browser can prefetch the response (and optionally
// fully prerender the page in a hidden tab) before the user clicks.
// On Chromium-family browsers a successful prerender activation is a
// 0 ms paint — the next page is already painted, the activation just
// flips the foreground tab. Spec: https://wicg.github.io/nav-speculation/.
//
// Where it renders: head-only, as a single inline
// `<script type="speculationrules">…</script>` block. The browser
// parses the JSON once at document load and follows the rules from
// then on; mutating the rules at runtime requires re-injecting a new
// script tag.
//
// Coexistence with htmx-ext-preload. Both will fetch the same URL
// when configured against the same link. Pick one per link: either
// drop `hx-ext="preload"` from links covered by Speculation Rules
// (recommended — Speculation Rules is browser-native, can prerender,
// and integrates with the bf-cache), or scope each tool to disjoint
// link sets via CSS selectors. Coexisting "blindly" doubles the
// network cost of cold loads on those links.
//
// Interaction with hx-boost. When a link has `hx-boost="true"`
// (active by default on every descendant of an `hx-boost="true"`
// ancestor), htmx intercepts the click and does an XHR fragment
// swap rather than a full-document navigation. Speculation Rules
// `prerender` activates only on full-document navigations, so the
// prerendered tab is never promoted; the prerender bandwidth is
// spent for nothing. `prefetch` still pays off — the htmx XHR hits
// the browser's HTTP cache for the prefetched URL and renders from
// cache. For htmx sites: use `prefetch` rules for boosted links and
// reserve `prerender` rules for links explicitly opted out of boost
// via `hx-boost="false"`.
//
// Side effects in prerender pages. A prerendered document runs its
// scripts in a hidden tab; analytics, A/B-test variant assignment,
// session-token rotation, and any code that should "happen on
// navigation" must guard against `document.prerendering === true` and
// re-fire on the `prerenderingchange` event when activation flips the
// page to the foreground. Without that gate, you'll over-count
// pageviews, leak experiment exposures, or rotate session tokens for
// pages the user never visits.
//
// Storage during prerender. `sessionStorage` writes are deferred
// until activation; reads return the pre-activation snapshot.
// `localStorage` writes propagate immediately to other tabs but the
// receiving tab cannot send `BroadcastChannel` messages back to a
// prerendered tab. If your htmx handlers cross tabs via these
// mechanisms, gate them on `prerenderingchange`.
//
// Bandwidth on metered connections. `EagernessImmediate` paired with
// `Prerender` rules will fetch *and* execute the target page in the
// background as soon as the rule is parsed; for a five-link nav this
// can mean five full page renders worth of JS, CSS, fonts, and images
// hit the user's data plan before they've moved their cursor. Default
// scaffolds to `EagernessModerate` which only acts on hover-ish
// signals.

// Eagerness controls when the browser acts on a speculation rule.
// The four values map 1:1 to the spec — typed as a named string so
// the compiler rejects typos that the browser would otherwise
// silently ignore (a misspelled "moderete" parses as JSON but
// matches no spec value, and the rule dies in `chrome://prerender`
// instead of throwing at the call site).
//
//   - EagernessImmediate fires the moment the rule is parsed. Pair
//     with Prefetch for a small handful of high-confidence next
//     pages (e.g. the only "Continue" button in a checkout). Pair
//     with Prerender only when bandwidth is truly free — see the
//     bandwidth note in the package comment.
//   - EagernessEager fires on weak signals like the cursor entering
//     the viewport area near the link, before any pointer interaction.
//   - EagernessModerate fires on hover (~200 ms). The recommended
//     default for marketing-site nav.
//   - EagernessConservative fires on `pointerdown` only — strictly
//     less aggressive than the htmx-ext-preload "mousedown" mode
//     (htmx fires the XHR; conservative speculation only starts
//     fetch). Useful when bandwidth or server load is the primary
//     concern.
type Eagerness string

const (
	// EagernessImmediate instructs the browser to speculate as soon as the rule is parsed, before any user interaction.
	EagernessImmediate Eagerness = "immediate"
	// EagernessEager instructs the browser to speculate on weak signals such as the cursor entering the link's viewport area.
	EagernessEager Eagerness = "eager"
	// EagernessModerate instructs the browser to speculate on hover (~200 ms); the recommended default for nav links.
	EagernessModerate Eagerness = "moderate"
	// EagernessConservative instructs the browser to speculate only on pointerdown, minimizing wasted fetches on metered connections.
	EagernessConservative Eagerness = "conservative"
)

// SpeculationRule is one entry under either the "prerender" or
// "prefetch" action of a Speculation Rules document.
//
// HrefMatches accepts the URL Pattern syntax — `/work/*`, `/posts/*`,
// `/` (exact), `/{kind}/:slug` — anchored to the current origin.
// Cross-origin URLs require an explicit `source: "list"` shape that
// this helper does not yet emit; file an issue if you need it.
//
// Eagerness is required by the spec; an empty value renders an empty
// rules document (the spec requires at least one Eagerness per rule
// and the browser drops rules with empty fields).
type SpeculationRule struct {
	HrefMatches []string
	Eagerness   Eagerness
}

// SpeculationRules groups rules by action. Either slice may be nil
// or empty; the helper omits the corresponding JSON key entirely
// when the slice has no entries (the spec accepts a document with
// only "prefetch" or only "prerender", but rejects an empty array
// for an action that is named).
type SpeculationRules struct {
	Prerender []SpeculationRule
	Prefetch  []SpeculationRule
}

// SpeculationRulesScript returns the inline
// `<script type="speculationrules">{...}</script>` head node for the
// configured rules. An empty rules document (no Prerender + no
// Prefetch entries) returns an empty RawHTML node so callers can
// wire the helper unconditionally and toggle entire rule sets via
// `if condition { rules.Prerender = ... }` rather than a per-call
// branch in the head builder.
//
// JSON-marshal failures (which should be unreachable for the typed
// shape but possible if a future field gains an unmarshalable type)
// also return an empty RawHTML node — a malformed performance hint
// must never break a page render. Mirrors the JSON-LD precedent at
// jsonLDScript.
func SpeculationRulesScript(rules SpeculationRules) view.Node {
	doc := map[string]any{}
	if len(rules.Prerender) > 0 {
		if encoded := encodeRules(rules.Prerender); len(encoded) > 0 {
			doc["prerender"] = encoded
		}
	}
	if len(rules.Prefetch) > 0 {
		if encoded := encodeRules(rules.Prefetch); len(encoded) > 0 {
			doc["prefetch"] = encoded
		}
	}
	if len(doc) == 0 {
		return view.RawHTML{}
	}
	b, err := json.Marshal(doc)
	if err != nil {
		return view.RawHTML{}
	}
	return view.Script{Type: "speculationrules", Body: string(b)}
}

// encodeRules walks a slice of SpeculationRule into the JSON-shaped
// `[]any` the spec expects: each rule becomes
// `{"source":"document","where":{"href_matches":[...]},"eagerness":"..."}`.
// Rules with empty HrefMatches or empty Eagerness are skipped — a
// rule the browser would silently drop should not even appear in
// the emitted JSON, since debugging "no rule fires" is easier when
// devtools shows the rule set actually has the entry.
func encodeRules(rules []SpeculationRule) []any {
	out := make([]any, 0, len(rules))
	for _, r := range rules {
		if len(r.HrefMatches) == 0 || r.Eagerness == "" {
			continue
		}
		out = append(out, map[string]any{
			"source":    "document",
			"where":     map[string]any{"href_matches": r.HrefMatches},
			"eagerness": string(r.Eagerness),
		})
	}
	return out
}
