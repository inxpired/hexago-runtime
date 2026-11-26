package sw_test

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/sw"
)

func swScript5455(t *testing.T) string {
	t.Helper()
	return string(sw.Script(sw.Config{
		BuildVersion: "v1",
		HTMLPaths:    []string{"/"},
		AssetPaths:   []string{"/assets/"},
	}))
}

// #5455: the asset path must bind its cache write to event.waitUntil,
// skip partial responses, and swallow a rejected put.
func TestScript_CacheFirst_PutBoundToWaitUntil(t *testing.T) {
	body := swScript5455(t)
	if strings.Contains(body, "cache.put(req, resp.clone());") {
		t.Errorf("cacheFirst still fires a fire-and-forget cache.put")
	}
	start := strings.Index(body, "if (matchAny(url.pathname, ASSET_PATHS))")
	end := strings.Index(body, "if (matchAny(url.pathname, HTML_PATHS))")
	if start < 0 || end < start {
		t.Fatalf("asset branch not found in fetch handler")
	}
	branch := body[start:end]
	if !strings.Contains(branch, "event.waitUntil(") {
		t.Errorf("asset branch does not call event.waitUntil: %s", branch)
	}
	fs := strings.Index(body, "function cacheFirst")
	fe := strings.Index(body, "function htmlSWR")
	if fs < 0 || fe < fs {
		t.Fatalf("cacheFirst not found")
	}
	fn := body[fs:fe]
	if !strings.Contains(fn, "resp.status === 200") {
		t.Errorf("cacheFirst must only cache full 200 responses (206 makes put reject): %s", fn)
	}
	if !strings.Contains(fn, ".catch(") {
		t.Errorf("cacheFirst must swallow a rejected put: %s", fn)
	}
}

// #5456: the HTML bypass keys on the REQUEST HX-Request header, not on
// the response Vary header that full-page responses also carry.
func TestScript_HTMLBypassKeysOnRequestHeaderNotResponseVary(t *testing.T) {
	body := swScript5455(t)
	if strings.Contains(body, "variants.indexOf('hx-request')") || strings.Contains(body, "headers.get('Vary')") {
		t.Errorf("htmlSWR still skips caching on response Vary: HX-Request, which full pages also set")
	}
	i := strings.Index(body, "req.headers.get('HX-Request')")
	j := strings.Index(body, "htmlSWR(req, HTML_CACHE)")
	if i < 0 || j < 0 || i > j {
		t.Errorf("HX-Request request-header bypass must come before htmlSWR in the fetch handler")
	}
	if !strings.Contains(body, "resp.status !== 200") {
		t.Errorf("htmlSWR must not cache non-200 (206) responses")
	}
}
