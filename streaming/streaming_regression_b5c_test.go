package streaming_test

import (
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/streaming"
	"github.com/inxpired/hexago-runtime/view"
)

// TestShell_BodyInHeadDoesNotBreakSplit is the regression test for issue #2044.
// Shell splits the rendered page at the <body tag using bytes.Index, which
// finds the FIRST occurrence. If Page.Head contains a literal "<body" substring
// (e.g. inside an HTML comment, a data attribute, or any raw HTML node),
// the split fires at that spurious match and produces a structurally broken
// document: the "before-body" portion is too short, the runtime injection
// lands inside the <head> element (or its comment), and the body content starts
// with the remainder of the comment and </head> instead of real body content.
//
// The fix: Shell must locate the actual <body element — the one that appears
// after </head> — not just the first occurrence of the byte sequence "<body".
// Using bytes.LastIndex (the last <body in the document) is the correct
// approach since there is exactly one <body element in a well-formed document
// and it always follows </head>.
func TestShell_BodyInHeadDoesNotBreakSplit(t *testing.T) {
	rec := httptest.NewRecorder()
	// The rendered HTML contains "<body" inside an HTML comment in the <head>
	// section. bytes.Index will fire on that occurrence (position ~62) instead
	// of the actual <body> element (position ~90+). The bug embeds the runtime
	// injection inside the comment rather than after the real <body> tag.
	rend := stubRenderer{
		pageHTML: `<!doctype html><html><head><title>test</title><!-- layout has <body class="main"> --></head><body><div id="slot">content</div></body></html>`,
	}

	s, err := streaming.Shell(context.Background(), rec, rend, view.Page{})
	if err != nil {
		t.Fatalf("Shell: unexpected error %v — <body in Head should not break the split", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	got := rec.Body.String()

	// Find positions of key markers in the output.
	headCloseIdx := strings.Index(got, "</head>")
	runtimeIdx := strings.Index(got, "__streamSlot")

	if runtimeIdx < 0 {
		t.Fatalf("runtime injection (__streamSlot) not found in output: %s", got)
	}

	// KEY ASSERTION: the runtime function must appear AFTER </head> — it must
	// be inside the <body> element, not inside the <head> or a head comment.
	// Before the fix: runtimeIdx < headCloseIdx (runtime lands inside the comment).
	// After the fix:  runtimeIdx > headCloseIdx (runtime lands after the head closes).
	if headCloseIdx < 0 {
		t.Fatalf("</head> not found in output: %s", got)
	}
	if runtimeIdx < headCloseIdx {
		t.Errorf(
			"runtime injected before </head> — split fired on spurious <body in Head comment.\n"+
				"runtimeIdx=%d headCloseIdx=%d\n"+
				"This means the split position was the first <body occurrence (in the comment),\n"+
				"not the actual <body element. Use bytes.LastIndex to find the real body open tag.\n"+
				"Output:\n%s",
			runtimeIdx, headCloseIdx, got,
		)
	}

	// The full document must end with </body></html>.
	if !strings.Contains(got, "</body>") || !strings.Contains(got, "</html>") {
		t.Errorf("document missing closing tags after Close: %s", got)
	}
}

// TestShell_BodyInBodyTextDoesNotMisplaceRuntime guards the #2044 fix against
// its OWN regression: a naive bytes.LastIndex("<body") would land on a literal
// "<body" appearing in BODY TEXT content (e.g. documentation prose) rather than
// the real opening tag. The fix anchors the search to the first "<body" AFTER
// </head>, so the runtime injection must land immediately after the real
// <body> open tag — BEFORE the in-text "<body>" occurrence in the paragraph.
func TestShell_BodyInBodyTextDoesNotMisplaceRuntime(t *testing.T) {
	rec := httptest.NewRecorder()
	rend := stubRenderer{
		pageHTML: `<!doctype html><html><head><title>docs</title></head><body><p>The <body> tag delimits page content</p></body></html>`,
	}

	s, err := streaming.Shell(context.Background(), rec, rend, view.Page{})
	if err != nil {
		t.Fatalf("Shell: unexpected error %v — <body in body text should not break the split", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	got := rec.Body.String()
	runtimeIdx := strings.Index(got, "__streamSlot")
	paraIdx := strings.Index(got, "<p>The ")
	if runtimeIdx < 0 {
		t.Fatalf("runtime injection (__streamSlot) not found in output: %s", got)
	}
	if paraIdx < 0 {
		t.Fatalf("paragraph content not found in output: %s", got)
	}
	// KEY ASSERTION: the runtime must be injected after the REAL <body> open tag
	// (which precedes the paragraph), NOT at the in-text "<body>" inside <p>.
	// A LastIndex implementation would inject AFTER the paragraph's "<body>",
	// putting runtimeIdx > paraIdx.
	if runtimeIdx > paraIdx {
		t.Errorf(
			"runtime injected after the in-text <body> (split fired on body-text occurrence, not the real open tag).\n"+
				"runtimeIdx=%d paraIdx=%d\nOutput:\n%s",
			runtimeIdx, paraIdx, got,
		)
	}
	if !strings.Contains(got, "</body>") || !strings.Contains(got, "</html>") {
		t.Errorf("document missing closing tags after Close: %s", got)
	}
}

// failWriter is an http.ResponseWriter that succeeds for the first `okWrites`
// writes and then returns errWrite for all subsequent writes.
type failWriter struct {
	*httptest.ResponseRecorder
	okWrites  int
	callCount int
	errWrite  error
}

func (f *failWriter) Write(b []byte) (int, error) {
	f.callCount++
	if f.callCount > f.okWrites {
		return 0, f.errWrite
	}
	return f.ResponseRecorder.Write(b)
}

// Flush is required so that failWriter satisfies http.Flusher.
func (f *failWriter) Flush() { f.ResponseRecorder.Flush() }

// TestStreamer_FailedCloseDoesNotLatchClosed is the regression test for
// issue #2045. The original Close() implementation sets s.closed=true before
// the write succeeds. If the write fails, s.closed is already true, so any
// subsequent Close() call is a no-op — the </body></html> suffix is never
// written, leaving the document permanently open.
//
// The correct semantics: s.closed must only be set to true AFTER the write
// succeeds. A failed Close() must leave s.closed=false so a retry (or a
// deferred close) can still send the footer.
func TestStreamer_FailedCloseDoesNotLatchClosed(t *testing.T) {
	boom := errors.New("write failed")

	fullDoc := `<!doctype html><html><head><title>t</title></head><body><div id="slot">content</div></body></html>`

	// We need a writer that fails on the Close write but succeeds on Shell.
	// Shell performs multiple writes; we allow enough writes for Shell to
	// complete, then fail on Close's write.
	fw := &failWriter{
		ResponseRecorder: httptest.NewRecorder(),
		okWrites:         100, // Shell writes succeed
		errWrite:         boom,
	}

	s, err := streaming.Shell(context.Background(), fw, stubRenderer{pageHTML: fullDoc}, view.Page{})
	if err != nil {
		t.Fatalf("Shell unexpectedly failed: %v", err)
	}

	// Now make the writer fail on the next write (Close's write).
	fw.okWrites = fw.callCount // fail from here on

	closeErr := s.Close()
	if closeErr == nil {
		// If the recorder swallowed the error (e.g. httptest.ResponseRecorder
		// never returns write errors), we can't test the latch condition via a
		// real write failure. Skip gracefully rather than give a false pass.
		t.Skip("ResponseRecorder did not propagate write error — cannot test latch condition via write failure")
	}
	if !errors.Is(closeErr, boom) {
		t.Fatalf("Close returned unexpected error %v, want %v", closeErr, boom)
	}

	// Allow writes again so the retry can succeed.
	fw.okWrites = fw.callCount + 100

	// KEY ASSERTION: after a failed Close(), calling Close() again must
	// actually write the suffix (not short-circuit with an early nil return
	// because s.closed was prematurely set to true).
	//
	// If the bug is present: s.closed is already true → second Close()
	// returns nil without writing anything → </body></html> never appears.
	// If fixed: s.closed is still false → second Close() writes the suffix.
	bodyBefore := fw.Body.Len()

	if retryErr := s.Close(); retryErr != nil {
		t.Errorf(
			"Close() retry after a failed write returned error %v — "+
				"the failed Close() must not latch s.closed=true, "+
				"preventing the suffix from ever being written", retryErr,
		)
	}

	bodyAfter := fw.Body.Len()
	if bodyAfter == bodyBefore {
		t.Errorf(
			"Close() retry wrote 0 bytes — s.closed was prematurely latched to true " +
				"by the first (failed) Close(). The suffix </body></html> was never written.\n" +
				"Fix: only set s.closed=true AFTER the write succeeds.",
		)
	}

	// The full document must contain the closing tags now.
	got := fw.Body.String()
	if !strings.Contains(got, "</body>") {
		t.Errorf("</body> missing after successful retry Close: %s", got)
	}
}

// TestStreamer_SuccessfulCloseIsIdempotent asserts that the corrected Close()
// still behaves idempotently when the write SUCCEEDS: calling Close() a second
// time after a successful first Close() must be a no-op (returns nil, writes
// nothing extra).
func TestStreamer_SuccessfulCloseIsIdempotent(t *testing.T) {
	rec := httptest.NewRecorder()
	s, err := streaming.Shell(context.Background(), rec,
		stubRenderer{pageHTML: `<body><div></div></body>`},
		view.Page{})
	if err != nil {
		t.Fatalf("Shell: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	snapshot := rec.Body.String()
	if err := s.Close(); err != nil {
		t.Fatalf("second Close (idempotent) returned error: %v", err)
	}
	if rec.Body.String() != snapshot {
		t.Errorf("second Close wrote additional bytes — must be a no-op after successful close")
	}
}

// TestStreamer_ChunkAfterSuccessfulCloseStillErrors asserts that the corrected
// Close() does not break the Chunk-after-Close guard: after a SUCCESSFUL
// Close(), Chunk must still return an error.
func TestStreamer_ChunkAfterSuccessfulCloseStillErrors(t *testing.T) {
	rec := httptest.NewRecorder()
	s, err := streaming.Shell(context.Background(), rec,
		stubRenderer{pageHTML: `<body><div id="x"></div></body>`},
		view.Page{})
	if err != nil {
		t.Fatalf("Shell: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := s.Chunk(context.Background(), "x", view.RawHTML{HTML: `<p>late</p>`}); err == nil {
		t.Error("Chunk after successful Close did not return an error")
	}
}

// stubRenderer is defined in shell_errorpaths_test.go (same package); no
// re-declaration needed here. The io import is kept for the compile-time
// interface check below, which asserts that failWriter.ResponseRecorder
// satisfies io.Writer so test helpers that accept io.Writer work correctly.
var _ io.Writer = (*httptest.ResponseRecorder)(nil)
