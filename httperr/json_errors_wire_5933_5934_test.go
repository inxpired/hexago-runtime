package httperr_test

// Regression tests for the JSONErrors wrapper as a real client sees it. A
// ResponseRecorder is not used: it does not reproduce net/http's handling of
// 1xx responses, implicit statuses on Flush, or Content-Length.

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/textproto"
	"testing"

	"github.com/inxpired/hexago-runtime/httperr"
)

// wireResponse is what the client received for one request.
type wireResponse struct {
	informational []int
	status        int
	header        http.Header
	body          string
}

// wireDo serves root on loopback and issues one request. A truncated body
// (a stale Content-Length) fails the test.
func wireDo(t *testing.T, method, path string, root http.Handler) wireResponse {
	t.Helper()
	srv := httptest.NewServer(root)
	t.Cleanup(srv.Close)

	var got wireResponse
	ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{
		Got1xxResponse: func(code int, _ textproto.MIMEHeader) error {
			got.informational = append(got.informational, code)
			return nil
		},
	})
	req, err := http.NewRequestWithContext(ctx, method, srv.URL+path, nil)
	if err != nil {
		t.Fatalf("NewRequestWithContext: %v", err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading the body (status %d): %v", resp.StatusCode, err)
	}
	got.status, got.header, got.body = resp.StatusCode, resp.Header, string(body)
	return got
}

// notFoundReplacement is the exact body JSONErrors writes for a 404.
const notFoundReplacement = `{"error":"not found"}` + "\n"

// wireGet is a GET of a handler wrapped in JSONErrors.
func wireGet(t *testing.T, h http.HandlerFunc) wireResponse {
	t.Helper()
	return wireDo(t, http.MethodGet, "/", httperr.JSONErrors(h))
}

func TestJSONErrors_Wire_EarlyHintsKeepFinalStatus_5933(t *testing.T) {
	got := wireGet(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Link", "</app.css>; rel=preload; as=style")
		w.WriteHeader(http.StatusEarlyHints)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, "unavailable")
	})
	if len(got.informational) != 1 || got.informational[0] != http.StatusEarlyHints {
		t.Errorf("informational responses = %v, want [103]", got.informational)
	}
	if got.status != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503", got.status)
	}
	if got.body != "unavailable" {
		t.Errorf("body = %q, want %q", got.body, "unavailable")
	}
}

func TestJSONErrors_Wire_EarlyHintsBeforeInterceptedStatus_5933(t *testing.T) {
	got := wireGet(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		w.WriteHeader(http.StatusNotFound)
	})
	if len(got.informational) != 1 || got.informational[0] != http.StatusEarlyHints {
		t.Errorf("informational responses = %v, want [103]", got.informational)
	}
	if got.status != http.StatusNotFound || got.body != notFoundReplacement {
		t.Errorf("response = %d %q, want 404 %q", got.status, got.body, notFoundReplacement)
	}
}

func TestJSONErrors_Wire_FirstFinalStatusWins_5933(t *testing.T) {
	cases := []struct {
		name       string
		handler    http.HandlerFunc
		wantStatus int
		wantBody   string
	}{
		{
			name: "404 then Flush",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNotFound)
				w.(http.Flusher).Flush()
			},
			wantStatus: http.StatusNotFound,
			wantBody:   notFoundReplacement,
		},
		{
			name: "404, Flush, Write, Flush",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNotFound)
				w.(http.Flusher).Flush()
				_, _ = io.WriteString(w, "handler bytes")
				w.(http.Flusher).Flush()
			},
			wantStatus: http.StatusNotFound,
			wantBody:   notFoundReplacement,
		},
		{
			name: "Flush then 404",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.(http.Flusher).Flush()
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, "stream")
			},
			wantStatus: http.StatusOK,
			wantBody:   "stream",
		},
		{
			name: "404 then 500",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNotFound)
				w.WriteHeader(http.StatusInternalServerError)
			},
			wantStatus: http.StatusNotFound,
			wantBody:   notFoundReplacement,
		},
		{
			name: "Write then 404",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, "ok")
				w.WriteHeader(http.StatusNotFound)
			},
			wantStatus: http.StatusOK,
			wantBody:   "ok",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := wireGet(t, tc.handler)
			if got.status != tc.wantStatus {
				t.Errorf("status = %d, want %d", got.status, tc.wantStatus)
			}
			if got.body != tc.wantBody {
				t.Errorf("body = %q, want %q", got.body, tc.wantBody)
			}
		})
	}
}

func TestJSONErrors_Wire_HandlerJSONPassesThrough_5934(t *testing.T) {
	const domainBody = `{"error":"article missing","code":"article_missing"}`
	for _, contentType := range []string{
		"application/json",
		"application/json; charset=utf-8",
		"Application/JSON;charset=UTF-8",
		"application/json; charset",
		"application/problem+json",
		"application/vnd.api+json; charset=utf-8",
	} {
		for _, status := range []int{http.StatusNotFound, http.StatusMethodNotAllowed} {
			t.Run(http.StatusText(status)+" "+contentType, func(t *testing.T) {
				got := wireGet(t, func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", contentType)
					w.Header().Set("ETag", `"v1"`)
					w.WriteHeader(status)
					_, _ = io.WriteString(w, domainBody)
				})
				if got.status != status || got.body != domainBody {
					t.Errorf("response = %d %q, want %d %q", got.status, got.body, status, domainBody)
				}
				if ct := got.header.Get("Content-Type"); ct != contentType {
					t.Errorf("Content-Type = %q, want %q", ct, contentType)
				}
				if etag := got.header.Get("ETag"); etag != `"v1"` {
					t.Errorf("ETag = %q, want the handler's own", etag)
				}
			})
		}
	}
}

// staleBody404 is a text 404 carrying headers that describe its own body.
func staleBody404(contentType string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		h := w.Header()
		h.Set("Content-Type", contentType)
		h.Set("Content-Length", "3")
		h.Set("Content-Range", "bytes 0-2/3")
		h.Set("Content-Disposition", `attachment; filename="abc.txt"`)
		h.Set("Content-Encoding", "br")
		h.Set("ETag", `"abc"`)
		h.Set("Last-Modified", "Mon, 02 Jan 2006 15:04:05 GMT")
		h.Set("X-Request-Id", "kept")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, "abc")
	}
}

func TestJSONErrors_Wire_ReplacementDropsStaleHeaders_5934(t *testing.T) {
	for _, contentType := range []string{"", "text/plain; charset=utf-8", "application/jsonp"} {
		t.Run("content type "+contentType, func(t *testing.T) {
			got := wireGet(t, staleBody404(contentType))
			if got.status != http.StatusNotFound || got.body != notFoundReplacement {
				t.Errorf("response = %d %q, want 404 %q", got.status, got.body, notFoundReplacement)
			}
			for _, name := range []string{"Content-Range", "Content-Disposition", "Content-Encoding", "ETag", "Last-Modified"} {
				if v := got.header.Get(name); v != "" {
					t.Errorf("stale %s = %q survived the replacement", name, v)
				}
			}
			if ct := got.header.Get("Content-Type"); ct != "application/json" {
				t.Errorf("Content-Type = %q, want application/json", ct)
			}
			if v := got.header.Get("X-Request-Id"); v != "kept" {
				t.Errorf("X-Request-Id = %q, want it preserved", v)
			}
		})
	}
}

// A Content-Encoding set outside JSONErrors belongs to an outer writer that
// still encodes the replacement, so it must survive.
func TestJSONErrors_Wire_ReplacementKeepsOuterContentEncoding_5934(t *testing.T) {
	inner := httperr.JSONErrors(staleBody404("text/plain"))
	got := wireDo(t, http.MethodGet, "/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "x-outer")
		inner.ServeHTTP(w, r)
	}))
	if v := got.header.Get("Content-Encoding"); v != "x-outer" {
		t.Errorf("Content-Encoding = %q, want the outer middleware's x-outer", v)
	}
	if got.status != http.StatusNotFound || got.body != notFoundReplacement {
		t.Errorf("response = %d %q, want 404 %q", got.status, got.body, notFoundReplacement)
	}
}

// The control: the stdlib mux's own plain-text 404 and 405 are rewritten.
func TestJSONErrors_Wire_MuxErrorsStillRewritten_5934(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /resource", func(http.ResponseWriter, *http.Request) {})
	root := httperr.JSONErrors(mux)

	notFound := wireDo(t, http.MethodGet, "/unknown", root)
	if notFound.status != http.StatusNotFound || notFound.body != notFoundReplacement {
		t.Errorf("response = %d %q, want 404 %q", notFound.status, notFound.body, notFoundReplacement)
	}

	notAllowed := wireDo(t, http.MethodPost, "/resource", root)
	const want = `{"error":"method not allowed"}` + "\n"
	if notAllowed.status != http.StatusMethodNotAllowed || notAllowed.body != want {
		t.Errorf("response = %d %q, want 405 %q", notAllowed.status, notAllowed.body, want)
	}
	if allow := notAllowed.header.Get("Allow"); allow != "GET, HEAD" {
		t.Errorf("Allow = %q, want %q", allow, "GET, HEAD")
	}
}
