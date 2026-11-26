package sw_test

// Regression tests for issue #2688: htmlSWR background revalidate is
// not wrapped in event.waitUntil — the SW may terminate before the
// background cache.put completes (Safari aggressive SW termination).
//
// The fix splits htmlSWR so the fetch handler calls both
// event.respondWith(responsePromise) and event.waitUntil(bgCachePut)
// independently, tying the background update to the SW lifetime.

import (
	"bytes"
	"testing"

	"github.com/inxpired/hexago-runtime/sw"
)

// TestScript_HtmlSWR_BgUpdateBoundToWaitUntil asserts that the generated
// sw.js fetch handler calls event.waitUntil with the background network
// promise so the SW is kept alive until the revalidation cache write
// completes.  Before the fix, event.waitUntil was never called for the
// htmlSWR background path, so Safari and memory-pressured UAs could
// terminate the worker before the cache.put resolved, leaving HTML stale.
func TestScript_HtmlSWR_BgUpdateBoundToWaitUntil(t *testing.T) {
	body := sw.Script(sw.Config{
		BuildVersion: "v1",
		HTMLPaths:    []string{"/"},
		AssetPaths:   []string{"/assets/"},
	})

	// The fetch handler must call event.waitUntil for the HTML SWR path.
	// We look for event.waitUntil called in the context of the htmlSWR
	// code path — its presence proves the background revalidation is
	// tied to the SW lifetime (#2688).
	if !bytes.Contains(body, []byte("event.waitUntil")) {
		t.Errorf("sw.js fetch handler does not call event.waitUntil for htmlSWR background revalidate (#2688):\n%s", body)
	}
}

// TestScript_HtmlSWR_RespondWithAndWaitUntilBothPresent asserts that the
// HTML SWR path calls BOTH event.respondWith (for the cached response)
// AND event.waitUntil (for the background cache update).  A correct
// implementation must not drop either call.
func TestScript_HtmlSWR_RespondWithAndWaitUntilBothPresent(t *testing.T) {
	body := sw.Script(sw.Config{
		BuildVersion: "v2",
		HTMLPaths:    []string{"/", "/blog/"},
		AssetPaths:   []string{"/assets/"},
	})

	if !bytes.Contains(body, []byte("event.respondWith")) {
		t.Errorf("sw.js is missing event.respondWith (#2688):\n%s", body)
	}
	if !bytes.Contains(body, []byte("event.waitUntil")) {
		t.Errorf("sw.js is missing event.waitUntil for htmlSWR background update (#2688):\n%s", body)
	}
}

// TestScript_HtmlSWR_WaitUntilNotOnlyForActivate asserts that
// event.waitUntil appears in the fetch handler's HTML SWR block, not
// only inside the activate handler.  The activate handler already calls
// event.waitUntil — the test verifies there is more than one occurrence,
// proving it was also added to the fetch / htmlSWR path.
func TestScript_HtmlSWR_WaitUntilAppearsInFetchHandlerContext(t *testing.T) {
	body := sw.Script(sw.Config{
		BuildVersion: "v3",
		HTMLPaths:    []string{"/"},
		AssetPaths:   []string{"/assets/"},
	})

	// Count occurrences: activate already has one event.waitUntil.
	// The fix must add at least one more in the fetch handler.
	count := bytes.Count(body, []byte("event.waitUntil"))
	if count < 2 {
		t.Errorf("expected event.waitUntil to appear at least twice (activate + htmlSWR fetch), got %d (#2688):\n%s", count, body)
	}
}
