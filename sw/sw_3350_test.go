package sw_test

// Regression tests for issue #3350: on a cold-cache first visit, htmlSWR's
// two independent cachePromise.then() chains each called fetch(req) — one to
// serve the page (responsePromise) and a separate one to populate the cache
// (bgCachePut). That fired two parallel network requests to the same URL, and
// the response returned to the page was never cache.put, so the bytes served
// to the user and the bytes stored in the cache could diverge if server state
// changed between the two requests.
//
// The fix routes both promises through a single coordinated 'plan' chain: the
// cache-miss path fetches once, serves that response, and caches a *clone* of
// the very same response; the background write only issues its own fetch when
// revalidating a warm-cache hit.
//
// These tests validate the emitted JS source text (the sw package's tests are
// source-text assertions, not a JS runtime). The two design invariants pinned
// here are: (1) the served response is the source of the cached bytes on a
// cold miss — proven by cloning the served response for the cache; and (2) the
// background cache-write does not unconditionally fetch — its fetch is gated on
// a warm-cache revalidation, so a cold miss issues no second request.

import (
	"bytes"
	"testing"

	"github.com/inxpired/hexago-runtime/sw"
)

// TestScript_HtmlSWR_ColdMissCachesServedResponseClone pins invariant (1):
// on a cache miss the response served to the page is cloned to populate the
// cache, so served-vs-cached can never diverge. If a future refactor reverts
// to a separate background fetch for the cold-miss cache write, the served
// response would no longer be the source of the cached bytes and this clone
// disappears from the response-serving path.
func TestScript_HtmlSWR_ColdMissCachesServedResponseClone(t *testing.T) {
	body := sw.Script(sw.Config{
		BuildVersion: "v1",
		HTMLPaths:    []string{"/"},
		AssetPaths:   []string{"/assets/"},
	})

	if !bytes.Contains(body, []byte("resp.clone()")) {
		t.Errorf("htmlSWR must cache a clone of the response served to the page on a "+
			"cold miss (served==cached, #3350) — resp.clone() missing:\n%s", body)
	}
}

// TestScript_HtmlSWR_BackgroundFetchIsConditional pins invariant (2): the
// background cache-write must NOT unconditionally fetch(req). The pre-fix
// bgCachePut opened with `const resp = await fetch(req)` at the top of its
// .then() — an unconditional network request on every HTML nav, doubling up
// with the responsePromise fetch on a cold cache. The fix gates the background
// fetch on a warm-cache revalidation via the `revalidate` flag; a cold miss
// reuses the already-served response's clone instead of fetching again.
func TestScript_HtmlSWR_BackgroundFetchIsConditional(t *testing.T) {
	body := sw.Script(sw.Config{
		BuildVersion: "v1",
		HTMLPaths:    []string{"/"},
	})

	// The background fetch is guarded by the revalidate flag — proving a
	// cold miss does not trigger a second, independent network request.
	if !bytes.Contains(body, []byte("p.revalidate ?")) {
		t.Errorf("htmlSWR background cache-write must gate its fetch on a warm-cache "+
			"revalidation (no unconditional second fetch on a cold miss, #3350):\n%s", body)
	}

	// Guard against a regression to the old shape where the background chain
	// and the response chain were two independent cachePromise.then() chains
	// that each fetched. In the fix both the served response and the
	// background cache-write derive from ONE shared plan, so `plan.then(`
	// appears exactly twice (responsePromise + bgCachePut) and there is no
	// second, independent cache-lookup-and-fetch chain.
	if got := bytes.Count(body, []byte("plan.then(")); got != 2 {
		t.Errorf("htmlSWR must derive both the served response and the background "+
			"cache-write from a single coordinated plan (got %d plan.then(, want 2) "+
			"so a cold miss issues one fetch (#3350):\n%s", got, body)
	}
}
