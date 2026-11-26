// Package listfilter provides case-insensitive substring filtering
// helpers for in-memory list pages — the "search across these columns"
// pattern that every Hexago handler ends up writing by hand.
//
// Why a runtime package: a real-world list/filter UI wired `?q=`
// search on every list page, and each handler grew a copy of the
// same loop — lowercase the needle, lowercase each candidate field,
// OR them together with strings.Contains. Same shape across multiple
// entity handlers, only the field set differing. Pulling that into a
// generic runtime helper lets the handlers shrink to a single call
// and gives Hexago a stable home for future filter-bar primitives
// (date-range, enum-equals, numeric-range — see issue #444).
//
// Hexagonal-architecture note: this package is a substrate primitive
// (utility, not abstraction). Handlers and presenters are free to
// import it the same way they import stdlib helpers. There is no
// Port to define and no implementation to swap — filtering is a
// pure function of the input slice, the needle, and the extractor.
//
// Unicode-fold semantics: both helpers use strings.ToLower on the
// haystack and needle, which matches strings.EqualFold's locale-
// independent simple Unicode case folding (Unicode case-fold table,
// no Turkish-locale special-casing). Turkish dotless i (U+0131 'ı')
// is therefore distinct from ASCII 'i' (U+0069) under this folding,
// matching what stdlib EqualFold reports. Callers that need
// locale-aware folding should pre-normalize via golang.org/x/text/cases
// before passing to these helpers.
package listfilter

import (
	"reflect"
	"strings"
)

// SubstringMatch returns the subset of items whose extract-returned
// string contains needle (case-insensitive). Returns items unchanged
// when needle is empty — the "no filter applied" case the calling
// handler usually wants ("?q=" missing or blank).
//
// The returned slice is a fresh allocation when filtering occurred;
// it shares no backing array with items, so callers can append to
// the result without aliasing surprise. When needle is empty the
// caller's items slice is returned as-is (zero-copy fast path).
//
// Use with a multi-field extractor that joins the searchable columns:
//
//	filtered := listfilter.SubstringMatch(all, q, func(v *VendorResponse) string {
//	    return v.Name + " " + v.Code + " " + v.Email + " " + v.Phone + " " + v.Address
//	})
//
// For the explicit per-field shape (which mirrors the legacy
// DataTables "search across these columns" pattern), see
// SubstringMatchFields — both helpers compose the same way.
//
// Nil items returns nil; empty items returns the same empty slice;
// nil-pointer items entries are skipped silently (production admin-
// portal handlers guarded against nil pointers in their loops, and
// lifting that guard here matches the load-bearing precedent).
func SubstringMatch[T any](items []T, needle string, extract func(T) string) []T {
	if needle == "" {
		return items
	}
	if len(items) == 0 {
		return items
	}
	lowerNeedle := strings.ToLower(needle)
	out := make([]T, 0, len(items))
	for _, item := range items {
		if isNilPointer(item) {
			continue
		}
		if strings.Contains(strings.ToLower(extract(item)), lowerNeedle) {
			out = append(out, item)
		}
	}
	return out
}

// SubstringMatchFields is the variadic-field convenience that
// mirrors the legacy DataTables "search across these columns"
// pattern. Each field is matched independently; the item passes
// when ANY field contains the needle (case-insensitive).
//
//	filtered := listfilter.SubstringMatchFields(all, q,
//	    func(v *VendorResponse) []string {
//	        return []string{v.Name, v.Code, v.Email, v.Phone, v.Address}
//	    })
//
// Semantics match SubstringMatch for the empty-needle and
// nil-element edge cases. The fields slice itself can be empty
// (no fields to match) — in that case no items pass the filter
// and an empty slice is returned. When needle is empty the
// caller's items slice is returned as-is.
//
// Why a separate helper instead of always concatenating:
// concatenating fields with a single delimiter ("name code email")
// can produce false matches across field boundaries (e.g., needle
// "ar do" hits the boundary between "Bavaria" and "Domingo" in
// "Bavaria Domingo"). The per-field shape avoids that by only
// searching within each value. Pick the helper that matches what
// the handler is documenting to its users.
func SubstringMatchFields[T any](items []T, needle string, fields func(T) []string) []T {
	if needle == "" {
		return items
	}
	if len(items) == 0 {
		return items
	}
	lowerNeedle := strings.ToLower(needle)
	out := make([]T, 0, len(items))
	for _, item := range items {
		if isNilPointer(item) {
			continue
		}
		for _, f := range fields(item) {
			if strings.Contains(strings.ToLower(f), lowerNeedle) {
				out = append(out, item)
				break
			}
		}
	}
	return out
}

// isNilPointer reports whether v is a typed nil pointer (or a nil
// interface). The plain `v == nil` check fails for typed-nil
// pointers because the wrapping any-interface header carries a
// non-nil type word, so we route through reflect for pointer kinds.
//
// Non-pointer T (value types like string, int, struct{...}) always
// returns false — value types cannot be nil. Map / slice / chan /
// func nils are also recognized as nil because they share the
// IsNil-able kind set; this is a deliberate broader-than-pointers
// guard so callers passing []SomeSlice can still benefit, even
// though the load-bearing case from production admin-portal code is
// typed nil pointers to response structs.
func isNilPointer(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice, reflect.Chan, reflect.Func:
		return rv.IsNil()
	}
	return false
}
