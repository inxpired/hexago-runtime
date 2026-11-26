package uploads

// Direct unit tooth for unwrapCSSURL — the CSS `url(...)` wrapper stripper
// behind the #3299 url()-wrapped-scheme bypass fix. Pins the pass-through
// (no wrapper) case and every quoting variant (single, double, unquoted),
// plus the leading-whitespace-inside-the-wrapper trim.

import "testing"

func TestUnwrapCSSURL(t *testing.T) {
	cases := []struct{ in, want string }{
		{"javascript:alert(1)", "javascript:alert(1)"}, // no url() wrapper: pass through
		{`url("javascript:alert(1)")`, `javascript:alert(1)")`},
		{`url('javascript:alert(1)')`, `javascript:alert(1)')`},
		{`url(javascript:alert(1))`, `javascript:alert(1))`},
		{"url(  javascript:alert(1))", `javascript:alert(1))`},
	}
	for _, tc := range cases {
		if got := unwrapCSSURL(tc.in); got != tc.want {
			t.Errorf("unwrapCSSURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
