package htmltmpl

// href_safety_test.go — unit-level regression guards for href_safety.go
// internal functions.
//
// This is an internal test file (package htmltmpl, not htmltmpl_test) so it
// can exercise unexported functions directly — safeSrcset,
// isURLBearingAttrName, sanitiseHTMXJSValSinkValue, sanitiseHTMXTriggerValue,
// stripTriggerFilterBrackets — without requiring a full render round-trip.
//
// Issues covered:
//
//   - #2949: safeSrcset fast-path bypass via control-char-obfuscated schemes
//     (e.g. "java\tscript:"). The old fast path used strings.Contains on the
//     literal scheme string and missed candidates with ASCII control characters
//     embedded in the scheme name. Fix: always tokenise every candidate.
//
//   - #3102: isURLBearingAttrName completeness gap. The original set covered
//     only {href, src, action}. Other URL-bearing attribute names
//     (xlink:href, ping, poster, cite, longdesc, background, data, codebase)
//     were missing, allowing a javascript:/data:/vbscript: value in those
//     attribute names to reach the browser verbatim from the dynamic Attrs
//     map. Fix: extend the recogniser to cover the full set.
//
//   - #3221: hx-vals / hx-headers "js:" prefix and hx-trigger "[jsFilter]"
//     expression are value-side JS sinks. sanitiseHTMXJSValSinkValue and
//     sanitiseHTMXTriggerValue are the unit under test here.

import "testing"

// =============================================================================
// #2949: safeSrcset control-char bypass regression guard
// =============================================================================

// TestSafeSrcsetControlCharBypass is the unit-level regression guard for the
// fast-path bypass described in issue #2949.
//
// Security property: safeSrcset must block every control-char-obfuscated URL
// candidate (e.g. "java\tscript:") just as safeHref does, because browsers
// strip ASCII control characters during URL normalisation — "java\tscript:"
// parses as "javascript:" after browser normalisation even though it does not
// contain the literal substring "javascript:".
//
// The old fast path returned the srcset unchanged when strings.Contains
// (lower(srcset), "javascript:") was false — that was false for
// "java\tscript:..." — so the dangerous candidate escaped to the browser.
// The fix removes the fast path: all candidates are always tokenised and
// validated through safeHref (which in turn calls urlsafe.SanitizeHref,
// which rejects any byte < 0x20).
func TestSafeSrcsetControlCharBypass(t *testing.T) {
	cases := []struct {
		name   string
		srcset string
		// wantScheme is the scheme token that must NOT survive in the output.
		wantBlocked string
	}{
		{
			name:        "tab-inside-scheme java\\tscript (issue #2949 primary vector)",
			srcset:      "java\tscript:alert(1) 1x",
			wantBlocked: "script:",
		},
		{
			name:        "NUL-inside-scheme java\\x00script",
			srcset:      "java\x00script:alert(1) 1x",
			wantBlocked: "script:",
		},
		{
			name:        "tab-before-scheme \\tjavascript",
			srcset:      "\tjavascript:alert(1) 1x",
			wantBlocked: "javascript:",
		},
		{
			name:        "NUL-before-scheme \\x00javascript",
			srcset:      "\x00javascript:alert(1) 1x",
			wantBlocked: "javascript:",
		},
		{
			name:        "tab-inside-scheme second candidate",
			srcset:      "/good.png 1x, java\tscript:alert(1) 2x",
			wantBlocked: "script:",
		},
		{
			name:        "tab-before data: scheme",
			srcset:      "\tdata:text/html,<h1>x</h1> 1x",
			wantBlocked: "data:",
		},
		{
			name:        "tab-before vbscript: scheme",
			srcset:      "\tvbscript:msgbox(1) 1x",
			wantBlocked: "vbscript:",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := safeSrcset(tc.srcset)
			if containsCaseInsensitive(got, tc.wantBlocked) {
				t.Errorf("safeSrcset(%q) = %q; dangerous token %q survived (issue #2949 regression)",
					tc.srcset, got, tc.wantBlocked)
			}
		})
	}
}

// TestSafeSrcsetControlCharLegitimatePassThrough guards against over-blocking:
// srcset values with no dangerous scheme (legitimate https:// and relative
// paths) must pass through safeSrcset with their URL candidates intact.
//
// Note: safeSrcset normalises inter-candidate whitespace (the space after a
// comma separator is consumed by TrimSpace during tokenisation). The test
// checks that URL values survive, not that the exact original string is
// byte-stable — byte-stability of the full srcset string is not a security
// property and would be a fragile golden.
func TestSafeSrcsetControlCharLegitimatePassThrough(t *testing.T) {
	cases := []struct {
		name     string
		srcset   string
		wantURLs []string // URL substrings that must survive in the output
	}{
		{
			name:     "single https candidate",
			srcset:   "https://cdn.example.com/hero.webp 1x",
			wantURLs: []string{"https://cdn.example.com/hero.webp"},
		},
		{
			name:     "two candidates https+relative",
			srcset:   "https://cdn.example.com/hero.webp 1x, /img/hero@2x.webp 2x",
			wantURLs: []string{"https://cdn.example.com/hero.webp", "/img/hero@2x.webp"},
		},
		{
			name:     "relative only",
			srcset:   "/img/hero.webp 1x",
			wantURLs: []string{"/img/hero.webp"},
		},
		{
			name:     "no descriptor",
			srcset:   "https://cdn.example.com/hero.webp",
			wantURLs: []string{"https://cdn.example.com/hero.webp"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := safeSrcset(tc.srcset)
			for _, url := range tc.wantURLs {
				if !containsSubstr(got, url) {
					t.Errorf("safeSrcset(%q) = %q; expected URL %q to survive (false positive)",
						tc.srcset, got, url)
				}
			}
			// The output must not contain a placeholder "#" (no dangerous scheme
			// was present so no candidate should have been neutralised).
			if containsSubstr(got, `"#"`) || got == "#" {
				t.Errorf("safeSrcset(%q) = %q; placeholder # appeared in legitimate srcset",
					tc.srcset, got)
			}
		})
	}
}

// TestSafeSrcsetEmptyReturnedUnchanged is a trivial edge-case guard: empty
// srcset must be returned as-is without a split/join round-trip.
func TestSafeSrcsetEmptyReturnedUnchanged(t *testing.T) {
	got := safeSrcset("")
	if got != "" {
		t.Errorf("safeSrcset(\"\") = %q; expected empty string", got)
	}
}

// =============================================================================
// #3102: isURLBearingAttrName completeness regression guard
// =============================================================================

// TestIsURLBearingAttrNameCoversAll asserts that every URL-bearing attribute
// name listed in issue #3102 (the defence-in-depth broadening set) is
// recognised by isURLBearingAttrName so that the dynamic Attrs map routes its
// value through safeHref.
//
// Security property: a caller-supplied Attrs entry for any of these names must
// not allow a javascript:/data:/vbscript: URL to reach the browser verbatim.
// writeExtraAttrs gates on isURLBearingAttrName; this test ensures the gate
// covers the full set, not just the original {href, src, action} trio.
func TestIsURLBearingAttrNameCoversAll(t *testing.T) {
	// Primary set (existed before #3102):
	primarySet := []string{
		"href", "src", "action",
	}
	// Broadened set (added by #3102 for defence-in-depth):
	broadenedSet := []string{
		"xlink:href",
		"ping",
		"poster",
		"cite",
		"longdesc",
		"background",
		"data",
		"codebase",
	}
	// htmx URL-bearing attributes (added by #2836 Attrs bypass fix; #3298
	// added hx-replace-url, the history.replaceState sibling of hx-push-url):
	htmxSet := []string{
		"hx-get", "hx-post", "hx-put", "hx-delete", "hx-patch",
		"hx-push-url", "hx-replace-url",
	}

	allURLBearing := append(append(primarySet, broadenedSet...), htmxSet...)
	for _, name := range allURLBearing {
		t.Run(name, func(t *testing.T) {
			if !isURLBearingAttrName(name) {
				t.Errorf("isURLBearingAttrName(%q) = false; must be true (URL-bearing attr not covered, issues #3102/#2836)",
					name)
			}
		})
	}
}

// TestIsURLBearingAttrNameCaseInsensitive confirms the check is case-insensitive
// (HTML attribute names are case-insensitive per the HTML5 spec).
func TestIsURLBearingAttrNameCaseInsensitive(t *testing.T) {
	cases := []string{
		"HREF", "Href", "hReF",
		"SRC", "Src", "sRc",
		"ACTION", "Action",
		"XLINK:HREF", "Xlink:Href",
		"PING", "Ping",
		"POSTER", "Poster",
		"CITE", "Cite",
		"LONGDESC", "LongDesc",
		"BACKGROUND", "Background",
		"DATA", "Data",
		"CODEBASE", "Codebase",
	}
	for _, name := range cases {
		t.Run(name, func(t *testing.T) {
			if !isURLBearingAttrName(name) {
				t.Errorf("isURLBearingAttrName(%q) = false; case-insensitive match failed (issue #3102)",
					name)
			}
		})
	}
}

// TestIsURLBearingAttrNameDoesNotBlockNonURL confirms that non-URL attribute
// names are not treated as URL-bearing (no false positives that would cause
// safeHref to corrupt legitimate attribute values like class, id, or aria-*).
//
// Note: hx-get / hx-post / hx-put / hx-delete / hx-patch / hx-push-url are
// intentionally NOT listed here — they ARE URL-bearing (issue #2836 fix) and
// are covered by TestIsURLBearingAttrNameCoversAll and the
// TestHTMXURLAttrs* regression tests in renderer_htmx_attrs_bypass_2836_test.go.
// Non-URL htmx attributes (hx-target, hx-swap, hx-trigger) remain non-URL.
func TestIsURLBearingAttrNameDoesNotBlockNonURL(t *testing.T) {
	nonURLNames := []string{
		"class", "id", "data-id", "aria-label",
		// htmx non-URL attrs (hx-target, hx-swap, hx-trigger are not URL sinks):
		"hx-target", "hx-swap", "hx-trigger", "hx-encoding",
		"@click", "v-on:click", ":class",
		"style", "type", "name", "value",
		// "data-" prefix attributes are NOT the same as the HTML <object data=""> attribute.
		// "data" alone is URL-bearing; "data-anything" is a custom data attribute.
		"data-href", "data-src",
	}
	for _, name := range nonURLNames {
		t.Run(name, func(t *testing.T) {
			if isURLBearingAttrName(name) {
				t.Errorf("isURLBearingAttrName(%q) = true; non-URL attr wrongly marked as URL-bearing (false positive)",
					name)
			}
		})
	}
}

// =============================================================================
// helpers
// =============================================================================

// containsCaseInsensitive reports whether s contains substr, ignoring case.
// Used instead of importing strings here to keep the test helper minimal and
// explicit.
func containsCaseInsensitive(s, substr string) bool {
	sl := toLowerASCII(s)
	return len(substr) > 0 && containsSubstr(sl, toLowerASCII(substr))
}

func toLowerASCII(s string) string {
	b := make([]byte, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		b[i] = c
	}
	return string(b)
}

func containsSubstr(s, sub string) bool {
	if len(sub) == 0 {
		return true
	}
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// =============================================================================
// #3221: sanitiseHTMXJSValSinkValue unit tests
// =============================================================================

// TestSanitiseHTMXJSValSinkValueNeutralisesJSPrefix verifies that
// sanitiseHTMXJSValSinkValue replaces any "js:"-prefixed value with "{}".
func TestSanitiseHTMXJSValSinkValueNeutralisesJSPrefix(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"plain js: prefix", "js:{myVal: 1}", "{}"},
		{"JS: uppercase", "JS:{myVal: 1}", "{}"},
		{"Js: mixed case", "Js:{myVal: 1}", "{}"},
		{"leading space then js:", " js:{myVal: 1}", "{}"},
		{"leading tab then js:", "\tjs:{myVal: 1}", "{}"},
		{"leading newline then js:", "\njs:{myVal: 1}", "{}"},
		{"plain JSON passthrough", `{"key": "val"}`, `{"key": "val"}`},
		{"empty string passthrough", "", ""},
		{"empty object passthrough", "{}", "{}"},
		{"non-js value passthrough", "some-value", "some-value"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sanitiseHTMXJSValSinkValue(tc.in)
			if got != tc.want {
				t.Errorf("sanitiseHTMXJSValSinkValue(%q) = %q; want %q", tc.in, got, tc.want)
			}
		})
	}
}

// =============================================================================
// #3221: sanitiseHTMXTriggerValue + stripTriggerFilterBrackets unit tests
// =============================================================================

// TestSanitiseHTMXTriggerValueStripsFilters verifies that bracketed JS filter
// expressions are stripped from hx-trigger values while event names survive.
func TestSanitiseHTMXTriggerValueStripsFilters(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "single event no filter passthrough",
			in:   "click",
			want: "click",
		},
		{
			name: "click with shiftKey filter",
			in:   "click[event.shiftKey]",
			want: "click",
		},
		{
			name: "keyup with regex filter",
			in:   "keyup[/^Enter$/.test(event.key)]",
			want: "keyup",
		},
		{
			name: "multi-event first has filter",
			in:   "click[someJS()], keyup",
			want: "click, keyup",
		},
		{
			name: "multi-event second has filter",
			in:   "click, keyup[someJS()]",
			want: "click, keyup",
		},
		{
			name: "both events have filters",
			in:   "click[jsA()], keyup[jsB()]",
			want: "click, keyup",
		},
		{
			name: "event with modifiers no filter",
			in:   "click once",
			want: "click once",
		},
		{
			name: "event with delay no filter",
			in:   "click delay:500ms",
			want: "click delay:500ms",
		},
		{
			name: "empty string passthrough",
			in:   "",
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sanitiseHTMXTriggerValue(tc.in)
			if got != tc.want {
				t.Errorf("sanitiseHTMXTriggerValue(%q) = %q; want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestStripTriggerFilterBracketsUnit unit-tests the bracket-stripping helper
// directly, including the edge case of unclosed brackets.
func TestStripTriggerFilterBracketsUnit(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"no brackets passthrough", "click", "click"},
		{"single bracket pair", "click[expr]", "click"},
		{"bracket at start", "[expr]click", "click"},
		{"unclosed bracket stripped to open", "click[unclosed", "click"},
		{"empty brackets", "click[]", "click"},
		{"nested brackets", "click[[expr]]", "click"},
		{"multiple bracket pairs", "click[a][b]", "click"},
		{"empty string", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := stripTriggerFilterBrackets(tc.in)
			if got != tc.want {
				t.Errorf("stripTriggerFilterBrackets(%q) = %q; want %q", tc.in, got, tc.want)
			}
		})
	}
}

// =============================================================================
// #3221: isHTMXJSValSinkAttrName + isHTMXTriggerAttrName unit tests
// =============================================================================

// TestIsHTMXJSValSinkAttrName verifies the recogniser for hx-vals and
// hx-headers (and their data- and case variants).
func TestIsHTMXJSValSinkAttrName(t *testing.T) {
	trueNames := []string{
		"hx-vals", "hx-headers",
		"HX-VALS", "HX-HEADERS",
		"Hx-Vals", "Hx-Headers",
		"data-hx-vals", "data-hx-headers",
		"DATA-HX-VALS", "DATA-HX-HEADERS",
	}
	for _, name := range trueNames {
		t.Run("true/"+name, func(t *testing.T) {
			if !isHTMXJSValSinkAttrName(name) {
				t.Errorf("isHTMXJSValSinkAttrName(%q) = false; want true", name)
			}
		})
	}
	falseNames := []string{
		"hx-get", "hx-post", "hx-trigger", "hx-target", "hx-swap",
		"hx-push-url", "onclick", "data-hx-get",
	}
	for _, name := range falseNames {
		t.Run("false/"+name, func(t *testing.T) {
			if isHTMXJSValSinkAttrName(name) {
				t.Errorf("isHTMXJSValSinkAttrName(%q) = true; want false", name)
			}
		})
	}
}

// TestIsHTMXTriggerAttrName verifies the recogniser for hx-trigger.
func TestIsHTMXTriggerAttrName(t *testing.T) {
	trueNames := []string{
		"hx-trigger", "HX-TRIGGER", "Hx-Trigger",
		"data-hx-trigger", "DATA-HX-TRIGGER",
	}
	for _, name := range trueNames {
		t.Run("true/"+name, func(t *testing.T) {
			if !isHTMXTriggerAttrName(name) {
				t.Errorf("isHTMXTriggerAttrName(%q) = false; want true", name)
			}
		})
	}
	falseNames := []string{
		"hx-get", "hx-post", "hx-vals", "hx-headers", "hx-target", "hx-swap",
		"onclick", "data-hx-get",
	}
	for _, name := range falseNames {
		t.Run("false/"+name, func(t *testing.T) {
			if isHTMXTriggerAttrName(name) {
				t.Errorf("isHTMXTriggerAttrName(%q) = true; want false", name)
			}
		})
	}
}

// =============================================================================
// #3221 gap (adversarial verify 2026-06-25): javascript: bypass +
// comma-in-filter mangle
// =============================================================================

// TestSanitiseHTMXJSValSinkValueNeutralisesJavascriptPrefix is the NEGATIVE-
// CONTROL regression test for the "javascript:" bypass (issue #3221 gap).
//
// htmx's maybeEval has TWO separate evaluation branches: one for "js:" and one
// for "javascript:". The prior sanitiseHTMXJSValSinkValue only checked the
// 3-char "js:" prefix. A value beginning with "javascript:" (first 3 chars
// are "jav", not "js:") bypassed the guard and was emitted verbatim — an XSS
// vector via Attrs["hx-vals"]="javascript:alert(document.cookie)".
//
// This test FAILS against pre-fix code and PASSES with the fix.
func TestSanitiseHTMXJSValSinkValueNeutralisesJavascriptPrefix(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"javascript: plain", "javascript:alert(document.cookie)", "{}"},
		{"JAVASCRIPT: uppercase", "JAVASCRIPT:alert(1)", "{}"},
		{"Javascript: mixed case", "Javascript:alert(1)", "{}"},
		{"leading space then javascript:", " javascript:alert(1)", "{}"},
		{"leading tab then javascript:", "\tjavascript:alert(1)", "{}"},
		{"leading newline then javascript:", "\njavascript:alert(1)", "{}"},
		// Positive controls — legitimate values must still pass through:
		{"plain JSON passthrough", `{"key": "val"}`, `{"key": "val"}`},
		{"empty object passthrough", "{}", "{}"},
		// "js:" still caught:
		{"js: still caught", "js:{fn()}", "{}"},
		// Partial match must NOT trigger:
		{"javascripts: no match", "javascripts:nope", "javascripts:nope"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sanitiseHTMXJSValSinkValue(tc.in)
			if got != tc.want {
				t.Errorf("sanitiseHTMXJSValSinkValue(%q) = %q; want %q (issue #3221 javascript: bypass regression)",
					tc.in, got, tc.want)
			}
		})
	}
}

// TestSanitiseHTMXTriggerValueBracketAwareCommaplit is the NEGATIVE-CONTROL
// regression test for the comma-inside-filter mangle (issue #3221 gap).
//
// The prior sanitiseHTMXTriggerValue split on "," BEFORE stripping brackets,
// so a comma inside a filter expression (e.g. click[fn('a,b')]) was split
// mid-bracket, leaving a mangled stray "]" in the output. This test FAILS
// against pre-fix code and PASSES with the bracket-aware split.
func TestSanitiseHTMXTriggerValueBracketAwareCommaplit(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "comma inside filter quotes not split",
			in:   "click[fn('a,b')]",
			want: "click",
		},
		{
			name: "comma inside filter + plain second event",
			in:   "click[fn('a,b')], keyup",
			want: "click, keyup",
		},
		{
			name: "comma inside filter no quotes",
			in:   "click[fn(a,b)]",
			want: "click",
		},
		{
			name: "two events each with comma-containing filter",
			in:   "click[fn(a,b)], keyup[fn(c,d)]",
			want: "click, keyup",
		},
		// Positive controls — ordinary comma splits still work:
		{
			name: "two plain events still split",
			in:   "click, keyup",
			want: "click, keyup",
		},
		{
			name: "multi-event with filter on second still splits",
			in:   "click, keyup[jsExpr()]",
			want: "click, keyup",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sanitiseHTMXTriggerValue(tc.in)
			if got != tc.want {
				t.Errorf("sanitiseHTMXTriggerValue(%q) = %q; want %q (issue #3221 comma-in-filter regression)",
					tc.in, got, tc.want)
			}
		})
	}
}

// TestSplitTriggerSpecsBracketAwareUnit unit-tests the bracket-aware split
// helper directly.
func TestSplitTriggerSpecsBracketAwareUnit(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{
			name: "no comma",
			in:   "click",
			want: []string{"click"},
		},
		{
			name: "two events",
			in:   "click, keyup",
			want: []string{"click", " keyup"},
		},
		{
			name: "comma inside bracket not split",
			in:   "click[fn('a,b')]",
			want: []string{"click[fn('a,b')]"},
		},
		{
			name: "comma inside bracket then outer comma",
			in:   "click[fn('a,b')], keyup",
			want: []string{"click[fn('a,b')]", " keyup"},
		},
		{
			name: "multiple outer commas",
			in:   "a, b, c",
			want: []string{"a", " b", " c"},
		},
		{
			name: "empty string",
			in:   "",
			want: []string{""},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := splitTriggerSpecsBracketAware(tc.in)
			if len(got) != len(tc.want) {
				t.Errorf("splitTriggerSpecsBracketAware(%q) = %v (len %d); want %v (len %d)",
					tc.in, got, len(got), tc.want, len(tc.want))
				return
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Errorf("splitTriggerSpecsBracketAware(%q)[%d] = %q; want %q",
						tc.in, i, got[i], tc.want[i])
				}
			}
		})
	}
}
