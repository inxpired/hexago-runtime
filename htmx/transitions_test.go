package htmx_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/htmx"
	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/htmltmpl"
)

// renderHead renders a slice of view.Nodes through the html/template
// renderer in HEAD context — every helper in this package is intended
// for Page.Head, so this is the canonical exercise.
func renderHead(t *testing.T, nodes ...view.Node) string {
	t.Helper()
	var buf bytes.Buffer
	if err := htmltmpl.New().RenderPage(context.Background(), &buf, view.Page{
		Title: "test",
		Head:  nodes,
		Body:  []view.Node{view.Text{Value: ""}},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	return buf.String()
}

func TestViewTransitionScript_RendersInlineScript(t *testing.T) {
	got := renderHead(t, htmx.ViewTransitionScript())
	if !strings.Contains(got, "<script>") {
		t.Fatalf("no inline <script> emitted: %s", got)
	}
	if !strings.Contains(got, "document.startViewTransition") {
		t.Errorf("script body missing startViewTransition feature detect: %s", got)
	}
	if !strings.Contains(got, "htmx.config.globalViewTransitions") {
		t.Errorf("script body missing globalViewTransitions assignment: %s", got)
	}
	if !strings.Contains(got, "DOMContentLoaded") {
		t.Errorf("script body missing DOMContentLoaded fallback for early-running case: %s", got)
	}
}

func TestViewTransitionScript_FeatureDetectGuardsAssignment(t *testing.T) {
	got := renderHead(t, htmx.ViewTransitionScript())
	idxDetect := strings.Index(got, "typeof document.startViewTransition")
	idxAssign := strings.Index(got, "globalViewTransitions=true")
	if idxDetect < 0 || idxAssign < 0 {
		t.Fatalf("missing feature detect or assignment: %s", got)
	}
	if idxDetect > idxAssign {
		t.Errorf("feature detect must precede the htmx config write: detect@%d assign@%d", idxDetect, idxAssign)
	}
}

func TestViewTransitionCSS_RendersStyleBlock(t *testing.T) {
	got := renderHead(t, htmx.ViewTransitionCSS())
	if !strings.Contains(got, "<style>") {
		t.Fatalf("no inline <style> emitted: %s", got)
	}
	if !strings.Contains(got, "::view-transition-old") || !strings.Contains(got, "::view-transition-new") {
		t.Errorf("style missing both old + new pseudo-elements: %s", got)
	}
	if !strings.Contains(got, "180ms") {
		t.Errorf("style missing default duration: %s", got)
	}
}

func TestViewTransitionCSS_HasReducedMotionOverride(t *testing.T) {
	got := renderHead(t, htmx.ViewTransitionCSS())
	if !strings.Contains(got, "prefers-reduced-motion:reduce") {
		t.Errorf("style missing prefers-reduced-motion media query: %s", got)
	}
	if !strings.Contains(got, "animation:none") {
		t.Errorf("reduced-motion override missing animation:none: %s", got)
	}
}

// Compile-time check that the helpers return view.Node so they
// compose into Page.Head alongside the other head helpers.
var (
	_ view.Node = htmx.ViewTransitionScript()
	_ view.Node = htmx.ViewTransitionCSS()
)
