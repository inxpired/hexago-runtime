// Package httputil provides small URL-composition helpers for Hexago
// projects. The helpers exist because every list-page UI that ships
// chip filters + a search bar + a pager has to compose href values
// like "?status=open&q=widget&page=2" while preserving whichever
// params the surrounding controls already set. Hand-rolled string
// concatenation gets that wrong subtly (extra "?", dropped "&",
// unescaped spaces, double-encoded colons), so ship it as substrate.
//
// Why a runtime package: a reference admin handler introduced a private
// ComposeFilterHref + inline queryEscape pair on a single list page;
// every subsequent list page wanted the same helper. Lift it once,
// here, with a stable contract and full test coverage so future
// list-page work doesn't re-derive the URL-composition rules.
//
// Hexagonal-architecture note: this is a substrate primitive
// (utility, not abstraction). Domain code never imports it; HTTP
// handlers and HTML-render templates that build hrefs do. There is
// no Port to define — URL composition is a pure function of the
// inputs.
//
// Scope (today): three helpers covering the chip / search / pager
// composition shapes of a list page. A
// `BaseHrefBuilder` chain is intentionally NOT included — that
// belongs in the typed filterbar.FilterBar builder codegen (issue #444), which
// will use this package internally.
package httputil

import (
	"net/url"
	"sort"
	"strings"
)

// ComposeQuery appends URL-encoded params to baseHref and returns
// the composed URL. Empty values (zero-length strings) are skipped
// so callers can pass conditional filters without pre-filtering the
// map. Keys are emitted in sorted order so generated URLs are
// deterministic — important for diff-based tests and reproducible
// HTML output.
//
// When the resulting param set is empty (no params, or every value
// was the empty string) the function returns baseHref unchanged.
//
// baseHref may already carry a query string ("?existing=v") or a
// fragment ("#anchor"): the new params are appended to the existing
// query (via "&"), and any fragment is preserved. The URL is composed
// via [url.Parse] so that both cases are handled correctly — naive
// string concatenation with "?" would produce a double-? or place the
// query inside the fragment.
//
// Examples:
//
//	ComposeQuery("/orders", nil)
//	  → "/orders"
//	ComposeQuery("/orders", map[string]string{})
//	  → "/orders"
//	ComposeQuery("/orders", map[string]string{"status": "open"})
//	  → "/orders?status=open"
//	ComposeQuery("/orders", map[string]string{"status": "open", "q": "widget co"})
//	  → "/orders?q=widget+co&status=open"   (sorted by key)
//	ComposeQuery("/orders", map[string]string{"status": "", "q": "x"})
//	  → "/orders?q=x"                      (empty values skipped)
//	ComposeQuery("/orders?page=1", map[string]string{"status": "open"})
//	  → "/orders?page=1&status=open"        (existing query preserved)
//	ComposeQuery("/orders#top", map[string]string{"status": "open"})
//	  → "/orders?status=open#top"           (fragment preserved)
//
// Use ComposeQueryOrdered when caller order matters (e.g., human-
// readable URLs that prefer "?status=open&q=widget" over the
// alphabetical "?q=widget&status=open").
func ComposeQuery(baseHref string, params map[string]string) string {
	if len(params) == 0 {
		return baseHref
	}
	keys := make([]string, 0, len(params))
	for k, v := range params {
		if v == "" {
			continue
		}
		keys = append(keys, k)
	}
	if len(keys) == 0 {
		return baseHref
	}
	sort.Strings(keys)
	return appendQueryToHref(baseHref, func(q url.Values) {
		for _, k := range keys {
			q.Set(k, params[k])
		}
	})
}

// ComposeQueryOrdered is the variant of ComposeQuery with caller-
// controlled param order. Pass key/value pairs as alternating
// arguments: ComposeQueryOrdered("/x", "status", "open", "q", "y")
// produces "/x?status=open&q=y" (status first, regardless of
// alphabetic order).
//
// Empty values are skipped just like ComposeQuery. An odd-length
// kvs slice silently drops the trailing key — this is the same
// permissive behavior `url.Values` uses for callers that build
// pairs from conditional code paths.
//
// baseHref may already carry a query string or fragment — both are
// handled correctly via [url.Parse] (see [ComposeQuery] for details).
// Keys supplied in kvs override any same-named key already present in
// baseHref's query string (last-writer-wins within kvs itself for
// duplicate keys — the last value for a given key in the kvs slice
// appears in the output). This prevents the double-key URLs that
// occurred when a pager re-applied "page=N" to a URL that already
// carried "page=M" (#2292).
//
// Examples:
//
//	ComposeQueryOrdered("/orders")
//	  → "/orders"
//	ComposeQueryOrdered("/orders", "status", "open")
//	  → "/orders?status=open"
//	ComposeQueryOrdered("/orders", "status", "open", "q", "widget co")
//	  → "/orders?status=open&q=widget+co"
//	ComposeQueryOrdered("/orders", "status", "", "q", "x")
//	  → "/orders?q=x"                    (empty value skipped)
//	ComposeQueryOrdered("/orders", "status")
//	  → "/orders"                       (odd-length: trailing key dropped)
//	ComposeQueryOrdered("/orders?page=1", "page", "2")
//	  → "/orders?page=2"                (kvs overrides baseHref key)
func ComposeQueryOrdered(baseHref string, kvs ...string) string {
	if len(kvs) < 2 {
		return baseHref
	}

	// First pass: determine which keys kvs provides and what their last
	// non-empty value is. This governs which baseHref params are stripped
	// to avoid duplicates (#2292).
	kvsKeys := make(map[string]bool, len(kvs)/2)
	for i := 0; i+1 < len(kvs); i += 2 {
		k, v := kvs[i], kvs[i+1]
		if v != "" {
			kvsKeys[k] = true
		}
	}

	// Second pass: build the kvs output in caller order, emitting each key
	// only at its LAST occurrence (last-writer-wins for duplicates).
	// Walk backwards to record each key's last valid position.
	lastPos := make(map[string]int, len(kvs)/2)
	for i := 0; i+1 < len(kvs); i += 2 {
		if kvs[i+1] != "" {
			lastPos[kvs[i]] = i
		}
	}
	newParts := make([]string, 0, len(kvsKeys))
	for i := 0; i+1 < len(kvs); i += 2 {
		k, v := kvs[i], kvs[i+1]
		if v == "" {
			continue
		}
		if lastPos[k] != i {
			// Not the last occurrence — skip this duplicate.
			continue
		}
		newParts = append(newParts, url.QueryEscape(k)+"="+url.QueryEscape(v))
	}
	if len(newParts) == 0 {
		return baseHref
	}
	newQuery := strings.Join(newParts, "&")
	return appendOrderedQueryToHrefDedup(baseHref, newQuery, kvsKeys)
}

// appendOrderedQueryToHrefDedup appends newQuery to baseHref while removing
// any keys from baseHref's existing query that appear in overrideKeys.
// This prevents duplicate-key URLs when callers supply kvs entries that
// already exist in baseHref (#2292). Caller order of newQuery is preserved.
func appendOrderedQueryToHrefDedup(baseHref, newQuery string, overrideKeys map[string]bool) string {
	u, err := url.Parse(baseHref)
	if err != nil {
		// Defensive fallback — no dedup possible without parsing.
		sep := "?"
		if strings.Contains(baseHref, "?") {
			sep = "&"
		}
		return baseHref + sep + newQuery
	}
	// If baseHref has no existing query, just set the new one.
	if u.RawQuery == "" {
		u.RawQuery = newQuery
		return u.String()
	}
	// Strip overridden keys from the existing baseHref query, preserving
	// the order of the remaining params.
	existing := u.RawQuery
	var filteredParts []string
	for part := range strings.SplitSeq(existing, "&") {
		if part == "" {
			continue
		}
		// Extract the key from the encoded part (key=value or bare key).
		key, _, _ := strings.Cut(part, "=")
		decodedKey, _ := url.QueryUnescape(key)
		if overrideKeys[decodedKey] {
			// This key is being overridden by kvs — drop it.
			continue
		}
		filteredParts = append(filteredParts, part)
	}
	combined := newQuery
	if len(filteredParts) > 0 {
		combined = strings.Join(filteredParts, "&") + "&" + newQuery
	}
	u.RawQuery = combined
	return u.String()
}

// appendQueryToHref parses baseHref, calls setParams to populate
// additional query params into the existing query values, then returns
// the reconstructed URL string. Using url.Parse ensures an existing
// query string is appended to (not doubled with a second "?") and an
// existing fragment is preserved (not buried after the new query).
//
// The query is built by merging existing params with new ones added by
// setParams. url.Values.Encode sorts keys for determinism — this is the
// correct behavior for ComposeQuery (sorted order is the documented contract).
//
// Fallback: if url.Parse returns an error (extremely rare — Go's parser
// accepts almost any byte sequence), fall back to naive append so
// callers get something rather than an empty string.
func appendQueryToHref(baseHref string, setParams func(url.Values)) string {
	u, err := url.Parse(baseHref)
	if err != nil {
		// Defensive: url.Parse rarely errors; fall back to naive append.
		var b strings.Builder
		b.WriteString(baseHref)
		b.WriteByte('?')
		q := url.Values{}
		setParams(q)
		b.WriteString(q.Encode())
		return b.String()
	}
	q := u.Query()
	setParams(q)
	u.RawQuery = q.Encode()
	return u.String()
}

// PreserveAndAppend takes an existing URL (which may or may not
// already include a query string) and returns a new URL with
// `key=value` set or replaced, preserving every other existing
// param. The pager's BaseHref composition is the canonical use:
// "given the current chip+search URL, what's the href that flips
// the page param to N while keeping every other filter intact?"
//
// Behavior:
//   - currentURL with no query string → "currentURL?key=value"
//   - currentURL with existing other params → params merged,
//     output query keys are sorted for determinism
//   - currentURL already containing key → value is replaced (not appended)
//   - empty value → key is REMOVED from the output (caller's way to clear a filter)
//   - currentURL with a fragment (#anchor) → fragment is preserved
//   - unparseable currentURL → falls back to naive append (best-effort);
//     Go's url.Parse is extremely permissive, so this case is rare in practice
//
// Examples:
//
//	PreserveAndAppend("/orders", "page", "2")
//	  → "/orders?page=2"
//	PreserveAndAppend("/orders?status=open", "page", "2")
//	  → "/orders?page=2&status=open"
//	PreserveAndAppend("/orders?status=open&page=1", "page", "3")
//	  → "/orders?page=3&status=open"      (replace, not duplicate)
//	PreserveAndAppend("/orders?status=open&q=x", "q", "")
//	  → "/orders?status=open"             (empty value clears)
//	PreserveAndAppend("/orders#top", "page", "2")
//	  → "/orders?page=2#top"              (fragment preserved)
func PreserveAndAppend(currentURL, key, value string) string {
	u, err := url.Parse(currentURL)
	if err != nil {
		// Extremely defensive: url.Parse rarely returns a non-nil
		// error in practice (it accepts almost any byte sequence).
		// Fall back to naive append so callers get *something*
		// rather than crashing on a malformed input.
		if value == "" {
			return currentURL
		}
		sep := "?"
		if strings.Contains(currentURL, "?") {
			sep = "&"
		}
		return currentURL + sep + url.QueryEscape(key) + "=" + url.QueryEscape(value)
	}
	q := u.Query()
	if value == "" {
		q.Del(key)
	} else {
		q.Set(key, value)
	}
	// url.Values.Encode sorts keys for determinism — exactly the
	// behavior we want so PreserveAndAppend output is stable across
	// runs and across map-iteration order.
	u.RawQuery = q.Encode()
	return u.String()
}
