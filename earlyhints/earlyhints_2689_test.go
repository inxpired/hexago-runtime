package earlyhints_test

// Regression tests for issue #2689: linkHeader emits empty as= / type=
// tokens when the raw Hint.As or Hint.Type value consists only of
// characters stripped by hintStripParam (";", ",", CR, LF).  The raw
// value is non-empty so the guard (h.As != "") passes, but after
// sanitization it reduces to "", producing malformed "; as=" in the Link
// header (RFC 8288 §3 violation).  The fix checks the stripped value
// rather than the raw value before emitting the parameter.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/earlyhints"
)

// TestMiddleware_StripOnlyAsValueProducesNoAsToken asserts that when
// Hint.As is a string composed entirely of strippable characters (";")
// the emitted Link header does NOT contain an empty "as=" token.
// Before the fix, "; as=" was emitted, which is a malformed Link header
// per RFC 8288 §3 (#2689).
func TestMiddleware_StripOnlyAsValueProducesNoAsToken(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mw := earlyhints.Middleware(earlyhints.Hints{
		Static: []earlyhints.Hint{
			// As is all strippable chars — strips to "".
			{Href: "/app.css", As: ";;,"},
		},
	}, inner)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.ProtoMajor, req.ProtoMinor, req.Proto = 2, 0, "HTTP/2.0"
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, req)

	link := rec.Header().Get("Link")
	if strings.Contains(link, "as=") {
		t.Errorf("empty stripped As value leaked into Link header as `as=` token (#2689): %q", link)
	}
}

// TestMiddleware_StripOnlyTypeValueProducesNoTypeToken asserts that when
// Hint.Type is a string composed entirely of strippable characters (";")
// the emitted Link header does NOT contain an empty "type=" token (#2689).
func TestMiddleware_StripOnlyTypeValueProducesNoTypeToken(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mw := earlyhints.Middleware(earlyhints.Hints{
		Static: []earlyhints.Hint{
			{Href: "/app.css", As: "style", Type: ";;;"},
		},
	}, inner)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.ProtoMajor, req.ProtoMinor, req.Proto = 2, 0, "HTTP/2.0"
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, req)

	link := rec.Header().Get("Link")
	if strings.Contains(link, "type=") {
		t.Errorf("empty stripped Type value leaked into Link header as `type=` token (#2689): %q", link)
	}
}

// TestMiddleware_ValidAsAndTypePassThrough asserts that normal non-empty
// As and Type values still emit correctly after the fix — the guard must
// not accidentally suppress valid values.
func TestMiddleware_ValidAsAndTypePassThrough(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mw := earlyhints.Middleware(earlyhints.Hints{
		Static: []earlyhints.Hint{
			{Href: "/Inter.woff2", As: "font", Type: "font/woff2", CrossOrigin: true},
		},
	}, inner)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.ProtoMajor, req.ProtoMinor, req.Proto = 2, 0, "HTTP/2.0"
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, req)

	link := rec.Header().Get("Link")
	if !strings.Contains(link, "as=font") {
		t.Errorf("valid As='font' not emitted in Link header (#2689): %q", link)
	}
	if !strings.Contains(link, "type=font/woff2") {
		t.Errorf("valid Type='font/woff2' not emitted in Link header (#2689): %q", link)
	}
}

// TestMiddleware_SemicolonInjectionInAsDoesNotEmitEmptyToken asserts the
// specific example from the issue: As=";", which passes the old `!= ""`
// guard but strips to "", must not produce "; as=" in the Link header.
func TestMiddleware_SemicolonInjectionInAsDoesNotEmitEmptyToken(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mw := earlyhints.Middleware(earlyhints.Hints{
		Static: []earlyhints.Hint{{Href: "/x.css", As: ";"}},
	}, inner)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.ProtoMajor, req.ProtoMinor, req.Proto = 2, 0, "HTTP/2.0"
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, req)

	link := rec.Header().Get("Link")
	// Before fix: "; as=" appears verbatim.
	if strings.Contains(link, "as=") {
		t.Errorf("As=';' should not produce empty 'as=' token in Link header (#2689): %q", link)
	}
}
