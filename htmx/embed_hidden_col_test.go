package htmx

import (
	"context"
	"testing"
)

// TestEmbedHiddenCol_RoundTrip pins the request-context carry the generated
// <Entity>ListFragment uses to DROP a constant parent-back-ref column inside a
// parent's embedded by-parent child section (FIX-B): ListFragment computes the
// column from the by-parent path and stashes it with WithEmbedHiddenCol, and
// <Entity>ItemFragment reads it back with EmbedHiddenColFromContext to wrap that
// cell in view.ShowIf(false, …).
func TestEmbedHiddenCol_RoundTrip(t *testing.T) {
	t.Parallel()
	ctx := WithEmbedHiddenCol(context.Background(), "order_id")
	if got := EmbedHiddenColFromContext(ctx); got != "order_id" {
		t.Errorf("EmbedHiddenColFromContext must round-trip the stashed column, got %q want %q", got, "order_id")
	}
}

// TestEmbedHiddenColFromContext_NilSafe pins that a plain list render — no stash
// (the entity's own list page, a direct <Entity>ItemFragment call, or a frozen
// views.go that predates the ctx read) — yields "" so every column is kept, and
// that both helpers tolerate a nil context and do not collide with the sibling
// render-context keys.
func TestEmbedHiddenColFromContext_NilSafe(t *testing.T) {
	t.Parallel()
	if got := EmbedHiddenColFromContext(context.Background()); got != "" {
		t.Errorf("EmbedHiddenColFromContext must return \"\" when nothing is stashed, got %q", got)
	}
	var nilCtx context.Context
	if got := EmbedHiddenColFromContext(nilCtx); got != "" {
		t.Errorf("EmbedHiddenColFromContext must be nil-safe (\"\", no panic), got %q", got)
	}
	if WithEmbedHiddenCol(nilCtx, "x") == nil {
		t.Error("WithEmbedHiddenCol must tolerate a nil context")
	}
	// A column stashed under the embed-hidden key must not leak into the
	// sibling render-context carries (distinct unexported key types).
	ctx := WithEmbedHiddenCol(context.Background(), "account_id")
	if _, ok := ListWindowFromContext(ctx); ok {
		t.Error("embed-hidden stash must not collide with the list-window context key")
	}
	if LockedDefaultsFromContext(ctx) != nil {
		t.Error("embed-hidden stash must not collide with the locked-defaults context key")
	}
}
