package htmx

import (
	"context"
	"testing"
)

// TestListWindow_RoundTrip pins the request-context carry the generated list
// handler / <Entity>ListPage use to render the offset-pagination strip INSIDE
// the swapped #<entities> region (#3460): the caller stashes the offset /
// cursor-peek count / page-size window with WithListWindow, and
// <Entity>ListFragment reads it back with ListWindowFromContext to build the
// prev/next strip as a child of the fragment.
func TestListWindow_RoundTrip(t *testing.T) {
	t.Parallel()
	ctx := WithListWindow(context.Background(), ListWindow{Offset: 50, Count: 51, PageSize: 50})
	got, ok := ListWindowFromContext(ctx)
	if !ok {
		t.Fatal("ListWindowFromContext must report ok=true when a window was stashed")
	}
	if got.Offset != 50 || got.Count != 51 || got.PageSize != 50 {
		t.Errorf("ListWindowFromContext must round-trip the stashed window, got %+v", got)
	}
}

// TestListWindowFromContext_NilSafe pins that a direct <Entity>ListFragment
// call — no stash (a unit test, or an existing frozen views.go that predates
// the ctx read) — yields ok=false so no pagination strip renders, and that both
// helpers tolerate a nil context.
func TestListWindowFromContext_NilSafe(t *testing.T) {
	t.Parallel()
	if _, ok := ListWindowFromContext(context.Background()); ok {
		t.Error("ListWindowFromContext must report ok=false when nothing is stashed")
	}
	var nilCtx context.Context
	if _, ok := ListWindowFromContext(nilCtx); ok {
		t.Error("ListWindowFromContext must be nil-safe (ok=false, no panic)")
	}
	if WithListWindow(nilCtx, ListWindow{}) == nil {
		t.Error("WithListWindow must tolerate a nil context")
	}
	// A window stashed under the list-window key must not leak into the
	// locked-defaults / create-options carries (distinct unexported key types).
	ctx := WithListWindow(context.Background(), ListWindow{Offset: 1, Count: 2, PageSize: 1})
	if LockedDefaultsFromContext(ctx) != nil {
		t.Error("list-window stash must not collide with the locked-defaults context key")
	}
	if CreateOptionsFromContext(ctx) != nil {
		t.Error("list-window stash must not collide with the create-options context key")
	}
}
