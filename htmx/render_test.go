package htmx_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/inxpired/hexago-runtime/htmx"
	"github.com/inxpired/hexago-runtime/view"
)

// stubRenderer records which method was called and with what node.
// It also lets a test fail RenderPage / RenderFragment to exercise
// the onErr branch.
type stubRenderer struct {
	pageCalls     int
	fragmentCalls int
	lastPage      view.Node
	lastFragment  view.Node
	pageBody      string
	fragmentBody  string
	pageErr       error
	fragmentErr   error
}

func (s *stubRenderer) RenderPage(_ context.Context, w io.Writer, n view.Node) error {
	s.pageCalls++
	s.lastPage = n
	if s.pageErr != nil {
		return s.pageErr
	}
	if s.pageBody != "" {
		if _, err := io.WriteString(w, s.pageBody); err != nil {
			return err
		}
	}
	return nil
}

func (s *stubRenderer) RenderFragment(_ context.Context, w io.Writer, n view.Node) error {
	s.fragmentCalls++
	s.lastFragment = n
	if s.fragmentErr != nil {
		return s.fragmentErr
	}
	if s.fragmentBody != "" {
		if _, err := io.WriteString(w, s.fragmentBody); err != nil {
			return err
		}
	}
	return nil
}

func TestRenderListResponse_FullPagePath(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/foos", nil) // no HX-Request header → full page
	rend := &stubRenderer{pageBody: "<!doctype html><body>page</body>"}

	fragmentCalled, pageCalled := 0, 0
	fragment := func() view.Node {
		fragmentCalled++
		return view.Fragment{ID: "frag"}
	}
	page := func() view.Node {
		pageCalled++
		return view.Page{Title: "Foos"}
	}

	htmx.RenderListResponse(rec, req, rend, fragment, page, func(http.ResponseWriter, error) {
		t.Fatalf("onErr should not be called on success")
	})

	if rend.pageCalls != 1 {
		t.Fatalf("RenderPage calls = %d, want 1", rend.pageCalls)
	}
	if rend.fragmentCalls != 0 {
		t.Fatalf("RenderFragment calls = %d, want 0", rend.fragmentCalls)
	}
	if pageCalled != 1 {
		t.Fatalf("page closure called %d times, want 1", pageCalled)
	}
	if fragmentCalled != 0 {
		t.Fatalf("fragment closure called %d times, want 0 — partial-only nodes shouldn't be built on the full-page path", fragmentCalled)
	}
	if got := rec.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want %q", got, "text/html; charset=utf-8")
	}
	if got := rec.Body.String(); got != "<!doctype html><body>page</body>" {
		t.Fatalf("body = %q, want page body", got)
	}
}

func TestRenderListResponse_PartialPath(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/foos", nil)
	req.Header.Set(htmx.HeaderRequest, "true")
	rend := &stubRenderer{fragmentBody: "<div>fragment</div>"}

	fragmentCalled, pageCalled := 0, 0
	fragment := func() view.Node {
		fragmentCalled++
		return view.Fragment{ID: "frag"}
	}
	page := func() view.Node {
		pageCalled++
		return view.Page{Title: "Foos"}
	}

	htmx.RenderListResponse(rec, req, rend, fragment, page, func(http.ResponseWriter, error) {
		t.Fatalf("onErr should not be called on success")
	})

	if rend.fragmentCalls != 1 {
		t.Fatalf("RenderFragment calls = %d, want 1", rend.fragmentCalls)
	}
	if rend.pageCalls != 0 {
		t.Fatalf("RenderPage calls = %d, want 0", rend.pageCalls)
	}
	if fragmentCalled != 1 {
		t.Fatalf("fragment closure called %d times, want 1", fragmentCalled)
	}
	if pageCalled != 0 {
		t.Fatalf("page closure called %d times, want 0 — page shell should be skipped on partial path", pageCalled)
	}
	if got := rec.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Fatalf("Content-Type = %q", got)
	}
	if got := rec.Body.String(); got != "<div>fragment</div>" {
		t.Fatalf("body = %q, want fragment body", got)
	}
}

func TestRenderListResponse_OnErrFiresOnPageError(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/foos", nil)
	wantErr := errors.New("boom")
	rend := &stubRenderer{pageErr: wantErr}

	var gotErr error
	var gotW http.ResponseWriter
	htmx.RenderListResponse(rec, req, rend,
		func() view.Node { return view.Fragment{} },
		func() view.Node { return view.Page{} },
		func(w http.ResponseWriter, err error) {
			gotW = w
			gotErr = err
		},
	)

	if !errors.Is(gotErr, wantErr) {
		t.Fatalf("onErr received %v, want %v", gotErr, wantErr)
	}
	if gotW != rec {
		t.Fatalf("onErr received different ResponseWriter than passed in")
	}
}

func TestRenderListResponse_OnErrFiresOnFragmentError(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/foos", nil)
	req.Header.Set(htmx.HeaderRequest, "true")
	wantErr := errors.New("frag boom")
	rend := &stubRenderer{fragmentErr: wantErr}

	var gotErr error
	htmx.RenderListResponse(rec, req, rend,
		func() view.Node { return view.Fragment{} },
		func() view.Node { return view.Page{} },
		func(_ http.ResponseWriter, err error) {
			gotErr = err
		},
	)

	if !errors.Is(gotErr, wantErr) {
		t.Fatalf("onErr received %v, want %v", gotErr, wantErr)
	}
}

func TestRenderListResponse_NilOnErrSwallowsError(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/foos", nil)
	rend := &stubRenderer{pageErr: errors.New("boom")}

	// Should not panic with nil onErr.
	htmx.RenderListResponse(rec, req, rend,
		func() view.Node { return view.Fragment{} },
		func() view.Node { return view.Page{} },
		nil,
	)

	if rend.pageCalls != 1 {
		t.Fatalf("RenderPage was not invoked")
	}
}

func TestRenderListResponse_ContentTypeSetEvenOnError(t *testing.T) {
	// Content-Type is set BEFORE the renderer runs so even an error
	// response carries the right type for the partial body.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/foos", nil)
	rend := &stubRenderer{pageErr: errors.New("boom")}

	htmx.RenderListResponse(rec, req, rend,
		func() view.Node { return view.Fragment{} },
		func() view.Node { return view.Page{} },
		func(http.ResponseWriter, error) {},
	)

	if got := rec.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want set even on render error", got)
	}
}

func TestRenderListResponse_VaryHXRequestSetOnBothPaths(t *testing.T) {
	// sw uses Vary: HX-Request as the bypass signal so htmx
	// fragments never poison the HTML cache. The header must be set on
	// both the partial and full-page paths, since the same URL serves
	// both response shapes.
	for _, partial := range []bool{false, true} {
		t.Run(map[bool]string{false: "full-page", true: "partial"}[partial], func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest("GET", "/foos", nil)
			if partial {
				req.Header.Set(htmx.HeaderRequest, "true")
			}
			rend := &stubRenderer{}
			htmx.RenderListResponse(rec, req, rend,
				func() view.Node { return view.Fragment{} },
				func() view.Node { return view.Page{} },
				func(http.ResponseWriter, error) {},
			)
			if got := rec.Header().Get("Vary"); got != "HX-Request" {
				t.Errorf("Vary = %q, want HX-Request (partial=%v)", got, partial)
			}
		})
	}
}

// TestRenderListResponse_CacheControlPrivateNoStore is a regression test for
// #2983: RenderListResponse must always emit Cache-Control: private, no-store
// so that an operator who refactors from the generated inline list/show handler
// to this helper does not silently lose the cache-safety guarantee. Both the
// htmx fragment path and the full-page path render per-owner authenticated data;
// neither must be stored by shared caches or htmx-ext-preload.
func TestRenderListResponse_CacheControlPrivateNoStore(t *testing.T) {
	for _, partial := range []bool{false, true} {
		t.Run(map[bool]string{false: "full-page", true: "partial"}[partial], func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest("GET", "/foos", nil)
			if partial {
				req.Header.Set(htmx.HeaderRequest, "true")
			}
			rend := &stubRenderer{}
			htmx.RenderListResponse(rec, req, rend,
				func() view.Node { return view.Fragment{} },
				func() view.Node { return view.Page{} },
				func(http.ResponseWriter, error) {},
			)
			got := rec.Header().Get("Cache-Control")
			if got != "private, no-store" {
				t.Errorf("Cache-Control = %q; want \"private, no-store\" (partial=%v) — #2983: helper must match inline-handler cache safety", got, partial)
			}
		})
	}
}

// TestRenderListResponse_CacheControlSetEvenOnRenderError verifies that the
// Cache-Control: private, no-store header is set even when the renderer
// returns an error, so that the onErr response is also cache-safe (#2983).
func TestRenderListResponse_CacheControlSetEvenOnRenderError(t *testing.T) {
	for _, partial := range []bool{false, true} {
		t.Run(map[bool]string{false: "full-page", true: "partial"}[partial], func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest("GET", "/foos", nil)
			if partial {
				req.Header.Set(htmx.HeaderRequest, "true")
			}
			var rend stubRenderer
			if partial {
				rend.fragmentErr = errors.New("render err")
			} else {
				rend.pageErr = errors.New("render err")
			}
			htmx.RenderListResponse(rec, req, &rend,
				func() view.Node { return view.Fragment{} },
				func() view.Node { return view.Page{} },
				func(http.ResponseWriter, error) {},
			)
			got := rec.Header().Get("Cache-Control")
			if got != "private, no-store" {
				t.Errorf("Cache-Control = %q; want \"private, no-store\" on error path (partial=%v)", got, partial)
			}
		})
	}
}

// partialWriteRenderer writes some bytes to w and THEN returns an error,
// simulating a real renderer that has already committed a partial body
// before encountering an error mid-render. This is the mechanism that
// makes the pre-fix onErr silently drop the error status (#2003).
type partialWriteRenderer struct {
	partialBody string
	renderErr   error
}

func (p *partialWriteRenderer) RenderPage(_ context.Context, w io.Writer, _ view.Node) error {
	if p.partialBody != "" {
		if _, err := io.WriteString(w, p.partialBody); err != nil {
			return err
		}
	}
	return p.renderErr
}

func (p *partialWriteRenderer) RenderFragment(_ context.Context, w io.Writer, _ view.Node) error {
	if p.partialBody != "" {
		if _, err := io.WriteString(w, p.partialBody); err != nil {
			return err
		}
	}
	return p.renderErr
}

// TestRenderListResponse_MidRenderError_StatusNotCommittedAt200 is a
// regression test for #2003: when the renderer writes partial bytes and
// THEN returns an error, the response status must NOT be 200; the onErr
// handler must be able to set a non-200 status (the old code passed the
// raw w directly, so the renderer's first write committed an implicit 200
// before onErr was called).
func TestRenderListResponse_MidRenderError_StatusNotCommittedAt200(t *testing.T) {
	for _, partial := range []bool{false, true} {
		t.Run(map[bool]string{false: "full-page", true: "partial"}[partial], func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest("GET", "/foos", nil)
			if partial {
				req.Header.Set(htmx.HeaderRequest, "true")
			}
			rend := &partialWriteRenderer{
				partialBody: "<html><body>partial",
				renderErr:   errors.New("mid-render failure"),
			}

			htmx.RenderListResponse(rec, req, rend,
				func() view.Node { return view.Fragment{} },
				func() view.Node { return view.Page{} },
				func(w http.ResponseWriter, err error) {
					// onErr shapes the error response — must be able to set status.
					http.Error(w, "render failed", http.StatusInternalServerError)
				},
			)

			// The onErr handler set 500; the response must NOT be 200.
			if rec.Code == http.StatusOK {
				t.Fatalf("status = 200 after mid-render error; want 500 (#2003: onErr must be called before headers are committed)")
			}
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want 500", rec.Code)
			}
		})
	}
}
