package idempotency

import (
	"context"
	"testing"
)

// TestContextWithIdempotencyKey_StampsKey asserts that
// ContextWithIdempotencyKey stores the key and
// IdempotencyKeyFromContext retrieves it.
func TestContextWithIdempotencyKey_StampsKey(t *testing.T) {
	ctx := context.Background()
	ctx = ContextWithIdempotencyKey(ctx, "req-abc-123")

	got := IdempotencyKeyFromContext(ctx)
	if got != "req-abc-123" {
		t.Errorf("IdempotencyKeyFromContext: got %q, want %q", got, "req-abc-123")
	}
}

// TestContextWithIdempotencyKey_EmptyKeyIsNoop asserts that passing an
// empty key leaves the context unchanged — IdempotencyKeyFromContext
// still returns "" because the key was not stamped.
func TestContextWithIdempotencyKey_EmptyKeyIsNoop(t *testing.T) {
	ctx := ContextWithIdempotencyKey(context.Background(), "")
	if got := IdempotencyKeyFromContext(ctx); got != "" {
		t.Errorf("empty key: IdempotencyKeyFromContext should return \"\"; got %q", got)
	}
}

// TestIdempotencyKeyFromContext_AbsentReturnsEmpty asserts that a
// context that has never been through ContextWithIdempotencyKey
// returns "" without panicking.
func TestIdempotencyKeyFromContext_AbsentReturnsEmpty(t *testing.T) {
	ctx := context.Background()
	if got := IdempotencyKeyFromContext(ctx); got != "" {
		t.Errorf("absent key: got %q, want \"\"", got)
	}
}

// TestContextWithIdempotencyKey_OverridesParent asserts that a child
// context created with a different key shadows the parent's key.
func TestContextWithIdempotencyKey_OverridesParent(t *testing.T) {
	parent := ContextWithIdempotencyKey(context.Background(), "parent-key")
	child := ContextWithIdempotencyKey(parent, "child-key")

	if got := IdempotencyKeyFromContext(child); got != "child-key" {
		t.Errorf("child ctx: got %q, want %q", got, "child-key")
	}
	// Parent is unaffected by the child override.
	if got := IdempotencyKeyFromContext(parent); got != "parent-key" {
		t.Errorf("parent ctx after child override: got %q, want %q", got, "parent-key")
	}
}
