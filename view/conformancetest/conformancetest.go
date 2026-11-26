// Package conformancetest drives a Renderer against the IR
// conformance fixtures. It lives in its own subpackage so the main
// view package stays free of the testing import.
package conformancetest

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
)

// Run executes every fixture in view.Fixtures() against r. Each
// fixture becomes a t.Run subtest; divergences name the fixture.
func Run(t *testing.T, r view.Renderer) {
	t.Helper()
	ctx := context.Background()
	for _, f := range view.Fixtures() {
		t.Run(f.Name, func(t *testing.T) {
			var buf bytes.Buffer
			var err error
			switch f.Mode {
			case view.ModePage:
				err = r.RenderPage(ctx, &buf, f.Node)
			default:
				err = r.RenderFragment(ctx, &buf, f.Node)
			}
			if err != nil {
				t.Fatalf("render %s: %v", f.Name, err)
			}
			got := view.NormalizeHTML(buf.String())
			want := view.NormalizeHTML(f.Want)
			if got != want {
				t.Fatalf("fixture %q mismatch\n got: %s\nwant: %s", f.Name, got, want)
			}
		})
	}
}

// RunNegative executes every fixture in view.NegativeFixtures() against r.
// Each fixture becomes a t.Run subtest that asserts r returns a non-nil
// error satisfying errors.Is(err, f.WantErr).
//
// This lifts routing guards, head-only placement guards, and
// escaping-safety invariants out of htmltmpl's package-private tests
// into a shared contract so any future backend importing conformancetest
// automatically inherits the full negative-path enforcement.
func RunNegative(t *testing.T, r view.Renderer) {
	t.Helper()
	ctx := context.Background()
	for _, f := range view.NegativeFixtures() {
		t.Run(f.Name, func(t *testing.T) {
			var buf bytes.Buffer
			var err error
			switch f.Mode {
			case view.ModePage:
				err = r.RenderPage(ctx, &buf, f.Node)
			default:
				err = r.RenderFragment(ctx, &buf, f.Node)
			}
			if err == nil {
				t.Fatalf("fixture %q: expected error wrapping %v, got nil", f.Name, f.WantErr)
			}
			if !errors.Is(err, f.WantErr) {
				t.Fatalf("fixture %q: got %v, want errors.Is(err, %v)", f.Name, err, f.WantErr)
			}
		})
	}
}
