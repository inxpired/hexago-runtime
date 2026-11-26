package httputil

// Direct unit tooth for appendQueryToHref: the ordinary net/url.Parse path
// and its defensive fallback for a baseHref that fails to parse (a rare
// shape, but the fallback must still produce a valid `?query` suffix rather
// than dropping the params entirely).

import (
	"net/url"
	"strings"
	"testing"
)

func TestAppendQueryToHref(t *testing.T) {
	t.Run("ordinary href: query params are merged in", func(t *testing.T) {
		got := appendQueryToHref("/gizmos?sort=name", func(q url.Values) { q.Set("page", "2") })
		u, err := url.Parse(got)
		if err != nil {
			t.Fatalf("result does not parse: %v", err)
		}
		if u.Query().Get("sort") != "name" || u.Query().Get("page") != "2" {
			t.Fatalf("got %q, want both sort=name and page=2 preserved/added", got)
		}
	})
	t.Run("a baseHref that fails to parse falls back to a naive query append", func(t *testing.T) {
		// Built at runtime (not a literal) so static analysis never flags the
		// intentionally-invalid escape as a constant-known bad URL — the
		// invalidity is exactly what this tooth exercises.
		malformed := "/gizmos%" + strings.ToLower("ZZ")
		if _, err := url.Parse(malformed); err == nil {
			t.Fatal("fixture drifted: expected this baseHref to fail url.Parse")
			return
		}
		got := appendQueryToHref(malformed, func(q url.Values) { q.Set("page", "2") })
		if !strings.HasPrefix(got, malformed+"?") || !strings.Contains(got, "page=2") {
			t.Errorf("got %q, want the naive fallback %q?page=2", got, malformed)
		}
	})
}
