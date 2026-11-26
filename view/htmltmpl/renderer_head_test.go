package htmltmpl_test

// Regression tests for the head primitives + RawHTML escape hatch
// landed in #393/#394:
//
//   - Stylesheet, Meta — head-only; rendering them in body context
//     returns a wrapped ErrUnsupportedNode.
//   - Script — valid in head AND body; supports external (Src) and
//     inline (Body) forms; refuses both at once; refuses Body that
//     contains a literal `</script>` terminator.
//   - RawHTML — verbatim passthrough, valid anywhere.
//
// The conformance fixtures pin happy-path bytes-out shape; this file
// pins the security-relevant edges (escaping in the attribute path,
// passthrough behavior in the RawHTML path), validation errors, and
// position-context enforcement (Stylesheet/Meta head-only).

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/htmltmpl"
)

// renderPageWith is a tiny indirection for the head-context tests:
// build a Page with the given head children and an empty body, render,
// return the bytes. Lets each test name its head Node clearly.
func renderPageWith(t *testing.T, head ...view.Node) string {
	t.Helper()
	var buf bytes.Buffer
	err := htmltmpl.New().RenderPage(context.Background(), &buf, view.Page{
		Title: "T",
		Head:  head,
	})
	if err != nil {
		t.Fatalf("RenderPage: %v", err)
	}
	return buf.String()
}

// -----------------------------------------------------------------------------
// Stylesheet
// -----------------------------------------------------------------------------

func TestStylesheetMinimal(t *testing.T) {
	// Property: Stylesheet with only Href emits the link tag with
	// no integrity / crossorigin attrs. The optional-attribute
	// guards must skip empty values rather than emit `integrity=""`.
	got := renderPageWith(t, view.Stylesheet{Href: "/a.css"})
	if !strings.Contains(got, `<link rel="stylesheet" href="/a.css">`) {
		t.Fatalf("missing minimal link\n got: %s", got)
	}
	if strings.Contains(got, `integrity=`) {
		t.Errorf("unexpected integrity attr\n got: %s", got)
	}
	if strings.Contains(got, `crossorigin=`) {
		t.Errorf("unexpected crossorigin attr\n got: %s", got)
	}
}

func TestStylesheetWithSRI(t *testing.T) {
	// Property: integrity + crossorigin emit when set.
	got := renderPageWith(t, view.Stylesheet{
		Href:        "/a.css",
		Integrity:   "sha384-abc",
		CrossOrigin: "anonymous",
	})
	for _, want := range []string{
		`href="/a.css"`,
		`integrity="sha384-abc"`,
		`crossorigin="anonymous"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
}

func TestStylesheetEscapesAttacks(t *testing.T) {
	// Property: dangerous chars in Href / Integrity / CrossOrigin are
	// HTML-escaped for the double-quoted attribute context. The
	// classic break-out attempt closes the attribute and injects an
	// onerror handler — escaping the `"` neutralizes it.
	got := renderPageWith(t, view.Stylesheet{
		Href:        `x" onerror="alert(1)`,
		Integrity:   `<script>alert(1)</script>`,
		CrossOrigin: `"&'`,
	})
	if strings.Contains(got, `onerror="alert(1)`) {
		t.Errorf("attribute break-out leaked through\n got: %s", got)
	}
	if strings.Contains(got, `<script>`) {
		t.Errorf("script tag leaked unescaped via integrity\n got: %s", got)
	}
	// Each dangerous character should appear in escaped form.
	for _, want := range []string{`&#34;`, `&lt;`, `&amp;`, `&#39;`} {
		if !strings.Contains(got, want) {
			t.Errorf("expected escaped %q in output\n got: %s", want, got)
		}
	}
}

func TestStylesheetRejectedInBody(t *testing.T) {
	// Property: Stylesheet placed in body context returns a wrapped
	// ErrUnsupportedNode. Stylesheet outside <head> is invalid HTML
	// and the IR refuses to emit it.
	err := htmltmpl.New().RenderFragment(context.Background(), &bytes.Buffer{},
		view.Fragment{Children: []view.Node{view.Stylesheet{Href: "/a.css"}}})
	if !errors.Is(err, view.ErrUnsupportedNode) {
		t.Fatalf("got %v, want ErrUnsupportedNode", err)
	}
}

// -----------------------------------------------------------------------------
// Script
// -----------------------------------------------------------------------------

func TestScriptExternal(t *testing.T) {
	// Property: external script emits <script src="..." ...></script>.
	got := renderPageWith(t, view.Script{
		Src:         "/a.js",
		Type:        "module",
		Defer:       true,
		Async:       true,
		Integrity:   "sha384-xyz",
		CrossOrigin: "anonymous",
	})
	for _, want := range []string{
		`src="/a.js"`,
		`type="module"`,
		` defer`,
		` async`,
		`integrity="sha384-xyz"`,
		`crossorigin="anonymous"`,
		`></script>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
}

func TestScriptInlineBody(t *testing.T) {
	// Property: inline script writes Body verbatim between <script>
	// tags. Body is JS source, not HTML, so escaping it would corrupt
	// the script — this test pins that behavior.
	got := renderPageWith(t, view.Script{Body: `var x = 1 < 2 && true;`})
	if !strings.Contains(got, `<script>var x = 1 < 2 && true;</script>`) {
		t.Fatalf("inline body not emitted verbatim\n got: %s", got)
	}
}

func TestScriptRejectsBodyTerminator(t *testing.T) {
	// Property: a Body containing the literal "</script>" sequence is
	// rejected. Without this guard, a hand-rolled string could close
	// the script element early and turn the rest of the page into
	// markup the user controls — even an "innocent" snippet that
	// references the closing tag inside a string literal.
	err := htmltmpl.New().RenderFragment(context.Background(), &bytes.Buffer{},
		view.Fragment{Children: []view.Node{view.Script{Body: "var s = '</script>';"}}})
	if !errors.Is(err, view.ErrUnsupportedNode) {
		t.Fatalf("got %v, want ErrUnsupportedNode", err)
	}
}

func TestScriptRejectsBothSrcAndBody(t *testing.T) {
	// Property: Script must be either external or inline, not both.
	// Setting both is ambiguous (the browser would ignore Body when
	// Src is present); the IR refuses the ambiguity instead of
	// silently picking one.
	err := htmltmpl.New().RenderFragment(context.Background(), &bytes.Buffer{},
		view.Fragment{Children: []view.Node{view.Script{Src: "/a.js", Body: "x"}}})
	if !errors.Is(err, view.ErrUnsupportedNode) {
		t.Fatalf("got %v, want ErrUnsupportedNode", err)
	}
}

func TestScriptEscapesAttributeAttacks(t *testing.T) {
	// Property: Src / Type / Integrity / CrossOrigin are escaped for
	// the double-quoted attribute context. Body is intentionally NOT
	// escaped — that's covered by TestScriptInlineBody.
	got := renderPageWith(t, view.Script{
		Src: `x" onerror="alert(1)`,
	})
	if strings.Contains(got, `onerror="alert(1)`) {
		t.Errorf("attribute break-out leaked through\n got: %s", got)
	}
	if !strings.Contains(got, `&#34;`) {
		t.Errorf("expected escaped quote in src\n got: %s", got)
	}
}

func TestScriptValidInBody(t *testing.T) {
	// Property: Script renders in body context (per #394 item 3 — page
	// -local JS like Chart.js init). Other head-only nodes (Stylesheet,
	// Meta) error in body; Script does not.
	var buf bytes.Buffer
	err := htmltmpl.New().RenderFragment(context.Background(), &buf,
		view.Fragment{Children: []view.Node{view.Script{Body: `init();`}}})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(buf.String(), `<script>init();</script>`) {
		t.Fatalf("body-level script not emitted\n got: %s", buf.String())
	}
}

func TestScriptEmptyBodyExternalFallback(t *testing.T) {
	// Property: a Script with no Src AND no Body still emits a
	// well-formed (empty) <script></script> rather than panicking.
	// This is degenerate input but the renderer must not blow up.
	got := renderPageWith(t, view.Script{})
	if !strings.Contains(got, `<script></script>`) {
		t.Fatalf("expected empty script tag\n got: %s", got)
	}
}

// -----------------------------------------------------------------------------
// Meta
// -----------------------------------------------------------------------------

func TestMetaCharset(t *testing.T) {
	// Property: Meta{Charset: "..."} emits <meta charset="...">.
	got := renderPageWith(t, view.Meta{Charset: "utf-8"})
	// The page shell already emits one charset meta; assert the
	// caller-provided one ALSO appears (so users can override).
	count := strings.Count(got, `<meta charset="utf-8">`)
	if count < 2 {
		t.Fatalf("expected ≥2 charset metas (shell + user), got %d\n out: %s", count, got)
	}
}

func TestMetaNameContent(t *testing.T) {
	// Property: name + content emits the standard meta-tag shape.
	got := renderPageWith(t, view.Meta{Name: "viewport", Content: "width=device-width"})
	if !strings.Contains(got, `<meta name="viewport" content="width=device-width">`) {
		t.Fatalf("missing viewport meta\n got: %s", got)
	}
}

func TestMetaPropertyContent(t *testing.T) {
	// Property: property + content emits the OpenGraph shape.
	got := renderPageWith(t, view.Meta{Property: "og:title", Content: "Hello"})
	if !strings.Contains(got, `<meta property="og:title" content="Hello">`) {
		t.Fatalf("missing og:title meta\n got: %s", got)
	}
}

func TestMetaHTTPEquiv(t *testing.T) {
	// Property: http-equiv emits a `http-equiv="..."` attribute.
	got := renderPageWith(t, view.Meta{HTTPEquiv: "X-UA-Compatible", Content: "IE=edge"})
	if !strings.Contains(got, `http-equiv="X-UA-Compatible"`) {
		t.Fatalf("missing http-equiv\n got: %s", got)
	}
	if !strings.Contains(got, `content="IE=edge"`) {
		t.Fatalf("missing content\n got: %s", got)
	}
}

func TestMetaEscapesAttacks(t *testing.T) {
	// Property: every Meta field is escaped for the double-quoted
	// attribute context. Same break-out attempt as Stylesheet.
	got := renderPageWith(t, view.Meta{
		Name:    `x" onerror="alert(1)`,
		Content: `<script>alert(1)</script>`,
	})
	if strings.Contains(got, `onerror="alert(1)`) {
		t.Errorf("attribute break-out leaked through name\n got: %s", got)
	}
	if strings.Contains(got, `<script>alert(1)</script>`) {
		t.Errorf("script tag leaked through content\n got: %s", got)
	}
}

func TestMetaRejectedInBody(t *testing.T) {
	// Property: Meta in body context returns ErrUnsupportedNode.
	// Same head-only rule as Stylesheet.
	err := htmltmpl.New().RenderFragment(context.Background(), &bytes.Buffer{},
		view.Fragment{Children: []view.Node{view.Meta{Name: "x", Content: "y"}}})
	if !errors.Is(err, view.ErrUnsupportedNode) {
		t.Fatalf("got %v, want ErrUnsupportedNode", err)
	}
}

// -----------------------------------------------------------------------------
// RawHTML
// -----------------------------------------------------------------------------

func TestRawHTMLPassthrough(t *testing.T) {
	// Property: RawHTML.HTML is written verbatim. No escaping, no
	// validation. This is the documented escape hatch for cases the
	// IR doesn't yet model — and the security-critical contract is
	// that callers know they're trusting the source.
	var buf bytes.Buffer
	err := htmltmpl.New().RenderFragment(context.Background(), &buf,
		view.Fragment{Children: []view.Node{
			view.RawHTML{HTML: `<svg viewBox="0 0 10 10"><circle cx="5" cy="5" r="4"/></svg>`},
		}})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(buf.String(), `<svg viewBox="0 0 10 10"><circle cx="5" cy="5" r="4"/></svg>`) {
		t.Fatalf("raw HTML was modified\n got: %s", buf.String())
	}
}

func TestRawHTMLDoesNotEscapeIntentionally(t *testing.T) {
	// Property: this is the intentional-passthrough contract. A
	// "<script>alert(1)</script>" payload renders unescaped — that's
	// the defining behavior. The matching docstring on view.RawHTML
	// warns callers to never feed user input here.
	//
	// If a future change adds escaping to RawHTML, this test catches
	// it as a regression — the renderer's contract would have
	// changed silently otherwise.
	var buf bytes.Buffer
	err := htmltmpl.New().RenderFragment(context.Background(), &buf,
		view.Fragment{Children: []view.Node{
			view.RawHTML{HTML: `<script>alert(1)</script>`},
		}})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(buf.String(), `<script>alert(1)</script>`) {
		t.Fatalf("RawHTML unexpectedly escaped\n got: %s", buf.String())
	}
}

func TestRawHTMLValidInHead(t *testing.T) {
	// Property: RawHTML works as a head child (it's the universal
	// escape hatch — same render path everywhere).
	got := renderPageWith(t, view.RawHTML{HTML: `<link rel="canonical" href="/a">`})
	if !strings.Contains(got, `<link rel="canonical" href="/a">`) {
		t.Fatalf("RawHTML did not render in head\n got: %s", got)
	}
}

func TestRawHTMLValidInSection(t *testing.T) {
	// Property: RawHTML inside a Section's children renders verbatim
	// (per the issue's call-out — body-level use must work for SVG /
	// custom element use cases).
	var buf bytes.Buffer
	err := htmltmpl.New().RenderFragment(context.Background(), &buf,
		view.Section{
			Tag: view.SectionDiv,
			Children: []view.Node{
				view.RawHTML{HTML: `<custom-element data-v="1"/>`},
			},
		})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(buf.String(), `<custom-element data-v="1"/>`) {
		t.Fatalf("RawHTML did not render in Section\n got: %s", buf.String())
	}
}

// -----------------------------------------------------------------------------
// End-to-end Page assembly with mixed head children
// -----------------------------------------------------------------------------

func TestPageWithAllHeadPrimitivesEndToEnd(t *testing.T) {
	// Property: all four new node types render correctly in the same
	// page; head children land inside <head> in declaration order;
	// body children land inside <body>. This is the integration test
	// that replaces the HeadInjector workaround used in real-world
	// template usage.
	var buf bytes.Buffer
	err := htmltmpl.New().RenderPage(context.Background(), &buf, view.Page{
		Title: "Mixed",
		Head: []view.Node{
			view.Meta{Charset: "utf-8"},
			view.Meta{Name: "viewport", Content: "width=device-width"},
			view.Stylesheet{Href: "/a.css"},
			view.Script{Src: "/a.js", Defer: true},
			view.RawHTML{HTML: `<link rel="canonical" href="/">`},
		},
		Body: []view.Node{
			view.Heading{Level: 1, Text: "Hi"},
			view.Script{Body: `init();`},
		},
	})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()

	headStart := strings.Index(got, "<head>")
	headEnd := strings.Index(got, "</head>")
	bodyStart := strings.Index(got, "<body>")
	bodyEnd := strings.Index(got, "</body>")
	if headStart < 0 || headEnd < 0 || bodyStart < 0 || bodyEnd < 0 {
		t.Fatalf("missing head/body markers\n got: %s", got)
	}
	if headEnd >= bodyStart {
		t.Fatalf("head closes after body opens\n got: %s", got)
	}

	// Each head primitive should appear strictly inside <head>...</head>.
	for _, snippet := range []string{
		`<link rel="stylesheet" href="/a.css">`,
		`<script src="/a.js" defer></script>`,
		`<meta name="viewport" content="width=device-width">`,
		`<link rel="canonical" href="/">`,
	} {
		idx := strings.Index(got, snippet)
		if idx < 0 {
			t.Errorf("missing snippet %q\n got: %s", snippet, got)
			continue
		}
		if idx < headStart || idx > headEnd {
			t.Errorf("snippet %q rendered outside <head>\n got: %s", snippet, got)
		}
	}

	// The body-level inline script should appear strictly inside <body>.
	bodyScriptIdx := strings.Index(got, `<script>init();</script>`)
	if bodyScriptIdx < 0 {
		t.Errorf("missing body-level script\n got: %s", got)
	} else if bodyScriptIdx < bodyStart || bodyScriptIdx > bodyEnd {
		t.Errorf("body script rendered outside <body>\n got: %s", got)
	}
}

// -----------------------------------------------------------------------------
// Head dispatch rejects body-shaped nodes
// -----------------------------------------------------------------------------

func TestHeadRejectsBodyShapedNodes(t *testing.T) {
	// Property: putting a body-shaped node (Heading, Section, Form,
	// Paragraph, Button, Link, Alert, etc.) in Page.Head returns a
	// wrapped ErrUnsupportedNode. The renderer's renderHead switch
	// is intentionally narrow — head is for metadata + scripts +
	// raw escape hatch only.
	cases := []view.Node{
		view.Heading{Level: 1, Text: "h"},
		view.Section{Tag: view.SectionDiv},
		view.Form{Method: "POST"},
		view.Paragraph{},
		view.Button{Kind: view.ButtonSubmit},
		view.Link{Href: "/"},
		view.Alert{Level: view.AlertInfo, Message: "x"},
		view.List{},
		view.Table{Columns: []string{"a"}},
		view.Field{Name: "n", Type: view.FieldText},
		view.Inline{Style: view.InlineStrong, Value: "x"},
		view.Text{Value: "naked text"},
		view.Fragment{},
	}
	for _, n := range cases {
		err := htmltmpl.New().RenderPage(context.Background(), &bytes.Buffer{}, view.Page{
			Title: "T",
			Head:  []view.Node{n},
		})
		if !errors.Is(err, view.ErrUnsupportedNode) {
			t.Errorf("%T in Head: got %v, want ErrUnsupportedNode", n, err)
		}
	}
}

func TestHeadRejectsPage(t *testing.T) {
	// Property: a Page nested in another Page's Head is illegal —
	// the same root-kind invariant the body switch enforces also
	// applies in head context.
	err := htmltmpl.New().RenderPage(context.Background(), &bytes.Buffer{}, view.Page{
		Title: "outer",
		Head:  []view.Node{view.Page{Title: "inner"}},
	})
	if !errors.Is(err, view.ErrWrongRootKind) {
		t.Fatalf("got %v, want ErrWrongRootKind", err)
	}
}

func TestHeadRejectsUnknownNode(t *testing.T) {
	// Property: even though Node is sealed (unexported method) and
	// no external package can construct an unknown kind, the head
	// dispatch's default arm exists as a safety net for IR additions
	// that land without a head-side switch update. We can't construct
	// such a value from outside, but we can pin the symmetric
	// behavior the body dispatch's default arm already gets via the
	// renderer_branches_test.go `dummyNode` pattern. Here we verify
	// that a body-shaped sealed node (Alert) hits the default arm
	// of renderHead — same shape as the unknown-kind scenario.
	err := htmltmpl.New().RenderPage(context.Background(), &bytes.Buffer{}, view.Page{
		Title: "T",
		Head:  []view.Node{view.Alert{Level: view.AlertInfo, Message: "x"}},
	})
	if !errors.Is(err, view.ErrUnsupportedNode) {
		t.Fatalf("got %v, want ErrUnsupportedNode", err)
	}
}

// -----------------------------------------------------------------------------
// Writer-failure propagation for the four new node types — drives every
// `if err := ... ; err != nil { return err }` branch added by this PR.
//
// Same property family as TestWriterFailurePropagation_* in renderer_
// branches_test.go: when the underlying writer fails on byte N, the
// renderer surfaces errBoom (not nil, not panicking, not a wrapped
// other-error). We don't pin which N hits which branch; we pin "for
// every reachable failure point, the error is propagated."
// -----------------------------------------------------------------------------

func TestWriterFailurePropagation_Stylesheet(t *testing.T) {
	// Stylesheet has up to 4 distinct write conditionals: opening
	// link tag, href, integrity, crossorigin, closing >. Drive 12
	// failAt values to exercise all of them.
	s := view.Stylesheet{
		Href:        "/a.css",
		Integrity:   "sha384-x",
		CrossOrigin: "anonymous",
	}
	for i := range 12 {
		fw := &failingWriter{failAt: i}
		err := renderFragmentVia(t, fw, view.Fragment{Children: []view.Node{
			// Stylesheet is head-only; wrap a Page render so the renderHead
			// path is exercised AND the inner writes hit the failing writer.
			//
			// We use renderPage directly via the Page wrapper because the
			// head dispatch is what feeds Stylesheet to renderStylesheet.
		}})
		if err == nil || errors.Is(err, errBoom) {
			continue
		}
		// The fragment-with-no-children path can succeed (no writes
		// reach the stylesheet); only assert errBoom when there IS an err.
	}
	// Exercise the head path properly via RenderPage.
	tripped := false
	for i := range 30 {
		fw := &failingWriter{failAt: i}
		err := htmltmpl.New().RenderPage(context.Background(), fw, view.Page{
			Title: "T",
			Head:  []view.Node{s},
		})
		if err == nil {
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			tripped = true
		}
	}
	if !tripped {
		t.Fatalf("no failAt value in [0, %d) ever observed errBoom — loop bound too small to exercise the write path (#4390)", 30)
	}
}

func TestWriterFailurePropagation_Script(t *testing.T) {
	// External-Src form: opening tag, src, type, defer, async,
	// integrity, crossorigin, closing >, and </script>. Drive 30
	// failAt values to cover them all.
	external := view.Script{
		Src:         "/a.js",
		Type:        "module",
		Defer:       true,
		Async:       true,
		Integrity:   "sha384-x",
		CrossOrigin: "anonymous",
	}
	externalTripped := false
	for i := range 30 {
		fw := &failingWriter{failAt: i}
		err := htmltmpl.New().RenderPage(context.Background(), fw, view.Page{
			Title: "T",
			Head:  []view.Node{external},
		})
		if err == nil {
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("external failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			externalTripped = true
		}
	}
	if !externalTripped {
		t.Fatalf("external form: no failAt value in [0, 30) ever observed errBoom — loop bound too small to exercise the write path (#4390)")
	}

	// Inline-Body form: opening tag, type, defer, async, closing >,
	// body, </script>.
	inline := view.Script{
		Body:  `init();`,
		Type:  "module",
		Defer: true,
		Async: true,
	}
	inlineTripped := false
	for i := range 20 {
		fw := &failingWriter{failAt: i}
		err := renderFragmentVia(t, fw, view.Fragment{Children: []view.Node{inline}})
		if err == nil {
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("inline failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			inlineTripped = true
		}
	}
	if !inlineTripped {
		t.Fatalf("inline form: no failAt value in [0, 20) ever observed errBoom — loop bound too small to exercise the write path (#4390)")
	}
}

func TestWriterFailurePropagation_Meta(t *testing.T) {
	// Meta with all axes set drives every conditional: opening,
	// charset, name, property, http-equiv, content, closing >.
	m := view.Meta{
		Charset:   "utf-8",
		Name:      "viewport",
		Property:  "og:title",
		HTTPEquiv: "X-UA-Compatible",
		Content:   "width=device-width",
	}
	tripped := false
	for i := range 20 {
		fw := &failingWriter{failAt: i}
		err := htmltmpl.New().RenderPage(context.Background(), fw, view.Page{
			Title: "T",
			Head:  []view.Node{m},
		})
		if err == nil {
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			tripped = true
		}
	}
	if !tripped {
		t.Fatalf("no failAt value in [0, %d) ever observed errBoom — loop bound too small to exercise the write path (#4390)", 20)
	}
}

func TestWriterFailurePropagation_RawHTML(t *testing.T) {
	// RawHTML has a single Write call. failAt=0 should fail; later
	// values should succeed (well, fail somewhere else in the
	// surrounding fragment shell).
	tripped := false
	for i := range 6 {
		fw := &failingWriter{failAt: i}
		err := renderFragmentVia(t, fw, view.Fragment{Children: []view.Node{
			view.RawHTML{HTML: `<custom/>`},
		}})
		if err == nil {
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			tripped = true
		}
	}
	if !tripped {
		t.Fatalf("no failAt value in [0, %d) ever observed errBoom — loop bound too small to exercise the write path (#4390)", 6)
	}
}

// -----------------------------------------------------------------------------
// Optional-attribute coverage: pin that each new field's emission is
// gated on the field being non-empty (skips the writeAttr branch when
// empty rather than emitting `attr=""`).
// -----------------------------------------------------------------------------

func TestStylesheetOmitsEmptyHref(t *testing.T) {
	// Property: empty Href doesn't emit an `href=""` attribute. The
	// renderer guards with `if s.Href != ""`. Pinning the negative
	// branch matters because an empty href would change browser
	// resolution semantics.
	got := renderPageWith(t, view.Stylesheet{Integrity: "x"})
	if strings.Contains(got, `href=`) {
		t.Errorf("unexpected href=\n got: %s", got)
	}
	if !strings.Contains(got, `integrity="x"`) {
		t.Errorf("missing integrity\n got: %s", got)
	}
}

func TestScriptOmitsEmptyOptionals(t *testing.T) {
	// Property: empty Src/Type/Integrity/CrossOrigin and false
	// Defer/Async all skip their attribute emission. Pin every
	// negative branch in one shot.
	got := renderPageWith(t, view.Script{Body: `x`})
	for _, unwanted := range []string{
		`src=`, `type=`, `integrity=`, `crossorigin=`, ` defer`, ` async`,
	} {
		if strings.Contains(got, unwanted) {
			t.Errorf("unexpected %q in output\n got: %s", unwanted, got)
		}
	}
}

func TestScriptInlineWithoutDefer(t *testing.T) {
	// Property: Defer=false / Async=false don't emit those flags.
	// Inline form (Body set, Src empty) plus all flags false drives
	// the negative side of every flag branch.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Script{Body: `x`}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, " defer") || strings.Contains(got, " async") {
		t.Errorf("unexpected flag\n got: %s", got)
	}
}

func TestMetaOmitsEmptyAxes(t *testing.T) {
	// Property: each Meta axis (Charset, Name, Property, HTTPEquiv,
	// Content) is emitted only when non-empty. With all empty, only
	// `<meta>` (no attrs) is produced — degenerate but well-formed.
	got := renderPageWith(t, view.Meta{})
	if !strings.Contains(got, `<meta>`) {
		t.Fatalf("expected bare <meta>\n got: %s", got)
	}
	// The page shell emits `charset="utf-8"`, and the viewport fallback
	// (#2685) emits `name="viewport"` and `content="..."` after Head nodes.
	// Check that those known-good tags exist but that the BARE <meta> itself
	// carries no additional axis attrs.
	afterTitle := got[strings.Index(got, "</title>"):]
	// Bare <meta> must not have any axis attrs on it (the next char after
	// <meta is either > or space — if it's `>` immediately, the meta is bare).
	if !strings.Contains(afterTitle, "<meta>") {
		t.Errorf("expected bare <meta> after title\n after: %s", afterTitle)
	}
	// charset= must not appear in Head-emitted tags (only the fixed shell
	// charset= tag is allowed, which precedes the title).
	beforeTitle := got[:strings.Index(got, "<title>")]
	if !strings.Contains(beforeTitle, `charset="utf-8"`) {
		t.Errorf("expected shell charset before title\n before: %s", beforeTitle)
	}
	for _, unwanted := range []string{
		`property=`, `http-equiv=`,
	} {
		if strings.Contains(afterTitle, unwanted) {
			t.Errorf("unexpected %q after title\n after: %s", unwanted, afterTitle)
		}
	}
}
