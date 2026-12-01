package sw_test

// Source pins for issue #5919: activate deleted every cache on the origin
// whose name did not end in the build version, so caches the page made and
// caches of a sibling app went with it.
//
// These run wherever the module's tests run. The behaviour itself is executed
// by the source repository's tests: against stand-ins in an embedded JavaScript
// engine, and in headless Chrome where one is installed.

import (
	"strings"
	"testing"
)

// TestScript_CachesNamespacedByRegistrationScope_5919 pins the cache names:
// both start with a prefix built from the registration scope, closed by a
// space so that scope "/" cannot prefix-match scope "/b/".
func TestScript_CachesNamespacedByRegistrationScope_5919(t *testing.T) {
	body := swScript5455(t)
	for _, want := range []string{
		"const CACHE_PREFIX = 'hexago-sw ' + self.registration.scope + ' ';",
		"const HTML_CACHE = CACHE_PREFIX + 'html-' + BUILD_VERSION;",
		"const ASSET_CACHE = CACHE_PREFIX + 'assets-' + BUILD_VERSION;",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("sw.js misses %q (#5919):\n%s", want, body)
		}
	}
}

// TestScript_ActivateDeletesOnlyOwnObsoleteCaches_5919 pins the activate
// filter: a cache is deleted only when this registration owns it and it is
// not one of the current build's two caches.
func TestScript_ActivateDeletesOnlyOwnObsoleteCaches_5919(t *testing.T) {
	body := swScript5455(t)
	want := ".filter((k) => k.startsWith(CACHE_PREFIX) && k !== HTML_CACHE && k !== ASSET_CACHE)"
	if !strings.Contains(body, want) {
		t.Errorf("activate must delete only this registration's obsolete caches, want %q (#5919):\n%s", want, body)
	}
	if got := strings.Count(body, "caches.delete("); got != 1 {
		t.Errorf("sw.js has %d caches.delete( calls, want the one behind the ownership filter (#5919):\n%s", got, body)
	}
}
