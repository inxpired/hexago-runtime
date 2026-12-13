package i18n

import "strings"

// MapTranslator builds a [Translator] over static per-locale message
// maps with a deterministic fallback chain — the shipped form of the
// long-deferred second part. Install it at boot:
//
//	i18n.SetTranslator(i18n.MapTranslator(map[i18n.Locale]map[string]string{
//		"id": messagesID,
//	}, "en"))
//
// Lookup order for a request resolved to locale loc:
//
//  1. catalogs[loc][key] — the exact resolved locale.
//  2. catalogs[base(loc)][key] — the language-only prefix ("id-ID" →
//     "id"), so a region-qualified resolution still finds a
//     generic-language catalog.
//  3. catalogs[chain...][key] — each configured default locale in
//     order (each also tried at its language-only prefix).
//  4. "" — the terminal value.
//
// Returning "" (NEVER the key) at the end of the chain is deliberate:
// it hands control back to the [TCF] guard, so the worst case on
// screen is the call site's English fallback literal — never a raw
// key like "invoice.field.issue_date" (the raw-key regression class).
//
// Locale tags are matched case-insensitively: both the catalog map
// keys and the lookup locale are lowercased, matching the
// all-locales-lowercased contract of the LocaleResolver middleware.
// An entry whose value is "" is treated as missing (the chain
// continues), so a stubbed-but-untranslated row degrades to the same
// English fallback as an absent row.
//
// The catalogs are copied (shallowly, per-locale map references) into
// a normalized index at construction time; the per-key inner maps are
// referenced as-is, so callers must not mutate them after
// installation. MapTranslator itself performs no I/O and allocates
// nothing per lookup beyond the base-tag slice — safe for the render
// hot path.
func MapTranslator(catalogs map[Locale]map[string]string, chain ...Locale) Translator {
	// Normalize catalog keys once at construction so lookup never has
	// to case-fold the map side.
	idx := make(map[Locale]map[string]string, len(catalogs))
	for loc, messages := range catalogs {
		n := normalizeTag(loc)
		if n == "" || messages == nil {
			continue
		}
		idx[n] = messages
	}
	defaults := make([]Locale, 0, len(chain))
	for _, loc := range chain {
		if n := normalizeTag(loc); n != "" {
			defaults = append(defaults, n)
		}
	}

	return func(loc Locale, key string) string {
		// 1+2: exact resolved locale, then its language-only base.
		for _, cand := range tagWithBase(normalizeTag(loc)) {
			if v := idx[cand][key]; v != "" {
				return v
			}
		}
		// 3: configured default chain, each with its base.
		for _, def := range defaults {
			for _, cand := range tagWithBase(def) {
				if v := idx[cand][key]; v != "" {
					return v
				}
			}
		}
		// 4: terminal — hand back to the TCF guard. Never the key.
		return ""
	}
}

// normalizeTag lowercases + trims a locale tag for catalog matching.
func normalizeTag(loc Locale) Locale {
	return Locale(strings.ToLower(strings.TrimSpace(string(loc))))
}

// tagWithBase returns loc followed by its language-only prefix when
// the tag carries a region/script subtag ("id-id" → ["id-id", "id"]).
// An empty tag yields no candidates.
func tagWithBase(loc Locale) []Locale {
	if loc == "" {
		return nil
	}
	if i := strings.IndexByte(string(loc), '-'); i > 0 {
		return []Locale{loc, loc[:i]}
	}
	return []Locale{loc}
}
