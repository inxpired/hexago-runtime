package imagefade_test

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view/imagefade"
)

// TestSafeCSSWidth_AcceptReject pins the CSS-injection guard via the
// public API: well-formed numeric+unit widths emit a scoped width
// class + <style> block; anything else (empty, junk, metacharacter
// injection, bad unit, malformed decimal) is rejected silently — no
// width class, no style block.
func TestSafeCSSWidth_AcceptReject(t *testing.T) {
	accept := []string{"12.5rem", "100px", "50vw", "3fr", "75%", "2em", "10vmin", "5cqw"}
	for _, w := range accept {
		got := renderHTML(t, imagefade.ImageFade("/i.jpg", "alt", imagefade.ImageFadeOpts{Width: w}))
		if !strings.Contains(got, "imagefade-w-") || !strings.Contains(got, "<style>") {
			t.Errorf("Width %q should be accepted (scoped class + <style>); got: %s", w, got)
		}
	}
	reject := []string{"", "abc", "45%}body{color:red", "px", ".5", "1.", "1.2.3", "100 px", "100px;"}
	for _, w := range reject {
		got := renderHTML(t, imagefade.ImageFade("/i.jpg", "alt", imagefade.ImageFadeOpts{Width: w}))
		if strings.Contains(got, "imagefade-w-") {
			t.Errorf("Width %q must be rejected (no scoped width class); got: %s", w, got)
		}
	}
}

// TestHTMLAttrEscape_ViaAlt pins both branches of htmlAttrEscape: a
// plain alt passes through untouched (fast path), while HTML-attribute
// metacharacters are entity-escaped.
func TestHTMLAttrEscape_ViaAlt(t *testing.T) {
	plain := renderHTML(t, imagefade.ImageFade("/i.jpg", "plain alt text", imagefade.ImageFadeOpts{}))
	if !strings.Contains(plain, "plain alt text") {
		t.Errorf("plain alt should pass through unescaped; got: %s", plain)
	}
	esc := renderHTML(t, imagefade.ImageFade("/i.jpg", `a"b&c<d>`, imagefade.ImageFadeOpts{}))
	for _, want := range []string{"&quot;", "&amp;", "&lt;", "&gt;"} {
		if !strings.Contains(esc, want) {
			t.Errorf("alt metacharacter not escaped (missing %s); got: %s", want, esc)
		}
	}
}
