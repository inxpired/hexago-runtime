package i18n

import (
	"context"
	"testing"
)

func TestWithSupported_RoundTripPreservesOrder(t *testing.T) {
	in := []Locale{"en", "id", "fr"}
	ctx := WithSupported(context.Background(), in)
	got := SupportedFromContext(ctx)
	if len(got) != 3 || got[0] != "en" || got[1] != "id" || got[2] != "fr" {
		t.Fatalf("SupportedFromContext = %v, want [en id fr]", got)
	}
}

func TestWithSupported_DefensiveCopy(t *testing.T) {
	in := []Locale{"en", "id"}
	ctx := WithSupported(context.Background(), in)
	in[0] = "MUTATED"
	if got := SupportedFromContext(ctx); got[0] != "en" {
		t.Fatalf("caller mutation leaked into stored slice: %v", got)
	}
}

func TestWithSupported_EmptyIsNoOp(t *testing.T) {
	base := context.Background()
	if ctx := WithSupported(base, nil); ctx != base {
		t.Fatal("WithSupported(nil slice) should return the parent unchanged")
	}
	if ctx := WithSupported(base, []Locale{}); ctx != base {
		t.Fatal("WithSupported(empty slice) should return the parent unchanged")
	}
}

func TestWithSupported_NilCtxTreatedAsBackground(t *testing.T) {
	//nolint:staticcheck // SA1012: nil ctx tolerance is the documented contract under test.
	ctx := WithSupported(nil, []Locale{"en"})
	if got := SupportedFromContext(ctx); len(got) != 1 || got[0] != "en" {
		t.Fatalf("SupportedFromContext = %v, want [en]", got)
	}
}

func TestSupportedFromContext_MissingAndNilReturnNil(t *testing.T) {
	if got := SupportedFromContext(context.Background()); got != nil {
		t.Fatalf("bare context: got %v, want nil (toggle self-suppresses)", got)
	}
	//nolint:staticcheck // SA1012: nil ctx tolerance is the documented contract under test.
	if got := SupportedFromContext(nil); got != nil {
		t.Fatalf("nil context: got %v, want nil", got)
	}
}

func TestWithSwitchHrefs_RoundTrip(t *testing.T) {
	ctx := WithSwitchHrefs(context.Background(), map[Locale]string{
		"id": "/billing/invoices?q=ACME&page=3&setlang=id",
	})
	href, ok := SwitchHref(ctx, "id")
	if !ok || href != "/billing/invoices?q=ACME&page=3&setlang=id" {
		t.Fatalf("SwitchHref = %q, %v", href, ok)
	}
	if _, ok := SwitchHref(ctx, "fr"); ok {
		t.Fatal("SwitchHref for an unstored locale must report ok=false")
	}
}

func TestWithSwitchHrefs_DefensiveCopy(t *testing.T) {
	in := map[Locale]string{"id": "/x?setlang=id"}
	ctx := WithSwitchHrefs(context.Background(), in)
	in["id"] = "MUTATED"
	if href, _ := SwitchHref(ctx, "id"); href != "/x?setlang=id" {
		t.Fatalf("caller mutation leaked into stored map: %q", href)
	}
}

func TestWithSwitchHrefs_EmptyIsNoOp(t *testing.T) {
	base := context.Background()
	if ctx := WithSwitchHrefs(base, nil); ctx != base {
		t.Fatal("WithSwitchHrefs(nil map) should return the parent unchanged")
	}
}

func TestSwitchHref_MissingAndNilCtx(t *testing.T) {
	if _, ok := SwitchHref(context.Background(), "id"); ok {
		t.Fatal("bare context must report ok=false")
	}
	//nolint:staticcheck // SA1012: nil ctx tolerance is the documented contract under test.
	if _, ok := SwitchHref(nil, "id"); ok {
		t.Fatal("nil context must report ok=false")
	}
}

func TestDisplayName(t *testing.T) {
	cases := []struct {
		loc  Locale
		want string
	}{
		{"en", "English"},
		{"id", "Bahasa Indonesia"},
		{"EN", "English"},             // case-insensitive table match
		{"id-ID", "Bahasa Indonesia"}, // region subtag falls back to base language
		{"fr", "FR"},                  // unknown → uppercased tag
		{"fr-CA", "FR-CA"},            // unknown with region → uppercased tag
	}
	for _, tc := range cases {
		if got := DisplayName(tc.loc); got != tc.want {
			t.Errorf("DisplayName(%q) = %q, want %q", tc.loc, got, tc.want)
		}
	}
}

func TestTCF_IdentityTranslatorReturnsFallback(t *testing.T) {
	// Default (identity) translator echoes the key — TCF must render
	// the English fallback literal, never the raw key.
	SetTranslator(nil)
	if got := TCF(context.Background(), "common.yes", "Yes"); got != "Yes" {
		t.Fatalf("TCF under identity translator = %q, want %q", got, "Yes")
	}
}

func TestTCF_EmptyTranslationReturnsFallback(t *testing.T) {
	// A MapTranslator-style catalog returns "" at the end of its
	// chain — TCF must render the fallback.
	SetTranslator(func(_ Locale, _ string) string { return "" })
	t.Cleanup(func() { SetTranslator(nil) })
	if got := TCF(context.Background(), "common.no", "No"); got != "No" {
		t.Fatalf("TCF over empty translation = %q, want %q", got, "No")
	}
}

func TestTCF_ResolvedTranslationWins(t *testing.T) {
	SetTranslator(func(loc Locale, key string) string {
		if loc == "id" && key == "common.yes" {
			return "Ya"
		}
		return key
	})
	t.Cleanup(func() { SetTranslator(nil) })
	ctx := WithLocale(context.Background(), "id")
	if got := TCF(ctx, "common.yes", "Yes"); got != "Ya" {
		t.Fatalf("TCF with resolving catalog = %q, want %q", got, "Ya")
	}
	// Unresolved key on the SAME wired translator still guards.
	if got := TCF(ctx, "common.unknown", "Fallback"); got != "Fallback" {
		t.Fatalf("TCF for missing entry = %q, want %q", got, "Fallback")
	}
}
