package htmx

import (
	"context"
	"testing"
)

// TestLockedDefaults_RoundTrip pins the request-context carry the generated
// list handler / writeCreateFieldError use for a context-locked create: the
// handler resolves `default_from: <locked_ref>.<field>` values server-side,
// stashes them with WithLockedDefaults, and <Entity>CreateForm reads them
// back with LockedDefaultsFromContext to seed the declaring inputs.
func TestLockedDefaults_RoundTrip(t *testing.T) {
	t.Parallel()
	vals := map[string]string{"customer_id": "p-42", "amount": "1500"}
	ctx := WithLockedDefaults(context.Background(), vals)
	got := LockedDefaultsFromContext(ctx)
	if got["customer_id"] != "p-42" || got["amount"] != "1500" {
		t.Errorf("LockedDefaultsFromContext must round-trip the stashed values, got %v", got)
	}
}

// TestLockedDefaultsFromContext_NilSafe pins that an UNLOCKED render — no
// stash — yields nil (the declaring input then seeds "" and the client-side
// combobox pick-fill remains the only fill path), and that both helpers
// tolerate a nil context (a direct CreateForm call in generated view tests).
func TestLockedDefaultsFromContext_NilSafe(t *testing.T) {
	t.Parallel()
	if LockedDefaultsFromContext(context.Background()) != nil {
		t.Error("LockedDefaultsFromContext must return nil when nothing is stashed")
	}
	var nilCtx context.Context
	if LockedDefaultsFromContext(nilCtx) != nil {
		t.Error("LockedDefaultsFromContext must be nil-safe")
	}
	if WithLockedDefaults(nilCtx, nil) == nil {
		t.Error("WithLockedDefaults must tolerate a nil context")
	}
	// A map stashed under the locked-defaults key must not leak into the
	// create-options carry (distinct unexported key types).
	ctx := WithLockedDefaults(context.Background(), map[string]string{"amount": "1"})
	if CreateOptionsFromContext(ctx) != nil {
		t.Error("locked-defaults stash must not collide with the create-options context key")
	}
}

// TestLockedDefaultLabels_RoundTrip pins the FIX-B ref-declaring seed's LABEL
// carry: withLockedDefaults resolves the declaring ref's display label and
// stashes it with WithLockedDefaultLabels; <Entity>CreateForm reads it back
// with LockedDefaultLabelsFromContext to seed the combobox's data-selected-label.
func TestLockedDefaultLabels_RoundTrip(t *testing.T) {
	t.Parallel()
	labels := map[string]string{"customer_id": "Jane Doe"}
	ctx := WithLockedDefaultLabels(context.Background(), labels)
	if got := LockedDefaultLabelsFromContext(ctx); got["customer_id"] != "Jane Doe" {
		t.Errorf("LockedDefaultLabelsFromContext must round-trip the stashed label, got %v", got)
	}
}

// TestLockedDefaultLabelsFromContext_NilSafe pins nil-safety and that the label
// stash is a DISTINCT context key from the value stash (a scalar-only render
// stashes values but no labels; the two must not alias).
func TestLockedDefaultLabelsFromContext_NilSafe(t *testing.T) {
	t.Parallel()
	if LockedDefaultLabelsFromContext(context.Background()) != nil {
		t.Error("LockedDefaultLabelsFromContext must return nil when nothing is stashed")
	}
	var nilCtx context.Context
	if LockedDefaultLabelsFromContext(nilCtx) != nil {
		t.Error("LockedDefaultLabelsFromContext must be nil-safe")
	}
	if WithLockedDefaultLabels(nilCtx, nil) == nil {
		t.Error("WithLockedDefaultLabels must tolerate a nil context")
	}
	// The value stash and label stash are distinct keys: a values-only context
	// must not surface those values as labels, and vice-versa.
	vctx := WithLockedDefaults(context.Background(), map[string]string{"customer_id": "p-1"})
	if LockedDefaultLabelsFromContext(vctx) != nil {
		t.Error("the value stash must not surface under the label key")
	}
	lctx := WithLockedDefaultLabels(context.Background(), map[string]string{"customer_id": "Jane"})
	if LockedDefaultsFromContext(lctx) != nil {
		t.Error("the label stash must not surface under the value key")
	}
}
