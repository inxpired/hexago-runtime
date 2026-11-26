package httputil_test

import (
	"testing"

	"github.com/inxpired/hexago-runtime/httputil"
)

// TestComposeQuery_FilterPreserveContract ports the 5 contract tests
// from a real-world list/filter UI reference impl (originally named
// ComposeFilterHref) which proved the chip+search composition
// behavior. These five cases are the load-bearing ones: every list
// page that wires chip filters + a search bar will hit at least one
// of them, so they pin the contract that downstream consumers depend
// on.
//
// The reference impl had the signature
// `ComposeFilterHref(baseHref, status, query string)`; the substrate
// generalizes to `map[string]string` so the same five cases
// materialize as a two-key parameter map.
func TestComposeQuery_FilterPreserveContract(t *testing.T) {
	cases := []struct {
		name   string
		base   string
		params map[string]string
		want   string
	}{
		// Case 1: empty status + empty query → base unchanged
		{
			name:   "empty params returns base unchanged",
			base:   "/orders",
			params: map[string]string{"status": "", "q": ""},
			want:   "/orders",
		},
		// Case 2: status only
		{
			name:   "status only",
			base:   "/orders",
			params: map[string]string{"status": "open", "q": ""},
			want:   "/orders?status=open",
		},
		// Case 3: query only — needs URL encoding
		{
			name:   "query only with space",
			base:   "/orders",
			params: map[string]string{"status": "", "q": "widget co"},
			want:   "/orders?q=widget+co",
		},
		// Case 4: both status and query
		{
			name:   "both status and query",
			base:   "/orders",
			params: map[string]string{"status": "open", "q": "widget"},
			want:   "/orders?q=widget&status=open", // sorted by key
		},
		// Case 5: nil-safe / no params
		{
			name:   "nil params returns base unchanged",
			base:   "/orders",
			params: nil,
			want:   "/orders",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := httputil.ComposeQuery(tc.base, tc.params)
			if got != tc.want {
				t.Errorf("ComposeQuery(%q, %v) = %q, want %q", tc.base, tc.params, got, tc.want)
			}
		})
	}
}

// TestComposeQuery_DeterministicOrder pins the sorted-key contract.
// Map iteration order in Go is randomized, so without explicit
// sorting the same input would produce different output across runs
// — breaking diff-based tests, golden-file regressions, and any
// downstream byte-stable assertion. Three+ keys make the contract
// observable (with 2 keys you'd hit "right order" 50% of the time).
func TestComposeQuery_DeterministicOrder(t *testing.T) {
	params := map[string]string{
		"zebra": "z",
		"alpha": "a",
		"mango": "m",
	}
	want := "/x?alpha=a&mango=m&zebra=z"
	// Run several times to make iteration-order randomness observable
	// if it weren't being sorted.
	for i := range 20 {
		got := httputil.ComposeQuery("/x", params)
		if got != want {
			t.Errorf("iter %d: ComposeQuery(...) = %q, want %q", i, got, want)
		}
	}
}

// TestComposeQuery_URLEncodesValuesAndKeys covers the URL-encoding
// behavior callers need when filter / search values contain reserved
// or non-ASCII characters. Spaces become "+" (form-encoding), "&"
// becomes "%26" (so it can't terminate the param), and unicode
// becomes percent-encoded UTF-8.
func TestComposeQuery_URLEncodesValuesAndKeys(t *testing.T) {
	cases := []struct {
		name   string
		params map[string]string
		want   string
	}{
		{
			name:   "space becomes plus",
			params: map[string]string{"q": "hello world"},
			want:   "/x?q=hello+world",
		},
		{
			name:   "ampersand percent-encoded",
			params: map[string]string{"q": "a&b"},
			want:   "/x?q=a%26b",
		},
		{
			name:   "equals sign percent-encoded",
			params: map[string]string{"q": "x=y"},
			want:   "/x?q=x%3Dy",
		},
		{
			name:   "unicode percent-encoded as utf-8",
			params: map[string]string{"q": "café"},
			want:   "/x?q=caf%C3%A9",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := httputil.ComposeQuery("/x", tc.params)
			if got != tc.want {
				t.Errorf("ComposeQuery(%v) = %q, want %q", tc.params, got, tc.want)
			}
		})
	}
}

// TestComposeQueryOrdered_PreservesCallerOrder pins the contract
// that distinguishes the Ordered variant from the sorted default:
// pairs come out in the order the caller supplied them. This is the
// human-readable-URL case (operators reading server logs prefer
// "?status=open&q=widget" because status is the more salient filter,
// even though "q" sorts first alphabetically).
func TestComposeQueryOrdered_PreservesCallerOrder(t *testing.T) {
	cases := []struct {
		name string
		base string
		kvs  []string
		want string
	}{
		{
			name: "no kvs returns base",
			base: "/x",
			kvs:  nil,
			want: "/x",
		},
		{
			name: "single pair",
			base: "/x",
			kvs:  []string{"status", "open"},
			want: "/x?status=open",
		},
		{
			name: "two pairs preserve order (status first)",
			base: "/x",
			kvs:  []string{"status", "open", "q", "widget"},
			want: "/x?status=open&q=widget",
		},
		{
			name: "three pairs preserve order (z first, a last)",
			base: "/x",
			kvs:  []string{"zebra", "z", "mango", "m", "alpha", "a"},
			want: "/x?zebra=z&mango=m&alpha=a",
		},
		{
			name: "empty value skipped, order preserved among rest",
			base: "/x",
			kvs:  []string{"status", "", "q", "x"},
			want: "/x?q=x",
		},
		{
			name: "all empty values returns base unchanged",
			base: "/x",
			kvs:  []string{"status", "", "q", ""},
			want: "/x",
		},
		{
			name: "odd-length: trailing key dropped",
			base: "/x",
			kvs:  []string{"status", "open", "page"},
			want: "/x?status=open",
		},
		{
			name: "single trailing key alone returns base",
			base: "/x",
			kvs:  []string{"status"},
			want: "/x",
		},
		{
			name: "values get URL-encoded (space → plus)",
			base: "/x",
			kvs:  []string{"q", "widget co"},
			want: "/x?q=widget+co",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := httputil.ComposeQueryOrdered(tc.base, tc.kvs...)
			if got != tc.want {
				t.Errorf("ComposeQueryOrdered(%q, %v) = %q, want %q", tc.base, tc.kvs, got, tc.want)
			}
		})
	}
}

// TestPreserveAndAppend covers the pager BaseHref use case: given
// the current chip+search+page URL, produce the href that flips one
// param while preserving all the others. The crucial behaviors are
// (a) parse-and-rebuild (not naive concat — handles the
// no-query-yet case correctly), (b) replace-not-duplicate when the
// key already exists (otherwise pagers append &page=2 to URLs that
// already have &page=1, producing duplicates), and (c) clear-on-
// empty so callers can drop a filter without a separate API.
func TestPreserveAndAppend(t *testing.T) {
	cases := []struct {
		name       string
		currentURL string
		key        string
		value      string
		want       string
	}{
		{
			name:       "no query yet, append page",
			currentURL: "/orders",
			key:        "page",
			value:      "2",
			want:       "/orders?page=2",
		},
		{
			name:       "existing other param, merge with sorted output",
			currentURL: "/orders?status=open",
			key:        "page",
			value:      "2",
			want:       "/orders?page=2&status=open",
		},
		{
			name:       "key already present is replaced not duplicated",
			currentURL: "/orders?status=open&page=1",
			key:        "page",
			value:      "3",
			want:       "/orders?page=3&status=open",
		},
		{
			name:       "empty value clears the key",
			currentURL: "/orders?status=open&q=x",
			key:        "q",
			value:      "",
			want:       "/orders?status=open",
		},
		{
			name:       "empty value on URL without that key is a no-op",
			currentURL: "/orders?status=open",
			key:        "q",
			value:      "",
			want:       "/orders?status=open",
		},
		{
			name:       "empty value clearing the only key drops the question mark",
			currentURL: "/orders?q=x",
			key:        "q",
			value:      "",
			want:       "/orders",
		},
		{
			name:       "fragment preserved",
			currentURL: "/orders#top",
			key:        "page",
			value:      "2",
			want:       "/orders?page=2#top",
		},
		{
			name:       "fragment preserved with existing query",
			currentURL: "/orders?status=open#top",
			key:        "page",
			value:      "2",
			want:       "/orders?page=2&status=open#top",
		},
		{
			name:       "value with space gets URL-encoded",
			currentURL: "/orders",
			key:        "q",
			value:      "widget co",
			want:       "/orders?q=widget+co",
		},
		{
			name:       "absolute URL with host preserved",
			currentURL: "https://example.com/orders?status=open",
			key:        "page",
			value:      "2",
			want:       "https://example.com/orders?page=2&status=open",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := httputil.PreserveAndAppend(tc.currentURL, tc.key, tc.value)
			if got != tc.want {
				t.Errorf("PreserveAndAppend(%q, %q, %q) = %q, want %q",
					tc.currentURL, tc.key, tc.value, got, tc.want)
			}
		})
	}
}

// TestPreserveAndAppend_UnparseableURL_FallsBackToNaiveAppend
// covers the defensive fallback path: when url.Parse rejects the
// input (which it occasionally does for malformed escapes / invalid
// ports / leading "%"), the helper falls back to a naive concat
// rather than panicking. The fallback isn't pretty but it gives
// callers *something* — better than a crash in a render path.
//
// The "%" input triggers Go's "invalid URL escape" error from
// url.Parse, exercising the err-branch in PreserveAndAppend.
func TestPreserveAndAppend_UnparseableURL_FallsBackToNaiveAppend(t *testing.T) {
	cases := []struct {
		name       string
		currentURL string
		key        string
		value      string
		want       string
	}{
		{
			name:       "unparseable URL with no query — fallback appends with ?",
			currentURL: "%",
			key:        "page",
			value:      "2",
			want:       "%?page=2",
		},
		{
			name:       "unparseable URL containing ? — fallback appends with &",
			currentURL: "%?existing=v",
			key:        "page",
			value:      "2",
			want:       "%?existing=v&page=2",
		},
		{
			name:       "unparseable URL with empty value — returned unchanged",
			currentURL: "%",
			key:        "page",
			value:      "",
			want:       "%",
		},
		{
			name:       "unparseable URL value gets URL-encoded in fallback",
			currentURL: "%",
			key:        "q",
			value:      "a b",
			want:       "%?q=a+b",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := httputil.PreserveAndAppend(tc.currentURL, tc.key, tc.value)
			if got != tc.want {
				t.Errorf("PreserveAndAppend(%q, %q, %q) = %q, want %q",
					tc.currentURL, tc.key, tc.value, got, tc.want)
			}
		})
	}
}

// TestComposeQuery_EmptyBaseHref documents the contract for an
// empty base href: the function does NOT prepend a host or scheme,
// it just returns "?...". This is the "give me a query-string-only
// fragment" use case (e.g., HTMX `hx-vals` shapes that take a bare
// query). Pinning the behavior keeps it from drifting if someone
// later adds a "must start with /" check.
func TestComposeQuery_EmptyBaseHref(t *testing.T) {
	got := httputil.ComposeQuery("", map[string]string{"q": "x"})
	want := "?q=x"
	if got != want {
		t.Errorf("ComposeQuery(\"\", ...) = %q, want %q", got, want)
	}

	// And empty base + empty params still returns "" — i.e. the
	// "no params" early-out wins regardless of base shape.
	got2 := httputil.ComposeQuery("", nil)
	if got2 != "" {
		t.Errorf("ComposeQuery(\"\", nil) = %q, want %q", got2, "")
	}
}

// TestComposeQuery_BaseHrefWithExistingQueryOrFragment is the regression
// test for issue #2007: when baseHref already contains a "?" query string
// the naive "baseHref + ?" produces a double-? URL; when it contains a "#"
// fragment the appended query lands inside the fragment and is silently
// dropped. Both are fixed by url.Parse-based composition matching
// PreserveAndAppend's behavior.
func TestComposeQuery_BaseHrefWithExistingQueryOrFragment(t *testing.T) {
	cases := []struct {
		name   string
		base   string
		params map[string]string
		want   string
	}{
		{
			name:   "existing query appends with ampersand not double-question-mark",
			base:   "/orders?page=1",
			params: map[string]string{"status": "open"},
			want:   "/orders?page=1&status=open",
		},
		{
			name:   "existing query merges multiple new params (sorted)",
			base:   "/orders?page=2",
			params: map[string]string{"status": "open", "q": "widget"},
			want:   "/orders?page=2&q=widget&status=open",
		},
		{
			name:   "fragment-only base inserts query before fragment",
			base:   "/orders#results",
			params: map[string]string{"status": "open"},
			want:   "/orders?status=open#results",
		},
		{
			name:   "existing query and fragment both handled correctly",
			base:   "/orders?page=1#results",
			params: map[string]string{"status": "open"},
			want:   "/orders?page=1&status=open#results",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := httputil.ComposeQuery(tc.base, tc.params)
			if got != tc.want {
				t.Errorf("ComposeQuery(%q, %v) = %q, want %q", tc.base, tc.params, got, tc.want)
			}
		})
	}
}

// TestComposeQueryOrdered_DuplicateKeys_2292 is the failing-first regression test
// for issue #2292. When baseHref already contains a key and kvs also provides
// a new value for that same key, ComposeQueryOrdered must emit only the kvs value
// (last-writer wins), not both values — duplicate keys in a query string produce
// undefined behavior in many consumers and break filter-state management.
//
// Design property: keys supplied in kvs override any same-named keys already
// present in baseHref's query string.
func TestComposeQueryOrdered_DuplicateKeys_2292(t *testing.T) {
	cases := []struct {
		name string
		base string
		kvs  []string
		want string
	}{
		{
			name: "override existing key — single param",
			base: "/orders?page=1",
			kvs:  []string{"page", "2"},
			want: "/orders?page=2",
		},
		{
			name: "override existing key — keep other params from base",
			base: "/orders?status=open&page=1",
			kvs:  []string{"page", "3"},
			want: "/orders?status=open&page=3",
		},
		{
			name: "caller-order kvs override base key",
			base: "/orders?q=old",
			kvs:  []string{"status", "open", "q", "new"},
			want: "/orders?status=open&q=new",
		},
		{
			name: "duplicate key within kvs itself — last value wins",
			base: "/orders",
			kvs:  []string{"page", "1", "page", "2"},
			want: "/orders?page=2",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := httputil.ComposeQueryOrdered(tc.base, tc.kvs...)
			if got != tc.want {
				t.Errorf("ComposeQueryOrdered(%q, %v) = %q, want %q (#2292)",
					tc.base, tc.kvs, got, tc.want)
			}
		})
	}
}

// TestComposeQueryOrdered_BaseHrefWithExistingQueryOrFragment is the
// regression test for issue #2007 on the Ordered variant.
func TestComposeQueryOrdered_BaseHrefWithExistingQueryOrFragment(t *testing.T) {
	cases := []struct {
		name string
		base string
		kvs  []string
		want string
	}{
		{
			name: "existing query appends with ampersand not double-question-mark",
			base: "/orders?page=1",
			kvs:  []string{"status", "open"},
			want: "/orders?page=1&status=open",
		},
		{
			name: "fragment-only base inserts query before fragment",
			base: "/orders#results",
			kvs:  []string{"status", "open"},
			want: "/orders?status=open#results",
		},
		{
			name: "existing query and fragment both handled correctly",
			base: "/orders?page=1#results",
			kvs:  []string{"status", "open"},
			want: "/orders?page=1&status=open#results",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := httputil.ComposeQueryOrdered(tc.base, tc.kvs...)
			if got != tc.want {
				t.Errorf("ComposeQueryOrdered(%q, %v) = %q, want %q", tc.base, tc.kvs, got, tc.want)
			}
		})
	}
}
