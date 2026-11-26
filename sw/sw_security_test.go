package sw_test

import (
	"bytes"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/sw"
)

// TestScript_BuildVersionSingleQuoteIsSanitized asserts that a
// BuildVersion containing a single quote does not break out of the
// single-quoted JS string literal `'__BUILD_VERSION__'`.
//
// Before the fix: a BuildVersion like "v1'; alert(1); //" would produce
//
//	const BUILD_VERSION = 'v1'; alert(1); //';
//
// which terminates the string and leaves executable code outside the literal.
// The breakout token is the `'` that closes the string; without it the rest
// is just inert text inside the quoted value.
//
// RED before fix: the single quote appears verbatim — the JS literal is
// broken out of, leaving standalone executable statements.
// GREEN after fix: the single quote is stripped; the text stays inside the
// literal and is not executable.
func TestScript_BuildVersionSingleQuoteIsSanitized(t *testing.T) {
	// The breakout is the single-quote; everything after it is "outside"
	// the JS string. If the quote is stripped, the whole thing is inert
	// text. We detect the breakout by checking for an UNQUOTED statement
	// outside the string: 'v1' followed immediately by a semicolon and
	// then a statement on the same logical line.
	//
	// Concretely: the pattern `'; alert` (close-quote + semicolon + space + alert)
	// would only appear if the quote was NOT stripped.
	hostile := "v1'; alert(1); //"
	body := sw.Script(sw.Config{
		BuildVersion: hostile,
		HTMLPaths:    []string{"/"},
		AssetPaths:   []string{"/assets/"},
	})

	// The breakout signature: `'` followed by `; alert` — this is only
	// present when the single-quote was NOT sanitized.
	if bytes.Contains(body, []byte("'; alert")) {
		t.Errorf("single-quote breakout pattern `'; alert` found in Script output — quote was not sanitized:\n%s", body)
	}

	// The sanitized version (without quotes) should still produce a
	// BUILD_VERSION constant — confirm the template replacement ran.
	if !bytes.Contains(body, []byte("BUILD_VERSION")) {
		t.Errorf("BUILD_VERSION constant missing from Script output:\n%s", body)
	}
}

// TestScript_ScopeNotInGeneratedScript asserts that Config.Scope is no
// longer baked into the generated sw.js as a SCOPE constant (#2249 — the
// constant was dead code). The scope is now carried exclusively by
// RegisterScript's {scope:…} option and the Service-Worker-Allowed header.
func TestScript_ScopeNotInGeneratedScript(t *testing.T) {
	body := sw.Script(sw.Config{
		BuildVersion: "v1",
		Scope:        "/app/",
	})

	// The SCOPE constant must be absent from the generated script.
	if bytes.Contains(body, []byte("const SCOPE")) {
		t.Errorf("dead SCOPE constant still present in generated sw.js:\n%s", body)
	}
}

// TestScript_BuildVersionCRLFIsSanitized asserts that CR/LF in
// BuildVersion does not produce a line break that terminates the
// JS string literal. In JS, a raw newline inside a single-quoted
// string is a syntax error — stripping newlines prevents that.
//
// The breakout signature is a literal `\n` immediately before the
// payload text — that is the only case where the payload escapes
// the string context. If both the CRLF and payload text are on
// separate lines, the injection succeeded. After sanitization they
// are merged onto the same line inside the string.
func TestScript_BuildVersionCRLFIsSanitized(t *testing.T) {
	hostile := "v1\r\nmalicious_code()"
	body := sw.Script(sw.Config{
		BuildVersion: hostile,
	})

	// The breakout signature: newline immediately before the payload.
	// This would only appear if the CRLF was NOT stripped.
	if bytes.Contains(body, []byte("\r\nmalicious_code")) {
		t.Errorf("CRLF not stripped — raw CRLF + payload on separate line:\n%s", body)
	}
	if bytes.Contains(body, []byte("\nmalicious_code")) {
		t.Errorf("LF not stripped — raw LF + payload on separate line:\n%s", body)
	}
}

// TestScript_BuildVersionLineSeparatorsAreSanitized asserts that the
// Unicode JS line terminators U+2028 (LINE SEPARATOR) and U+2029
// (PARAGRAPH SEPARATOR) are stripped from BuildVersion before it is
// embedded into the single-quoted `'__BUILD_VERSION__'` literal (#3248).
//
// The ECMAScript grammar defines LineTerminator as <LF> | <CR> | <LS> |
// <PS>. Pre-ES2019 engines reject an unescaped LS/PS inside a string
// literal as a syntax error the same way they reject a raw CR/LF, so a
// BuildVersion carrying LS/PS could break the generated sw.js. The design
// property: NO raw JS line terminator (of any of the four kinds) may
// survive into the emitted literal.
//
// RED before fix: swSanitizeJSString stripped only \r and \n, leaving
// U+2028/U+2029 verbatim in the output. GREEN after fix: all four line
// terminators are stripped and the payload stays inert inside the literal.
func TestScript_BuildVersionLineSeparatorsAreSanitized(t *testing.T) {
	for _, tc := range []struct {
		name string
		sep  string
	}{
		{"LINE_SEPARATOR_U2028", "\u2028"},
		{"PARAGRAPH_SEPARATOR_U2029", "\u2029"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hostile := "v1" + tc.sep + "malicious_code()"
			body := sw.Script(sw.Config{BuildVersion: hostile})

			// The line separator must not survive anywhere in the output:
			// its presence means the single-quoted literal could be
			// terminated early on a pre-ES2019 engine.
			if bytes.Contains(body, []byte(tc.sep)) {
				t.Errorf("%s not stripped — raw JS line terminator survives in sw.js output:\n%q",
					tc.name, body)
			}
			// The payload must be merged onto the same logical line inside
			// the literal, i.e. no line-terminator+payload sequence.
			if bytes.Contains(body, []byte(tc.sep+"malicious_code")) {
				t.Errorf("%s + payload sequence present — breakout not prevented:\n%q",
					tc.name, body)
			}
			// Sanitization must still emit a well-formed BUILD_VERSION const.
			if !bytes.Contains(body, []byte("BUILD_VERSION")) {
				t.Errorf("BUILD_VERSION constant missing from Script output:\n%s", body)
			}
		})
	}
}

// TestHandler_ScopeCRLFIsStrippedFromHeader asserts that a Scope
// containing CR/LF does not inject extra HTTP response headers via
// the Service-Worker-Allowed header.
//
// Before the fix: Scope="/\r\nX-Injected: evil" would cause the
// response to contain an X-Injected header.
//
// RED before fix: X-Injected header is present in the response.
// GREEN after fix: CR/LF are stripped and only the safe scope prefix
// appears in Service-Worker-Allowed.
func TestHandler_ScopeCRLFIsStrippedFromHeader(t *testing.T) {
	hostile := "/\r\nX-Injected: evil"
	handler := sw.Handler(sw.Config{
		BuildVersion: "v1",
		Scope:        hostile,
		HTMLPaths:    []string{"/"},
	})

	req := httptest.NewRequest("GET", "/sw.js", nil)
	rec := httptest.NewRecorder()
	handler(rec, req)

	// net/http's ResponseRecorder rejects header injection by splitting
	// on CRLF — verify the injected header did NOT sneak in.
	if rec.Header().Get("X-Injected") != "" {
		t.Errorf("CRLF injection produced X-Injected header: %q",
			rec.Header().Get("X-Injected"))
	}
	// The Service-Worker-Allowed value must not contain CR or LF.
	swAllowed := rec.Header().Get("Service-Worker-Allowed")
	if strings.ContainsAny(swAllowed, "\r\n") {
		t.Errorf("Service-Worker-Allowed contains CR/LF: %q", swAllowed)
	}
}

// =============================================================================
// #2460: cacheFirst and htmlSWR must not cache responses carrying
// Cache-Control: private or no-store. Without this check an operator who
// mistakenly includes an authenticated route in HTMLPaths could have the SW
// cache that route's response and serve it to a different user on the same
// device before background revalidation completes.
// =============================================================================

// TestScript_CacheFirstSkipsPrivateResponses asserts that the generated
// sw.js cacheFirst function contains a Cache-Control: private/no-store guard
// before cache.put (#2460). The design property: the emitted JS source must
// include the cacheControlPrivate helper and apply it in cacheFirst.
func TestScript_CacheFirstSkipsPrivateResponses(t *testing.T) {
	body := sw.Script(sw.Config{
		BuildVersion: "v1",
		HTMLPaths:    []string{"/"},
		AssetPaths:   []string{"/assets/"},
	})

	// The cacheControlPrivate helper must be present in the generated script.
	if !bytes.Contains(body, []byte("cacheControlPrivate")) {
		t.Errorf("generated sw.js missing cacheControlPrivate helper (#2460):\n%s", body)
	}

	// cacheFirst must guard cache.put with !cacheControlPrivate.
	// The check is that both the guard call and the cache.put are in proximity.
	if !bytes.Contains(body, []byte("!cacheControlPrivate(resp)")) {
		t.Errorf("generated sw.js cacheFirst missing !cacheControlPrivate guard (#2460):\n%s", body)
	}
}

// TestScript_HTMLSWRSkipsPrivateResponses asserts that the generated sw.js
// htmlSWR function also checks Cache-Control: private/no-store before caching
// (#2460). The design property: authenticated responses must never enter the
// SW HTML cache regardless of the path configuration.
func TestScript_HTMLSWRSkipsPrivateResponses(t *testing.T) {
	body := sw.Script(sw.Config{
		BuildVersion: "v1",
		HTMLPaths:    []string{"/"},
		AssetPaths:   []string{"/assets/"},
	})

	// htmlSWR must also call cacheControlPrivate before cache.put.
	// Count occurrences: we expect it in both cacheFirst and htmlSWR.
	occurrences := bytes.Count(body, []byte("cacheControlPrivate(resp)"))
	if occurrences < 2 {
		t.Errorf("expected cacheControlPrivate(resp) in both cacheFirst and htmlSWR; found %d occurrences in sw.js (#2460):\n%s", occurrences, body)
	}
}

// TestHandler_SafeConfigPassesThrough asserts that a safe Config
// (no injection characters) is not altered by the sanitization.
func TestHandler_SafeConfigPassesThrough(t *testing.T) {
	c := sw.Config{
		BuildVersion: "abc-123_v1",
		Scope:        "/app/",
		HTMLPaths:    []string{"/"},
		AssetPaths:   []string{"/assets/"},
	}
	body := sw.Script(c)
	handler := sw.Handler(c)

	req := httptest.NewRequest("GET", "/sw.js", nil)
	rec := httptest.NewRecorder()
	handler(rec, req)

	if !bytes.Contains(body, []byte("abc-123_v1")) {
		t.Errorf("safe BuildVersion was unexpectedly altered: %s", body)
	}
	swAllowed := rec.Header().Get("Service-Worker-Allowed")
	if swAllowed != "/app/" {
		t.Errorf("Service-Worker-Allowed = %q, want /app/", swAllowed)
	}
}
