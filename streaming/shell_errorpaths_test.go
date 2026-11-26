package streaming_test

import (
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"testing"

	"github.com/inxpired/hexago-runtime/streaming"
	"github.com/inxpired/hexago-runtime/view"
)

// stubRenderer emits caller-controlled bytes (or an error) so the
// Shell/Chunk error branches can be driven deterministically.
type stubRenderer struct {
	pageHTML string
	pageErr  error
	fragErr  error
}

func (s stubRenderer) RenderPage(_ context.Context, w io.Writer, _ view.Node) error {
	if s.pageErr != nil {
		return s.pageErr
	}
	_, _ = io.WriteString(w, s.pageHTML)
	return nil
}

func (s stubRenderer) RenderFragment(_ context.Context, w io.Writer, _ view.Node) error {
	if s.fragErr != nil {
		return s.fragErr
	}
	_, _ = io.WriteString(w, "<span>frag</span>")
	return nil
}

// TestShell_RenderPageError pins the RenderPage-failure branch:
// the renderer's error is surfaced unchanged.
func TestShell_RenderPageError(t *testing.T) {
	boom := errors.New("render boom")
	_, err := streaming.Shell(context.Background(), httptest.NewRecorder(),
		stubRenderer{pageErr: boom}, view.Page{})
	if !errors.Is(err, boom) {
		t.Errorf("Shell must surface RenderPage error; got %v", err)
	}
}

// TestShell_MalformedShellVariants pins all three ErrMalformedShell
// branches: missing <body, an unterminated <body tag, and a missing
// </body>.
func TestShell_MalformedShellVariants(t *testing.T) {
	cases := map[string]string{
		"no body element":    "<html><head></head></html>",
		"unterminated <body": "<body",
		"no closing </body>": "<body>content but never closed",
	}
	for name, html := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := streaming.Shell(context.Background(), httptest.NewRecorder(),
				stubRenderer{pageHTML: html}, view.Page{})
			if !errors.Is(err, streaming.ErrMalformedShell) {
				t.Errorf("%s: got %v; want ErrMalformedShell", name, err)
			}
		})
	}
}

// TestStreamer_ChunkRenderFragmentError pins Chunk's fragment-render
// failure branch: a well-formed shell opens the stream, then a
// RenderFragment error from the same renderer is returned by Chunk
// (the stream is not closed by a chunk failure).
func TestStreamer_ChunkRenderFragmentError(t *testing.T) {
	boom := errors.New("frag boom")
	s, err := streaming.Shell(context.Background(), httptest.NewRecorder(),
		stubRenderer{pageHTML: `<body><div id="slot"></div></body>`, fragErr: boom},
		view.Page{})
	if err != nil {
		t.Fatalf("Shell (well-formed) unexpectedly failed: %v", err)
	}
	if cerr := s.Chunk(context.Background(), "slot", view.Text{Value: "x"}); !errors.Is(cerr, boom) {
		t.Errorf("Chunk must surface RenderFragment error; got %v", cerr)
	}
}
