package streaming_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/streaming"
	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/htmltmpl"
)

// flushlessRecorder wraps httptest.ResponseRecorder but explicitly
// hides the Flush method via type assertion. Used to test the
// ErrNoFlusher path.
type flushlessRecorder struct {
	rec *httptest.ResponseRecorder
}

func (f *flushlessRecorder) Header() http.Header         { return f.rec.Header() }
func (f *flushlessRecorder) Write(b []byte) (int, error) { return f.rec.Write(b) }
func (f *flushlessRecorder) WriteHeader(c int)           { f.rec.WriteHeader(c) }

// simplePage returns a minimal Page node usable as the Shell input.
func simplePage(bodyText string) view.Node {
	return view.Page{
		Title: "test",
		Lang:  "en",
		Head:  []view.Node{view.Meta{Charset: "utf-8"}},
		Body:  []view.Node{view.RawHTML{HTML: bodyText}},
	}
}

func TestShell_NoFlusherErrors(t *testing.T) {
	rec := &flushlessRecorder{rec: httptest.NewRecorder()}
	rend := htmltmpl.New()
	_, err := streaming.Shell(context.Background(), rec, rend, simplePage(`<div id="hero"></div>`))
	if !errors.Is(err, streaming.ErrNoFlusher) {
		t.Errorf("err = %v want ErrNoFlusher", err)
	}
}

func TestShell_WritesPrefixAndRuntimeStopsBeforeBodyClose(t *testing.T) {
	rec := httptest.NewRecorder()
	rend := htmltmpl.New()
	_, err := streaming.Shell(context.Background(), rec, rend, simplePage(`<div id="hero">skel</div>`))
	if err != nil {
		t.Fatalf("Shell: %v", err)
	}
	got := rec.Body.String()
	if !strings.Contains(got, "<!doctype") && !strings.Contains(got, "<!DOCTYPE") {
		t.Errorf("missing doctype: %s", got)
	}
	if !strings.Contains(got, `<div id="hero">skel</div>`) {
		t.Errorf("body content not flushed: %s", got)
	}
	if !strings.Contains(got, "__streamSlot") {
		t.Errorf("runtime not injected: %s", got)
	}
	if strings.Contains(got, "</body>") {
		t.Errorf("</body> leaked into shell write — Close should hold it: %s", got)
	}
	if strings.Contains(got, "</html>") {
		t.Errorf("</html> leaked into shell write — Close should hold it: %s", got)
	}
}

func TestShell_DefaultsContentType(t *testing.T) {
	rec := httptest.NewRecorder()
	rend := htmltmpl.New()
	_, err := streaming.Shell(context.Background(), rec, rend, simplePage(`<div></div>`))
	if err != nil {
		t.Fatalf("Shell: %v", err)
	}
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/html") {
		t.Errorf("Content-Type = %q want text/html*", got)
	}
}

func TestShell_PreservesCallerContentType(t *testing.T) {
	rec := httptest.NewRecorder()
	rec.Header().Set("Content-Type", "text/html; charset=us-ascii")
	rend := htmltmpl.New()
	_, err := streaming.Shell(context.Background(), rec, rend, simplePage(`<div></div>`))
	if err != nil {
		t.Fatalf("Shell: %v", err)
	}
	if got := rec.Header().Get("Content-Type"); got != "text/html; charset=us-ascii" {
		t.Errorf("Content-Type = %q want preserved us-ascii", got)
	}
}

func TestShell_NoNonceByDefault(t *testing.T) {
	// Back-compat: without WithNonce, the injected runtime <script> carries
	// no nonce attribute — byte-identical to the pre-#3348 output.
	rec := httptest.NewRecorder()
	rend := htmltmpl.New()
	_, err := streaming.Shell(context.Background(), rec, rend, simplePage(`<div id="hero"></div>`))
	if err != nil {
		t.Fatalf("Shell: %v", err)
	}
	got := rec.Body.String()
	if !strings.Contains(got, "<script>function __streamSlot") {
		t.Errorf("expected bare <script> runtime tag without WithNonce; got: %s", got)
	}
	if strings.Contains(got, "nonce=") {
		t.Errorf("nonce attribute emitted without WithNonce; got: %s", got)
	}
}

func TestShell_WithNonceOnRuntimeScript(t *testing.T) {
	// #3348: the injected runtime <script> must carry the CSP nonce so a
	// nonce-based Content-Security-Policy allows it (otherwise the browser
	// blocks __streamSlot and skeletons never render).
	rec := httptest.NewRecorder()
	rend := htmltmpl.New()
	_, err := streaming.Shell(context.Background(), rec, rend, simplePage(`<div id="hero"></div>`), streaming.WithNonce("abc123=="))
	if err != nil {
		t.Fatalf("Shell: %v", err)
	}
	got := rec.Body.String()
	if !strings.Contains(got, `<script nonce="abc123==">function __streamSlot`) {
		t.Errorf("runtime <script> missing nonce attribute; got: %s", got)
	}
}

func TestStreamer_ChunkWithNonce(t *testing.T) {
	// #3348: each Chunk's inline <script> must also carry the nonce so the
	// per-chunk __streamSlot call executes under the same CSP policy.
	rec := httptest.NewRecorder()
	rend := htmltmpl.New()
	s, err := streaming.Shell(context.Background(), rec, rend, simplePage(`<div id="hero"></div>`), streaming.WithNonce("abc123=="))
	if err != nil {
		t.Fatalf("Shell: %v", err)
	}
	if err := s.Chunk(context.Background(), "hero", view.RawHTML{HTML: `<div id="hero">Hi</div>`}); err != nil {
		t.Fatalf("Chunk: %v", err)
	}
	got := rec.Body.String()
	if !strings.Contains(got, `<script nonce="abc123==">__streamSlot(`) {
		t.Errorf("chunk <script> missing nonce attribute; got: %s", got)
	}
}

func TestShell_NonceHTMLEscapedInAttribute(t *testing.T) {
	// A malformed nonce containing a double-quote must not break out of the
	// nonce="..." attribute: it is HTML-escaped (" -> &#34;) before emission.
	rec := httptest.NewRecorder()
	rend := htmltmpl.New()
	_, err := streaming.Shell(context.Background(), rec, rend, simplePage(`<div id="hero"></div>`), streaming.WithNonce(`a"b`))
	if err != nil {
		t.Fatalf("Shell: %v", err)
	}
	got := rec.Body.String()
	if strings.Contains(got, `nonce="a"b"`) {
		t.Errorf("nonce quote not escaped — attribute breakout possible; got: %s", got)
	}
	if !strings.Contains(got, `nonce="a&#34;b"`) {
		t.Errorf("expected HTML-escaped nonce attribute; got: %s", got)
	}
}

func TestStreamer_ChunkWritesInlineScript(t *testing.T) {
	rec := httptest.NewRecorder()
	rend := htmltmpl.New()
	s, err := streaming.Shell(context.Background(), rec, rend, simplePage(`<div id="hero"></div>`))
	if err != nil {
		t.Fatalf("Shell: %v", err)
	}
	if err := s.Chunk(context.Background(), "hero", view.RawHTML{HTML: `<div id="hero">Hello!</div>`}); err != nil {
		t.Fatalf("Chunk: %v", err)
	}
	got := rec.Body.String()
	if !strings.Contains(got, `__streamSlot("hero"`) {
		t.Errorf("chunk did not call runtime with slot name: %s", got)
	}
	if !strings.Contains(got, `Hello!`) {
		t.Errorf("chunk body not in output: %s", got)
	}
}

func TestStreamer_ChunkAfterCloseErrors(t *testing.T) {
	rec := httptest.NewRecorder()
	rend := htmltmpl.New()
	s, err := streaming.Shell(context.Background(), rec, rend, simplePage(`<div></div>`))
	if err != nil {
		t.Fatalf("Shell: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := s.Chunk(context.Background(), "x", view.RawHTML{HTML: ``}); err == nil {
		t.Error("Chunk after Close did not error")
	}
}

func TestStreamer_CloseWritesSuffix(t *testing.T) {
	rec := httptest.NewRecorder()
	rend := htmltmpl.New()
	s, err := streaming.Shell(context.Background(), rec, rend, simplePage(`<div></div>`))
	if err != nil {
		t.Fatalf("Shell: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	got := rec.Body.String()
	if !strings.Contains(got, "</body>") {
		t.Errorf("Close did not write </body>: %s", got)
	}
	if !strings.Contains(got, "</html>") {
		t.Errorf("Close did not write </html>: %s", got)
	}
}

func TestStreamer_CloseIsIdempotent(t *testing.T) {
	rec := httptest.NewRecorder()
	rend := htmltmpl.New()
	s, err := streaming.Shell(context.Background(), rec, rend, simplePage(`<div></div>`))
	if err != nil {
		t.Fatalf("Shell: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	got := rec.Body.String()
	if err := s.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if got != rec.Body.String() {
		t.Errorf("second Close wrote bytes — should be no-op")
	}
}

func TestStreamer_ChunkEscapesScriptInjection(t *testing.T) {
	// A chunk body containing </script> would terminate our wrapping
	// inline script early. encoding/json escapes `<` to `<` so the
	// dangerous sequence becomes harmless.
	rec := httptest.NewRecorder()
	rend := htmltmpl.New()
	s, err := streaming.Shell(context.Background(), rec, rend, simplePage(`<div></div>`))
	if err != nil {
		t.Fatalf("Shell: %v", err)
	}
	if err := s.Chunk(context.Background(), "x", view.RawHTML{HTML: `</script><script>alert(1)</script>`}); err != nil {
		t.Fatalf("Chunk: %v", err)
	}
	got := rec.Body.String()
	// json.Marshal on a string escapes < to <, so the literal "</script>" sequence never appears in our output.
	if strings.Contains(got, `</script><script>alert(1)`) {
		t.Errorf("script injection not escaped — found raw </script> in payload: %s", got)
	}
}

func TestSkeleton_RendersDivWithIdAndClass(t *testing.T) {
	got := skeletonHTML(t, "hero", 0)
	if !strings.Contains(got, `id="hero"`) {
		t.Errorf("missing id: %s", got)
	}
	if !strings.Contains(got, `class="hexago-stream-skeleton"`) {
		t.Errorf("missing class: %s", got)
	}
	if strings.Contains(got, "min-height") {
		t.Errorf("min-height set when minHeight=0: %s", got)
	}
}

func TestSkeleton_MinHeightSetWhenPositive(t *testing.T) {
	got := skeletonHTML(t, "hero", 240)
	if !strings.Contains(got, "min-height:240px") {
		t.Errorf("min-height not set for minHeight=240: %s", got)
	}
}

func TestSkeleton_EmptySlotReturnsEmpty(t *testing.T) {
	got := skeletonHTML(t, "", 100)
	if strings.Contains(got, "hexago-stream-skeleton") {
		t.Errorf("empty slot still rendered skeleton: %s", got)
	}
}

// TestSkeleton_EscapesHTMLSpecialsInSlotID verifies that a slot id containing
// HTML-special characters is encoded safely before reaching the id="..."
// attribute. Skeleton encodes the id value with html/template.HTMLEscapeString
// (#2283), which maps < to &lt; and > to &gt; — so the raw tag characters
// never appear verbatim in the id and the XSS/attribute-injection vector is
// defused. (Pre-#2283 Skeleton used json.Marshal, which HTML-safe-encodes < as
// the < JSON escape; the current implementation uses HTML entities, not
// JSON escapes.)
func TestSkeleton_EscapesHTMLSpecialsInSlotID(t *testing.T) {
	malicious := `<img src=x onerror=alert(1)>`
	got := skeletonHTML(t, malicious, 0)
	// The raw payload must not appear verbatim in the output.
	if strings.Contains(got, malicious) {
		t.Errorf("slot id injection not escaped; found raw payload in output: %s", got)
	}
	// The raw "<img" opening (the dangerous marker start) must not survive:
	// if Skeleton stopped escaping the id, the payload's own "<img" would
	// appear as a real tag. This is the anti-regression guard for the < byte.
	if strings.Contains(got, `<img`) {
		t.Errorf("raw <img tag survived in slot id; got: %s", got)
	}
	// Positive assertion (replaces the pre-#3349 vacuous `strings.Contains(got,
	// "<")` tautology, which always passed because the "<div" wrapper supplies
	// a literal <). Pin the ACTUAL encoding: HTMLEscapeString turns the slot's
	// "<img ... >" into "&lt;img ... &gt;", so the escaped form must be present.
	if !strings.Contains(got, `&lt;img`) {
		t.Errorf("expected HTML-entity-escaped &lt;img in slot id; got: %s", got)
	}
	if !strings.Contains(got, `&gt;`) {
		t.Errorf("expected HTML-entity-escaped &gt; for the slot's > char; got: %s", got)
	}
	// The full escaped id must be present as the attribute value — proves the
	// whole slot string round-trips through HTMLEscapeString into id="...".
	if !strings.Contains(got, `id="&lt;img src=x onerror=alert(1)&gt;"`) {
		t.Errorf("escaped id attribute not emitted as expected; got: %s", got)
	}
	// The skeleton class must still be present (the element is still emitted).
	if !strings.Contains(got, `class="hexago-stream-skeleton"`) {
		t.Errorf("skeleton class missing after escaping; got: %s", got)
	}
}

// TestSkeleton_EscapesHTMLSpecialsInSlotIDWithHeight verifies the same
// escaping applies in the min-height variant of the skeleton.
func TestSkeleton_EscapesHTMLSpecialsInSlotIDWithHeight(t *testing.T) {
	malicious := `hero"><script>alert(1)</script><div id="`
	got := skeletonHTML(t, malicious, 200)
	if strings.Contains(got, `<script>`) {
		t.Errorf("slot id injection not escaped in height variant; raw payload found: %s", got)
	}
	if !strings.Contains(got, "min-height:200px") {
		t.Errorf("min-height missing in height variant; got: %s", got)
	}
}

func skeletonHTML(t *testing.T, slot string, height int) string {
	t.Helper()
	rec := httptest.NewRecorder()
	rend := htmltmpl.New()
	if err := rend.RenderFragment(context.Background(), rec, view.Fragment{
		Children: []view.Node{streaming.Skeleton(slot, height)},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	return rec.Body.String()
}
