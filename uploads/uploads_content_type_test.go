package uploads_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/uploads"
)

// The part Content-Type is attacker-controlled and the stored value is what a
// CDN or browser later serves the object as. A value that only starts like an
// allowed type ("image/png;, text/html") must be refused, and an accepted one
// must reach Storage as the bare canonical media type.
func TestHandler_PartContentTypeIsCanonicalised(t *testing.T) {
	const (
		htmlish = "hello <script>alert(1)</script>"
		svg     = `<svg xmlns="http://www.w3.org/2000/svg"><rect width="1" height="1"/></svg>`
	)
	withSVG := uploads.Opts{AllowedContentTypes: []string{"image/png", "image/svg+xml"}}

	tests := []struct {
		name        string
		opts        uploads.Opts
		contentType string
		body        string
		wantType    string // "" means: rejected with 400, nothing stored
		wantExt     string
	}{
		{name: "list after empty parameter", contentType: "image/png;, text/html", body: htmlish},
		{name: "list after parameter", contentType: "image/png;x=1, text/html", body: htmlish},
		{name: "list after charset", contentType: "image/png; charset=binary, text/html", body: htmlish},
		{name: "upper case with spaces", contentType: "IMAGE/PNG ; a=b;,text/html", body: htmlish},
		{name: "bare list", contentType: "image/png, text/html", body: htmlish},
		{name: "parameter without value", contentType: "image/png ;x", body: htmlish},
		{name: "duplicate parameter", contentType: "image/png; a=1; a=2", body: htmlish},
		{name: "svg list after empty parameter", opts: withSVG, contentType: "image/svg+xml;, text/html", body: svg},
		{name: "svg list after parameter", opts: withSVG, contentType: "image/svg+xml;x=1, text/html", body: svg},

		{name: "parameter dropped", contentType: "image/png; charset=binary", body: "PNGDATA", wantType: "image/png", wantExt: ".png"},
		{name: "quoted list in parameter dropped", contentType: `image/png; a="x, text/html"`, body: "PNGDATA", wantType: "image/png", wantExt: ".png"},
		{name: "case folded", contentType: "IMAGE/JPEG", body: "JPEGDATA", wantType: "image/jpeg", wantExt: ".jpg"},
		{name: "trailing semicolon", contentType: "image/gif;", body: "GIFDATA", wantType: "image/gif", wantExt: ".gif"},
		{name: "svg parameter dropped", opts: withSVG, contentType: "image/svg+xml; charset=utf-8", body: svg, wantType: "image/svg+xml", wantExt: ".svg"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			storage := &stubStorage{}
			h := uploads.NewHandler(storage, tc.opts)
			ct, body := buildMultipart(t, "image", "x.png", tc.contentType, []byte(tc.body))
			req := httptest.NewRequest(http.MethodPost, "/admin/uploads", body)
			req.Header.Set("Content-Type", ct)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			calls := storage.calls()
			if tc.wantType == "" {
				if rec.Code != http.StatusBadRequest {
					t.Errorf("%q: status = %d, want 400; body=%s", tc.contentType, rec.Code, rec.Body.String())
				}
				if len(calls) != 0 {
					t.Errorf("%q: stored %d object(s) with content type %q, want none", tc.contentType, len(calls), calls[0].contentType)
				}
				return
			}
			if rec.Code != http.StatusOK {
				t.Fatalf("%q: status = %d, want 200; body=%s", tc.contentType, rec.Code, rec.Body.String())
			}
			if len(calls) != 1 {
				t.Fatalf("%q: %d storage calls, want 1", tc.contentType, len(calls))
			}
			if calls[0].contentType != tc.wantType {
				t.Errorf("%q: stored content type = %q, want %q", tc.contentType, calls[0].contentType, tc.wantType)
			}
			if !strings.HasSuffix(calls[0].key, tc.wantExt) {
				t.Errorf("%q: key = %q, want suffix %q", tc.contentType, calls[0].key, tc.wantExt)
			}
		})
	}
}
