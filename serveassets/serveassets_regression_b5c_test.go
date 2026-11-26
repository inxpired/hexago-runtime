package serveassets_test

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/serveassets"
)

// TestWithBuildHash_FragmentIsPreservedAfterQueryParam is the regression test
// for issue #2033. WithBuildHash appends "?v=<hash>" (or "&v=<hash>") by
// checking whether href already contains "?" — but it does NOT strip the
// "#" fragment before deciding the separator. A URL like
// "/page.html#section" has no "?", so sep="?" and the result becomes
// "/page.html#section?v=hash". Browsers treat everything after "#" as the
// fragment, so the cache-bust query parameter is silently ignored.
//
// The fix: detect and preserve the "#" fragment; insert the cache-bust
// parameter BEFORE the fragment so it lands in the query string where
// browsers and servers will honour it.
func TestWithBuildHash_FragmentIsPreservedAfterQueryParam(t *testing.T) {
	prev := serveassets.BuildHash()
	t.Cleanup(func() { serveassets.SetBuildHash(prev) })
	serveassets.SetBuildHash("abc123")

	cases := []struct {
		name    string
		href    string
		want    string
		wantNot string
	}{
		{
			name:    "fragment-only URL",
			href:    "/page.html#section",
			want:    "/page.html?v=abc123#section",
			wantNot: "#section?v=",
		},
		{
			name:    "existing query + fragment",
			href:    "/page.html?theme=dark#section",
			want:    "/page.html?theme=dark&v=abc123#section",
			wantNot: "#section&v=",
		},
		{
			name:    "no fragment (plain href) still works",
			href:    "/assets/css/app.css",
			want:    "/assets/css/app.css?v=abc123",
			wantNot: "##", // no double fragment
		},
		{
			name:    "empty fragment (bare hash) — hash preserved",
			href:    "/page.html#",
			want:    "/page.html?v=abc123#",
			wantNot: "#?v=",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := serveassets.WithBuildHash(tc.href)
			if got != tc.want {
				t.Errorf("WithBuildHash(%q) = %q, want %q", tc.href, got, tc.want)
			}
			if tc.wantNot != "" && strings.Contains(got, tc.wantNot) {
				t.Errorf(
					"WithBuildHash(%q) = %q contains forbidden substring %q — "+
						"cache-bust is landing inside the fragment and will be ignored by browsers",
					tc.href, got, tc.wantNot,
				)
			}
		})
	}
}
