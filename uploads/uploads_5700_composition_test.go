package uploads_test

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/htmx"
	"github.com/inxpired/hexago-runtime/middleware"
	"github.com/inxpired/hexago-runtime/uploads"
)

// #5086 / #5700: composition tests through the middleware chain the generator
// really emits, not a hand-rolled MaxBodyBytesMiddleware-only stack. The two
// chains (the open htmx mux and the gated admin mux) are copied from the
// generator. Both wrap the mux in LocaleResolver -> MaxBodyBytesMiddleware ->
// CSRFIssueMiddleware -> CSRFMiddleware -> mux; the open chain adds
// HTMLErrorMiddleware outermost (inert here: it only intercepts requests that
// send HX-Request: true).
const (
	csrfCookie  = "htmx-csrf"
	csrfToken   = "tok-5700"
	globalCap   = 1 << 20 // the generated cfg.MaxBodyBytes default
	routeCap    = 4 << 20 // the upload route's own cap
	twoMiB      = 2 << 20
	uploadPath  = "/admin/uploads"
	plainPath   = "/plain"
	uploadField = "image"
)

type chainBuilder func(maxBody func(http.Handler) http.Handler, mux http.Handler) http.Handler

var composedChains = map[string]chainBuilder{
	"open htmx mux (wiring.go:181)": func(maxBody func(http.Handler) http.Handler, mux http.Handler) http.Handler {
		return htmx.HTMLErrorMiddleware("/auth/login")(middleware.LocaleResolver(middleware.LocaleResolverOpts{})(maxBody(htmx.CSRFIssueMiddleware(csrfCookie)(htmx.CSRFMiddleware(csrfCookie)(mux)))))
	},
	"gated admin mux (auth.go:2525)": func(maxBody func(http.Handler) http.Handler, mux http.Handler) http.Handler {
		return middleware.LocaleResolver(middleware.LocaleResolverOpts{})(maxBody(htmx.CSRFIssueMiddleware(csrfCookie)(htmx.CSRFMiddleware(csrfCookie)(mux))))
	},
}

// plainHandler mimics any other POST route: it reads the whole body and maps a
// MaxBytesError to 413.
func plainHandler(w http.ResponseWriter, r *http.Request) {
	if _, err := io.Copy(io.Discard, r.Body); err != nil {
		http.Error(w, "too large", http.StatusRequestEntityTooLarge)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// formMultipart builds a multipart body with an optional csrf_token form field
// (written FIRST, as the no-JS form renders it) and an image part of n bytes.
func formMultipart(t *testing.T, formToken string, n int) (string, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if formToken != "" {
		if err := mw.WriteField(htmx.FormFieldCSRFToken, formToken); err != nil {
			t.Fatal(err)
		}
	}
	part, err := mw.CreatePart(map[string][]string{
		"Content-Disposition": {`form-data; name="` + uploadField + `"; filename="x.png"`},
		"Content-Type":        {"image/png"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(bytes.Repeat([]byte("a"), n)); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return mw.FormDataContentType(), &buf
}

// post sends body to target through h with the CSRF cookie set and, when
// headerCSRF, the HX-CSRF-Token header (the JS/EasyMDE path).
func post(h http.Handler, target, contentType string, body io.Reader, headerCSRF bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, target, body)
	req.Header.Set("Content-Type", contentType)
	req.AddCookie(&http.Cookie{Name: csrfCookie, Value: csrfToken})
	if headerCSRF {
		req.Header.Set(htmx.HeaderCSRFToken, csrfToken)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// handlerMux wires the real uploads handler (MaxBytes = routeCap; it lifts the
// global cap for its own route through htmx.RaiseBodyLimit) next to a plain
// route, the way the editor scaffold registers it on the htmx mux.
func handlerMux(t *testing.T) (*http.ServeMux, *stubStorage) {
	t.Helper()
	storage := &stubStorage{}
	mux := http.NewServeMux()
	uploads.NewHandler(storage, uploads.Opts{MaxBytes: routeCap}).RegisterRoutes(mux, "/admin")
	mux.HandleFunc("POST "+plainPath, plainHandler)
	return mux, storage
}

func TestComposedChain_UploadRouteGetsItsOwnCap(t *testing.T) {
	t.Parallel()
	for name, build := range composedChains {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mux, storage := handlerMux(t)
			h := build(htmx.MaxBodyBytesMiddleware(globalCap), mux)

			ct, body := formMultipart(t, "", twoMiB)
			if rec := post(h, uploadPath, ct, body, true); rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
				t.Fatalf("header-CSRF 2 MiB upload (over the 1 MiB global cap, under the route cap): status = %d, want 2xx; body=%s", rec.Code, rec.Body.String())
			}
			if n := len(storage.calls()); n != 1 {
				t.Fatalf("storage calls = %d, want 1", n)
			}

			// Same body, non-upload route: the global cap holds.
			ct, body = formMultipart(t, "", twoMiB)
			if rec := post(h, plainPath, ct, body, true); rec.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("2 MiB multipart on a non-upload route: status = %d, want 413", rec.Code)
			}
			// Positive control: a small body on the same route passes.
			ct, body = formMultipart(t, "", 100)
			if rec := post(h, plainPath, ct, body, true); rec.Code != http.StatusNoContent {
				t.Fatalf("control: small multipart on the non-upload route: status = %d, want 204", rec.Code)
			}

			// Over the route cap is still cut.
			ct, body = formMultipart(t, "", routeCap+1024)
			if rec := post(h, uploadPath, ct, body, true); rec.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("upload over the route cap: status = %d, want 413", rec.Code)
			}
		})
	}
}

// The no-JS limitation: with no HX-CSRF-Token header CSRFMiddleware parses the
// body for the csrf_token form field under its OWN fixed 1 MiB cap
// (maxCSRFFormBytes), before the upload handler ever runs, so a >1 MiB
// multipart without the header is refused 413 even though the route cap is
// larger.
func TestComposedChain_NoJSFormFieldCSRFUploadOverOneMiBIs413(t *testing.T) {
	t.Parallel()
	for name, build := range composedChains {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mux, storage := handlerMux(t)
			h := build(htmx.MaxBodyBytesMiddleware(globalCap), mux)

			ct, body := formMultipart(t, csrfToken, twoMiB)
			rec := post(h, uploadPath, ct, body, false)
			if rec.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("no-JS 2 MiB multipart: status = %d, want 413 from CSRFMiddleware's fixed 1 MiB cap", rec.Code)
			}
			if !strings.Contains(rec.Body.String(), "csrf: request body too large") {
				t.Errorf("body = %q, want the CSRF cap's own message (proves it was CSRFMiddleware, not the handler)", rec.Body.String())
			}
			if n := len(storage.calls()); n != 0 {
				t.Errorf("storage called %d times for a refused upload", n)
			}

			// Positive control: a small no-JS form post with the token field reaches the handler.
			ct, body = formMultipart(t, csrfToken, 100)
			if rec := post(h, uploadPath, ct, body, false); rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
				t.Fatalf("control: small no-JS upload: status = %d, want 2xx; body=%s", rec.Code, rec.Body.String())
			}
		})
	}
}

// countingBody counts the bytes actually read from a request body.
type countingBody struct {
	io.Reader
	n int64
}

func (c *countingBody) Read(p []byte) (int, error) {
	n, err := c.Reader.Read(p)
	c.n += int64(n)
	return n, err
}

// With the handler's early refusal out of the picture (a bare route that only
// calls RaiseBodyLimit and reads), a urlencoded body must still be cut at the
// global cap, because RaiseBodyLimit refuses to raise for it.
func TestComposedChain_RaiseBodyLimitRefusesUrlencoded(t *testing.T) {
	t.Parallel()
	for name, build := range composedChains {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mux := http.NewServeMux()
			mux.HandleFunc("POST "+uploadPath, func(w http.ResponseWriter, r *http.Request) {
				htmx.RaiseBodyLimit(r, routeCap)
				plainHandler(w, r)
			})
			h := build(htmx.MaxBodyBytesMiddleware(globalCap), mux)
			flood := strings.NewReader("a=" + strings.Repeat("b", twoMiB))
			if rec := post(h, uploadPath, "application/x-www-form-urlencoded", flood, true); rec.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("urlencoded 2 MiB after RaiseBodyLimit: status = %d, want 413", rec.Code)
			}
			ct, body := formMultipart(t, "", twoMiB)
			if rec := post(h, uploadPath, ct, body, true); rec.Code != http.StatusNoContent {
				t.Fatalf("control: multipart 2 MiB after RaiseBodyLimit: status = %d, want 204", rec.Code)
			}
		})
	}
}

// #5700 finding 1: a urlencoded body to the upload route must not get the
// raised cap. net/http's ParseForm buffers the whole body, so raising for it
// would let up to the route cap per request into memory. The handler refuses a
// non-multipart body (400) without reading it; the counting reader proves how
// many bytes were really consumed, and the control proves it does count.
func TestComposedChain_UrlencodedFloodToUploadRouteKeepsGlobalCap(t *testing.T) {
	t.Parallel()
	for name, build := range composedChains {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mux, storage := handlerMux(t)
			h := build(htmx.MaxBodyBytesMiddleware(globalCap), mux)

			flood := &countingBody{Reader: strings.NewReader("a=" + strings.Repeat("b", twoMiB))}
			if rec := post(h, uploadPath, "application/x-www-form-urlencoded", flood, true); rec.Code != http.StatusBadRequest {
				t.Fatalf("2 MiB urlencoded body to the upload route: status = %d, want 400, body=%s", rec.Code, rec.Body.String())
			}
			if flood.n > globalCap+1 {
				t.Fatalf("consumed %d bytes of a urlencoded body, want at most the %d global cap", flood.n, globalCap)
			}
			// Positive control: the same-size multipart upload IS read in full.
			ctm, body := formMultipart(t, "", twoMiB)
			read := &countingBody{Reader: body}
			if rec := post(h, uploadPath, ctm, read, true); rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
				t.Fatalf("control: 2 MiB multipart: status = %d", rec.Code)
			}
			if read.n < twoMiB {
				t.Fatalf("control: counting reader saw %d bytes of a 2 MiB multipart upload", read.n)
			}
			if n := len(storage.calls()); n != 1 {
				t.Errorf("storage calls = %d, want 1 (the control upload only)", n)
			}
		})
	}
}

// The PerPathLimit shape: MaxBodyBytesMiddleware configured with PerPathLimit raises the
// cap itself, with NO handler-side RaiseBodyLimit. The route here is a bare
// handler that only applies its own MaxBytesReader, so a pass proves the
// middleware did the raise.
func TestComposedChain_PerPathLimitRaisesUploadRouteOnly(t *testing.T) {
	t.Parallel()
	for name, build := range composedChains {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mux := http.NewServeMux()
			mux.HandleFunc("POST "+uploadPath, func(w http.ResponseWriter, r *http.Request) {
				r.Body = http.MaxBytesReader(w, r.Body, routeCap)
				plainHandler(w, r)
			})
			mux.HandleFunc("POST "+plainPath, plainHandler)
			h := build(htmx.MaxBodyBytesMiddleware(globalCap, htmx.PerPathLimit(uploadPath, routeCap)), mux)

			ct, body := formMultipart(t, "", twoMiB)
			if rec := post(h, uploadPath, ct, body, true); rec.Code != http.StatusNoContent {
				t.Fatalf("2 MiB multipart to the PerPathLimit route: status = %d, want 204", rec.Code)
			}
			ct, body = formMultipart(t, "", twoMiB)
			if rec := post(h, plainPath, ct, body, true); rec.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("2 MiB multipart to another route: status = %d, want 413", rec.Code)
			}
			flood := strings.NewReader("a=" + strings.Repeat("b", twoMiB))
			if rec := post(h, uploadPath, "application/x-www-form-urlencoded", flood, true); rec.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("2 MiB urlencoded body to the PerPathLimit route: status = %d, want 413", rec.Code)
			}
			ct, body = formMultipart(t, "", routeCap+1024)
			if rec := post(h, uploadPath, ct, body, true); rec.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("multipart over the PerPathLimit cap: status = %d, want 413", rec.Code)
			}
		})
	}
}
