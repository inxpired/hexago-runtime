package balancedcardgrid_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/balancedcardgrid"
)

// ---- helpers ----------------------------------------------------------------

// asSection casts a view.Node to view.Section, failing the test if the type
// assertion fails.
func asSection(t *testing.T, n view.Node) view.Section {
	t.Helper()
	s, ok := n.(view.Section)
	if !ok {
		t.Fatalf("expected view.Section, got %T", n)
	}
	return s
}

// textCard builds a CardOpts whose content is a view.Text node with the
// given label. Used throughout tests to populate grids without caring about
// rich card content.
func textCard(label string) balancedcardgrid.CardOpts {
	return balancedcardgrid.CardOpts{
		Content: view.Text{Value: label},
	}
}

// makeCards returns n textCards labelled "Card 1" … "Card N".
func makeCards(n int) []balancedcardgrid.CardOpts {
	cards := make([]balancedcardgrid.CardOpts, n)
	for i := range cards {
		cards[i] = textCard(fmt.Sprintf("Card %d", i+1))
	}
	return cards
}

// rowNodes returns the row-wrapper children of the outer grid Section,
// skipping the leading RawHTML <style> child that Grid() now emits as its
// first child (issue #889 fix).
func rowNodes(t *testing.T, n view.Node) []view.Node {
	t.Helper()
	all := asSection(t, n).Children
	// Skip leading RawHTML nodes (the scoped <style> block).
	start := 0
	for start < len(all) {
		if _, ok := all[start].(view.RawHTML); ok {
			start++
		} else {
			break
		}
	}
	return all[start:]
}

// rowCount returns the number of row-wrapper children inside the outer grid
// Section, excluding the leading <style> RawHTML child.
func rowCount(t *testing.T, n view.Node) int {
	t.Helper()
	return len(rowNodes(t, n))
}

// cardsInRow returns the number of card wrappers inside the Nth row (1-indexed).
func cardsInRow(t *testing.T, grid view.Node, rowIdx int) int {
	t.Helper()
	rows := rowNodes(t, grid)
	if rowIdx < 1 || rowIdx > len(rows) {
		t.Fatalf("rowIdx %d out of range [1,%d]", rowIdx, len(rows))
	}
	return len(asSection(t, rows[rowIdx-1]).Children)
}

// cardDataRow extracts the data-row attribute value from the Nth card in the
// Nth row. Both rowIdx and cardIdx are 1-indexed.
func cardDataRow(t *testing.T, grid view.Node, rowIdx, cardIdx int) string {
	t.Helper()
	rows := rowNodes(t, grid)
	row := asSection(t, rows[rowIdx-1])
	card := asSection(t, row.Children[cardIdx-1])
	return card.Attrs["data-row"]
}

// ---- RowAssignments unit tests (n=1..13) ------------------------------------

// TestRowAssignments_N1 verifies that a single card is assigned to row 1
// (degenerate case — unavoidable lone card).
func TestRowAssignments_N1(t *testing.T) {
	got := balancedcardgrid.RowAssignments(1)
	if len(got) != 1 || got[0] != 1 {
		t.Errorf("n=1: got %v, want [1]", got)
	}
}

// TestRowAssignments_N2 verifies that 2 cards produce one row of 2
// (n%3==2 case).
func TestRowAssignments_N2(t *testing.T) {
	got := balancedcardgrid.RowAssignments(2)
	want := []int{1, 1}
	assertRows(t, 2, got, want)
}

// TestRowAssignments_N3 verifies that 3 cards produce one row of 3
// (n%3==0 case).
func TestRowAssignments_N3(t *testing.T) {
	got := balancedcardgrid.RowAssignments(3)
	want := []int{1, 1, 1}
	assertRows(t, 3, got, want)
}

// TestRowAssignments_N4 verifies that 4 cards produce two rows of 2,
// never a lone last card (n%3==1 case: 2+2).
func TestRowAssignments_N4(t *testing.T) {
	got := balancedcardgrid.RowAssignments(4)
	want := []int{1, 1, 2, 2}
	assertRows(t, 4, got, want)
}

// TestRowAssignments_N5 verifies that 5 cards produce rows 3+2
// (n%3==2 case).
func TestRowAssignments_N5(t *testing.T) {
	got := balancedcardgrid.RowAssignments(5)
	want := []int{1, 1, 1, 2, 2}
	assertRows(t, 5, got, want)
}

// TestRowAssignments_N6 verifies that 6 cards produce two rows of 3
// (n%3==0 case).
func TestRowAssignments_N6(t *testing.T) {
	got := balancedcardgrid.RowAssignments(6)
	want := []int{1, 1, 1, 2, 2, 2}
	assertRows(t, 6, got, want)
}

// TestRowAssignments_N7 verifies that 7 cards produce rows 3+2+2
// (n%3==1 case: 3 leads then 2+2).
func TestRowAssignments_N7(t *testing.T) {
	got := balancedcardgrid.RowAssignments(7)
	want := []int{1, 1, 1, 2, 2, 3, 3}
	assertRows(t, 7, got, want)
}

// TestRowAssignments_N8 verifies that 8 cards produce rows 3+3+2
// (n%3==2 case).
func TestRowAssignments_N8(t *testing.T) {
	got := balancedcardgrid.RowAssignments(8)
	want := []int{1, 1, 1, 2, 2, 2, 3, 3}
	assertRows(t, 8, got, want)
}

// TestRowAssignments_N9 verifies that 9 cards produce three rows of 3
// (n%3==0 case).
func TestRowAssignments_N9(t *testing.T) {
	got := balancedcardgrid.RowAssignments(9)
	want := []int{1, 1, 1, 2, 2, 2, 3, 3, 3}
	assertRows(t, 9, got, want)
}

// TestRowAssignments_N10 verifies that 10 cards produce rows 3+3+2+2
// (n%3==1 case: two 3-rows then 2+2).
func TestRowAssignments_N10(t *testing.T) {
	got := balancedcardgrid.RowAssignments(10)
	want := []int{1, 1, 1, 2, 2, 2, 3, 3, 4, 4}
	assertRows(t, 10, got, want)
}

// TestRowAssignments_N11 verifies that 11 cards produce rows 3+3+3+2
// (n%3==2 case).
func TestRowAssignments_N11(t *testing.T) {
	got := balancedcardgrid.RowAssignments(11)
	want := []int{1, 1, 1, 2, 2, 2, 3, 3, 3, 4, 4}
	assertRows(t, 11, got, want)
}

// TestRowAssignments_N12 verifies that 12 cards produce four rows of 3
// (n%3==0 case).
func TestRowAssignments_N12(t *testing.T) {
	got := balancedcardgrid.RowAssignments(12)
	want := []int{1, 1, 1, 2, 2, 2, 3, 3, 3, 4, 4, 4}
	assertRows(t, 12, got, want)
}

// TestRowAssignments_N13 verifies that 13 cards produce rows 3+3+3+2+2
// (n%3==1 case: three 3-rows then 2+2).
func TestRowAssignments_N13(t *testing.T) {
	got := balancedcardgrid.RowAssignments(13)
	want := []int{1, 1, 1, 2, 2, 2, 3, 3, 3, 4, 4, 5, 5}
	assertRows(t, 13, got, want)
}

// TestRowAssignments_NoLoneLastCard asserts the core invariant: for n in
// 2..13, no row contains exactly 1 card (i.e. a lone card never sits alone
// as the last row).
func TestRowAssignments_NoLoneLastCard(t *testing.T) {
	for n := 2; n <= 13; n++ {
		t.Run(fmt.Sprintf("n=%d", n), func(t *testing.T) {
			assignments := balancedcardgrid.RowAssignments(n)
			rowCounts := map[int]int{}
			for _, r := range assignments {
				rowCounts[r]++
			}
			// Find the last row.
			maxRow := 0
			for r := range rowCounts {
				if r > maxRow {
					maxRow = r
				}
			}
			if rowCounts[maxRow] == 1 {
				t.Errorf("n=%d: last row %d has exactly 1 card (assignments=%v)",
					n, maxRow, assignments)
			}
		})
	}
}

// TestRowAssignments_LengthMatchesN verifies the slice length contract.
func TestRowAssignments_LengthMatchesN(t *testing.T) {
	for n := 0; n <= 15; n++ {
		got := balancedcardgrid.RowAssignments(n)
		if len(got) != n {
			t.Errorf("n=%d: len(RowAssignments)=%d, want %d", n, len(got), n)
		}
	}
}

// TestRowAssignments_Zero verifies that RowAssignments(0) returns an empty
// (non-nil in behavior, but zero-length) slice.
func TestRowAssignments_Zero(t *testing.T) {
	got := balancedcardgrid.RowAssignments(0)
	if len(got) != 0 {
		t.Errorf("n=0: got %v, want []", got)
	}
}

// TestRowAssignments_ContiguousRowNumbers verifies that row numbers are
// contiguous starting from 1 for all n in 1..13.
func TestRowAssignments_ContiguousRowNumbers(t *testing.T) {
	for n := 1; n <= 13; n++ {
		assignments := balancedcardgrid.RowAssignments(n)
		seen := map[int]bool{}
		for _, r := range assignments {
			seen[r] = true
		}
		for r := 1; ; r++ {
			if !seen[r] {
				// Verify all prior rows were seen.
				for want := 1; want < r; want++ {
					if !seen[want] {
						t.Errorf("n=%d: row %d missing from %v", n, want, assignments)
					}
				}
				break
			}
		}
		// Verify no row < 1.
		for _, r := range assignments {
			if r < 1 {
				t.Errorf("n=%d: row %d < 1 in %v", n, r, assignments)
			}
		}
	}
}

// ---- Grid() view.Node tests -------------------------------------------------

// TestGrid_EmptyCards verifies that an empty Cards slice renders an outer
// container with only the scoped <style> child and no row children.
func TestGrid_EmptyCards(t *testing.T) {
	n := balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{})
	s := asSection(t, n)
	// The scoped <style> block is always emitted as the first child (#889).
	// Row count (excluding the style child) must be zero.
	if rc := rowCount(t, n); rc != 0 {
		t.Errorf("empty Cards: want 0 row children, got %d", rc)
	}
	// The outer section must have exactly 1 child: the <style> RawHTML.
	if len(s.Children) != 1 {
		t.Errorf("empty Cards: want 1 total child (style block), got %d", len(s.Children))
	}
	if _, ok := s.Children[0].(view.RawHTML); !ok {
		t.Errorf("empty Cards: Children[0] = %T, want view.RawHTML", s.Children[0])
	}
	if s.Class != "balancedcardgrid" {
		t.Errorf("outer class = %q, want %q", s.Class, "balancedcardgrid")
	}
}

// TestGrid_OuterClass verifies that the outer container always carries
// "balancedcardgrid" as its class prefix.
func TestGrid_OuterClass(t *testing.T) {
	n := balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{
		Cards: makeCards(3),
	})
	s := asSection(t, n)
	if !strings.HasPrefix(s.Class, "balancedcardgrid") {
		t.Errorf("outer class %q does not have balancedcardgrid prefix", s.Class)
	}
}

// TestGrid_OuterClassWithExtra verifies that an extra Class is appended
// after a space to the outer container class.
func TestGrid_OuterClassWithExtra(t *testing.T) {
	n := balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{
		Cards: makeCards(3),
		Class: "no-anim",
	})
	s := asSection(t, n)
	if s.Class != "balancedcardgrid no-anim" {
		t.Errorf("outer class = %q, want %q", s.Class, "balancedcardgrid no-anim")
	}
}

// TestGrid_RowStructureN3 verifies that 3 cards produce 1 row of 3.
func TestGrid_RowStructureN3(t *testing.T) {
	grid := balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{Cards: makeCards(3)})
	if got := rowCount(t, grid); got != 1 {
		t.Errorf("n=3: want 1 row, got %d", got)
	}
	if got := cardsInRow(t, grid, 1); got != 3 {
		t.Errorf("n=3: row 1 has %d cards, want 3", got)
	}
}

// TestGrid_RowStructureN4 verifies that 4 cards produce 2 rows of 2 each.
func TestGrid_RowStructureN4(t *testing.T) {
	grid := balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{Cards: makeCards(4)})
	if got := rowCount(t, grid); got != 2 {
		t.Errorf("n=4: want 2 rows, got %d", got)
	}
	for r := 1; r <= 2; r++ {
		if got := cardsInRow(t, grid, r); got != 2 {
			t.Errorf("n=4: row %d has %d cards, want 2", r, got)
		}
	}
}

// TestGrid_RowStructureN5 verifies that 5 cards produce rows of 3+2.
func TestGrid_RowStructureN5(t *testing.T) {
	grid := balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{Cards: makeCards(5)})
	if got := rowCount(t, grid); got != 2 {
		t.Errorf("n=5: want 2 rows, got %d", got)
	}
	if got := cardsInRow(t, grid, 1); got != 3 {
		t.Errorf("n=5: row 1 has %d cards, want 3", got)
	}
	if got := cardsInRow(t, grid, 2); got != 2 {
		t.Errorf("n=5: row 2 has %d cards, want 2", got)
	}
}

// TestGrid_RowStructureN7 verifies that 7 cards produce rows of 3+2+2.
func TestGrid_RowStructureN7(t *testing.T) {
	grid := balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{Cards: makeCards(7)})
	want := []int{3, 2, 2}
	if got := rowCount(t, grid); got != 3 {
		t.Errorf("n=7: want 3 rows, got %d", got)
	}
	for i, w := range want {
		if got := cardsInRow(t, grid, i+1); got != w {
			t.Errorf("n=7: row %d has %d cards, want %d", i+1, got, w)
		}
	}
}

// TestGrid_RowStructureN10 verifies that 10 cards produce rows of 3+3+2+2.
func TestGrid_RowStructureN10(t *testing.T) {
	grid := balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{Cards: makeCards(10)})
	want := []int{3, 3, 2, 2}
	if got := rowCount(t, grid); got != 4 {
		t.Errorf("n=10: want 4 rows, got %d", got)
	}
	for i, w := range want {
		if got := cardsInRow(t, grid, i+1); got != w {
			t.Errorf("n=10: row %d has %d cards, want %d", i+1, got, w)
		}
	}
}

// TestGrid_RowStructureN13 verifies that 13 cards produce rows of 3+3+3+2+2.
func TestGrid_RowStructureN13(t *testing.T) {
	grid := balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{Cards: makeCards(13)})
	want := []int{3, 3, 3, 2, 2}
	if got := rowCount(t, grid); got != 5 {
		t.Errorf("n=13: want 5 rows, got %d", got)
	}
	for i, w := range want {
		if got := cardsInRow(t, grid, i+1); got != w {
			t.Errorf("n=13: row %d has %d cards, want %d", i+1, got, w)
		}
	}
}

// TestGrid_DataRowAttribute verifies that cards carry the correct data-row
// value for several representative n values.
func TestGrid_DataRowAttribute(t *testing.T) {
	cases := []struct {
		n           int
		rowIdx      int
		cardIdx     int
		wantDataRow string
	}{
		{n: 3, rowIdx: 1, cardIdx: 1, wantDataRow: "1"},
		{n: 5, rowIdx: 2, cardIdx: 1, wantDataRow: "2"},
		{n: 7, rowIdx: 3, cardIdx: 2, wantDataRow: "3"},
		{n: 10, rowIdx: 4, cardIdx: 1, wantDataRow: "4"},
		{n: 13, rowIdx: 5, cardIdx: 2, wantDataRow: "5"},
	}

	for _, tc := range cases {
		t.Run(fmt.Sprintf("n=%d_row%d_card%d", tc.n, tc.rowIdx, tc.cardIdx), func(t *testing.T) {
			grid := balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{
				Cards: makeCards(tc.n),
			})
			got := cardDataRow(t, grid, tc.rowIdx, tc.cardIdx)
			if got != tc.wantDataRow {
				t.Errorf("data-row = %q, want %q", got, tc.wantDataRow)
			}
		})
	}
}

// TestGrid_RowClass verifies that each row wrapper carries the
// "balancedcardgrid-row balancedcardgrid-row--N" class.
func TestGrid_RowClass(t *testing.T) {
	grid := balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{Cards: makeCards(7)})
	rows := rowNodes(t, grid)
	for i, rowNode := range rows {
		row := asSection(t, rowNode)
		wantRowNum := i + 1
		wantClass := fmt.Sprintf("balancedcardgrid-row balancedcardgrid-row--%d", wantRowNum)
		if row.Class != wantClass {
			t.Errorf("row %d class = %q, want %q", wantRowNum, row.Class, wantClass)
		}
	}
}

// TestGrid_CardClass verifies that card wrappers carry "balancedcardgrid-card"
// as their default class.
func TestGrid_CardClass(t *testing.T) {
	grid := balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{Cards: makeCards(3)})
	rows := rowNodes(t, grid)
	row := asSection(t, rows[0])
	for i, cardNode := range row.Children {
		card := asSection(t, cardNode)
		if card.Class != "balancedcardgrid-card" {
			t.Errorf("card %d class = %q, want balancedcardgrid-card", i+1, card.Class)
		}
	}
}

// TestGrid_CardClassWithExtra verifies that a per-card extra Class is
// appended after "balancedcardgrid-card".
func TestGrid_CardClassWithExtra(t *testing.T) {
	cards := []balancedcardgrid.CardOpts{
		{Content: view.Text{Value: "Featured"}, Class: "featured"},
		{Content: view.Text{Value: "Normal"}},
	}
	grid := balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{Cards: cards})
	rows := rowNodes(t, grid)
	row := asSection(t, rows[0])

	card0 := asSection(t, row.Children[0])
	if card0.Class != "balancedcardgrid-card featured" {
		t.Errorf("card0 class = %q, want %q", card0.Class, "balancedcardgrid-card featured")
	}

	card1 := asSection(t, row.Children[1])
	if card1.Class != "balancedcardgrid-card" {
		t.Errorf("card1 class = %q, want %q", card1.Class, "balancedcardgrid-card")
	}
}

// TestGrid_CardContent verifies that the card's Content node appears as the
// sole child of the card wrapper Section.
func TestGrid_CardContent(t *testing.T) {
	content := view.Text{Value: "Hello"}
	cards := []balancedcardgrid.CardOpts{{Content: content}}
	grid := balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{Cards: cards})

	rows := rowNodes(t, grid)
	row := asSection(t, rows[0])
	card := asSection(t, row.Children[0])

	if len(card.Children) != 1 {
		t.Fatalf("card.Children len = %d, want 1", len(card.Children))
	}
	txt, ok := card.Children[0].(view.Text)
	if !ok {
		t.Fatalf("card.Children[0] = %T, want view.Text", card.Children[0])
	}
	if txt.Value != "Hello" {
		t.Errorf("card text = %q, want %q", txt.Value, "Hello")
	}
}

// TestGrid_ScopedClassNames verifies that every emitted class name on the
// outer container, row wrappers, and card wrappers carries the
// "balancedcardgrid-" prefix (or is "no-anim" for the animation-off token).
func TestGrid_ScopedClassNames(t *testing.T) {
	grid := balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{
		Cards: makeCards(5),
		Class: "no-anim",
	})
	outer := asSection(t, grid)
	assertAllScopedTokens(t, "outer", outer.Class)

	for _, rowNode := range rowNodes(t, grid) {
		row := asSection(t, rowNode)
		assertAllScopedTokens(t, "row", row.Class)
		for _, cardNode := range row.Children {
			card := asSection(t, cardNode)
			assertAllScopedTokens(t, "card", card.Class)
		}
	}
}

// TestGrid_NoAnim verifies that adding "no-anim" to Class propagates to the
// outer container class string and that the outer class still starts with
// "balancedcardgrid".
func TestGrid_NoAnim(t *testing.T) {
	grid := balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{
		Cards: makeCards(3),
		Class: "no-anim",
	})
	outer := asSection(t, grid)
	if !strings.Contains(outer.Class, "no-anim") {
		t.Errorf("outer class %q missing no-anim token", outer.Class)
	}
	if !strings.HasPrefix(outer.Class, "balancedcardgrid") {
		t.Errorf("outer class %q does not start with balancedcardgrid", outer.Class)
	}
}

// TestGrid_NodeType verifies that Grid returns a view.Section (not a
// RawHTML or other node type), confirming it is built from IR node types only.
func TestGrid_NodeType(t *testing.T) {
	grid := balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{Cards: makeCards(3)})
	if _, ok := grid.(view.Section); !ok {
		t.Errorf("Grid() returned %T, want view.Section", grid)
	}
}

// TestGrid_OuterSectionTag verifies that the outer container uses
// view.SectionDiv as its tag.
func TestGrid_OuterSectionTag(t *testing.T) {
	grid := balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{Cards: makeCards(3)})
	outer := asSection(t, grid)
	if outer.Tag != view.SectionDiv {
		t.Errorf("outer Tag = %q, want SectionDiv", outer.Tag)
	}
}

// TestGrid_RowSectionTag verifies that row wrappers use view.SectionDiv.
func TestGrid_RowSectionTag(t *testing.T) {
	grid := balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{Cards: makeCards(3)})
	for i, rowNode := range rowNodes(t, grid) {
		row := asSection(t, rowNode)
		if row.Tag != view.SectionDiv {
			t.Errorf("row %d Tag = %q, want SectionDiv", i+1, row.Tag)
		}
	}
}

// TestGrid_CardSectionTag verifies that card wrappers use view.SectionDiv.
func TestGrid_CardSectionTag(t *testing.T) {
	grid := balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{Cards: makeCards(3)})
	rows := rowNodes(t, grid)
	row := asSection(t, rows[0])
	for i, cardNode := range row.Children {
		card := asSection(t, cardNode)
		if card.Tag != view.SectionDiv {
			t.Errorf("card %d Tag = %q, want SectionDiv", i+1, card.Tag)
		}
	}
}

// TestGrid_TotalCardCount verifies that the total number of card wrappers
// emitted equals the number of cards provided.
func TestGrid_TotalCardCount(t *testing.T) {
	for n := 0; n <= 13; n++ {
		t.Run(fmt.Sprintf("n=%d", n), func(t *testing.T) {
			grid := balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{
				Cards: makeCards(n),
			})
			total := 0
			for _, rowNode := range rowNodes(t, grid) {
				total += len(asSection(t, rowNode).Children)
			}
			if total != n {
				t.Errorf("n=%d: total emitted cards = %d, want %d", n, total, n)
			}
		})
	}
}

// TestGrid_DataRowConsistency verifies that every card in a given row shares
// the same data-row value, and that the value matches the 1-indexed row
// position within the outer container's children slice.
func TestGrid_DataRowConsistency(t *testing.T) {
	for n := 1; n <= 13; n++ {
		t.Run(fmt.Sprintf("n=%d", n), func(t *testing.T) {
			grid := balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{
				Cards: makeCards(n),
			})
			for rowIdx, rowNode := range rowNodes(t, grid) {
				row := asSection(t, rowNode)
				wantDataRow := fmt.Sprintf("%d", rowIdx+1)
				for cardIdx, cardNode := range row.Children {
					card := asSection(t, cardNode)
					got := card.Attrs["data-row"]
					if got != wantDataRow {
						t.Errorf("n=%d row %d card %d: data-row=%q, want %q",
							n, rowIdx+1, cardIdx+1, got, wantDataRow)
					}
				}
			}
		})
	}
}

// TestGrid_NilContent verifies that a card with nil Content renders as an
// empty card wrapper (no children).
func TestGrid_NilContent(t *testing.T) {
	cards := []balancedcardgrid.CardOpts{{Content: nil}}
	grid := balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{Cards: cards})
	rows := rowNodes(t, grid)
	row := asSection(t, rows[0])
	card := asSection(t, row.Children[0])
	if len(card.Children) != 0 {
		t.Errorf("nil Content: card has %d children, want 0", len(card.Children))
	}
}

// TestGrid_ScopedCSSEmitted verifies that Grid always emits a scoped <style>
// block as the first child of the outer container, satisfying the #889 fix:
// the .no-anim suppression is self-contained in the package, not delegated to
// a consumer stylesheet.
func TestGrid_ScopedCSSEmitted(t *testing.T) {
	for _, n := range []int{0, 1, 3, 7} {
		t.Run(fmt.Sprintf("n=%d", n), func(t *testing.T) {
			grid := balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{
				Cards: makeCards(n),
			})
			outer := asSection(t, grid)
			if len(outer.Children) == 0 {
				t.Fatal("outer container has no children (want at least the style block)")
			}
			raw, ok := outer.Children[0].(view.RawHTML)
			if !ok {
				t.Fatalf("Children[0] = %T, want view.RawHTML (<style> block)", outer.Children[0])
			}
			if !strings.Contains(raw.HTML, "<style>") {
				t.Errorf("first child RawHTML does not contain <style> open tag:\n%s", raw.HTML)
			}
			if !strings.Contains(raw.HTML, "prefers-reduced-motion") {
				t.Errorf("scoped CSS missing prefers-reduced-motion guard:\n%s", raw.HTML)
			}
			if !strings.Contains(raw.HTML, ".no-anim") {
				t.Errorf("scoped CSS missing .no-anim suppression rule:\n%s", raw.HTML)
			}
			if !strings.Contains(raw.HTML, "balancedcardgrid-card") {
				t.Errorf("scoped CSS missing balancedcardgrid-card selector:\n%s", raw.HTML)
			}
		})
	}
}

// TestGrid_NoAnimSuppressesHoverLift verifies that the .no-anim suppression
// rule is present in the emitted CSS and correctly targets the card hover
// state, making the no-anim option functional (not a no-op).
func TestGrid_NoAnimSuppressesHoverLift(t *testing.T) {
	grid := balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{
		Cards: makeCards(3),
		Class: "no-anim",
	})
	outer := asSection(t, grid)
	raw, ok := outer.Children[0].(view.RawHTML)
	if !ok {
		t.Fatalf("Children[0] = %T, want view.RawHTML", outer.Children[0])
	}
	// The suppression rule must reference both the .no-anim class and the
	// .balancedcardgrid-card hover target. Without this, Class:"no-anim" is
	// a no-op (issue #889).
	if !strings.Contains(raw.HTML, ".no-anim .balancedcardgrid-card") {
		t.Errorf("CSS missing '.no-anim .balancedcardgrid-card' suppression selector:\n%s", raw.HTML)
	}
	if !strings.Contains(raw.HTML, ".no-anim .balancedcardgrid-card:hover") {
		t.Errorf("CSS missing '.no-anim .balancedcardgrid-card:hover' suppression selector:\n%s", raw.HTML)
	}
}

// TestGrid_HeadingLevel_H3UnderH2 is the regression backstop for issue #1038:
// a card grid embedded under an <h2> section should use <h3> card headings to
// avoid the h2→h4 skip that violates WCAG 1.3.1. This test verifies that a
// card with a view.Heading{Level: 3} content renders correctly — i.e., the
// grid does not alter the heading level supplied by the caller.
func TestGrid_HeadingLevel_H3UnderH2(t *testing.T) {
	cards := []balancedcardgrid.CardOpts{
		{Content: view.Heading{Level: 3, Text: "Trace context"}},
		{Content: view.Heading{Level: 3, Text: "Deadlines"}},
		{Content: view.Heading{Level: 3, Text: "Idempotency"}},
	}
	grid := balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{Cards: cards})
	rows := rowNodes(t, grid)
	if len(rows) == 0 {
		t.Fatal("no row nodes found")
	}
	row := asSection(t, rows[0])
	for i, cardNode := range row.Children {
		card := asSection(t, cardNode)
		if len(card.Children) != 1 {
			t.Fatalf("card %d: expected 1 child (the heading), got %d", i+1, len(card.Children))
		}
		h, ok := card.Children[0].(view.Heading)
		if !ok {
			t.Fatalf("card %d: child = %T, want view.Heading", i+1, card.Children[0])
		}
		if h.Level != 3 {
			t.Errorf("card %d: heading level = %d, want 3 (h3 under h2 section — issue #1038)", i+1, h.Level)
		}
	}
}

// TestGrid_HeadingLevel_H4UnderH3 verifies that a grid embedded under an <h3>
// section correctly passes through h4 card headings (the correct level in that
// context). The grid must not alter the heading level — level discipline is the
// caller's responsibility per the package contract (issue #1038).
func TestGrid_HeadingLevel_H4UnderH3(t *testing.T) {
	cards := []balancedcardgrid.CardOpts{
		{Content: view.Heading{Level: 4, Text: "Feature A"}},
		{Content: view.Heading{Level: 4, Text: "Feature B"}},
	}
	grid := balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{Cards: cards})
	rows := rowNodes(t, grid)
	if len(rows) == 0 {
		t.Fatal("no row nodes found")
	}
	row := asSection(t, rows[0])
	for i, cardNode := range row.Children {
		card := asSection(t, cardNode)
		if len(card.Children) != 1 {
			t.Fatalf("card %d: expected 1 child, got %d", i+1, len(card.Children))
		}
		h, ok := card.Children[0].(view.Heading)
		if !ok {
			t.Fatalf("card %d: child = %T, want view.Heading", i+1, card.Children[0])
		}
		if h.Level != 4 {
			t.Errorf("card %d: heading level = %d, want 4 (h4 under h3 section)", i+1, h.Level)
		}
	}
}

// ─────────────────────────── #1147 mobile-collapse self-emit ────────────────────────────

// TestGrid_MobileCollapseRuleEmitted verifies that the self-emitted <style>
// block produced by [Grid] contains an @media (max-width: MobileCollapseMaxWidth)
// rule that sets flex-direction: column on .balancedcardgrid-row, collapsing the
// multi-column desktop layout to a single-column stack on narrow viewports.
//
// This is the CI-hardening backstop for issue #1147: the self-emitter table
// of the view patterns claimed "Mobile-collapse self-emitted: yes"
// for balancedcardgrid but the package emitted NO @media rule. This test FAILS on
// the prior code (zero @media rule) and PASSES after the #1147 fix.
func TestGrid_MobileCollapseRuleEmitted(t *testing.T) {
	grid := balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{
		Cards: makeCards(3),
	})
	outer := asSection(t, grid)
	if len(outer.Children) == 0 {
		t.Fatal("outer container has no children (want at least the style block)")
	}
	raw, ok := outer.Children[0].(view.RawHTML)
	if !ok {
		t.Fatalf("Children[0] = %T, want view.RawHTML (<style> block)", outer.Children[0])
	}

	// The emitted CSS must contain the @media (max-width: 767.98px) collapse block.
	// The exact breakpoint value is the canonical view.MobileCollapseMaxWidth.
	wantMedia := "@media (max-width: " + view.MobileCollapseMaxWidth + ")"
	if !strings.Contains(raw.HTML, wantMedia) {
		t.Errorf("scoped CSS missing %q mobile-collapse @media rule;\ngot CSS:\n%s", wantMedia, raw.HTML)
	}
	if !strings.Contains(raw.HTML, "flex-direction: column") {
		t.Errorf("scoped CSS missing 'flex-direction: column' in mobile-collapse block;\ngot CSS:\n%s", raw.HTML)
	}
	if !strings.Contains(raw.HTML, ".balancedcardgrid-row") {
		t.Errorf("scoped CSS missing '.balancedcardgrid-row' selector in mobile-collapse block;\ngot CSS:\n%s", raw.HTML)
	}
}

// TestGrid_MobileCollapseBreakpointFromConstant verifies that the mobile-collapse
// breakpoint in the emitted CSS matches the canonical view.MobileCollapseMaxWidth
// constant (not a hand-typed literal). This ensures a future breakpoint change
// propagates from a single edit (issue #1147; TestNoHandTyped767_98InEmissionCode gate).
func TestGrid_MobileCollapseBreakpointFromConstant(t *testing.T) {
	grid := balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{
		Cards: makeCards(3),
	})
	outer := asSection(t, grid)
	raw, ok := outer.Children[0].(view.RawHTML)
	if !ok {
		t.Fatalf("Children[0] = %T, want view.RawHTML (<style> block)", outer.Children[0])
	}

	// Confirm the CSS contains the exact canonical breakpoint value.
	want := view.MobileCollapseMaxWidth // "767.98px"
	if !strings.Contains(raw.HTML, "max-width: "+want) {
		t.Errorf("emitted CSS max-width breakpoint does not match view.MobileCollapseMaxWidth (%q);\ngot CSS:\n%s",
			want, raw.HTML)
	}
}

// TestGrid_MobileCollapseEmittedForAllCardCounts verifies that the mobile-collapse
// @media rule is always present regardless of how many cards are in the grid —
// including the degenerate empty-cards case. The rule must be present whenever
// the <style> block is emitted.
func TestGrid_MobileCollapseEmittedForAllCardCounts(t *testing.T) {
	wantMedia := "@media (max-width: " + view.MobileCollapseMaxWidth + ")"
	for _, n := range []int{0, 1, 2, 3, 4, 7, 13} {
		t.Run(fmt.Sprintf("n=%d", n), func(t *testing.T) {
			grid := balancedcardgrid.Grid(balancedcardgrid.BalancedCardGridOpts{
				Cards: makeCards(n),
			})
			outer := asSection(t, grid)
			raw, ok := outer.Children[0].(view.RawHTML)
			if !ok {
				t.Fatalf("n=%d: Children[0] = %T, want view.RawHTML (<style> block)", n, outer.Children[0])
			}
			if !strings.Contains(raw.HTML, wantMedia) {
				t.Errorf("n=%d: scoped CSS missing %q mobile-collapse @media rule", n, wantMedia)
			}
		})
	}
}

// ---- helpers for assertion --------------------------------------------------

// assertRows compares got to want and reports n and the mismatch on failure.
func assertRows(t *testing.T, n int, got, want []int) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("n=%d: len=%d, want %d (got=%v, want=%v)", n, len(got), len(want), got, want)
		return
	}
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("n=%d: [%d]=%d, want %d (got=%v)", n, i, got[i], want[i], got)
		}
	}
}

// assertAllScopedTokens checks that every space-separated token in class
// starts with "balancedcardgrid" or is exactly "no-anim".
func assertAllScopedTokens(t *testing.T, context, class string) {
	t.Helper()
	for tok := range strings.FieldsSeq(class) {
		if tok == "no-anim" {
			continue
		}
		if !strings.HasPrefix(tok, "balancedcardgrid") {
			t.Errorf("%s class token %q does not carry balancedcardgrid- prefix", context, tok)
		}
	}
}
