package htmltmpl_test

// fieldnode_render_test.go — end-to-end HTML rendering of the node-shaped
// `render: url` (view.FileChip) and `render: image` (view.ImageThumb)
// renderers, including the href-safety chokepoint they inherit.

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/htmltmpl"
)

func renderNode(t *testing.T, n view.Node) string {
	t.Helper()
	var buf bytes.Buffer
	if err := htmltmpl.New().RenderFragment(context.Background(), &buf,
		view.Fragment{Children: []view.Node{n}}); err != nil {
		t.Fatalf("RenderFragment: %v", err)
	}
	return buf.String()
}

func TestFileChip_HTTP_RendersAnchor(t *testing.T) {
	got := renderNode(t, view.FileChip("https://cdn.example.com/f/report.pdf"))
	if !strings.Contains(got, `<a `) || !strings.Contains(got, `href="https://cdn.example.com/f/report.pdf"`) {
		t.Errorf("http file chip must render a clickable anchor; got:\n%s", got)
	}
	if !strings.Contains(got, "report.pdf") {
		t.Errorf("chip must show the filename; got:\n%s", got)
	}
}

func TestFileChip_S3_RendersNoAnchor(t *testing.T) {
	got := renderNode(t, view.FileChip("s3://acme-images/v1/9f8e.jpg"))
	if strings.Contains(got, "<a ") {
		t.Errorf("s3:// file chip must NOT render a dead anchor; got:\n%s", got)
	}
	if !strings.Contains(got, `class="hexago-file-chip"`) || !strings.Contains(got, "9f8e.jpg") {
		t.Errorf("s3:// chip must render a labelled span with the filename; got:\n%s", got)
	}
}

func TestImageThumb_HTTP_RendersLazyImgInAnchor(t *testing.T) {
	got := renderNode(t, view.ImageThumb("https://cdn.example.com/p/hero.png", "Hero"))
	if !strings.Contains(got, "<img ") || !strings.Contains(got, `src="https://cdn.example.com/p/hero.png"`) {
		t.Errorf("http image thumb must render an <img>; got:\n%s", got)
	}
	if !strings.Contains(got, `loading="lazy"`) {
		t.Errorf("thumbnail must be lazy-loaded; got:\n%s", got)
	}
	if !strings.Contains(got, `alt="Hero"`) {
		t.Errorf("thumbnail must carry alt text; got:\n%s", got)
	}
	if !strings.Contains(got, "<a ") {
		t.Errorf("thumbnail must link to the full image; got:\n%s", got)
	}
}

func TestImageThumb_S3_DegradesToChipNoImg(t *testing.T) {
	got := renderNode(t, view.ImageThumb("s3://acme-images/v1/photo.jpg", "Photo"))
	if strings.Contains(got, "<img ") {
		t.Errorf("s3:// image thumb must NOT render a broken <img>; got:\n%s", got)
	}
	if !strings.Contains(got, `class="hexago-file-chip"`) || !strings.Contains(got, "photo.jpg") {
		t.Errorf("s3:// image thumb must degrade to the file chip; got:\n%s", got)
	}
}

// TestFieldNode_HrefSafety_Neutralised proves the node-shaped renderers
// inherit the shared protocol allow-list: a stored javascript: value is
// neutralised at the render chokepoint (no new sink is opened).
func TestFieldNode_HrefSafety_Neutralised(t *testing.T) {
	// A javascript: value is a web-scheme miss (isWebURL is false), so it
	// degrades to the chip — no anchor at all, and the scheme never appears
	// in an href.
	got := renderNode(t, view.FileChip("javascript:alert(1)"))
	if strings.Contains(got, "<a ") {
		t.Errorf("javascript: value must not render an anchor; got:\n%s", got)
	}
	// A crafted http-looking href that the allow-list would still neutralise
	// is exercised by the shared renderer_href_security_test.go; here we only
	// assert the node path emits no javascript href.
	if strings.Contains(got, "href=\"javascript:") {
		t.Errorf("javascript: scheme leaked into an href; got:\n%s", got)
	}
}
