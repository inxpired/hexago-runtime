package autotable_test

import (
	"strings"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/view/autotable"
)

type ptrRow struct {
	Amount *int64     `json:"amount" view:"money,IDR"`
	Plain  *int64     `json:"plain"`
	When   *time.Time `json:"when" view:"date"`
	Label  *string    `json:"label" view:"badge"`
}

// TestRender_PointerCells pins #5462: pointer-typed cells deref (non-nil) or
// show the empty display (nil) under every renderer, never a fake zero.
func TestRender_PointerCells(t *testing.T) {
	t.Parallel()
	amt, plain := int64(150000), int64(3)
	when := time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC)
	label := "paid"
	full := renderNode(t, autotable.Render([]ptrRow{{&amt, &plain, &when, &label}}, autotable.Opts{}))
	if strings.Contains(full, "Rp 0") || !strings.Contains(full, "150") || !strings.Contains(full, "<td>3</td>") {
		t.Errorf("non-nil pointers must deref\n%s", full)
	}
	nilRow := renderNode(t, autotable.Render([]ptrRow{{}}, autotable.Opts{}))
	if strings.Count(nilRow, "<td>—</td>") != 4 {
		t.Errorf("nil pointers must all be em dash, got\n%s", nilRow)
	}
}
