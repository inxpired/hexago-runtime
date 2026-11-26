package htmltmpl_test

import (
	"context"
	"errors"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/htmltmpl"
)

// renderPageViaFailing renders p through a writer that fails on the
// Nth byte (mirrors the package's renderFragmentVia discipline for the
// head-only PageMeta path which RenderFragment can't reach).
func renderPageViaFailing(n int, p view.Node) error {
	fw := &failAtWriter{failAt: n}
	return htmltmpl.New().RenderPage(context.Background(), fw, p)
}

// failAtWriter is the local twin of the package's failingWriter (that
// one is in another _test file in the same package; redeclaring a
// minimal one keeps this file self-contained).
type failAtWriter struct {
	calls, failAt int
}

func (f *failAtWriter) Write(p []byte) (int, error) {
	f.calls++
	if f.calls > f.failAt {
		return 0, errors.New("boom")
	}
	return len(p), nil
}

// TestWriterFailurePropagation_RemainingRenderers extends the existing
// writer-error-propagation family to the render functions it didn't
// reach (modal/image/datalist/accordion/field/icon/avatar). Property: for
// every internal write point, a writer failure is propagated as an error
// (never swallowed, never a panic) — the same contract
// TestWriterFailurePropagation_Section etc. pin for the nodes they cover.
//
// Pagination / FilterBar / EmptyState / LoadingState are NOT here: those
// four were demoted out of the IR to Tier-2 builders (IR-tier tidy-up
// Phase 2). They self-render to view.RawHTML, so they have no internal
// renderer write points to fail at.
func TestWriterFailurePropagation_RemainingRenderers(t *testing.T) {
	nodes := []struct {
		name string
		n    view.Node
		max  int
	}{
		{"Modal", view.Modal{ID: "m", Class: "c", Open: true, Children: []view.Node{view.Text{Value: "x"}}}, 30},
		{"Image", view.Image{Src: "/a.png", Alt: "a", Class: "c", Width: 10, Height: 5, Loading: "lazy", Srcset: "/a2 2x", Attrs: map[string]string{"data-x": "y"}}, 40},
		{"Datalist", view.Datalist{ID: "d", Options: []view.DatalistOption{{Value: "v1", Label: "L1"}, {Value: "v2"}}}, 30},
		{"Accordion", view.Accordion{Class: "c", Attrs: map[string]string{"data-a": "1"}, Items: []view.AccordionItem{{Title: "T1", Body: []view.Node{view.Text{Value: "b1"}}, OpenByDefault: true}, {Title: "T2", Body: []view.Node{view.Text{Value: "b2"}}}}}, 50},
		{"FieldTextValidation", view.Field{Name: "u", Label: "U", Type: view.FieldText, Pattern: "[a-z]+", MinLength: 2, MaxLength: 9, ListID: "ul", Errors: []string{"bad", "again"}}, 50},
		{"FieldNumericRange", view.Field{Name: "qty", Label: "Qty", Type: view.FieldNumber, Min: "1", Max: "99", Step: "2"}, 40},
		// #1839: radio / range / search render branches. Each internal
		// write point must propagate a writer failure as an error.
		{"FieldSearch", view.Field{Name: "q", Label: "Q", Type: view.FieldSearch, Value: "v", Placeholder: "p", Required: true, Errors: []string{"e"}}, 50},
		{"FieldRange", view.Field{Name: "sz", Label: "Size", Type: view.FieldRange, Value: "5", Min: "0", Max: "10", Step: "1", Required: true, Errors: []string{"e"}}, 50},
		{"FieldRadio", view.Field{Name: "p", Label: "Plan", Type: view.FieldRadio, Value: "b", Required: true, Attrs: map[string]string{"data-x": "y"}, Options: []view.SelectOption{{Value: "a", Label: "A"}, {Value: "b", Label: "B"}}, Errors: []string{"e"}}, 60},
		{"Icon", view.Icon{Name: view.IconSearch, Size: 24, Class: "c"}, 20},
		{"AvatarImage", view.Avatar{ImageURL: "/u.png", Class: "h-8"}, 20},
		{"AvatarInitials", view.Avatar{Initials: "AB"}, 20},
	}
	for _, tc := range nodes {
		t.Run(tc.name, func(t *testing.T) {
			tripped := false
			for i := range tc.max {
				fw := &failingWriter{failAt: i}
				err := renderFragmentVia(t, fw, tc.n)
				if err != nil && !errors.Is(err, errBoom) {
					t.Fatalf("%s failAt=%d: got %v, want errBoom", tc.name, i, err)
				}
				if err != nil {
					tripped = true
				}
			}
			if !tripped {
				t.Fatalf("%s: no failAt value in [0, %d) ever observed errBoom — loop bound too small to exercise the write path (#4390)", tc.name, tc.max)
			}
		})
	}
}

// TestWriterFailurePropagation_PageMeta drives the head-only
// renderPageMeta writer-error branches via RenderPage + a failing
// writer (RenderFragment can't reach the <head>).
func TestWriterFailurePropagation_PageMeta(t *testing.T) {
	page := view.Page{
		Title: "T",
		Body:  []view.Node{view.Text{Value: "x"}},
		Meta: &view.PageMeta{
			Viewport: "v", Title: "MT", Description: "d", Canonical: "https://c",
			OGURL: "https://u", OGImage: "https://i", OGType: "article",
			NoIndex: true, JSONLD: map[string]any{"@type": "X"},
		},
	}
	sawFailure := false
	for i := range 80 {
		err := renderPageViaFailing(i, page)
		if err == nil {
			continue
		}
		// renderPageViaFailing uses its own "boom"; tolerate either
		// sentinel — the contract is "propagated, not swallowed".
		if err.Error() != "boom" && !errors.Is(err, errBoom) {
			t.Fatalf("PageMeta failAt=%d: got %v, want a propagated write error", i, err)
		}
		sawFailure = true
	}
	if !sawFailure {
		t.Fatalf("no failAt value in [0, 80) ever observed a propagated write error — loop bound too small to exercise the write path (#4390)")
	}
}
