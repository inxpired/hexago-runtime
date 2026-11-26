package i18n

import "testing"

func testCatalogs() map[Locale]map[string]string {
	return map[Locale]map[string]string{
		"id": {
			"common.yes":  "Ya",
			"only.in.id":  "Hanya ID",
			"empty.value": "",
		},
		"id-id": {
			"common.yes": "Ya (id-ID)",
		},
		"en": {
			"common.yes": "Yes",
			"only.in.en": "Only EN",
		},
	}
}

func TestMapTranslator_ExactLocaleWins(t *testing.T) {
	tr := MapTranslator(testCatalogs(), "en")
	if got := tr("id-id", "common.yes"); got != "Ya (id-ID)" {
		t.Fatalf("exact locale: got %q, want %q", got, "Ya (id-ID)")
	}
}

func TestMapTranslator_RegionFallsBackToBaseLanguage(t *testing.T) {
	tr := MapTranslator(testCatalogs(), "en")
	// "only.in.id" is absent from the id-id catalog → base "id" resolves.
	if got := tr("id-ID", "only.in.id"); got != "Hanya ID" {
		t.Fatalf("id-ID → id fallback: got %q, want %q", got, "Hanya ID")
	}
}

func TestMapTranslator_FallsBackToConfiguredDefault(t *testing.T) {
	tr := MapTranslator(testCatalogs(), "en")
	if got := tr("id", "only.in.en"); got != "Only EN" {
		t.Fatalf("default-chain fallback: got %q, want %q", got, "Only EN")
	}
}

func TestMapTranslator_TerminalIsEmptyNeverTheKey(t *testing.T) {
	tr := MapTranslator(testCatalogs(), "en")
	if got := tr("id-ID", "missing.everywhere"); got != "" {
		t.Fatalf("terminal value: got %q, want \"\" — MapTranslator must NEVER return the key", got)
	}
	// And with no chain at all.
	if got := MapTranslator(testCatalogs())("fr", "missing.everywhere"); got != "" {
		t.Fatalf("terminal value (no chain): got %q, want \"\"", got)
	}
}

func TestMapTranslator_EmptyEntryTreatedAsMissing(t *testing.T) {
	tr := MapTranslator(testCatalogs(), "en")
	// "empty.value" exists in id with "" — the chain must continue
	// (and terminate at "" since no other catalog has it).
	if got := tr("id", "empty.value"); got != "" {
		t.Fatalf("empty entry: got %q, want \"\"", got)
	}
}

func TestMapTranslator_CaseInsensitiveLocaleMatch(t *testing.T) {
	// Catalog keyed "ID" (authored uppercase) must still match a
	// lowercase-resolved request locale, and vice versa.
	tr := MapTranslator(map[Locale]map[string]string{
		"ID": {"k": "v"},
	})
	if got := tr("id", "k"); got != "v" {
		t.Fatalf("uppercase catalog key: got %q, want %q", got, "v")
	}
	if got := tr("Id-ID", "k"); got != "v" {
		t.Fatalf("mixed-case region tag: got %q, want %q", got, "v")
	}
}

func TestMapTranslator_ChainDefaultsTryTheirBase(t *testing.T) {
	// Chain entry "en-US" has no catalog of its own; its base "en" does.
	tr := MapTranslator(testCatalogs(), "en-US")
	if got := tr("fr", "only.in.en"); got != "Only EN" {
		t.Fatalf("chain base fallback: got %q, want %q", got, "Only EN")
	}
}

func TestMapTranslator_NilAndEmptyCatalogsSafe(t *testing.T) {
	if got := MapTranslator(nil, "en")("en", "k"); got != "" {
		t.Fatalf("nil catalogs: got %q, want \"\"", got)
	}
	tr := MapTranslator(map[Locale]map[string]string{"en": nil}, "en")
	if got := tr("en", "k"); got != "" {
		t.Fatalf("nil per-locale map: got %q, want \"\"", got)
	}
}

func TestMapTranslator_ComposesWithTCF(t *testing.T) {
	// End-to-end: the "" terminal hands control back to the TCF guard
	// so the worst case on screen is the English fallback literal.
	SetTranslator(MapTranslator(testCatalogs(), "en"))
	t.Cleanup(func() { SetTranslator(nil) })

	ctx := WithLocale(nil, "id") //nolint:staticcheck // SA1012: WithLocale is documented nil-tolerant.
	if got := TCF(ctx, "common.yes", "Yes"); got != "Ya" {
		t.Fatalf("wired catalog via TCF: got %q, want %q", got, "Ya")
	}
	if got := TCF(ctx, "missing.everywhere", "Readable English"); got != "Readable English" {
		t.Fatalf("terminal chain via TCF: got %q, want the fallback literal", got)
	}
}
