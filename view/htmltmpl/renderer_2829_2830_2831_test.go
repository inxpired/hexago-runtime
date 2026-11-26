package htmltmpl_test

// Regression tests for P3 batch: #2829 #2830 #2831.
// Each test names the exact broken property, then asserts it post-fix.

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/htmltmpl"
)

func renderFrag2829(t *testing.T, n view.Node) string {
	t.Helper()
	var buf bytes.Buffer
	if err := htmltmpl.New().RenderFragment(context.Background(), &buf, n); err != nil {
		t.Fatalf("RenderFragment: %v", err)
	}
	return buf.String()
}

// =============================================================================
// #2829 — renderForm hx-encoding auto-inject not stripped from Attrs —
//          double hx-encoding attribute when Attrs["hx-encoding"] also set
// =============================================================================

func TestFormHxEncodingNoDoubleWhenAttrsAlsoSet(t *testing.T) {
	// Property: when Form.Enctype="multipart/form-data" (or auto-detected via
	// file field) AND Attrs["hx-encoding"] is also set, hx-encoding must
	// appear exactly once — the auto-injected value wins, Attrs copy is dropped.
	// Before the fix, writeExtraAttrs emitted Attrs["hx-encoding"] unconditionally
	// after the auto-injected one (no attrsWithoutKey guard).
	got := renderFrag2829(t, view.Form{
		Enctype:  "multipart/form-data",
		Behavior: view.HTMXBehavior{Target: "#result"},
		Attrs: map[string]string{
			"hx-encoding": "multipart/form-data",
		},
	})
	if n := strings.Count(got, "hx-encoding="); n != 1 {
		t.Errorf("#2829 double hx-encoding: expected exactly 1, got %d\n got: %s", n, got)
	}
	if !strings.Contains(got, `hx-encoding="multipart/form-data"`) {
		t.Errorf("#2829 hx-encoding not emitted\n got: %s", got)
	}
}

func TestFormHxEncodingAutoInjectWithFileField(t *testing.T) {
	// Property: when a file field triggers auto-detection AND Attrs["hx-encoding"]
	// is set, still only one hx-encoding is emitted (auto-detect path).
	got := renderFrag2829(t, view.Form{
		Behavior: view.HTMXBehavior{Target: "#result"},
		Fields: []view.Node{
			view.Field{Name: "upload", Label: "Upload", Type: view.FieldFile},
		},
		Attrs: map[string]string{
			"hx-encoding": "multipart/form-data",
		},
	})
	if n := strings.Count(got, "hx-encoding="); n != 1 {
		t.Errorf("#2829 auto-detect + Attrs: expected exactly 1 hx-encoding, got %d\n got: %s", n, got)
	}
}

func TestFormHxEncodingNoDuplicateWhenHTMXEncodingSet(t *testing.T) {
	// Property: when HTMXBehavior.Encoding is non-empty, writeBehavior emits
	// hx-encoding via writeHTMXAttrs. If Attrs["hx-encoding"] is also set,
	// only one copy must appear — Attrs is deduped the same way as the
	// auto-inject path. Closes #2829.
	got := renderFrag2829(t, view.Form{
		Enctype:  "multipart/form-data",
		Behavior: view.HTMXBehavior{Encoding: "multipart/form-data"},
		Attrs: map[string]string{
			"hx-encoding": "multipart/form-data",
		},
	})
	// writeBehavior emits hx-encoding (Encoding != ""); Attrs copy must be dropped.
	if n := strings.Count(got, "hx-encoding="); n != 1 {
		t.Errorf("#2829 HTMXBehavior.Encoding + Attrs: expected exactly 1 hx-encoding, got %d\n got: %s", n, got)
	}
}

func TestFormHxEncodingNotEmittedForNonMultipart(t *testing.T) {
	// Property: for a non-multipart form, hx-encoding must not be auto-injected
	// (regression guard — auto-inject is conditional on multipart/form-data).
	got := renderFrag2829(t, view.Form{
		Enctype:  "application/x-www-form-urlencoded",
		Behavior: view.HTMXBehavior{Target: "#result"},
	})
	if strings.Contains(got, "hx-encoding=") {
		t.Errorf("#2829 regression: hx-encoding must not appear for non-multipart form\n got: %s", got)
	}
}

// =============================================================================
// #2830 — Table{} zero-value emits <thead><tr></tr></thead> with no <th> cells
//          — structurally invalid HTML
// =============================================================================

func TestTableZeroValueNoEmptyThead(t *testing.T) {
	// Property: Table{} (no Columns, no HeaderNodes, no Rows) must NOT emit
	// <thead>. An empty <thead><tr></tr></thead> with no <th> cells is invalid
	// per the HTML table model. The fix gates thead emission on cols > 0.
	got := renderFrag2829(t, view.Table{})
	if strings.Contains(got, "<thead>") {
		t.Errorf("#2830 zero-value Table: <thead> must not be emitted\n got: %s", got)
	}
	if strings.Contains(got, "<th") {
		t.Errorf("#2830 zero-value Table: <th> must not be emitted\n got: %s", got)
	}
	// <tbody> and </table> must still be present (valid empty table structure).
	if !strings.Contains(got, "<tbody>") {
		t.Errorf("#2830 zero-value Table: <tbody> missing\n got: %s", got)
	}
	if !strings.Contains(got, "</table>") {
		t.Errorf("#2830 zero-value Table: </table> missing\n got: %s", got)
	}
}

func TestTableWithColumnsEmitsThead(t *testing.T) {
	// Property: a Table with Columns set must still emit a valid <thead>
	// (regression guard — the fix must not suppress a real header).
	got := renderFrag2829(t, view.Table{
		Columns: []string{"Name", "Status"},
		Rows: [][]view.Node{
			{view.Text{Value: "Alice"}, view.Text{Value: "active"}},
		},
	})
	if !strings.Contains(got, "<thead>") {
		t.Errorf("#2830 regression: <thead> missing when Columns set\n got: %s", got)
	}
	if !strings.Contains(got, "<th") {
		t.Errorf("#2830 regression: <th> missing when Columns set\n got: %s", got)
	}
	if n := strings.Count(got, "<th "); n != 2 {
		t.Errorf("#2830 regression: expected 2 <th> cells, got %d\n got: %s", n, got)
	}
}

func TestTableWithHeaderNodesEmitsThead(t *testing.T) {
	// Property: a Table with HeaderNodes must still emit a valid <thead>
	// (regression guard — HeaderNodes path must also be unaffected by the fix).
	got := renderFrag2829(t, view.Table{
		HeaderNodes: []view.Node{view.Text{Value: "ID"}, view.Text{Value: "Email"}},
	})
	if !strings.Contains(got, "<thead>") {
		t.Errorf("#2830 regression: <thead> missing when HeaderNodes set\n got: %s", got)
	}
	if n := strings.Count(got, "<th "); n != 2 {
		t.Errorf("#2830 regression: expected 2 <th> cells, got %d\n got: %s", n, got)
	}
}

// =============================================================================
// #2831 — Icon.Size negative value emits width="-5" height="-5" — invalid SVG
// =============================================================================

func TestIconNegativeSizeDefaultsTo20(t *testing.T) {
	// Property: Icon{Size:-5} must emit width="20" height="20", not
	// width="-5" height="-5". The fix extends the existing ==0 guard to <=0,
	// mirroring Canvas{Width > 0} at line 1760.
	got := renderFrag2829(t, view.Icon{Name: "check", Size: -5})
	if strings.Contains(got, `width="-5"`) || strings.Contains(got, `height="-5"`) {
		t.Errorf("#2831 negative size: must not emit negative dimensions\n got: %s", got)
	}
	if !strings.Contains(got, `width="20"`) || !strings.Contains(got, `height="20"`) {
		t.Errorf("#2831 negative size: must default to 20\n got: %s", got)
	}
}

func TestIconZeroSizeDefaultsTo20(t *testing.T) {
	// Property: Icon{Size:0} must default to 20 (regression guard — the
	// existing ==0 path must still work after widening to <=0).
	got := renderFrag2829(t, view.Icon{Name: "check", Size: 0})
	if !strings.Contains(got, `width="20"`) || !strings.Contains(got, `height="20"`) {
		t.Errorf("#2831 regression: zero size must default to 20\n got: %s", got)
	}
}

func TestIconPositiveSizeRespected(t *testing.T) {
	// Property: Icon{Size:32} must emit width="32" height="32" —
	// positive explicit sizes must not be overridden.
	got := renderFrag2829(t, view.Icon{Name: "check", Size: 32})
	if !strings.Contains(got, `width="32"`) || !strings.Contains(got, `height="32"`) {
		t.Errorf("#2831 regression: explicit size 32 not respected\n got: %s", got)
	}
}
