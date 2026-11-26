package htmx

import (
	"context"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
)

// TestCreateOptionsContextRoundTrip pins the PR-D3 #4 context helpers: the list
// handler stashes the SSR create-form ref options with WithCreateOptions and
// <Entity>CreateForm reads them back with CreateOptionsFromContext to render a
// no-JS-usable native <select>.
func TestCreateOptionsContextRoundTrip(t *testing.T) {
	opts := map[string][]view.SelectOption{
		"customer_id": {{Value: "p1", Label: "Ada Example"}, {Value: "p2", Label: "Grace Example"}},
	}
	ctx := WithCreateOptions(context.Background(), opts)
	got := CreateOptionsFromContext(ctx)
	if len(got["customer_id"]) != 2 || got["customer_id"][0].Label != "Ada Example" {
		t.Fatalf("round-trip lost the options: %+v", got)
	}
}

// TestCreateOptionsFromContext_NilSafe pins that a request WITHOUT stashed
// options (a direct CreateForm call, a cross-context-only entity) returns nil,
// so the create form keeps its "Loading options…" placeholder (pre-#4 behavior).
func TestCreateOptionsFromContext_NilSafe(t *testing.T) {
	if CreateOptionsFromContext(context.Background()) != nil {
		t.Error("empty context must yield nil create options")
	}
	// A nil context (via a nil-valued variable, not a literal, so the guard is
	// exercised without tripping staticcheck SA1012) must be handled gracefully.
	var nilCtx context.Context
	if CreateOptionsFromContext(nilCtx) != nil {
		t.Error("nil context must yield nil create options")
	}
	if WithCreateOptions(nilCtx, nil) == nil {
		t.Error("WithCreateOptions must tolerate a nil context")
	}
}
