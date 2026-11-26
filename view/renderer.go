package view

import (
	"context"
	"errors"
	"io"
)

// Renderer converts an IR node tree into HTML bytes. Implementations
// are engine-specific (html/template, Templ, etc.); handlers depend
// only on this interface.
//
// The split between RenderPage and RenderFragment encodes the htmx
// full-vs-partial distinction at the type level: a page has a doctype
// shell, a fragment does not. Passing the wrong root kind returns an
// error rather than silently producing malformed HTML.
type Renderer interface {
	RenderPage(ctx context.Context, w io.Writer, page Node) error
	RenderFragment(ctx context.Context, w io.Writer, frag Node) error
}

// ErrUnsupportedNode is returned when a renderer encounters a node
// kind it does not know how to emit. This is how backends signal
// drift: if a new node kind lands in IR but one renderer lags, the
// conformance test catches it.
var ErrUnsupportedNode = errors.New("view: unsupported node kind")

// ErrWrongRootKind is returned when RenderPage gets a non-Page root
// or RenderFragment gets a Page root. Catches shape mismatches at
// the handler boundary.
var ErrWrongRootKind = errors.New("view: wrong root node kind for call")
