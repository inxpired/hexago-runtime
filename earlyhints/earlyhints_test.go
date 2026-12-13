package earlyhints_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/earlyhints"
)

// Regression tests: Hint.CrossOrigin bool cannot
// represent crossorigin=use-credentials, silently emitting the wrong
// CORS mode for authenticated preloads. The fix adds the typed
// Hint.CrossOriginMode axis (unset / anonymous / use-credentials) that
// takes precedence over the legacy bool when non-empty.
//
// Design properties pinned here:
//  1. CrossOriginUseCredentials emits `crossorigin=use-credentials` —
//     the mode the bool could never express.
//  2. CrossOriginAnonymous emits the bare `crossorigin` form (per the
//     HTML spec, bare crossorigin IS the Anonymous state).
//  3. The zero value defers to the legacy bool — existing callers keep
//     byte-identical output (backward compat, both bool states).
//  4. A non-empty mode is authoritative over the bool (precedence), and
//     the parameter is emitted exactly once (no doubling when both are
//     set) — pinned via full-string equality.
//  5. use-credentials matches ASCII case-insensitively, mirroring how
//     browsers parse enumerated attributes.
//  6. Unknown/invalid mode values collapse to bare `crossorigin`
//     (HTML invalid-value-default-is-Anonymous) and are NEVER echoed
//     into the header — the new axis adds no injection surface.

// linkValuesFor renders a single static hint through the middleware
// on an HTTP/2 request and returns the resulting Link header values.
func linkValuesFor(t *testing.T, h earlyhints.Hint) []string {
	t.Helper()
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mw := earlyhints.Middleware(earlyhints.Hints{
		Static: []earlyhints.Hint{h},
	}, inner)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.ProtoMajor, req.ProtoMinor, req.Proto = 2, 0, "HTTP/2.0"
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, req)
	return rec.Header().Values("Link")
}

func TestCrossOriginMode_LinkEmission(t *testing.T) {
	cases := []struct {
		name string
		hint earlyhints.Hint
		want string // full Link header value — exact equality catches doubling
	}{
		{
			// Property 1: the capability the bool could not express.
			// An authenticated CDN font preload must send credentials or
			// the CDN answers 401/403 and the preload silently fails.
			name: "use-credentials emits crossorigin=use-credentials",
			hint: earlyhints.Hint{
				Href: "/cdn/font.woff2", As: "font", Type: "font/woff2",
				CrossOriginMode: earlyhints.CrossOriginUseCredentials,
			},
			want: "</cdn/font.woff2>; rel=preload; as=font; type=font/woff2; crossorigin=use-credentials",
		},
		{
			// Property 2: anonymous is the bare form — emitting
			// crossorigin=anonymous would be spec-legal but gratuitously
			// different from every existing caller and from
			// serveassets.FontPreload; the bare form is canonical here.
			name: "anonymous emits bare crossorigin",
			hint: earlyhints.Hint{
				Href: "/cdn/font.woff2", As: "font",
				CrossOriginMode: earlyhints.CrossOriginAnonymous,
			},
			want: "</cdn/font.woff2>; rel=preload; as=font; crossorigin",
		},
		{
			// Property 3a: legacy bool=true output is byte-identical to
			// the old behavior.
			name: "unset mode defers to legacy bool true",
			hint: earlyhints.Hint{
				Href: "/fonts/Inter.woff2", As: "font", CrossOrigin: true,
			},
			want: "</fonts/Inter.woff2>; rel=preload; as=font; crossorigin",
		},
		{
			// Property 3b: legacy bool=false + zero-value mode emits no
			// crossorigin parameter at all.
			name: "unset mode and bool false emit no crossorigin",
			hint: earlyhints.Hint{Href: "/app.css", As: "style"},
			want: "</app.css>; rel=preload; as=style",
		},
		{
			// Property 4a: a non-empty mode is authoritative — bool false
			// does not suppress use-credentials.
			name: "mode wins over bool false",
			hint: earlyhints.Hint{
				Href: "/cdn/app.js", As: "script", CrossOrigin: false,
				CrossOriginMode: earlyhints.CrossOriginUseCredentials,
			},
			want: "</cdn/app.js>; rel=preload; as=script; crossorigin=use-credentials",
		},
		{
			// Property 4b: both set to the anonymous meaning emits the
			// parameter exactly once (exact equality would catch
			// "; crossorigin; crossorigin").
			name: "mode anonymous plus bool true emits crossorigin once",
			hint: earlyhints.Hint{
				Href: "/cdn/font.woff2", As: "font", CrossOrigin: true,
				CrossOriginMode: earlyhints.CrossOriginAnonymous,
			},
			want: "</cdn/font.woff2>; rel=preload; as=font; crossorigin",
		},
		{
			// Property 5: browsers parse enumerated attributes ASCII
			// case-insensitively; the Go side mirrors that so a literal
			// "USE-CREDENTIALS" does not silently downgrade to anonymous.
			name: "use-credentials matches case-insensitively",
			hint: earlyhints.Hint{
				Href: "/cdn/font.woff2", As: "font",
				CrossOriginMode: earlyhints.CrossOriginMode("USE-Credentials"),
			},
			want: "</cdn/font.woff2>; rel=preload; as=font; crossorigin=use-credentials",
		},
		{
			// Property 6a: an unknown mode value collapses to the bare
			// Anonymous form — the HTML invalid-value default — instead
			// of being echoed into the header.
			name: "unknown mode collapses to bare crossorigin",
			hint: earlyhints.Hint{
				Href: "/cdn/font.woff2", As: "font",
				CrossOriginMode: earlyhints.CrossOriginMode("use-creds"),
			},
			want: "</cdn/font.woff2>; rel=preload; as=font; crossorigin",
		},
		{
			// Property 6b: a hostile mode value (param/header injection
			// attempt) never reaches the header — the emitted tokens are
			// fixed literals, so no strip helper is even needed.
			name: "hostile mode value is never echoed",
			hint: earlyhints.Hint{
				Href: "/cdn/font.woff2", As: "font",
				CrossOriginMode: earlyhints.CrossOriginMode("evil; rel=stylesheet\r\nX-Injected: 1"),
			},
			want: "</cdn/font.woff2>; rel=preload; as=font; crossorigin",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			links := linkValuesFor(t, tc.hint)
			if len(links) != 1 {
				t.Fatalf("expected 1 Link header, got %d: %v", len(links), links)
			}
			if links[0] != tc.want {
				t.Errorf("Link = %q, want %q", links[0], tc.want)
			}
			if strings.Contains(links[0], "\r") || strings.Contains(links[0], "\n") {
				t.Errorf("Link header contains CR/LF: %q", links[0])
			}
		})
	}
}

// Regression tests: the middleware gated only on
// ProtoMajor >= 2, so POSTs, htmx fragment XHRs and asset fetches all got a
// 103 and a preload Link header.

func TestMiddleware_OnlyDocumentNavigationsGetHints(t *testing.T) {
	cases := []struct {
		name   string
		method string
		hdr    map[string]string
		want   bool
	}{
		{"GET no Accept", http.MethodGet, nil, true},
		{"GET browser navigation", http.MethodGet, map[string]string{"Accept": "text/html,application/xhtml+xml,*/*;q=0.8"}, true},
		{"HEAD document", http.MethodHead, map[string]string{"Accept": "text/html"}, true},
		{"POST", http.MethodPost, map[string]string{"Accept": "text/html"}, false},
		{"PUT", http.MethodPut, nil, false},
		{"GET htmx fragment", http.MethodGet, map[string]string{"HX-Request": "true", "Accept": "text/html"}, false},
		{"GET htmx fragment mixed case", http.MethodGet, map[string]string{"HX-Request": "TRUE"}, false},
		{"GET stylesheet fetch", http.MethodGet, map[string]string{"Accept": "text/css,*/*;q=0.1"}, false},
		{"GET image fetch", http.MethodGet, map[string]string{"Accept": "image/avif,image/webp,*/*"}, false},
		{"GET json XHR", http.MethodGet, map[string]string{"Accept": "application/json"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
			mw := earlyhints.Middleware(earlyhints.Hints{
				Static: []earlyhints.Hint{{Href: "/app.css", As: "style"}},
			}, inner)
			req := httptest.NewRequest(tc.method, "/", nil)
			req.ProtoMajor, req.ProtoMinor, req.Proto = 2, 0, "HTTP/2.0"
			for k, v := range tc.hdr {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			mw.ServeHTTP(rec, req)
			gotLink := rec.Header().Get("Link") != ""
			if gotLink != tc.want {
				t.Errorf("Link present = %v, want %v (Link=%q)", gotLink, tc.want, rec.Header().Get("Link"))
			}
		})
	}
}

// Regression tests: linkHeader emits empty as= / type=
// tokens when the raw Hint.As or Hint.Type value consists only of
// characters stripped by hintStripParam (";", ",", CR, LF).  The raw
// value is non-empty so the guard (h.As != "") passes, but after
// sanitization it reduces to "", producing malformed "; as=" in the Link
// header (RFC 8288 §3 violation).  The fix checks the stripped value
// rather than the raw value before emitting the parameter.

// TestMiddleware_StripOnlyAsValueProducesNoAsToken asserts that when
// Hint.As is a string composed entirely of strippable characters (";")
// the emitted Link header does NOT contain an empty "as=" token.
// Before the fix, "; as=" was emitted, which is a malformed Link header
// per RFC 8288 §3.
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
// the emitted Link header does NOT contain an empty "type=" token.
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

func TestMiddleware_HTTP1NoOps(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mw := earlyhints.Middleware(earlyhints.Hints{
		Static: []earlyhints.Hint{{Href: "/x.css", As: "style"}},
	}, inner)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.ProtoMajor, req.ProtoMinor, req.Proto = 1, 1, "HTTP/1.1"
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d want 200", rec.Code)
	}
	if got := rec.Header().Get("Link"); got != "" {
		t.Errorf("HTTP/1.1 path leaked Link header: %q", got)
	}
}

func TestMiddleware_HTTP2SetsLinkHeader(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mw := earlyhints.Middleware(earlyhints.Hints{
		Static: []earlyhints.Hint{
			{Href: "/assets/css/public.css", As: "style"},
			{Href: "/assets/fonts/Inter.woff2", As: "font", Type: "font/woff2", CrossOrigin: true},
		},
	}, inner)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.ProtoMajor, req.ProtoMinor, req.Proto = 2, 0, "HTTP/2.0"
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, req)

	links := rec.Header().Values("Link")
	if len(links) != 2 {
		t.Fatalf("expected 2 Link headers, got %d: %v", len(links), links)
	}
	if !strings.Contains(links[0], `</assets/css/public.css>; rel=preload; as=style`) {
		t.Errorf("style hint malformed: %q", links[0])
	}
	if !strings.Contains(links[1], `</assets/fonts/Inter.woff2>; rel=preload; as=font; type=font/woff2; crossorigin`) {
		t.Errorf("font hint malformed: %q", links[1])
	}
}

func TestMiddleware_NoHintsDelegatesImmediately(t *testing.T) {
	called := false
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	})
	mw := earlyhints.Middleware(earlyhints.Hints{}, inner)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.ProtoMajor, req.ProtoMinor, req.Proto = 2, 0, "HTTP/2.0"
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, req)

	if !called {
		t.Error("inner handler not called")
	}
	if got := rec.Header().Get("Link"); got != "" {
		t.Errorf("empty Hints emitted Link header: %q", got)
	}
}

func TestMiddleware_PerRouteLongestPrefixWins(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mw := earlyhints.Middleware(earlyhints.Hints{
		PerRoute: map[string][]earlyhints.Hint{
			"/":           {{Href: "/root.css", As: "style"}},
			"/work/":      {{Href: "/work-list.css", As: "style"}},
			"/work/case1": {{Href: "/work-case1.css", As: "style"}},
		},
	}, inner)

	cases := []struct {
		path string
		want string
	}{
		{"/about", "/root.css"},
		{"/work/foo", "/work-list.css"},
		{"/work/case1", "/work-case1.css"},
	}
	for _, c := range cases {
		req := httptest.NewRequest(http.MethodGet, c.path, nil)
		req.ProtoMajor, req.ProtoMinor, req.Proto = 2, 0, "HTTP/2.0"
		rec := httptest.NewRecorder()
		mw.ServeHTTP(rec, req)
		links := rec.Header().Values("Link")
		if len(links) != 1 || !strings.Contains(links[0], c.want) {
			t.Errorf("path %s: links = %v, want match for %s", c.path, links, c.want)
		}
	}
}

func TestMiddleware_EmptyKeyIsDefault(t *testing.T) {
	// In serveassets.CacheControl, the empty-string key is the catch-all.
	// Mirror that semantic here: an empty PerRoute key only fires when no
	// other key matches.
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mw := earlyhints.Middleware(earlyhints.Hints{
		PerRoute: map[string][]earlyhints.Hint{
			"":      {{Href: "/default.css", As: "style"}},
			"/work": {{Href: "/work.css", As: "style"}},
		},
	}, inner)

	t.Run("matched-route skips default", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/work", nil)
		req.ProtoMajor, req.ProtoMinor, req.Proto = 2, 0, "HTTP/2.0"
		rec := httptest.NewRecorder()
		mw.ServeHTTP(rec, req)
		if got := rec.Header().Get("Link"); !strings.Contains(got, "/work.css") {
			t.Errorf("expected /work.css, got %q", got)
		}
		if got := rec.Header().Get("Link"); strings.Contains(got, "/default.css") {
			t.Errorf("default fired alongside route match: %q", got)
		}
	})

	t.Run("unmatched-route hits default", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/contact", nil)
		req.ProtoMajor, req.ProtoMinor, req.Proto = 2, 0, "HTTP/2.0"
		rec := httptest.NewRecorder()
		mw.ServeHTTP(rec, req)
		if got := rec.Header().Get("Link"); !strings.Contains(got, "/default.css") {
			t.Errorf("expected default /default.css, got %q", got)
		}
	})
}

// countingWriter records every WriteHeader call so a test can assert how
// many times (and with which code) the middleware fires the status line.
// httptest.ResponseRecorder collapses to the first WriteHeader call and so
// cannot observe a would-be double-103 — this writer can.
type countingWriter struct {
	header http.Header
	codes  []int
}

func (c *countingWriter) Header() http.Header {
	if c.header == nil {
		c.header = make(http.Header)
	}
	return c.header
}
func (c *countingWriter) WriteHeader(code int)        { c.codes = append(c.codes, code) }
func (c *countingWriter) Write(b []byte) (int, error) { return len(b), nil }

// TestMiddleware_Sends103AtMostOnce pins the design property behind the
// "103 at most once" godoc: the middleware accumulates every
// applicable hint (Static + the matching PerRoute entry) and fires a SINGLE
// WriteHeader(103), never once per hint — even when three Link headers
// combine. The single-fire is a correctness/efficiency choice, NOT a panic
// guard: net/http does not panic on a repeated WriteHeader(103) (1xx codes
// never set the response wroteHeader flag, so a redundant call re-sends the
// 103 rather than crashing). This test asserts the real behavioral
// guarantee — exactly one 103 emitted — independent of that (now corrected)
// rationale, so it stays valid regardless of net/http's 1xx handling.
func TestMiddleware_Sends103AtMostOnce(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mw := earlyhints.Middleware(earlyhints.Hints{
		Static: []earlyhints.Hint{
			{Href: "/a.css", As: "style"},
			{Href: "/b.css", As: "style"},
		},
		PerRoute: map[string][]earlyhints.Hint{
			"/work": {{Href: "/work.css", As: "style"}},
		},
	}, inner)

	req := httptest.NewRequest(http.MethodGet, "/work", nil)
	req.ProtoMajor, req.ProtoMinor, req.Proto = 2, 0, "HTTP/2.0"
	cw := &countingWriter{}
	mw.ServeHTTP(cw, req)

	var early int
	for _, c := range cw.codes {
		if c == http.StatusEarlyHints {
			early++
		}
	}
	if early != 1 {
		t.Errorf("WriteHeader(103) fired %d times, want exactly 1 (codes=%v)", early, cw.codes)
	}
	// All three hints (2 static + 1 per-route) accumulate under the single 103.
	if got := len(cw.Header().Values("Link")); got != 3 {
		t.Errorf("Link headers = %d, want 3 accumulated under one 103", got)
	}
}

func TestMiddleware_StaticAndPerRouteCombine(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mw := earlyhints.Middleware(earlyhints.Hints{
		Static: []earlyhints.Hint{{Href: "/everywhere.css", As: "style"}},
		PerRoute: map[string][]earlyhints.Hint{
			"/work": {{Href: "/work.css", As: "style"}},
		},
	}, inner)

	req := httptest.NewRequest(http.MethodGet, "/work", nil)
	req.ProtoMajor, req.ProtoMinor, req.Proto = 2, 0, "HTTP/2.0"
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, req)

	links := rec.Header().Values("Link")
	if len(links) != 2 {
		t.Fatalf("expected 2 Link headers (static + per-route), got %d: %v", len(links), links)
	}
}

// TestMiddleware_EmptyHrefHintProducesNoHeaderAndNo103 is the regression
// test: Middleware called w.Header().Add("Link", linkHeader(hint))
// unconditionally; linkHeader returns "" for Hint{Href:""} but the caller
// never checked the return value. This produced a malformed "Link: " header
// and a spurious 103 WriteHeader call for any Hint with an empty Href.
// The fix: skip empty linkHeader results in the loop; skip w.WriteHeader(103)
// if no valid Link headers were added.
func TestMiddleware_EmptyHrefHintProducesNoHeaderAndNo103(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mw := earlyhints.Middleware(earlyhints.Hints{
		Static: []earlyhints.Hint{
			{Href: "", As: "style"}, // empty Href — must be skipped
			{Href: "", As: "font"},  // empty Href — must be skipped
		},
	}, inner)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.ProtoMajor, req.ProtoMinor, req.Proto = 2, 0, "HTTP/2.0"
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, req)

	// No Link header must be present — not even an empty-value one.
	if links := rec.Header().Values("Link"); len(links) != 0 {
		t.Errorf("empty-Href hints produced Link headers: %v", links)
	}
	// No spurious 103: recorder locks on the first WriteHeader call;
	// if a spurious 103 fired it would show Code=103, not 200.
	if rec.Code == http.StatusEarlyHints {
		t.Errorf("spurious 103 fired for all-empty-Href hints; Code = %d", rec.Code)
	}
}

// TestMiddleware_MixedHintsOnlyValidOnesEmitted checks that when a slice
// contains both empty-Href and non-empty-Href hints, only the valid hints
// produce Link headers.
func TestMiddleware_MixedHintsOnlyValidOnesEmitted(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mw := earlyhints.Middleware(earlyhints.Hints{
		Static: []earlyhints.Hint{
			{Href: "", As: "style"},         // must be skipped
			{Href: "/app.css", As: "style"}, // must emit
			{Href: "", As: "font"},          // must be skipped
		},
	}, inner)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.ProtoMajor, req.ProtoMinor, req.Proto = 2, 0, "HTTP/2.0"
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, req)

	links := rec.Header().Values("Link")
	if len(links) != 1 {
		t.Fatalf("expected 1 Link header (only the valid hint), got %d: %v", len(links), links)
	}
	if !strings.Contains(links[0], "/app.css") {
		t.Errorf("Link header does not reference /app.css: %q", links[0])
	}
	// Confirm no empty-value Link header sneaked in.
	for _, l := range links {
		if l == "" {
			t.Errorf("empty Link header value present")
		}
	}
}

func TestMiddleware_InnerHandlerStillRuns(t *testing.T) {
	// httptest.ResponseRecorder does not special-case 1xx informational
	// responses — it locks in whatever WriteHeader sees first. So when the
	// middleware sends 103 and the inner handler later sends 200, the
	// recorder reports 103. In production, real net/http handles the
	// 1xx-then-final dance correctly and the wire shows 103 then 200. Here
	// we verify the inner handler ran by checking the body was written.
	const body = "rendered"
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(body))
	})
	mw := earlyhints.Middleware(earlyhints.Hints{
		Static: []earlyhints.Hint{{Href: "/x.css", As: "style"}},
	}, inner)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.ProtoMajor, req.ProtoMinor, req.Proto = 2, 0, "HTTP/2.0"
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, req)

	if rec.Body.String() != body {
		t.Errorf("body = %q want %q (inner handler did not run)", rec.Body.String(), body)
	}
}

// =============================================================================
// linkHeader must strip CR and LF from Href, As, and Type fields to
// prevent header injection into the 103 Early Hints response. A caller-
// supplied Href containing \r\n can inject arbitrary HTTP headers between the
// Link: line and the next header, violating RFC 7230 §3.5.
// =============================================================================

// TestLinkHeaderStripsCRLFFromHref asserts that \r and \n in Href, As, or
// Type do not survive into the emitted Link header value. The security
// property is that no CR or LF characters reach the header value — their
// absence makes header injection impossible (a CR/LF in a header value is the
// injection vector; stripping them defuses it, even if surrounding text remains).
func TestLinkHeaderStripsCRLFFromHref(t *testing.T) {
	// Each case injects CR/LF into one of the three fields. The assertion is
	// that the emitted Link header value contains no raw CR or LF byte.
	cases := []struct {
		name  string
		hints earlyhints.Hints
	}{
		{
			name: "CR in Href",
			hints: earlyhints.Hints{
				Static: []earlyhints.Hint{{Href: "/x.css\r\nX-Injected: evil", As: "style"}},
			},
		},
		{
			name: "LF in Href",
			hints: earlyhints.Hints{
				Static: []earlyhints.Hint{{Href: "/x.css\nX-Injected: evil", As: "style"}},
			},
		},
		{
			name: "CRLF in As",
			hints: earlyhints.Hints{
				Static: []earlyhints.Hint{{Href: "/x.css", As: "style\r\nX-Injected: evil"}},
			},
		},
		{
			name: "CRLF in Type",
			hints: earlyhints.Hints{
				Static: []earlyhints.Hint{{Href: "/x.css", As: "style", Type: "text/css\r\nX-Injected: evil"}},
			},
		},
	}

	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mw := earlyhints.Middleware(tc.hints, inner)
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.ProtoMajor, req.ProtoMinor, req.Proto = 2, 0, "HTTP/2.0"
			rec := httptest.NewRecorder()
			mw.ServeHTTP(rec, req)

			for _, link := range rec.Header().Values("Link") {
				// The core security assertion: no raw CR or LF in the header
				// value. Their presence would enable header injection.
				if strings.ContainsAny(link, "\r\n") {
					t.Errorf("%s: Link header value contains raw CR/LF: %q", tc.name, link)
				}
			}
		})
	}
}

// =============================================================================
// linkHeader must strip '>' and '<' from Href (bracket injection) and
// ';' and ',' from As/Type (parameter injection). hintStripNewlines stripped
// only CR/LF; the bracket/param delimiters are a residual gap.
// =============================================================================

// TestLinkHeaderStripsGtFromHref asserts that '>' in Href is stripped so it
// cannot close the '<'…'>' URI-Reference bracket early and inject extra
// link-value parameters (e.g. "/app.css> as=script; nonce=x").
func TestLinkHeaderStripsGtFromHref(t *testing.T) {
	cases := []struct {
		name  string
		hints earlyhints.Hints
	}{
		{
			name: "GT in Href closes bracket early",
			hints: earlyhints.Hints{
				Static: []earlyhints.Hint{{Href: "/app.css> as=script; nonce=x", As: "style"}},
			},
		},
		{
			name: "LT in Href",
			hints: earlyhints.Hints{
				Static: []earlyhints.Hint{{Href: "/app.<css", As: "style"}},
			},
		},
	}

	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mw := earlyhints.Middleware(tc.hints, inner)
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.ProtoMajor, req.ProtoMinor, req.Proto = 2, 0, "HTTP/2.0"
			rec := httptest.NewRecorder()
			mw.ServeHTTP(rec, req)

			for _, link := range rec.Header().Values("Link") {
				if strings.ContainsAny(link, "<>") {
					// Only '<' and '>' used as structural brackets in the
					// fixed outer <Href> wrapper are acceptable; those are
					// the leading '<' and the '>; rel=preload' sequence.
					// A '>' or '<' INSIDE the Href segment itself is not.
					// To test this: the Href segment is between '<' and '>';
					// strip the outer bracket pair and check the remainder.
					inner := link
					if idx := strings.Index(inner, ">"); idx >= 0 {
						hrefPart := inner[1:idx] // between the outer < and >
						if strings.ContainsAny(hrefPart, "<>") {
							t.Errorf("%s: '>' or '<' survives inside Href in Link header: %q", tc.name, link)
						}
					}
				}
			}
		})
	}
}

// TestLinkHeaderStripsSemicolonFromAs asserts that ';' in As is stripped so
// it cannot inject extra link-value parameters (e.g. "style; as=script").
func TestLinkHeaderStripsSemicolonFromAs(t *testing.T) {
	cases := []struct {
		name  string
		hints earlyhints.Hints
	}{
		{
			name: "semicolon in As injects extra param",
			hints: earlyhints.Hints{
				Static: []earlyhints.Hint{{Href: "/x.css", As: "style; as=script"}},
			},
		},
		{
			name: "comma in As splits link-value",
			hints: earlyhints.Hints{
				Static: []earlyhints.Hint{{Href: "/x.css", As: "style, </evil.js>; rel=preload"}},
			},
		},
		{
			name: "semicolon in Type injects nonce",
			hints: earlyhints.Hints{
				Static: []earlyhints.Hint{{Href: "/x.css", As: "style", Type: "text/css; nonce=injected"}},
			},
		},
	}

	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mw := earlyhints.Middleware(tc.hints, inner)
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.ProtoMajor, req.ProtoMinor, req.Proto = 2, 0, "HTTP/2.0"
			rec := httptest.NewRecorder()
			mw.ServeHTTP(rec, req)

			for _, link := range rec.Header().Values("Link") {
				// Extract the As value: the text between "; as=" and the
				// next "; " structural delimiter (or end of string).
				if _, asRest, ok := strings.Cut(link, "; as="); ok {
					// The as value ends at the next "; " structural separator.
					asVal, _, _ := strings.Cut(asRest, "; ")
					// The as value itself must not contain ';' or ','.
					if strings.ContainsAny(asVal, ";,") {
						t.Errorf("%s: ';' or ',' survives in As value in Link header: %q (asVal=%q)", tc.name, link, asVal)
					}
				}
				// Extract the Type value: text after "; type=" to next "; " or end.
				if _, typeRest, ok := strings.Cut(link, "; type="); ok {
					typeVal, _, _ := strings.Cut(typeRest, "; ")
					if strings.ContainsAny(typeVal, ";,") {
						t.Errorf("%s: ';' or ',' survives in Type value in Link header: %q (typeVal=%q)", tc.name, link, typeVal)
					}
				}
			}
		})
	}
}

// =============================================================================
// linkHeader must strip ASCII whitespace so a Hint.Href stays a
// valid RFC 3986 URI-Reference (space would terminate the URI early and the
// preload is silently dropped) and a Hint.As / Hint.Type stays a single RFC
// 7230 tchar token (space would make parsers truncate the value at the first
// space). hintStripHref/hintStripParam previously stripped structural
// delimiters but not whitespace.
// =============================================================================

// hrefSegment returns the URI-Reference text between the outer '<' and the
// first '>' of a Link header value (i.e. the bytes the browser treats as the
// preload target). It is the region that must remain a valid RFC 3986
// URI-Reference — no raw whitespace.
func hrefSegment(link string) string {
	if len(link) == 0 || link[0] != '<' {
		return link
	}
	if idx := strings.Index(link, ">"); idx >= 1 {
		return link[1:idx]
	}
	return link
}

// TestLinkHeaderStripsWhitespaceFromHref pins the design property:
// no ASCII whitespace survives inside the URI-Reference segment of the emitted
// Link header. A space there is invalid per RFC 3986 §3.3 and terminates the
// URI in parsing browsers, silently dropping the preload. The assertion pins
// the invariant ("no whitespace in the URI segment"), not the exact stripped
// output.
func TestLinkHeaderStripsWhitespaceFromHref(t *testing.T) {
	cases := []struct {
		name string
		href string
	}{
		{"space in href", "/fonts/inter variable.woff2"},
		{"tab in href", "/fonts/inter\tvariable.woff2"},
		{"trailing space in href", "/x.css "},
		{"vertical tab and form feed", "/x\v\f.css"},
	}

	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mw := earlyhints.Middleware(earlyhints.Hints{
				Static: []earlyhints.Hint{{Href: tc.href, As: "font", CrossOrigin: true}},
			}, inner)
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.ProtoMajor, req.ProtoMinor, req.Proto = 2, 0, "HTTP/2.0"
			rec := httptest.NewRecorder()
			mw.ServeHTTP(rec, req)

			links := rec.Header().Values("Link")
			if len(links) != 1 {
				t.Fatalf("expected 1 Link header, got %d: %v", len(links), links)
			}
			seg := hrefSegment(links[0])
			if strings.ContainsAny(seg, " \t\v\f") {
				t.Errorf("%s: URI-Reference segment retains raw whitespace: %q (full: %q)", tc.name, seg, links[0])
			}
		})
	}
}

// TestLinkHeaderStripsWhitespaceFromParams pins the design property:
// no ASCII whitespace survives inside the as= or type= parameter value. A
// space makes the value not a valid RFC 7230 tchar token, so parsers truncate
// it at the first space — silently dropping the rest of the As/Type value. The
// assertion pins the invariant ("no whitespace in the param token"), not the
// exact stripped output.
func TestLinkHeaderStripsWhitespaceFromParams(t *testing.T) {
	cases := []struct {
		name  string
		hint  earlyhints.Hint
		check string // "as" or "type"
	}{
		{
			name:  "space in Type truncates MIME token",
			hint:  earlyhints.Hint{Href: "/x.css", As: "style", Type: "text/css charset=utf-8"},
			check: "type",
		},
		{
			name:  "tab in Type",
			hint:  earlyhints.Hint{Href: "/x.css", As: "style", Type: "font/woff2\tprobe"},
			check: "type",
		},
		{
			name:  "space in As truncates destination token",
			hint:  earlyhints.Hint{Href: "/x.css", As: "style script"},
			check: "as",
		},
	}

	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mw := earlyhints.Middleware(earlyhints.Hints{
				Static: []earlyhints.Hint{tc.hint},
			}, inner)
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.ProtoMajor, req.ProtoMinor, req.Proto = 2, 0, "HTTP/2.0"
			rec := httptest.NewRecorder()
			mw.ServeHTTP(rec, req)

			links := rec.Header().Values("Link")
			if len(links) != 1 {
				t.Fatalf("expected 1 Link header, got %d: %v", len(links), links)
			}
			link := links[0]
			marker := "; " + tc.check + "="
			_, rest, ok := strings.Cut(link, marker)
			if !ok {
				t.Fatalf("%s: emitted Link header has no %q param: %q", tc.name, tc.check, link)
			}
			// Value ends at the next structural "; " delimiter or end of string.
			val, _, _ := strings.Cut(rest, "; ")
			if strings.ContainsAny(val, " \t\v\f") {
				t.Errorf("%s: %s value retains raw whitespace: %q (full: %q)", tc.name, tc.check, val, link)
			}
		})
	}
}

// TestLinkHeaderCRLFFreeValuesPassThrough guards against over-stripping:
// normal Href/As/Type values (no newlines) must survive unchanged.
func TestLinkHeaderCRLFFreeValuesPassThrough(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mw := earlyhints.Middleware(earlyhints.Hints{
		Static: []earlyhints.Hint{
			{Href: "/assets/fonts/Inter.woff2", As: "font", Type: "font/woff2", CrossOrigin: true},
		},
	}, inner)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.ProtoMajor, req.ProtoMinor, req.Proto = 2, 0, "HTTP/2.0"
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, req)

	links := rec.Header().Values("Link")
	if len(links) != 1 {
		t.Fatalf("expected 1 Link header, got %d: %v", len(links), links)
	}
	if !strings.Contains(links[0], "/assets/fonts/Inter.woff2") {
		t.Errorf("Href not in Link header: %q", links[0])
	}
	if !strings.Contains(links[0], "as=font") {
		t.Errorf("As not in Link header: %q", links[0])
	}
	if !strings.Contains(links[0], "type=font/woff2") {
		t.Errorf("Type not in Link header: %q", links[0])
	}
}
