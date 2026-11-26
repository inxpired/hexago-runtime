// Regression tests for issue #3342: Hint.CrossOrigin bool cannot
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
package earlyhints_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/earlyhints"
)

// linkValuesFor3342 renders a single static hint through the middleware
// on an HTTP/2 request and returns the resulting Link header values.
func linkValuesFor3342(t *testing.T, h earlyhints.Hint) []string {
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
			// the pre-#3342 behavior.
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
			links := linkValuesFor3342(t, tc.hint)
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
