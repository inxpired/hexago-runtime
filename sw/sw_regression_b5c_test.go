package sw_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/sw"
)

// TestHtmlSWR_OfflineEmptyCacheReturnsFallbackResponse is the regression test
// for issue #2046. When the device is offline and the HTML cache is empty,
// htmlSWR's networkPromise rejects and its .catch returns `cached` which is
// undefined — respondWith(undefined) throws a TypeError.
//
// The fix: the .catch fallback must return a well-formed Response (e.g.
// new Response(”, {status: 503})) instead of the undefined `cached` value
// so respondWith never receives null/undefined.
//
// We validate the generated sw.js source contains the corrected catch
// branch rather than the bare `cached` return that yields undefined.
func TestHtmlSWR_OfflineEmptyCacheReturnsFallbackResponse(t *testing.T) {
	body := sw.Script(sw.Config{
		BuildVersion: "v1",
		HTMLPaths:    []string{"/"},
	})

	// The buggy pattern: .catch(() => cached)
	// When cached is undefined this returns undefined → TypeError.
	if bytes.Contains(body, []byte(".catch(() => cached)")) {
		t.Errorf(
			"htmlSWR still uses .catch(() => cached) — offline+empty-cache will return "+
				"undefined to respondWith(), causing a TypeError.\n"+
				"Fix: return a proper Response fallback (e.g. new Response('', {status:503})) "+
				"when cached is undefined.\nGenerated script:\n%s", body,
		)
	}

	// The fixed pattern must provide a Response object as fallback so the
	// browser never receives null/undefined from respondWith.
	if !bytes.Contains(body, []byte("new Response")) {
		t.Errorf(
			"htmlSWR offline fallback must construct a new Response(...) — "+
				"bare 'cached' is undefined when cache is empty.\nGenerated script:\n%s", body,
		)
	}
}

// TestRegisterScript_ScriptTagBreakout is the regression test for issue #2047.
// RegisterScript embeds scriptURL via fmt.Sprintf with %q, which produces a
// Go/JS double-quoted string but does NOT escape the HTML sequence </script>.
// A scriptURL containing </script> causes Script.Body to carry that substring,
// which the renderer rejects (it validates Script.Body does not contain the
// </script> terminator sequence). This means a user-supplied scriptURL
// containing the sequence crashes the page render with a server-side error.
//
// The fix: sanitize scriptURL before embedding — replace or escape any
// </script> occurrence so the rendered Script.Body is free of the terminator.
// The canonical JS-safe encoding is to replace "</" with "<\/" so the browser
// still parses the string correctly but the literal </script> never appears in
// the inline script element text.
func TestRegisterScript_ScriptTagBreakout(t *testing.T) {
	// A scriptURL containing the </script> terminator sequence.
	// Without the fix, fmt.Sprintf embeds this verbatim into Script.Body,
	// and the renderer returns ErrUnsupportedNode — the page cannot render.
	maliciousURL := `/sw.js</script><script>alert(document.cookie)</script><script>`

	// RegisterScript must NOT return a node that causes the renderer to fail.
	// renderHead will call t.Fatalf if the render errors — so this test's
	// "fail" mode before the fix is a fatal from renderHead, not a
	// subsequent assertion.
	node := sw.RegisterScript(maliciousURL, "/", true)

	// The key property: rendering must succeed (no error from renderer).
	got := renderHead(t, node)

	// The raw </script> sequence must not appear in a way that terminates
	// the inline script element and allows adjacent script injection.
	if strings.Contains(got, `</script>`) && strings.Contains(got, `<script>alert`) {
		t.Errorf(
			"RegisterScript: </script> breakout not sanitized — raw injection payload "+
				"causes script-tag termination.\nURL: %q\nOutput: %s", maliciousURL, got,
		)
	}

	// The registration call must still be present so the SW is actually registered.
	if !strings.Contains(got, "navigator.serviceWorker.register") {
		t.Errorf(
			"RegisterScript: registration call missing after sanitization.\n"+
				"URL: %q\nOutput: %s", maliciousURL, got,
		)
	}
}
