package seo_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/seo"
	"github.com/inxpired/hexago-runtime/view"
)

// extractSpeculation pulls the JSON body out of a rendered
// `<script type="speculationrules">…</script>` block. Fails the test
// if the fragment is absent or malformed.
func extractSpeculation(t *testing.T, rendered string) map[string]any {
	t.Helper()
	const open = `<script type="speculationrules">`
	const close = `</script>`
	i := strings.Index(rendered, open)
	if i < 0 {
		t.Fatalf("no speculationrules script in output: %s", rendered)
	}
	j := strings.Index(rendered[i+len(open):], close)
	if j < 0 {
		t.Fatalf("unterminated speculationrules script: %s", rendered)
	}
	body := rendered[i+len(open) : i+len(open)+j]
	var got map[string]any
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("speculationrules body is not valid JSON (%v): %s", err, body)
	}
	return got
}

func TestSpeculationRulesScript_PrefetchOnly(t *testing.T) {
	got := extractSpeculation(t, renderHead(t, seo.SpeculationRulesScript(seo.SpeculationRules{
		Prefetch: []seo.SpeculationRule{{
			HrefMatches: []string{"/*"},
			Eagerness:   seo.EagernessModerate,
		}},
	})))
	if _, has := got["prerender"]; has {
		t.Errorf("prerender key emitted when no prerender rules configured: %v", got)
	}
	pf, ok := got["prefetch"].([]any)
	if !ok || len(pf) != 1 {
		t.Fatalf("prefetch shape unexpected: %v", got["prefetch"])
	}
	rule := pf[0].(map[string]any)
	if rule["source"] != "document" {
		t.Errorf("source = %v want document", rule["source"])
	}
	if rule["eagerness"] != "moderate" {
		t.Errorf("eagerness = %v want moderate", rule["eagerness"])
	}
	where := rule["where"].(map[string]any)
	matches := where["href_matches"].([]any)
	if len(matches) != 1 || matches[0] != "/*" {
		t.Errorf("href_matches = %v want [/*]", matches)
	}
}

func TestSpeculationRulesScript_PrerenderOnly(t *testing.T) {
	got := extractSpeculation(t, renderHead(t, seo.SpeculationRulesScript(seo.SpeculationRules{
		Prerender: []seo.SpeculationRule{{
			HrefMatches: []string{"/work", "/about"},
			Eagerness:   seo.EagernessImmediate,
		}},
	})))
	if _, has := got["prefetch"]; has {
		t.Errorf("prefetch key emitted when no prefetch rules configured: %v", got)
	}
	pr, ok := got["prerender"].([]any)
	if !ok || len(pr) != 1 {
		t.Fatalf("prerender shape unexpected: %v", got["prerender"])
	}
	rule := pr[0].(map[string]any)
	if rule["eagerness"] != "immediate" {
		t.Errorf("eagerness = %v want immediate", rule["eagerness"])
	}
	matches := rule["where"].(map[string]any)["href_matches"].([]any)
	if len(matches) != 2 || matches[0] != "/work" || matches[1] != "/about" {
		t.Errorf("href_matches = %v want [/work /about]", matches)
	}
}

func TestSpeculationRulesScript_BothActions(t *testing.T) {
	got := extractSpeculation(t, renderHead(t, seo.SpeculationRulesScript(seo.SpeculationRules{
		Prefetch: []seo.SpeculationRule{{
			HrefMatches: []string{"/*"}, Eagerness: seo.EagernessConservative,
		}},
		Prerender: []seo.SpeculationRule{{
			HrefMatches: []string{"/work"}, Eagerness: seo.EagernessModerate,
		}},
	})))
	if _, has := got["prefetch"]; !has {
		t.Error("prefetch missing when prefetch rules configured")
	}
	if _, has := got["prerender"]; !has {
		t.Error("prerender missing when prerender rules configured")
	}
}

func TestSpeculationRulesScript_EmptyReturnsNoOp(t *testing.T) {
	rendered := renderHead(t, seo.SpeculationRulesScript(seo.SpeculationRules{}))
	if strings.Contains(rendered, "speculationrules") {
		t.Errorf("empty rules produced a script tag: %s", rendered)
	}
}

func TestSpeculationRulesScript_DropsRulesWithEmptyHrefMatches(t *testing.T) {
	got := extractSpeculation(t, renderHead(t, seo.SpeculationRulesScript(seo.SpeculationRules{
		Prefetch: []seo.SpeculationRule{
			{HrefMatches: nil, Eagerness: seo.EagernessModerate},
			{HrefMatches: []string{"/work"}, Eagerness: seo.EagernessModerate},
		},
	})))
	pf := got["prefetch"].([]any)
	if len(pf) != 1 {
		t.Errorf("expected 1 rule after dropping empty-href entry, got %d: %v", len(pf), pf)
	}
}

func TestSpeculationRulesScript_DropsRulesWithEmptyEagerness(t *testing.T) {
	got := extractSpeculation(t, renderHead(t, seo.SpeculationRulesScript(seo.SpeculationRules{
		Prefetch: []seo.SpeculationRule{
			{HrefMatches: []string{"/work"}, Eagerness: ""},
			{HrefMatches: []string{"/about"}, Eagerness: seo.EagernessModerate},
		},
	})))
	pf := got["prefetch"].([]any)
	if len(pf) != 1 {
		t.Errorf("expected 1 rule after dropping empty-eagerness entry, got %d: %v", len(pf), pf)
	}
}

// TestSpeculationRulesScript_AllInvalidRulesOmitsNamedAction guards against an empty named action:
// encodeRules skips every rule (empty Eagerness / empty HrefMatches), returning an
// empty slice. The outer guard previously only checked len(doc)==0 (the outer map),
// so it added doc["prerender"]=[] — an empty named action the spec rejects. The fix
// promotes the emptiness check to the encoded-slice level so no named key with an
// empty array ever appears in the emitted document.
func TestSpeculationRulesScript_AllInvalidRulesOmitsNamedAction(t *testing.T) {
	// All Prerender rules are invalid (no Eagerness) — named key must be omitted entirely.
	rendered := renderHead(t, seo.SpeculationRulesScript(seo.SpeculationRules{
		Prerender: []seo.SpeculationRule{{HrefMatches: []string{"/work"}, Eagerness: ""}},
	}))
	if strings.Contains(rendered, "speculationrules") {
		t.Errorf("document with all-invalid prerender rules must not emit a speculationrules script tag, got: %s", rendered)
	}
}

// TestSpeculationRulesScript_AllInvalidPrerenderSiblingPrefetchUnharmed is the
// sibling-poisoning scenario: a valid Prefetch rule paired with an
// all-invalid Prerender slice must still emit a clean document containing only
// the "prefetch" key — without a "prerender":[] key that would make the whole
// document malformed.
func TestSpeculationRulesScript_AllInvalidPrerenderSiblingPrefetchUnharmed(t *testing.T) {
	got := extractSpeculation(t, renderHead(t, seo.SpeculationRulesScript(seo.SpeculationRules{
		Prerender: []seo.SpeculationRule{{Eagerness: ""}},
		Prefetch: []seo.SpeculationRule{{
			HrefMatches: []string{"/*"},
			Eagerness:   seo.EagernessModerate,
		}},
	})))
	if _, has := got["prerender"]; has {
		t.Errorf("all-invalid prerender slice must not add 'prerender' key; got doc: %v", got)
	}
	if _, has := got["prefetch"]; !has {
		t.Errorf("valid prefetch sibling must still appear in doc; got: %v", got)
	}
	pf := got["prefetch"].([]any)
	if len(pf) != 1 {
		t.Errorf("prefetch should have 1 valid rule, got %d: %v", len(pf), pf)
	}
}

// TestSpeculationRulesScript_AllInvalidPrefetchSiblingPrerenderUnharmed mirrors the
// above in the opposite direction: a valid Prerender rule with an all-invalid
// Prefetch slice must not emit "prefetch":[].
func TestSpeculationRulesScript_AllInvalidPrefetchSiblingPrerenderUnharmed(t *testing.T) {
	got := extractSpeculation(t, renderHead(t, seo.SpeculationRulesScript(seo.SpeculationRules{
		Prerender: []seo.SpeculationRule{{
			HrefMatches: []string{"/work"},
			Eagerness:   seo.EagernessImmediate,
		}},
		Prefetch: []seo.SpeculationRule{{HrefMatches: nil, Eagerness: seo.EagernessModerate}},
	})))
	if _, has := got["prefetch"]; has {
		t.Errorf("all-invalid prefetch slice must not add 'prefetch' key; got doc: %v", got)
	}
	if _, has := got["prerender"]; !has {
		t.Errorf("valid prerender sibling must still appear in doc; got: %v", got)
	}
	pr := got["prerender"].([]any)
	if len(pr) != 1 {
		t.Errorf("prerender should have 1 valid rule, got %d: %v", len(pr), pr)
	}
}

// Compile-time check that all four spec values are exported.
var _ = []seo.Eagerness{
	seo.EagernessImmediate,
	seo.EagernessEager,
	seo.EagernessModerate,
	seo.EagernessConservative,
}

// Compile-time check that the helper returns view.Node so it composes
// into Page.Head alongside the other seo helpers.
var _ view.Node = seo.SpeculationRulesScript(seo.SpeculationRules{})
