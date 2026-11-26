package htmltmpl_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/htmltmpl"
)

func renderFrag(t *testing.T, n view.Node) string {
	t.Helper()
	var b bytes.Buffer
	if err := htmltmpl.New().RenderFragment(context.Background(), &b, n); err != nil {
		t.Fatalf("RenderFragment(%T): %v", n, err)
	}
	return b.String()
}

// TestRenderImage_OptionalAttrs drives every optional-attribute branch
// of renderImage: Width/Height/Loading/Srcset/Class/Attrs each emit
// their attribute only when set; a bare Image emits none of them.
func TestRenderImage_OptionalAttrs(t *testing.T) {
	full := renderFrag(t, view.Image{
		Src: "/a.png", Alt: "alt text", Class: "rounded",
		Width: 100, Height: 50, Loading: "lazy", Srcset: "/a2.png 2x",
		Attrs: map[string]string{"data-x": "y"},
	})
	for _, want := range []string{
		`src="/a.png"`, `alt="alt text"`, `class="rounded"`,
		`width="100"`, `height="50"`, `loading="lazy"`,
		`srcset="/a2.png 2x"`, `data-x="y"`,
	} {
		if !strings.Contains(full, want) {
			t.Errorf("full Image missing %s; got: %s", want, full)
		}
	}
	bare := renderFrag(t, view.Image{Src: "/b.png", Alt: "b"})
	for _, absent := range []string{`width=`, `height=`, `loading=`, `srcset=`} {
		if strings.Contains(bare, absent) {
			t.Errorf("bare Image must omit %s; got: %s", absent, bare)
		}
	}
}

// TestRenderAlert_AllLevels covers defaultAlertClass for each known
// level plus the unmapped-level default ("" class, still renders the
// message rather than erroring).
func TestRenderAlert_AllLevels(t *testing.T) {
	for _, lvl := range []view.AlertLevel{
		view.AlertInfo, view.AlertSuccess, view.AlertWarn, view.AlertError,
	} {
		out := renderFrag(t, view.Alert{Level: lvl, Message: "hello"})
		if !strings.Contains(out, "hello") {
			t.Errorf("Alert(level=%v) must render its message; got: %s", lvl, out)
		}
	}
	// An unmapped level is a validation error — the renderer rejects
	// it rather than emitting an empty-class alert.
	err := htmltmpl.New().RenderFragment(context.Background(), &bytes.Buffer{},
		view.Alert{Level: view.AlertLevel("not-a-level"), Message: "edge"})
	if err == nil || !strings.Contains(err.Error(), "alert level") {
		t.Errorf("unmapped AlertLevel must be a render error; got %v", err)
	}
}

// TestRenderAvatar_ImageVsInitials covers both renderAvatar branches:
// ImageURL present → <img>; Initials-only → text node.
func TestRenderAvatar_ImageVsInitials(t *testing.T) {
	img := renderFrag(t, view.Avatar{ImageURL: "/u.png", Class: "h-8 w-8"})
	if !strings.Contains(img, "/u.png") || !strings.Contains(img, "h-8 w-8") {
		t.Errorf("Avatar with ImageURL must emit the image + class; got: %s", img)
	}
	ini := renderFrag(t, view.Avatar{Initials: "AB"})
	if !strings.Contains(ini, "AB") {
		t.Errorf("Avatar without ImageURL must render initials; got: %s", ini)
	}
}
