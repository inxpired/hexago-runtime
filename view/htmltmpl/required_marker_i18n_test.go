package htmltmpl

// required_marker_i18n_test.go — the sr-only " (required)" keying tooth.
//
// The marker is the one user-visible string this renderer AUTHORS rather than
// receives through the view IR, so it was the one string a bilingual adoption
// could not translate: it went out as a hard-coded English literal on every
// required control's label. It now routes through i18n.TCF like every other
// keyed string, with the English literal as its fallback.

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/i18n"
	"github.com/inxpired/hexago-runtime/view"
)

// renderRequiredField renders a form carrying one required field of the given
// type through the public entry point, so the ctx really does travel the same
// route a request takes.
func renderRequiredField(t *testing.T, ctx context.Context, typ view.FieldType) string {
	t.Helper()
	var buf bytes.Buffer
	f := view.Field{Type: typ, Name: "code", Label: "Code", Required: true}
	if typ == view.FieldRadio {
		f.Options = []view.SelectOption{{Value: "a", Label: "A"}}
	}
	if err := New().RenderFragment(ctx, &buf, view.Form{Fields: []view.Node{f}}); err != nil {
		t.Fatalf("RenderFragment: %v", err)
	}
	return buf.String()
}

// TestRequiredMarker_IsKeyed pins that the sr-only marker resolves through the
// request locale on EVERY field arm that emits it — the generic label span, the
// checkbox span, and the radio <legend>.
func TestRequiredMarker_IsKeyed(t *testing.T) {
	t.Cleanup(func() { i18n.SetTranslator(nil) })
	i18n.SetTranslator(i18n.MapTranslator(map[i18n.Locale]map[string]string{
		"id": {"common.field.required": " (wajib)"},
	}, "id"))

	ctx := i18n.WithLocale(context.Background(), "id")
	for _, typ := range []view.FieldType{view.FieldText, view.FieldCheckbox, view.FieldRadio} {
		t.Run(string(typ), func(t *testing.T) {
			out := renderRequiredField(t, ctx, typ)
			if !strings.Contains(out, `<span class="sr-only"> (wajib)</span>`) {
				t.Errorf("required marker must render in the request locale:\n%s", out)
			}
			if strings.Contains(out, `<span class="sr-only"> (required)</span>`) {
				t.Errorf("the English literal must not survive a resolved translation:\n%s", out)
			}
		})
	}
}

// TestRequiredMarker_UnwiredIsByteIdentical is the byte-stability contract: an
// app with no translator installed (the freshly-scaffolded default) must emit
// exactly the markup it emitted before the string was keyed.
func TestRequiredMarker_UnwiredIsByteIdentical(t *testing.T) {
	const want = `<span aria-hidden="true" class="ml-0.5 text-red-500">*</span><span class="sr-only"> (required)</span>`
	for _, typ := range []view.FieldType{view.FieldText, view.FieldCheckbox, view.FieldRadio} {
		out := renderRequiredField(t, context.Background(), typ)
		if !strings.Contains(out, want) {
			t.Errorf("%s: unwired output must keep the English marker byte-for-byte:\n%s", typ, out)
		}
	}
}

// TestRequiredMarker_TranslationIsEscaped pins that a catalog entry cannot
// inject markup: the marker is written into a raw HTML position, so the
// translated value must be escaped even though the English literal needs no
// escaping.
func TestRequiredMarker_TranslationIsEscaped(t *testing.T) {
	t.Cleanup(func() { i18n.SetTranslator(nil) })
	i18n.SetTranslator(i18n.MapTranslator(map[i18n.Locale]map[string]string{
		"id": {"common.field.required": ` <script>alert(1)</script>`},
	}, "id"))

	out := renderRequiredField(t, i18n.WithLocale(context.Background(), "id"), view.FieldText)
	if strings.Contains(out, "<script>") {
		t.Errorf("a catalog value must not reach the page as live markup:\n%s", out)
	}
	if !strings.Contains(out, "&lt;script&gt;") {
		t.Errorf("the translated marker must be HTML-escaped:\n%s", out)
	}
}

// TestRenderer_ContextIsPerCall pins the concurrency contract of the ctx field:
// the shared Renderer returned by New() is never mutated, so two renders with
// different locales cannot bleed into one another.
func TestRenderer_ContextIsPerCall(t *testing.T) {
	t.Cleanup(func() { i18n.SetTranslator(nil) })
	i18n.SetTranslator(i18n.MapTranslator(map[i18n.Locale]map[string]string{
		"id": {"common.field.required": " (wajib)"},
	}, "en"))

	shared := New()
	render := func(ctx context.Context) string {
		var buf bytes.Buffer
		f := view.Field{Type: view.FieldText, Name: "code", Label: "Code", Required: true}
		if err := shared.RenderFragment(ctx, &buf, view.Form{Fields: []view.Node{f}}); err != nil {
			t.Fatalf("RenderFragment: %v", err)
		}
		return buf.String()
	}
	if got := render(i18n.WithLocale(context.Background(), "id")); !strings.Contains(got, " (wajib)") {
		t.Fatalf("first render should be Indonesian:\n%s", got)
	}
	if got := render(context.Background()); !strings.Contains(got, " (required)") {
		t.Errorf("a later render must not inherit the earlier call's locale:\n%s", got)
	}
	if shared.ctx != nil {
		t.Error("the shared Renderer must stay stateless — RenderFragment must render through a per-call copy")
	}
}
