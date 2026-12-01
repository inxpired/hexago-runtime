package sw_test

// Source pins for issue #5922: htmlSWR kept serving a cached page after the
// server answered 404, 410 or no-store for it, because the background
// revalidation returned early and never deleted the entry.
//
// These run wherever the module's tests run. The behaviour itself is executed
// by the source repository's tests: against stand-ins in an embedded JavaScript
// engine, and in headless Chrome where one is installed.

import (
	"strings"
	"testing"
)

// TestScript_HtmlSWR_EvictsPagesNoLongerServed_5922 pins the order of the
// revalidation decisions: a transient answer is kept first, then a refused,
// redirected or uncacheable one deletes the entry, and only a full 200 is
// written.
func TestScript_HtmlSWR_EvictsPagesNoLongerServed_5922(t *testing.T) {
	body := swScript5455(t)
	start := strings.Index(body, "function htmlSWR")
	end := strings.Index(body, "self.addEventListener('fetch'")
	if start < 0 || end < start {
		t.Fatalf("htmlSWR not found:\n%s", body)
	}
	fn := body[start:end]

	last := -1
	for _, step := range []string{
		"if (!resp || resp.status >= 500) return;",
		"const refused = resp.status === 401 || resp.status === 403 || resp.status === 404 || resp.status === 410;",
		"const redirected = resp.type === 'opaqueredirect' || resp.redirected;",
		"if (refused || redirected || (resp.ok && cacheControlPrivate(resp))) {",
		"await p.cache.delete(req, {ignoreVary: true});",
		"if (resp.status !== 200) return;",
		"await p.cache.put(req, resp);",
	} {
		i := strings.Index(fn, step)
		if i < 0 {
			t.Fatalf("htmlSWR misses %q (#5922):\n%s", step, fn)
		}
		if i < last {
			t.Errorf("htmlSWR runs %q out of order (#5922):\n%s", step, fn)
		}
		last = i
	}
}
