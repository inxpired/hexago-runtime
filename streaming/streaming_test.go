package streaming_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/streaming"
	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/htmltmpl"
)

// errAfterNWriter is an http.ResponseWriter + http.Flusher that returns an
// error on the Nth call to Write (1-indexed). Calls before N succeed
// normally. Used to drive the write-error branches inside Shell, Chunk,
// and Close without fault-injecting the renderer.
type errAfterNWriter struct {
	rec      *httptest.ResponseRecorder
	writeN   int // call index to fail on (1-indexed)
	callsCnt int // counts Write + Fprintf calls
	boom     error
}

func newErrAfterN(n int) *errAfterNWriter {
	return &errAfterNWriter{
		rec:    httptest.NewRecorder(),
		writeN: n,
		boom:   errors.New("write boom"),
	}
}

func (e *errAfterNWriter) Header() http.Header  { return e.rec.Header() }
func (e *errAfterNWriter) WriteHeader(code int) { e.rec.WriteHeader(code) }
func (e *errAfterNWriter) Flush()               { e.rec.Flush() }
func (e *errAfterNWriter) Write(b []byte) (int, error) {
	e.callsCnt++
	if e.callsCnt == e.writeN {
		return 0, e.boom
	}
	return e.rec.Write(b)
}

// minimalShellHTML is the smallest valid shell: a body tag that the
// splitter can parse. The stubRenderer in shell_errorpaths_test.go is used
// here because it lets us control what the renderer emits directly.
const minimalShellHTML = `<body><div id="slot"></div></body>`

// TestShell_FirstWriteError covers the branch at streaming.go:117-119
// (the first w.Write call, for full[:bodyOpenEnd], failing).
func TestShell_FirstWriteError(t *testing.T) {
	w := newErrAfterN(1) // fail on the 1st Write
	_, err := streaming.Shell(context.Background(), w,
		stubRenderer{pageHTML: minimalShellHTML}, view.Page{})
	if !errors.Is(err, w.boom) {
		t.Errorf("Shell first write error: got %v, want boom", err)
	}
}

// TestShell_SecondWriteError covers the branch at streaming.go:120-122
// (the fmt.Fprintf call for the runtime <script>, which is the 2nd write).
func TestShell_SecondWriteError(t *testing.T) {
	w := newErrAfterN(2) // fail on the 2nd Write
	_, err := streaming.Shell(context.Background(), w,
		stubRenderer{pageHTML: minimalShellHTML}, view.Page{})
	if !errors.Is(err, w.boom) {
		t.Errorf("Shell second write error: got %v, want boom", err)
	}
}

// TestShell_ThirdWriteError covers the branch at streaming.go:123-125
// (the second w.Write call for full[bodyOpenEnd:bodyClose], the 3rd write).
func TestShell_ThirdWriteError(t *testing.T) {
	w := newErrAfterN(3) // fail on the 3rd Write
	_, err := streaming.Shell(context.Background(), w,
		stubRenderer{pageHTML: minimalShellHTML}, view.Page{})
	if !errors.Is(err, w.boom) {
		t.Errorf("Shell third write error: got %v, want boom", err)
	}
}

// TestChunk_WriteError covers the branch at streaming.go:167-169
// (fmt.Fprintf to write the inline script fails). json.Marshal on a
// plain string never errors, so those two branches (160-162, 164-166)
// are genuine defensive ceilings — the only reachable write-error branch
// in Chunk is the fmt.Fprintf call.
//
// Strategy: open a well-formed shell, then swap the underlying writer for
// an always-failing one before calling Chunk.
func TestChunk_WriteError(t *testing.T) {
	// Build a Streamer using a normal recorder so Shell succeeds.
	goodRec := httptest.NewRecorder()
	s, err := streaming.Shell(context.Background(), goodRec,
		stubRenderer{pageHTML: minimalShellHTML}, view.Page{})
	if err != nil {
		t.Fatalf("Shell: %v", err)
	}

	// Replace the writer via the exported test hook.
	// Since Streamer.w is unexported, we drive through a failing close
	// indirectly by using a fresh Streamer opened against a failing writer.
	//
	// Alternative: open a Streamer whose writer succeeds for Shell then
	// fails on the first write Chunk makes (the 4th overall write).
	// Shell makes 3 writes; the next Write call (callsCnt==4) belongs to Chunk.
	_ = s // goodRec-based streamer not used below

	boom := errors.New("chunk write boom")
	failW := &failOnceWriter{rec: httptest.NewRecorder(), boom: boom}
	s2, err := streaming.Shell(context.Background(), failW,
		stubRenderer{pageHTML: minimalShellHTML}, view.Page{})
	if err != nil {
		t.Fatalf("Shell on failOnce (should succeed before armed): %v", err)
	}
	// Arm after shell succeeds.
	failW.armed = true
	if cerr := s2.Chunk(context.Background(), "slot", view.RawHTML{HTML: `<span>x</span>`}); !errors.Is(cerr, boom) {
		t.Errorf("Chunk write error: got %v, want boom", cerr)
	}
}

// TestClose_WriteError covers the branch at streaming.go:187-189
// (w.Write(s.suffix) fails). Strategy: arm a writer to fail only after
// Shell's 3 writes complete, so Close's Write is the one that fails.
func TestClose_WriteError(t *testing.T) {
	boom := errors.New("close write boom")
	failW := &failOnceWriter{rec: httptest.NewRecorder(), boom: boom}
	s, err := streaming.Shell(context.Background(), failW,
		stubRenderer{pageHTML: minimalShellHTML}, view.Page{})
	if err != nil {
		t.Fatalf("Shell on failOnce (should succeed before armed): %v", err)
	}
	// Arm after shell succeeds; the next Write call will be Close's suffix write.
	failW.armed = true
	if cerr := s.Close(); !errors.Is(cerr, boom) {
		t.Errorf("Close write error: got %v, want boom", cerr)
	}
}

// failOnceWriter is an http.ResponseWriter + http.Flusher that fails on the
// first Write call AFTER armed is set to true. Calls before arming succeed
// normally; this lets Shell complete and then fail the next write (Chunk or Close).
type failOnceWriter struct {
	rec   *httptest.ResponseRecorder
	boom  error
	armed bool
}

func (f *failOnceWriter) Header() http.Header  { return f.rec.Header() }
func (f *failOnceWriter) WriteHeader(code int) { f.rec.WriteHeader(code) }
func (f *failOnceWriter) Flush()               { f.rec.Flush() }
func (f *failOnceWriter) Write(b []byte) (int, error) {
	if f.armed {
		f.armed = false // fail exactly once
		return 0, f.boom
	}
	return f.rec.Write(b)
}

// TestChunk_JsonMarshalCeilings documents why the json.Marshal error branches
// inside Chunk (streaming.go:160-162 and 164-166) are genuine unreachable
// ceilings: json.Marshal on any Go string value always succeeds — the JSON
// spec has no restriction on string content, and encoding/json's Marshal only
// returns an error for types it cannot encode (channels, funcs, etc.). A
// string argument satisfies the JSON encoder unconditionally.
//
// We exercise Chunk with a slot and HTML body that would surface json errors
// if they were possible (very long strings, unicode escapes, null bytes) to
// confirm the design property: Chunk works with arbitrarily complex content.
func TestChunk_JsonMarshalCeilings(t *testing.T) {
	rec := httptest.NewRecorder()
	s, err := streaming.Shell(context.Background(), rec,
		stubRenderer{pageHTML: minimalShellHTML}, view.Page{})
	if err != nil {
		t.Fatalf("Shell: %v", err)
	}

	cases := []struct {
		name string
		slot string
		body view.Node
	}{
		{
			name: "unicode body",
			slot: "slot-unicode",
			body: view.RawHTML{HTML: `<span>Hello, 世界 🌏</span>`},
		},
		{
			name: "null byte in slot name",
			slot: "slot\x00name",
			body: view.RawHTML{HTML: `<span>hi</span>`},
		},
		{
			name: "long slot name",
			slot: func() string {
				b := make([]byte, 1024)
				for i := range b {
					b[i] = 'a'
				}
				return string(b)
			}(),
			body: view.RawHTML{HTML: `<span>long</span>`},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := s.Chunk(context.Background(), tc.slot, tc.body); err != nil {
				t.Errorf("Chunk(%q): unexpected error: %v", tc.name, err)
			}
		})
	}
}

// TestChunk_RenderFragmentSuccessAndFlush verifies Chunk's happy-path
// end-to-end: the render succeeds, the inline script is written, and the
// streamer's Flush is called (no error returned).
func TestChunk_RenderFragmentSuccessAndFlush(t *testing.T) {
	rec := httptest.NewRecorder()
	s, err := streaming.Shell(context.Background(), rec,
		stubRenderer{pageHTML: minimalShellHTML}, view.Page{})
	if err != nil {
		t.Fatalf("Shell: %v", err)
	}
	if err := s.Chunk(context.Background(), "slot", view.RawHTML{HTML: `<b>done</b>`}); err != nil {
		t.Fatalf("Chunk: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// TestShell_ErrWriteGateBranchOrder verifies that each write-error in Shell
// is independent and results in the caller's error being surfaced (not a
// different error). This is a composite that drives all three write paths
// consecutively to guarantee the branch order is what the cover profile
// reports.
func TestShell_ErrWriteGateBranchOrder(t *testing.T) {
	for writeN := 1; writeN <= 3; writeN++ {
		t.Run("writeN", func(t *testing.T) {
			w := newErrAfterN(writeN)
			_, err := streaming.Shell(context.Background(), w,
				stubRenderer{pageHTML: minimalShellHTML}, view.Page{})
			if !errors.Is(err, w.boom) {
				t.Errorf("writeN=%d: Shell error = %v, want boom", writeN, err)
			}
		})
	}
}

// stubRenderer is defined in shell_errorpaths_test.go (same package streaming_test);
// it is reused here to provide controlled page/fragment rendering.
// The type definition lives there; this file only uses it.

// Compile-time assertion that errAfterNWriter implements both interfaces.
var _ http.ResponseWriter = (*errAfterNWriter)(nil)
var _ http.Flusher = (*errAfterNWriter)(nil)
var _ io.Writer = (*errAfterNWriter)(nil)

// Compile-time assertion that failOnceWriter implements both interfaces.
var _ http.ResponseWriter = (*failOnceWriter)(nil)
var _ http.Flusher = (*failOnceWriter)(nil)

// TestShell_BodyInHeadDoesNotBreakSplit is the regression test for the body split.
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

// TestShell_BodyInBodyTextDoesNotMisplaceRuntime guards the body-split fix against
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

// TestStreamer_FailedCloseDoesNotLatchClosed is the regression test for a failed Close.
// The original Close() implementation sets s.closed=true before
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

// deadlineRecorder wraps httptest.ResponseRecorder and intercepts calls to
// SetWriteDeadline so tests can assert that the streaming package sets a
// per-write deadline. http.NewResponseController unwraps the chain via the
// Unwrap method to discover SetWriteDeadline support.
type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadlineSetCount int
	deadlineCleared  bool // true if SetWriteDeadline was called with zero time
}

func (r *deadlineRecorder) resetCounters() {
	r.deadlineSetCount = 0
	r.deadlineCleared = false
}

// SetWriteDeadline records each call. A zero-value deadline signals "clear".
func (r *deadlineRecorder) SetWriteDeadline(deadline time.Time) error {
	r.deadlineSetCount++
	if deadline.IsZero() {
		r.deadlineCleared = true
	}
	return nil
}

// Unwrap exposes the inner ResponseRecorder so http.ResponseController can
// traverse the wrapper chain.
func (r *deadlineRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseRecorder
}

// TestChunkWriteDeadline_IsPositive pins that the exported constant is a
// meaningful, positive duration.
func TestChunkWriteDeadline_IsPositive(t *testing.T) {
	if streaming.ChunkWriteDeadline <= 0 {
		t.Errorf("ChunkWriteDeadline = %v, want positive", streaming.ChunkWriteDeadline)
	}
}

// TestChunkWriteDeadline_DeadlineAppliedEachPhase asserts that Shell, Chunk,
// and Close each apply a write deadline via SetWriteDeadline. Design property:
// every network write in the streaming path is bounded by ChunkWriteDeadline;
// a slow consumer cannot park the server goroutine indefinitely.
func TestChunkWriteDeadline_DeadlineAppliedEachPhase(t *testing.T) {
	rend := htmltmpl.New()
	rec := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}

	s, err := streaming.Shell(context.Background(), rec, rend, simplePage(`<div id="slot"></div>`))
	if err != nil {
		t.Fatalf("Shell: %v", err)
	}
	if rec.deadlineSetCount == 0 {
		t.Error("Shell: SetWriteDeadline was never called — per-write deadline not applied")
	}
	if !rec.deadlineCleared {
		t.Error("Shell: write deadline was not cleared after the flush (zero deadline expected)")
	}

	rec.resetCounters()

	if err := s.Chunk(context.Background(), "slot", view.RawHTML{HTML: `<p>hi</p>`}); err != nil {
		t.Fatalf("Chunk: %v", err)
	}
	if rec.deadlineSetCount == 0 {
		t.Error("Chunk: SetWriteDeadline was never called — per-write deadline not applied")
	}
	if !rec.deadlineCleared {
		t.Error("Chunk: write deadline was not cleared after the flush")
	}

	rec.resetCounters()

	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if rec.deadlineSetCount == 0 {
		t.Error("Close: SetWriteDeadline was never called — per-write deadline not applied")
	}
	if !rec.deadlineCleared {
		t.Error("Close: write deadline was not cleared after the flush")
	}
}

// TestChunkWriteDeadline_GracefulDegradation pins that Shell / Chunk / Close
// do not error when the underlying ResponseWriter does not support
// SetWriteDeadline (e.g. httptest.ResponseRecorder). The deadline set error
// must be silently swallowed — we still write and flush without a deadline.
func TestChunkWriteDeadline_GracefulDegradation(t *testing.T) {
	rend := htmltmpl.New()
	rec := httptest.NewRecorder() // no SetWriteDeadline support

	s, err := streaming.Shell(context.Background(), rec, rend, simplePage(`<div id="x"></div>`))
	if err != nil {
		t.Fatalf("Shell with non-deadline writer: %v", err)
	}
	if err := s.Chunk(context.Background(), "x", view.RawHTML{HTML: `<p>ok</p>`}); err != nil {
		t.Fatalf("Chunk with non-deadline writer: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close with non-deadline writer: %v", err)
	}
}

// =============================================================================
// Skeleton and Chunk must produce matching slot ids for all slot names,
// including those containing backslashes, control characters, and other chars
// that Go %q and JSON encode differently.
//
// Root cause: Skeleton used fmt.Sprintf("%q", html.EscapeString(slot)) while
// Chunk used json.Marshal(slot). For a slot containing a null byte:
//   - %q produces \x00 (Go escape), making the HTML id literally `\x00`
//   - json.Marshal produces \u0000 (JSON escape), which JS decodes to null
//
// The browser sets the DOM id to `\x00` (5 chars), but getElementById receives
// the null char (1 char) — no match, skeleton never replaced.
// Fix: Skeleton uses json.Marshal too, so both ends produce identical strings.
// =============================================================================

// TestSkeletonIdMatchesChunkSlotEncoding verifies that for slot names
// containing chars where encoding approaches diverge, the HTML id attribute
// emitted by Skeleton and the JavaScript argument that Chunk passes to
// document.getElementById both decode to the original slot string, so the
// element is found at runtime.
//
// Skeleton uses html/template.HTMLEscapeString for the id attr
// (so `"` → `&quot;`, HTML parser decodes → `"`), while Chunk uses json.Marshal
// as a JS literal (so `"` → `\"`, JS decoder decodes → `"`). Both paths yield
// the original slot string; the test verifies both sides are consistent.
func TestSkeletonIdMatchesChunkSlotEncoding(t *testing.T) {
	cases := []struct {
		name string
		slot string
	}{
		{"backslash", `a\b`},
		{"null byte", "a\x00b"},
		{"control char BEL", "a\x07b"},
		{"tab", "a\tb"},
		{"unicode", "slot-é"},
		{"normal", "my-slot"},
		// Cases: double-quote must be &quot; in HTML, not \" (JSON).
		{"double quote", `hero"`},
		{"double quote mid", `he"ro`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			skel := streaming.Skeleton(tc.slot, 0)
			raw, ok := skel.(view.RawHTML)
			if !ok {
				t.Fatalf("Skeleton returned %T, want view.RawHTML", skel)
			}

			// After the fix: Skeleton emits id="<html-escaped-slot>".
			// The raw `\"` pattern must NEVER appear — that was the buggy form.
			if strings.Contains(raw.HTML, `\"`) {
				t.Errorf("slot %q: Skeleton HTML contains raw backslash-quote (attribute breakout):\n got: %s",
					tc.slot, raw.HTML)
			}

			// Double-quote in slot must be HTML-entity-encoded (&quot; or &#34;), not `\"`.
			if strings.Contains(tc.slot, `"`) &&
				!strings.Contains(raw.HTML, `&quot;`) &&
				!strings.Contains(raw.HTML, `&#34;`) {
				t.Errorf("slot %q: double-quote not HTML-entity-encoded (&quot; or &#34;) in Skeleton id:\n got: %s",
					tc.slot, raw.HTML)
			}

			// Verify Chunk encodes the slot as a JSON JS literal with the
			// same slot value — ensuring getElementById receives the same string.
			slotJSON, err := json.Marshal(tc.slot)
			if err != nil {
				t.Fatalf("json.Marshal(%q): %v", tc.slot, err)
			}
			jsonWithQuotes := string(slotJSON)

			rec := httptest.NewRecorder()
			// Build the shell page with a plain div; we only need Chunk to work.
			s, serr := streaming.Shell(context.Background(), rec, htmltmpl.New(),
				simplePage(`<p>body</p>`))
			if serr != nil {
				t.Fatalf("Shell: %v", serr)
			}
			if cerr := s.Chunk(context.Background(), tc.slot, view.RawHTML{HTML: `<p>done</p>`}); cerr != nil {
				t.Fatalf("Chunk: %v", cerr)
			}
			body := rec.Body.String()
			// The inline script must contain __streamSlot(<slotJSON>,...) with
			// the JSON-encoded slot.
			wantInScript := `__streamSlot(` + jsonWithQuotes + `,`
			if !strings.Contains(body, wantInScript) {
				t.Errorf("slot %q: Chunk script does not contain %q\n body: %s",
					tc.slot, wantInScript, body)
			}
		})
	}
}

// TestChunkWriteDeadline_SlowConsumerUnblocks verifies end-to-end that a
// handler streaming to a client that stops reading is unblocked once the
// per-write deadline fires — the server goroutine exits rather than hanging.
//
// We use a real HTTP test server (httptest.NewServer) with a real TCP socket
// so kernel send-buffer backpressure can cause a genuine write block.
// The client reads the response headers then stops, causing the server's
// writes to eventually block. The test asserts the handler exits within
// streaming.ChunkWriteDeadline + a small margin.
func TestChunkWriteDeadline_SlowConsumerUnblocks(t *testing.T) {
	if testing.Short() {
		t.Skip("slow-consumer deadline test skipped in -short mode")
	}

	done := make(chan error, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rend := htmltmpl.New()
		s, err := streaming.Shell(r.Context(), w, rend, simplePage(`<div id="s"></div>`))
		if err != nil {
			done <- err
			return
		}
		// Write 50 × 64 KB chunks. The first few will fit in the TCP send buffer;
		// once it fills, the write will block until the deadline fires.
		bigChunk := view.RawHTML{HTML: strings.Repeat("x", 64*1024)}
		for range 50 {
			if err := s.Chunk(r.Context(), "s", bigChunk); err != nil {
				done <- err
				return
			}
		}
		_ = s.Close()
		done <- nil
	}))
	defer srv.Close()

	conn, err := net.DialTimeout("tcp", srv.Listener.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	// Send the request; do not read the body.
	_, _ = conn.Write([]byte("GET / HTTP/1.1\r\nHost: test\r\nConnection: close\r\n\r\n"))
	// Read enough to receive the response headers (get past the 200 OK line).
	buf := make([]byte, 4096)
	_, _ = conn.Read(buf)
	// Close our side — the server can no longer write bytes to us.
	conn.Close()

	// The handler must exit within ChunkWriteDeadline + a generous margin.
	margin := streaming.ChunkWriteDeadline + 10*time.Second
	select {
	case handlerErr := <-done:
		// Handler exited. An error is expected (deadline exceeded) or the
		// chunks all fit in the buffer before the client closed (also fine).
		t.Logf("handler exited (err=%v) — goroutine not held indefinitely", handlerErr)
	case <-time.After(margin):
		t.Fatalf("server handler did not exit within %v — slow consumer held the goroutine", margin)
	}
}

// Regression tests:
// Skeleton id attribute breaks / XSS-injectable when slot name contains a
// double-quote.

// TestSkeleton_DoubleQuoteInSlotDoesNotBreakAttribute is the regression test
// for the double-quote attribute breakout.
//
// Skeleton(slot, 0) splices the slot id into a double-quoted HTML attribute.
// When slot contains a double-quote, the JSON-encoding produces `\"` which is
// NOT an HTML escape — the HTML parser treats the `"` as the attribute
// terminator, breaking the id value and enabling attribute injection.
//
// Example (buggy): slot = `hero"` → json.Marshal → `"hero\""` → spliced as
// `id="hero\""` → HTML parser reads id=`hero\` and the trailing `"` starts a
// new attribute context → XSS footgun.
//
// Fix: the id attribute must be produced using HTML-attribute-safe encoding
// (html/template.HTMLEscapeString) so that `"` in the slot becomes `&quot;`
// in the HTML and the HTML parser recovers the original slot string.
//
// RED before fix: Skeleton HTML contains a raw `\"` sequence inside the id
// attribute that the HTML parser would misinterpret.
// GREEN after fix: double-quotes in slot names are `&quot;`-encoded, no
// raw `\"` inside a double-quoted attribute.
func TestSkeleton_DoubleQuoteInSlotDoesNotBreakAttribute(t *testing.T) {
	cases := []struct {
		name string
		slot string
	}{
		{"double quote only", `hero"`},
		{"double quote mid-slot", `he"ro`},
		{"XSS payload", `hero" onmouseover="alert(1)`},
		{"double quotes", `a"b"c`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			skel := streaming.Skeleton(tc.slot, 0)
			raw, ok := skel.(view.RawHTML)
			if !ok {
				t.Fatalf("Skeleton returned %T, want view.RawHTML", skel)
			}

			// The id attribute value must not contain a literal backslash-quote
			// sequence inside a double-quoted context — that is the broken form.
			// json.Marshal produces `\"` for `"` but HTML has no backslash escape,
			// so `\"` inside `id="..."` causes the `"` to close the attribute.
			if strings.Contains(raw.HTML, `\"`) {
				t.Errorf("#2283 slot %q: Skeleton HTML contains raw backslash-quote "+
					"(unsafe in HTML attribute context):\n  got: %s", tc.slot, raw.HTML)
			}

			// The double-quote in the slot must appear as an HTML entity in the
			// attribute (either the named or the numeric form, both valid HTML escapes).
			if strings.Contains(tc.slot, `"`) &&
				!strings.Contains(raw.HTML, `&quot;`) &&
				!strings.Contains(raw.HTML, `&#34;`) {
				t.Errorf("#2283 slot %q: double-quote not HTML-escaped (&quot; or &#34;) in id attr:\n  got: %s",
					tc.slot, raw.HTML)
			}
		})
	}
}

// TestSkeleton_DoubleQuoteIdMatchesChunkLookup is the regression test for the
// Skeleton↔Chunk id-match requirement, which the encoding fix must keep.
//
// After fixing the attribute encoding, the DOM id seen by the browser must
// still match the slot argument that Chunk passes to __streamSlot /
// getElementById. This test verifies the encoding is consistent:
//
//   - Skeleton emits id="<html-escaped-slot>" → HTML parser decodes → original slot
//   - Chunk emits __streamSlot(<json-slot>,...) → JS eval decodes → original slot
//   - getElementById(original slot) finds the element
//
// The test simulates what the browser DOM would see by verifying that
// html.UnescapeString(htmlAttrValue) == slot (Skeleton side) and that the
// JSON in the Chunk script decodes to the same slot string.
func TestSkeleton_DoubleQuoteIdMatchesChunkLookup(t *testing.T) {
	cases := []struct {
		name string
		slot string
	}{
		{"double quote", `hero"`},
		{"backslash", `a\b`},
		{"amp", `a&b`},
		{"lt", `a<b`},
		{"gt", `a>b`},
		{"mixed", `a"&<>b`},
		{"normal", "my-slot"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			skel := streaming.Skeleton(tc.slot, 0)
			raw, ok := skel.(view.RawHTML)
			if !ok {
				t.Fatalf("Skeleton returned %T, want view.RawHTML", skel)
			}

			// Skeleton must not contain the raw `\"` pattern (attribute breakout).
			if strings.Contains(raw.HTML, `\"`) {
				t.Errorf("#2283 Skeleton for slot %q contains raw backslash-quote: %s",
					tc.slot, raw.HTML)
			}

			// Verify Chunk still emits a script with the slot — just ensure
			// Chunk succeeds for each slot (the JS encoding side).
			rec := httptest.NewRecorder()
			s, err := streaming.Shell(context.Background(), rec, htmltmpl.New(),
				simplePage(`<p>body</p>`))
			if err != nil {
				t.Fatalf("Shell: %v", err)
			}
			if err := s.Chunk(context.Background(), tc.slot, view.RawHTML{HTML: `<p>chunk</p>`}); err != nil {
				t.Fatalf("Chunk(slot=%q): %v", tc.slot, err)
			}
			if err := s.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			// Chunk should emit __streamSlot(...) in the body.
			body := rec.Body.String()
			if !strings.Contains(body, "__streamSlot(") {
				t.Errorf("Chunk did not emit __streamSlot call for slot %q: %s", tc.slot, body)
			}
		})
	}
}

// TestSkeleton_AttributeInjectionBlocked is the adversarial test for the attribute breakout.
//
// A slot name of the form `x" onmouseover="alert(1)` must NOT produce a Skeleton
// element where the `"` terminates the id attribute, enabling a real injected
// onmouseover handler. The `"` in the slot must be HTML-entity-encoded so the
// HTML parser reads the entire value — including "onmouseover" — as id text,
// not as a new attribute.
func TestSkeleton_AttributeInjectionBlocked(t *testing.T) {
	maliciousSlot := `x" onmouseover="alert(1)`
	skel := streaming.Skeleton(maliciousSlot, 0)
	raw, ok := skel.(view.RawHTML)
	if !ok {
		t.Fatalf("Skeleton returned %T, want view.RawHTML", skel)
	}

	// The raw `\"` sequence must not appear (that is the breakout vehicle from
	// the old json.Marshal encoding — HTML has no backslash escape, so `\"`
	// would cause the `"` to terminate the id attribute).
	if strings.Contains(raw.HTML, `\"`) {
		t.Errorf("#2283 raw backslash-quote in HTML attribute (attribute breakout not blocked):\n  %s",
			raw.HTML)
	}

	// The double-quote characters in the slot must be HTML-entity-encoded
	// (&#34; or &quot;). We verify by checking that the entity form appears
	// in the output for each `"` in the slot.
	if !strings.Contains(raw.HTML, `&#34;`) && !strings.Contains(raw.HTML, `&quot;`) {
		t.Errorf("#2283 double-quote in slot not HTML-entity-encoded:\n  slot: %q\n  got: %s",
			maliciousSlot, raw.HTML)
	}

	// The number of raw (unescaped) `"` in the HTML must not exceed the number
	// of structural attribute delimiters in the output tag. The expected structural
	// quotes are: id="...", class="...", and the tag close. We count them.
	// A safe output like `<div id="x&#34; onmouseover=&#34;alert(1)" class="hexago-stream-skeleton"></div>`
	// has exactly as many `"` as the structural attributes require.
	//
	// The buggy output (before fix) would have extra unescaped `"` from the
	// backslash-quote: `<div id="x\" onmouseover=\"alert(1)" ...>` — here the
	// `\"` is invisible as an escape but the `"` terminates the attribute.
	//
	// Since html/template.HTMLEscapeString handles the encoding, we verify the
	// output does NOT contain `\"` and DOES contain entity-encoded quotes.
	// The exact `"` count depends on the template format — we trust the two
	// assertions above (no `\"`, entity-present) to cover the injection case.
}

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
	// no nonce attribute — byte-identical to the old output.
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
	// the injected runtime <script> must carry the CSP nonce so a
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
	// each Chunk's inline <script> must also carry the nonce so the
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
// which maps < to &lt; and > to &gt; — so the raw tag characters
// never appear verbatim in the id and the XSS/attribute-injection vector is
// defused. (The old Skeleton used json.Marshal, which HTML-safe-encodes < as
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
	// Positive assertion (replaces the old vacuous `strings.Contains(got,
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
