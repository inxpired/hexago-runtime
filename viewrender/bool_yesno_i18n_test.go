package viewrender_test

import (
	"context"
	"testing"

	"github.com/inxpired/hexago-runtime/i18n"
	"github.com/inxpired/hexago-runtime/viewrender"
)

// TestRenderBoolYesNoCtx_UnwiredRendersYesNoNotRawKey is the
// regression test for the latent common.yes bug: before the TCF
// guard, RenderBoolYesNoCtx called bare i18n.TC, and the default
// identity translator echoed the KEY — an unwired project rendered
// the literal strings "common.yes" / "common.no" on screen instead of
// "Yes" / "No" (#2695 raw-key regression class; fixed in the
// bilingual-toggle PR-1).
func TestRenderBoolYesNoCtx_UnwiredRendersYesNoNotRawKey(t *testing.T) {
	i18n.SetTranslator(nil) // the default identity translator — an unwired project
	if got := viewrender.RenderBoolYesNoCtx(context.Background(), true); got != "Yes" {
		t.Fatalf("RenderBoolYesNoCtx(true) = %q, want %q (raw key must never render)", got, "Yes")
	}
	if got := viewrender.RenderBoolYesNoCtx(context.Background(), false); got != "No" {
		t.Fatalf("RenderBoolYesNoCtx(false) = %q, want %q (raw key must never render)", got, "No")
	}
}

// TestRenderBoolYesNoCtx_WiredCatalogTranslates proves a project that
// DOES wire a catalog still gets localized output through the guard.
func TestRenderBoolYesNoCtx_WiredCatalogTranslates(t *testing.T) {
	i18n.SetTranslator(i18n.MapTranslator(map[i18n.Locale]map[string]string{
		"id": {"common.yes": "Ya", "common.no": "Tidak"},
	}, "en"))
	t.Cleanup(func() { i18n.SetTranslator(nil) })

	ctx := i18n.WithLocale(context.Background(), "id")
	if got := viewrender.RenderBoolYesNoCtx(ctx, true); got != "Ya" {
		t.Fatalf("RenderBoolYesNoCtx(true) with id catalog = %q, want %q", got, "Ya")
	}
	if got := viewrender.RenderBoolYesNoCtx(ctx, false); got != "Tidak" {
		t.Fatalf("RenderBoolYesNoCtx(false) with id catalog = %q, want %q", got, "Tidak")
	}
	// A locale with no catalog entry still degrades to English, never
	// to the raw key.
	en := i18n.WithLocale(context.Background(), "fr")
	if got := viewrender.RenderBoolYesNoCtx(en, true); got != "Yes" {
		t.Fatalf("RenderBoolYesNoCtx(true) uncataloged locale = %q, want %q", got, "Yes")
	}
}
