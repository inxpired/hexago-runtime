package pagination_test

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view/pagination"
)

// #5466: Prev/Next copy is caller-supplied, defaults stay English.
func TestWindowed_LocalizedPrevNextLabels(t *testing.T) {
	opts := pagination.PaginationOpts{
		Current: 3, Total: 9, BaseHref: "/x?page=",
		Style: pagination.StyleWindowed, PrevLabel: "Sebelumnya", NextLabel: "Berikutnya <&>",
	}
	got := render(t, pagination.Pagination(opts))
	if !strings.Contains(got, ">Sebelumnya</a>") {
		t.Errorf("missing localized Prev link: %s", got)
	}
	if !strings.Contains(got, ">Berikutnya &lt;&amp;&gt;</a>") {
		t.Errorf("Next label missing or not escaped: %s", got)
	}
	if strings.Contains(got, ">Prev<") || strings.Contains(got, ">Next<") {
		t.Errorf("English defaults leaked: %s", got)
	}
}

// Disabled boundary spans carry the localized label too.
func TestWindowed_LocalizedLabelsOnDisabledBoundaries(t *testing.T) {
	first := render(t, pagination.Pagination(pagination.PaginationOpts{
		Current: 1, Total: 5, Style: pagination.StyleWindowed, PrevLabel: "Sebelumnya", NextLabel: "Berikutnya",
	}))
	if !strings.Contains(first, ">Sebelumnya</span>") {
		t.Errorf("disabled Prev span not localized: %s", first)
	}
	last := render(t, pagination.Pagination(pagination.PaginationOpts{
		Current: 5, Total: 5, Style: pagination.StyleWindowed, PrevLabel: "Sebelumnya", NextLabel: "Berikutnya",
	}))
	if !strings.Contains(last, ">Berikutnya</span>") {
		t.Errorf("disabled Next span not localized: %s", last)
	}
}

func TestWindowed_DefaultLabelsUnchanged(t *testing.T) {
	got := render(t, pagination.Pagination(pagination.PaginationOpts{
		Current: 2, Total: 5, Style: pagination.StyleWindowed,
	}))
	if !strings.Contains(got, ">Prev</a>") || !strings.Contains(got, ">Next</a>") {
		t.Errorf("default Prev/Next labels changed: %s", got)
	}
}

// #5466: a huge flat Total is bounded; at the threshold it is unchanged.
func TestFlat_LargeTotalIsWindowed(t *testing.T) {
	got := render(t, pagination.Pagination(pagination.PaginationOpts{
		Current: 25000, Total: 50000, BaseHref: "/x?page=", PrevLabel: "Sebelumnya",
	}))
	if n := strings.Count(got, "<a "); n > 20 {
		t.Errorf("Total=50000 emitted %d anchors, want a bounded strip", n)
	}
	if !strings.Contains(got, "?page=50000") || !strings.Contains(got, "?page=25001") {
		t.Errorf("windowed strip lost the last page or the neighbour link: %s", got)
	}
	if !strings.Contains(got, "Sebelumnya") {
		t.Errorf("localized label not honoured on the large-flat path: %s", got)
	}
}

func TestFlat_AtThresholdStaysFlat(t *testing.T) {
	got := render(t, pagination.Pagination(pagination.PaginationOpts{
		Current: 1, Total: pagination.FlatMaxPages, BaseHref: "/x?page=",
	}))
	if n := strings.Count(got, "<a "); n != pagination.FlatMaxPages {
		t.Errorf("flat strip at the threshold emitted %d anchors, want %d", n, pagination.FlatMaxPages)
	}
	if strings.Contains(got, "Prev") {
		t.Errorf("flat strip at the threshold must stay Prev/Next-free: %s", got)
	}
}
