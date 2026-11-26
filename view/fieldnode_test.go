package view

import "testing"

// fieldnode_test.go — node-shape contract for the node-shaped `render: url`
// (FileChip) and `render: image` (ImageThumb) field renderers. These assert
// the IR node each builder emits per value scheme; the end-to-end HTML +
// href-safety behaviour is pinned in
// view/htmltmpl/fieldnode_render_test.go.

func TestFileChip_HTTPValue_EmitsClickableLink(t *testing.T) {
	n := FileChip("https://cdn.example.com/files/report.pdf?sig=abc")
	l, ok := n.(Link)
	if !ok {
		t.Fatalf("FileChip(http) = %T; want view.Link (a clickable anchor)", n)
	}
	if l.Href != "https://cdn.example.com/files/report.pdf?sig=abc" {
		t.Errorf("Link.Href = %q; want the full value", l.Href)
	}
	if l.Label != "report.pdf" {
		t.Errorf("Link.Label = %q; want the filename %q", l.Label, "report.pdf")
	}
	if l.Attrs["target"] != "_blank" || l.Attrs["rel"] != "noopener noreferrer" {
		t.Errorf("Link must open in a new tab safely; got Attrs=%v", l.Attrs)
	}
}

func TestFileChip_S3Value_EmitsNonClickableChip(t *testing.T) {
	// A browser cannot fetch s3:// — the builder must NOT emit a Link (a dead
	// anchor); it must emit a non-clickable span chip.
	n := FileChip("s3://acme-images/report-1/9f8e.jpg")
	if _, isLink := n.(Link); isLink {
		t.Fatalf("FileChip(s3://) emitted a clickable Link — a dead link; want a non-clickable chip")
	}
	s, ok := n.(Section)
	if !ok {
		t.Fatalf("FileChip(s3://) = %T; want view.Section (the chip)", n)
	}
	if s.Tag != SectionSpan || s.Class != "hexago-file-chip" {
		t.Errorf("chip Section = {Tag:%q Class:%q}; want {span hexago-file-chip}", s.Tag, s.Class)
	}
	if len(s.Children) != 1 {
		t.Fatalf("chip must carry one Text child; got %d children", len(s.Children))
	}
	txt, ok := s.Children[0].(Text)
	if !ok || txt.Value != "9f8e.jpg" {
		t.Errorf("chip label = %#v; want Text %q (the filename)", s.Children[0], "9f8e.jpg")
	}
	if s.Attrs["title"] != "s3://acme-images/report-1/9f8e.jpg" {
		t.Errorf("chip title = %q; want the full storage URI", s.Attrs["title"])
	}
}

func TestFileChip_EmptyValue_EmitsEmDash(t *testing.T) {
	n := FileChip("")
	txt, ok := n.(Text)
	if !ok || txt.Value != emDashDisplay {
		t.Errorf("FileChip(\"\") = %#v; want Text %q (EmptyDisplay)", n, emDashDisplay)
	}
}

func TestImageThumb_HTTPValue_EmitsLazyImageLinkedToFull(t *testing.T) {
	n := ImageThumb("https://cdn.example.com/p/hero.png", "Hero")
	l, ok := n.(Link)
	if !ok {
		t.Fatalf("ImageThumb(http) = %T; want view.Link wrapping the thumbnail", n)
	}
	if l.Href != "https://cdn.example.com/p/hero.png" {
		t.Errorf("Link.Href = %q; want the full-image URL", l.Href)
	}
	if len(l.Children) != 1 {
		t.Fatalf("thumbnail Link must wrap exactly one Image child; got %d", len(l.Children))
	}
	img, ok := l.Children[0].(Image)
	if !ok {
		t.Fatalf("Link child = %T; want view.Image (the thumbnail)", l.Children[0])
	}
	if img.Src != "https://cdn.example.com/p/hero.png" {
		t.Errorf("Image.Src = %q; want the value", img.Src)
	}
	if img.Loading != "lazy" {
		t.Errorf("Image.Loading = %q; want %q (lazy-load on list surfaces)", img.Loading, "lazy")
	}
	if img.Alt != "Hero" {
		t.Errorf("Image.Alt = %q; want the supplied alt (native broken-image fallback)", img.Alt)
	}
	if img.Class != "hexago-thumb" {
		t.Errorf("Image.Class = %q; want hexago-thumb", img.Class)
	}
}

func TestImageThumb_EmptyAlt_FallsBackToFilename(t *testing.T) {
	n := ImageThumb("https://cdn.example.com/p/hero.png", "")
	l := n.(Link)
	img := l.Children[0].(Image)
	if img.Alt != "hero.png" {
		t.Errorf("Image.Alt = %q; want the filename fallback %q", img.Alt, "hero.png")
	}
}

func TestImageThumb_S3Value_DegradesToFileChip(t *testing.T) {
	// s3:// is not browser-fetchable as an <img> — must degrade to the file
	// chip (no broken image), NOT emit an Image with a dead src.
	n := ImageThumb("s3://acme-images/report-1/9f8e.jpg", "Photo")
	if _, isLink := n.(Link); isLink {
		t.Fatalf("ImageThumb(s3://) emitted a Link/Image; want the degraded file chip")
	}
	s, ok := n.(Section)
	if !ok {
		t.Fatalf("ImageThumb(s3://) = %T; want the FileChip Section", n)
	}
	if s.Class != "hexago-file-chip" {
		t.Errorf("degraded chip class = %q; want hexago-file-chip", s.Class)
	}
}

func TestImageThumb_EmptyValue_EmitsEmDash(t *testing.T) {
	n := ImageThumb("", "alt")
	txt, ok := n.(Text)
	if !ok || txt.Value != emDashDisplay {
		t.Errorf("ImageThumb(\"\") = %#v; want Text %q", n, emDashDisplay)
	}
}

func TestIsWebURL(t *testing.T) {
	web := []string{"http://a", "https://a", "HTTP://a", "HTTPS://A", "HtTpS://x"}
	nonWeb := []string{"s3://b/k", "gs://b/k", "file:///x", "ftp://x", "photo.jpg", " https://x", "", "//cdn/x"}
	for _, v := range web {
		if !isWebURL(v) {
			t.Errorf("isWebURL(%q) = false; want true", v)
		}
	}
	for _, v := range nonWeb {
		if isWebURL(v) {
			t.Errorf("isWebURL(%q) = true; want false", v)
		}
	}
}

func TestLastPathSegment(t *testing.T) {
	cases := map[string]string{
		"s3://bucket/a/b/c.jpg":             "c.jpg",
		"https://h/x/y/photo.png?sig=1&x=2": "photo.png",
		"https://h/doc.pdf#page=3":          "doc.pdf",
		"photo.jpg":                         "photo.jpg",
		"https://host/":                     "host",
		"s3://bucket/trailing/":             "trailing",
	}
	for in, want := range cases {
		if got := lastPathSegment(in); got != want {
			t.Errorf("lastPathSegment(%q) = %q; want %q", in, got, want)
		}
	}
}
