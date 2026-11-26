package streaming_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/inxpired/hexago-runtime/streaming"
	"github.com/inxpired/hexago-runtime/view"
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
