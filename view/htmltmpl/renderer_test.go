package htmltmpl_test

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/conformancetest"
	"github.com/inxpired/hexago-runtime/view/htmltmpl"
)

func TestConformance(t *testing.T) {
	conformancetest.Run(t, htmltmpl.New())
}

func TestConformanceNegative(t *testing.T) {
	conformancetest.RunNegative(t, htmltmpl.New())
}

func TestRenderFragmentRejectsPage(t *testing.T) {
	r := htmltmpl.New()
	err := r.RenderFragment(context.Background(), &bytes.Buffer{}, view.Page{})
	if !errors.Is(err, view.ErrWrongRootKind) {
		t.Fatalf("got %v, want ErrWrongRootKind", err)
	}
}

func TestRenderPageRejectsFragment(t *testing.T) {
	r := htmltmpl.New()
	err := r.RenderPage(context.Background(), &bytes.Buffer{}, view.Fragment{})
	if !errors.Is(err, view.ErrWrongRootKind) {
		t.Fatalf("got %v, want ErrWrongRootKind", err)
	}
}

func TestUnsupportedNodeError(t *testing.T) {
	r := htmltmpl.New()
	err := r.RenderFragment(context.Background(), &bytes.Buffer{}, view.Section{Tag: "video"})
	if !errors.Is(err, view.ErrUnsupportedNode) {
		t.Fatalf("got %v, want ErrUnsupportedNode", err)
	}
}

// The LoadingState self-emitter regression tests moved to
// view/loadingstate (the LoadingState builder package) — LoadingState
// was demoted out of the IR in the IR-tier tidy-up (Phase 2).
