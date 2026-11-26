package listfilter_test

import (
	"reflect"
	"testing"

	"github.com/inxpired/hexago-runtime/listfilter"
)

// vendor is a tiny *Response-shape stand-in mirroring the
// production admin-portal response type that motivated this package.
// Keeping it local avoids dragging a generated DTO into the test,
// and pinning the typed-pointer shape exercises the nil-pointer
// guard on the same value class real callers use.
type vendor struct {
	Name    string
	Code    string
	Email   string
	Phone   string
	Address string
}

// TestSubstringMatch_EmptyNeedle pins the "no filter applied" fast
// path: an empty needle returns the input slice as-is, including
// preserving identity for the zero-allocation contract documented
// on SubstringMatch. Handlers receive ?q=" "/?q= as empty after
// trim; this is the load-bearing pre-filter case.
func TestSubstringMatch_EmptyNeedle(t *testing.T) {
	items := []*vendor{{Name: "Acme"}, {Name: "Beta"}}
	got := listfilter.SubstringMatch(items, "", func(v *vendor) string { return v.Name })
	if len(got) != len(items) {
		t.Fatalf("empty needle: got len=%d, want %d", len(got), len(items))
	}
	// Identity check — empty-needle path must be zero-copy so
	// callers don't pay an O(n) allocation just to confirm "no
	// filter applied". reflect.ValueOf(...).Pointer() compares
	// the underlying array address.
	if reflect.ValueOf(got).Pointer() != reflect.ValueOf(items).Pointer() {
		t.Errorf("empty needle should return input slice unchanged (no copy)")
	}
}

// TestSubstringMatch_EmptyItems pins the empty-input contract:
// nil items returns nil, empty items returns the same empty slice.
// Handlers calling this on a not-yet-populated cache should not
// see an unexpected allocation.
func TestSubstringMatch_EmptyItems(t *testing.T) {
	t.Run("nil items", func(t *testing.T) {
		got := listfilter.SubstringMatch[*vendor](nil, "anything", func(v *vendor) string { return v.Name })
		if got != nil {
			t.Errorf("nil items + non-empty needle: got %v, want nil", got)
		}
	})
	t.Run("empty items", func(t *testing.T) {
		items := []*vendor{}
		got := listfilter.SubstringMatch(items, "anything", func(v *vendor) string { return v.Name })
		if len(got) != 0 {
			t.Errorf("empty items: got len=%d, want 0", len(got))
		}
	})
}

// TestSubstringMatch_ASCIICaseInsensitive pins the load-bearing
// case-insensitive ASCII semantics: the lookup matches regardless
// of input casing on either side of the comparison. This is the
// shape every production admin-portal handler uses and the one the
// issue body explicitly demonstrated.
func TestSubstringMatch_ASCIICaseInsensitive(t *testing.T) {
	items := []*vendor{
		{Name: "Acme Corp"},
		{Name: "BETA INDUSTRIES"},
		{Name: "gamma supplies"},
		{Name: "Delta Trading"},
	}
	cases := []struct {
		name      string
		needle    string
		wantNames []string
	}{
		{"lowercase needle hits any case", "acme", []string{"Acme Corp"}},
		{"uppercase needle hits any case", "BETA", []string{"BETA INDUSTRIES"}},
		{"mixed-case needle hits any case", "GaMmA", []string{"gamma supplies"}},
		{"partial substring", "ind", []string{"BETA INDUSTRIES"}},
		{"no match", "zeta", []string{}},
		{"matches multiple", "a", []string{"Acme Corp", "BETA INDUSTRIES", "gamma supplies", "Delta Trading"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := listfilter.SubstringMatch(items, tc.needle, func(v *vendor) string { return v.Name })
			gotNames := make([]string, 0, len(got))
			for _, v := range got {
				gotNames = append(gotNames, v.Name)
			}
			if !reflect.DeepEqual(gotNames, tc.wantNames) {
				t.Errorf("needle %q: got %v, want %v", tc.needle, gotNames, tc.wantNames)
			}
		})
	}
}

// TestSubstringMatch_UnicodeFold pins the Unicode-fold semantics
// documented on the package: the match uses strings.ToLower, which
// matches strings.EqualFold's locale-independent simple-fold
// behavior. Turkish dotless 'ı' (U+0131) is therefore distinct
// from ASCII 'i' (U+0069) — same as what stdlib EqualFold reports.
//
// The test cases below pin both sides of that contract:
//   - common Latin extended characters fold correctly (ñ, é, ü);
//   - Turkish dotless 'ı' does NOT match ASCII 'i' under simple
//     fold (callers needing Turkish-locale folding pre-normalize
//     via golang.org/x/text/cases).
func TestSubstringMatch_UnicodeFold(t *testing.T) {
	items := []*vendor{
		{Name: "Café Olé"},
		{Name: "Niño Pérez"},
		{Name: "Müller GmbH"},
		{Name: "Istanbul Trading"},  // ASCII 'i' in Istanbul
		{Name: "Iıstanbul Reverse"}, // Turkish dotless 'ı' in second position
	}
	cases := []struct {
		name      string
		needle    string
		wantNames []string
	}{
		{"latin-extended folds (lowercase needle)", "café", []string{"Café Olé"}},
		{"latin-extended folds (uppercase needle)", "CAFÉ", []string{"Café Olé"}},
		{"n-tilde folds", "niño", []string{"Niño Pérez"}},
		{"u-umlaut folds", "MÜLLER", []string{"Müller GmbH"}},
		// ASCII 'i' as needle: matches "Niño Pérez" (which has ASCII
		// 'i' before ñ), "Istanbul Trading" (ASCII 'i'), and
		// "Iıstanbul Reverse" (ASCII 'I' folds to 'i'). The dotless
		// 'ı' itself does NOT contribute to matches against ASCII i.
		{"ascii i matches ascii I but not dotless i", "i", []string{"Niño Pérez", "Istanbul Trading", "Iıstanbul Reverse"}},
		// Turkish dotless 'ı' (U+0131) as needle: matches ONLY items
		// containing dotless 'ı'. Does not match ASCII 'i' / 'I'.
		{"dotless i needle does not match ASCII i", "ı", []string{"Iıstanbul Reverse"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := listfilter.SubstringMatch(items, tc.needle, func(v *vendor) string { return v.Name })
			gotNames := make([]string, 0, len(got))
			for _, v := range got {
				gotNames = append(gotNames, v.Name)
			}
			if !reflect.DeepEqual(gotNames, tc.wantNames) {
				t.Errorf("needle %q: got %v, want %v", tc.needle, gotNames, tc.wantNames)
			}
		})
	}
}

// TestSubstringMatch_NilPointers pins the nil-element guard:
// production admin-portal handlers `if v == nil { continue }`'d
// through nil vendor pointers, and we lift that guard into the
// helper so each caller doesn't re-implement it.
func TestSubstringMatch_NilPointers(t *testing.T) {
	items := []*vendor{
		{Name: "Real Vendor"},
		nil,
		{Name: "Another Real"},
		nil,
	}
	got := listfilter.SubstringMatch(items, "real", func(v *vendor) string { return v.Name })
	if len(got) != 2 {
		t.Fatalf("got len=%d, want 2 (skipping nil pointers)", len(got))
	}
	if got[0].Name != "Real Vendor" || got[1].Name != "Another Real" {
		t.Errorf("nil-pointer guard failed; got %+v", got)
	}
}

// TestSubstringMatch_ValueTypes pins that value-type T (no
// reflect.IsNil() machinery applicable) compiles and runs cleanly.
// The use case: handlers that already de-reference pointers into
// presentation-layer structs before filtering.
func TestSubstringMatch_ValueTypes(t *testing.T) {
	items := []vendor{
		{Name: "First"},
		{Name: "Second"},
		{Name: "Third Match"},
	}
	got := listfilter.SubstringMatch(items, "match", func(v vendor) string { return v.Name })
	if len(got) != 1 || got[0].Name != "Third Match" {
		t.Errorf("got %+v, want single Third Match", got)
	}
}

// TestSubstringMatch_NoSharedBackingArray pins the docstring
// promise: the result is a fresh allocation. Mutating the result's
// length must not corrupt the input slice's backing array.
func TestSubstringMatch_NoSharedBackingArray(t *testing.T) {
	items := []*vendor{
		{Name: "Match A"},
		{Name: "Skip"},
		{Name: "Match B"},
	}
	got := listfilter.SubstringMatch(items, "match", func(v *vendor) string { return v.Name })
	if reflect.ValueOf(got).Pointer() == reflect.ValueOf(items).Pointer() {
		t.Errorf("filtered result shares backing array with input — caller appends could alias")
	}
}

// TestSubstringMatchFields_EmptyNeedle pins the empty-needle fast
// path on the variadic-field convenience: same zero-copy contract
// as SubstringMatch.
func TestSubstringMatchFields_EmptyNeedle(t *testing.T) {
	items := []*vendor{{Name: "Acme"}, {Name: "Beta"}}
	got := listfilter.SubstringMatchFields(items, "", func(v *vendor) []string {
		return []string{v.Name, v.Code}
	})
	if len(got) != len(items) {
		t.Fatalf("empty needle: got len=%d, want %d", len(got), len(items))
	}
	if reflect.ValueOf(got).Pointer() != reflect.ValueOf(items).Pointer() {
		t.Errorf("empty needle should return input slice unchanged (no copy)")
	}
}

// TestSubstringMatchFields_EmptyItems pins the empty-input contract
// on the variadic-field helper.
func TestSubstringMatchFields_EmptyItems(t *testing.T) {
	t.Run("nil items", func(t *testing.T) {
		got := listfilter.SubstringMatchFields[*vendor](nil, "anything", func(v *vendor) []string { return []string{v.Name} })
		if got != nil {
			t.Errorf("nil items: got %v, want nil", got)
		}
	})
	t.Run("empty items", func(t *testing.T) {
		got := listfilter.SubstringMatchFields([]*vendor{}, "anything", func(v *vendor) []string { return []string{v.Name} })
		if len(got) != 0 {
			t.Errorf("empty items: got len=%d, want 0", len(got))
		}
	})
}

// TestSubstringMatchFields_PerFieldORSemantics pins the per-field
// OR semantics: an item passes when ANY of its declared fields
// contains the needle. This is the load-bearing shape from
// production admin-portal handlers — search across name / code /
// email / phone / address with one needle.
func TestSubstringMatchFields_PerFieldORSemantics(t *testing.T) {
	items := []*vendor{
		{Name: "Acme Corp", Code: "AC001", Email: "ops@acme.test", Phone: "+62-21-555-1000", Address: "Jakarta"},
		{Name: "Beta Industries", Code: "BI002", Email: "info@beta.test", Phone: "+62-22-555-2000", Address: "Bandung"},
		{Name: "Gamma Supplies", Code: "GS003", Email: "hello@gamma.test", Phone: "+62-31-555-3000", Address: "Surabaya"},
	}
	extract := func(v *vendor) []string {
		return []string{v.Name, v.Code, v.Email, v.Phone, v.Address}
	}
	cases := []struct {
		name      string
		needle    string
		wantNames []string
	}{
		{"matches by name", "acme", []string{"Acme Corp"}},
		{"matches by code", "BI00", []string{"Beta Industries"}},
		{"matches by email domain", "@gamma", []string{"Gamma Supplies"}},
		{"matches by phone fragment", "555-2000", []string{"Beta Industries"}},
		{"matches by address city", "Surabaya", []string{"Gamma Supplies"}},
		{"matches multiple by shared substring", "555", []string{"Acme Corp", "Beta Industries", "Gamma Supplies"}},
		{"no match anywhere", "xyz999", []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := listfilter.SubstringMatchFields(items, tc.needle, extract)
			gotNames := make([]string, 0, len(got))
			for _, v := range got {
				gotNames = append(gotNames, v.Name)
			}
			if !reflect.DeepEqual(gotNames, tc.wantNames) {
				t.Errorf("needle %q: got %v, want %v", tc.needle, gotNames, tc.wantNames)
			}
		})
	}
}

// TestSubstringMatchFields_NoCrossFieldFalseMatch pins the design
// rationale documented on SubstringMatchFields: per-field semantics
// avoid the cross-field false-match problem that simple
// concatenation ("name code email") would introduce. A needle that
// straddles two field values must NOT match.
func TestSubstringMatchFields_NoCrossFieldFalseMatch(t *testing.T) {
	items := []*vendor{
		{Name: "Bavaria", Code: "Domingo"},
	}
	// "ariada" straddles end-of-Name + start-of-Code if you naively
	// concatenated with a single space delimiter ("Bavaria Domingo").
	// Per-field semantics must NOT match this.
	got := listfilter.SubstringMatchFields(items, "ariad", func(v *vendor) []string {
		return []string{v.Name, v.Code}
	})
	if len(got) != 0 {
		t.Errorf("cross-field substring should NOT match per-field; got %+v", got)
	}
	// Sanity: the per-field substring "avar" inside Name DOES match.
	got2 := listfilter.SubstringMatchFields(items, "avar", func(v *vendor) []string {
		return []string{v.Name, v.Code}
	})
	if len(got2) != 1 {
		t.Errorf("within-field substring should match; got %+v", got2)
	}
}

// TestSubstringMatchFields_EmptyFieldsSlice pins behavior when the
// extractor returns an empty fields slice for an item: that item
// has no searchable surface and cannot match. The result excludes
// it (rather than panicking or matching by default).
func TestSubstringMatchFields_EmptyFieldsSlice(t *testing.T) {
	items := []*vendor{
		{Name: "Has Name"},
		{Name: "Also Has Name"},
	}
	got := listfilter.SubstringMatchFields(items, "name", func(v *vendor) []string {
		return []string{} // no fields → no surface → no match
	})
	if len(got) != 0 {
		t.Errorf("empty fields slice should yield no matches; got %+v", got)
	}
}

// TestSubstringMatchFields_NilPointers pins the same nil-element
// guard the SubstringMatch test pinned. Real callers mix in
// nil-result paths from upstream calls; the helper must not panic.
func TestSubstringMatchFields_NilPointers(t *testing.T) {
	items := []*vendor{
		{Name: "Real Vendor"},
		nil,
		{Name: "Another Real"},
	}
	got := listfilter.SubstringMatchFields(items, "real", func(v *vendor) []string {
		return []string{v.Name}
	})
	if len(got) != 2 {
		t.Fatalf("got len=%d, want 2 (skipping nil pointers)", len(got))
	}
}

// TestSubstringMatchFields_UnicodeFold mirrors the Unicode-fold
// pinning test from SubstringMatch on the variadic-field helper —
// both helpers must share identical fold semantics so the choice
// between them is purely a fields-shape decision, never a semantics
// decision.
func TestSubstringMatchFields_UnicodeFold(t *testing.T) {
	items := []*vendor{
		{Name: "Café Olé", Address: "Madrid"},
		{Name: "Niño Pérez", Address: "Bogotá"},
	}
	got := listfilter.SubstringMatchFields(items, "BOGOTÁ", func(v *vendor) []string {
		return []string{v.Name, v.Address}
	})
	if len(got) != 1 || got[0].Name != "Niño Pérez" {
		t.Errorf("unicode-fold needle on Address field failed; got %+v", got)
	}
	// Dotless 'ı' negative-case parity with SubstringMatch.
	itemsTr := []*vendor{
		{Name: "Istanbul"},
	}
	got2 := listfilter.SubstringMatchFields(itemsTr, "ı", func(v *vendor) []string {
		return []string{v.Name}
	})
	if len(got2) != 0 {
		t.Errorf("dotless i should not match ASCII i; got %+v", got2)
	}
}
