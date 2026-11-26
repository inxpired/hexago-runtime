package view

// IR shape regression tests — each test exercises a field that was added to
// fix a reported defect. Tests fail to compile on main before the field exists
// (fail-first), and pass after the IR is updated. Rendering correctness is
// covered by the conformance fixtures in conformance.go exercised by
// conformancetest.Run in htmltmpl/renderer_test.go.

import "testing"

// TestScriptNonceField_Issue2646 asserts that Script carries a Nonce field
// (closes #2646). The field must be a string and round-trip through a struct
// literal without error.
func TestScriptNonceField_Issue2646(t *testing.T) {
	s := Script{
		Body:  "init();",
		Nonce: "abc123==",
	}
	if s.Nonce != "abc123==" {
		t.Errorf("Script.Nonce = %q, want %q", s.Nonce, "abc123==")
	}
	// Empty Nonce is the back-compat zero value.
	var empty Script
	if empty.Nonce != "" {
		t.Errorf("Script{}.Nonce = %q, want empty string", empty.Nonce)
	}
}

// TestModalAriaLabelFields_Issue2669 asserts that Modal carries AriaLabel and
// AriaLabelledBy string fields (closes #2669). Both fields must round-trip
// through struct literals.
func TestModalAriaLabelFields_Issue2669(t *testing.T) {
	m := Modal{
		ID:        "dialog",
		AriaLabel: "Confirm deletion",
	}
	if m.AriaLabel != "Confirm deletion" {
		t.Errorf("Modal.AriaLabel = %q, want %q", m.AriaLabel, "Confirm deletion")
	}

	m2 := Modal{
		ID:             "dialog2",
		AriaLabelledBy: "dialog2-heading",
	}
	if m2.AriaLabelledBy != "dialog2-heading" {
		t.Errorf("Modal.AriaLabelledBy = %q, want %q", m2.AriaLabelledBy, "dialog2-heading")
	}

	// Zero value → no labeling (back-compat).
	var empty Modal
	if empty.AriaLabel != "" {
		t.Errorf("Modal{}.AriaLabel = %q, want empty string", empty.AriaLabel)
	}
	if empty.AriaLabelledBy != "" {
		t.Errorf("Modal{}.AriaLabelledBy = %q, want empty string", empty.AriaLabelledBy)
	}
}

// TestFieldAcceptField_Issue2698 asserts that Field carries an Accept field
// (closes #2698). The field must be a string and round-trip through a struct
// literal without error.
func TestFieldAcceptField_Issue2698(t *testing.T) {
	f := Field{
		Name:   "photo",
		Label:  "Photo",
		Type:   FieldFile,
		Accept: "image/*",
	}
	if f.Accept != "image/*" {
		t.Errorf("Field.Accept = %q, want %q", f.Accept, "image/*")
	}

	// Zero value → no accept restriction (back-compat).
	var empty Field
	if empty.Accept != "" {
		t.Errorf("Field{}.Accept = %q, want empty string", empty.Accept)
	}
}

// TestLinkOrText_HrefBranches pins the UX-B ref-cell helper: a non-empty href
// yields a click-through Link, an empty href degrades to plain Text — both
// carrying the same label. Generated views pass href == "" for an unset ref or
// a target with no detail route, so this branch is what keeps a ref cell from
// ever emitting a dangling anchor to a missing record.
func TestLinkOrText_HrefBranches(t *testing.T) {
	n := LinkOrText("/authors/42", "Ada")
	lk, ok := n.(Link)
	if !ok {
		t.Fatalf("non-empty href must yield a Link, got %T", n)
	}
	if lk.Href != "/authors/42" || lk.Label != "Ada" {
		t.Errorf("Link = {Href:%q Label:%q}, want {/authors/42 Ada}", lk.Href, lk.Label)
	}

	n2 := LinkOrText("", "Ada")
	tx, ok := n2.(Text)
	if !ok {
		t.Fatalf("empty href must yield plain Text, got %T", n2)
	}
	if tx.Value != "Ada" {
		t.Errorf("Text.Value = %q, want Ada", tx.Value)
	}
}

// TestShowIf_DropsChildWhenFalse pins the embed-table column-drop helper: a
// true show returns the node unchanged; a false show returns an empty Text node
// so the child renders to zero bytes. Generated list tables wrap the
// parent-back-ref column's header + row cell in ShowIf so the column is dropped
// inside a parent's by-parent embed (constant there) and kept on the entity's
// own list page.
func TestShowIf_DropsChildWhenFalse(t *testing.T) {
	cell := Section{Tag: SectionTd, Children: []Node{Text{Value: "keep"}}}
	kept, ok := ShowIf(true, cell).(Section)
	if !ok {
		t.Fatalf("ShowIf(true, cell) must return the node unchanged (a Section), got %T", ShowIf(true, cell))
	}
	if kept.Tag != SectionTd {
		t.Errorf("ShowIf(true, cell).Tag = %q, want %q", kept.Tag, SectionTd)
	}
	dropped := ShowIf(false, cell)
	tx, ok := dropped.(Text)
	if !ok {
		t.Fatalf("ShowIf(false, …) must yield an empty Text node, got %T", dropped)
	}
	if tx.Value != "" {
		t.Errorf("ShowIf(false, …).Value = %q, want empty string (zero-byte render)", tx.Value)
	}
}
