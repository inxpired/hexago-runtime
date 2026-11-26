package autotable_test

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view/autotable"
)

type boolDateRow struct {
	Active bool   `json:"active"`
	Born   string `json:"born" view:"date"`
	Epoch  int64  `json:"epoch" view:"datetime"`
}

// TestRender_UntaggedBoolAndNonTimeDate pins #5463: false renders "No" (not an
// em dash) and a date-tagged non-time field shows its own text.
func TestRender_UntaggedBoolAndNonTimeDate(t *testing.T) {
	t.Parallel()
	got := renderNode(t, autotable.Render([]boolDateRow{{true, "2026-01-02", 5}, {false, "2026-02-03", 6}}, autotable.Opts{}))
	for _, want := range []string{"<td>Yes</td>", "<td>No</td>", "<td>2026-01-02</td>", "<td>2026-02-03</td>", "<td>5</td>"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n%s", want, got)
		}
	}
	if strings.Contains(got, "<td>—</td>") || strings.Contains(got, "<td>true</td>") {
		t.Errorf("unexpected em dash / true\n%s", got)
	}
}
