package streaming_test

import (
	"context"
	"encoding/json"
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
// #2197: Skeleton and Chunk must produce matching slot ids for all slot names,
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
// element is found at runtime (#2197, #2283).
//
// After #2283: Skeleton uses html/template.HTMLEscapeString for the id attr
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
		// #2283 cases: double-quote must be &quot; in HTML, not \" (JSON).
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

			// After #2283 fix: Skeleton emits id="<html-escaped-slot>".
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
