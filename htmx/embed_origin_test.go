package htmx

// embed_origin_test.go — unit teeth for the E1 embed-origin render stash
// (issue #4146). The by-parent handler records "this fragment was requested BY
// a parent document"; the row controls rendered into it read the flag back so
// their own mutation requests can be answered inline instead of retargeting a
// #<entity>-form-errors slot the parent document never renders.

import (
	"context"
	"testing"
)

// TestEmbedOrigin_RoundTrip pins the stash/read pair for BOTH values: an
// embed-originated render reads back true, and a nested WithEmbedOrigin(ctx,
// false) CLEARS an inherited true rather than merely leaving it — an own-page
// render composed under an embed render must not inherit the embed posture.
func TestEmbedOrigin_RoundTrip(t *testing.T) {
	t.Parallel()
	ctx := WithEmbedOrigin(context.Background(), true)
	if !EmbedOriginFromContext(ctx) {
		t.Error("EmbedOriginFromContext = false after WithEmbedOrigin(ctx, true), want true")
	}
	cleared := WithEmbedOrigin(ctx, false)
	if EmbedOriginFromContext(cleared) {
		t.Error("WithEmbedOrigin(ctx, false) must clear an inherited embed origin")
	}
	if !EmbedOriginFromContext(ctx) {
		t.Error("the nested clear must not mutate its parent context")
	}
}

// TestEmbedOriginFromContext_NilSafe pins the safe default and nil-tolerance:
// an unseeded context — the entity's own list page, a filter refresh, a direct
// builder call in a unit test, or a frozen handler that predates the seed —
// reads back false (own-page posture), a foreign context value is never
// mistaken for the seed, and both helpers tolerate a nil context.
func TestEmbedOriginFromContext_NilSafe(t *testing.T) {
	t.Parallel()
	if EmbedOriginFromContext(context.Background()) {
		t.Error("EmbedOriginFromContext must report false when nothing is stashed")
	}
	var nilCtx context.Context
	if EmbedOriginFromContext(nilCtx) {
		t.Error("EmbedOriginFromContext must be nil-safe (false, no panic)")
	}
	if WithEmbedOrigin(nilCtx, true) == nil {
		t.Error("WithEmbedOrigin must tolerate a nil context")
	}
	// The flag rides its own unexported key type, so a foreign value — and the
	// sibling render carries — can never be read as an embed origin.
	type otherKey struct{}
	if EmbedOriginFromContext(context.WithValue(context.Background(), otherKey{}, true)) {
		t.Error("EmbedOriginFromContext read a foreign context value as its seed")
	}
	if EmbedOriginFromContext(WithEmbedHiddenCol(context.Background(), "order_id")) {
		t.Error("the embed-hidden-col carry must not read back as an embed origin")
	}
}
