package htmx

import (
	"context"
	"testing"
)

// TestEmbedSectionTitleRoundTrip pins the embed-section-title context
// thread: the regen-owned by-parent handler stashes the parent section's
// lowercased display title with WithEmbedSectionTitle for ?embed=1 requests,
// and <Entity>ListFragment reads it back to phrase the empty-state copy after
// the SECTION ("No reports yet") instead of the child entity ("No employees
// yet" under an Employee's "Reports" section).
func TestEmbedSectionTitleRoundTrip(t *testing.T) {
	ctx := WithEmbedSectionTitle(context.Background(), "reports")
	got, ok := EmbedSectionTitleFromContext(ctx)
	if !ok || got != "reports" {
		t.Fatalf("EmbedSectionTitleFromContext = (%q, %v), want (\"reports\", true)", got, ok)
	}
}

// TestEmbedSectionTitleAbsent pins the nil-safe / absent behavior: no seed
// (the entity's own list page, a filter refresh, or an older handler) means
// (\"\", false) — the empty-state copy keeps the entity's own name.
func TestEmbedSectionTitleAbsent(t *testing.T) {
	if got, ok := EmbedSectionTitleFromContext(context.Background()); ok || got != "" {
		t.Fatalf("absent seed: got (%q, %v), want (\"\", false)", got, ok)
	}
	var nilCtx context.Context
	if got, ok := EmbedSectionTitleFromContext(nilCtx); ok || got != "" {
		t.Fatalf("nil ctx: got (%q, %v), want (\"\", false)", got, ok)
	}
	if WithEmbedSectionTitle(nilCtx, "x") == nil {
		t.Fatal("WithEmbedSectionTitle(nil, …) must return a non-nil context")
		return
	}
	// An empty seeded title reads back as absent — callers never phrase
	// "No  yet" from a blank section title.
	if got, ok := EmbedSectionTitleFromContext(WithEmbedSectionTitle(context.Background(), "")); ok || got != "" {
		t.Fatalf("empty seeded title: got (%q, %v), want (\"\", false)", got, ok)
	}
}
