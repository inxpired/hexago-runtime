package htmx_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/inxpired/hexago-runtime/htmx"
	"github.com/inxpired/hexago-runtime/view"
)

// TestIsPartial_HistoryRestoreIsNotPartial guards #5424: htmx re-GETs the URL
// with HX-Request AND HX-History-Restore-Request on a history cache miss and
// expects a full document, so IsPartial must report false for it.
func TestIsPartial_HistoryRestoreIsNotPartial(t *testing.T) {
	cases := []struct {
		name    string
		headers map[string]string
		want    bool
	}{
		{"plain navigation", nil, false},
		{"htmx xhr", map[string]string{htmx.HeaderRequest: "true"}, true},
		{"history restore", map[string]string{htmx.HeaderRequest: "true", htmx.HeaderHistoryRestoreRequest: "true"}, false},
		{"history restore header only", map[string]string{htmx.HeaderHistoryRestoreRequest: "true"}, false},
		{"restore header not true", map[string]string{htmx.HeaderRequest: "true", htmx.HeaderHistoryRestoreRequest: "false"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/widgets/42", nil)
			for k, v := range tc.headers {
				r.Header.Set(k, v)
			}
			if got := htmx.IsPartial(r); got != tc.want {
				t.Errorf("IsPartial = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestRenderListResponse_HistoryRestoreRendersFullPage guards the #5424
// consequence: the shared render shim must answer a history-restore re-GET
// with the full page, not the fragment.
func TestRenderListResponse_HistoryRestoreRendersFullPage(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/foos", nil)
	req.Header.Set(htmx.HeaderRequest, "true")
	req.Header.Set(htmx.HeaderHistoryRestoreRequest, "true")
	rend := &stubRenderer{pageBody: "<!doctype html><body>page</body>", fragmentBody: "<div>fragment</div>"}

	htmx.RenderListResponse(rec, req, rend,
		func() view.Node { return view.Fragment{ID: "frag"} },
		func() view.Node { return view.Page{Title: "Foos"} },
		func(http.ResponseWriter, error) { t.Fatalf("onErr should not be called") })

	if rend.pageCalls != 1 || rend.fragmentCalls != 0 {
		t.Fatalf("page/fragment calls = %d/%d, want 1/0", rend.pageCalls, rend.fragmentCalls)
	}
	if got := rec.Body.String(); got != "<!doctype html><body>page</body>" {
		t.Fatalf("body = %q, want the full page", got)
	}
}
