package serveassets

import (
	"bytes"
	"crypto/sha512"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Pinned sha384 Subresource-Integrity hashes of the upstream releases the
// vendored bytes must match. These are the SAME hashes the generated shell
// used to pin on its unpkg <script> tags before same-origin vendoring — kept
// here as the "these committed bytes ARE the pinned upstream release" contract.
//
//	htmx.min.js   = htmx.org@1.9.12
//	alpine.min.js = alpinejs@3.14.9/dist/cdn.min.js
//
// Recompute on a version bump:
//
//	openssl dgst -sha384 -binary vendored/<file> | openssl base64 -A
const (
	pinnedHtmxSHA384   = "ujb1lZYygJmzgSwoxRggbCHcjc0rB2XoQrxeTUQyRjrOnlCoYta87iKBWq3EsdM2"
	pinnedAlpineSHA384 = "9Ax3MmS9AClxJyd5/zafcXXjxmwFhZCdsT6HJoJjarvCaAkJlk5QDzjLJm+Wdx5F"
)

func sha384B64(b []byte) string {
	sum := sha512.Sum384(b)
	return base64.StdEncoding.EncodeToString(sum[:])
}

// TestVendoredJS_EmbeddedBytesArePinnedVersions asserts the committed vendored
// bytes exist, are non-empty, and hash to the pinned upstream releases. This
// is the offline supply-chain contract: a fresh clone ships the exact vetted
// htmx/Alpine bytes with no network fetch, and a silent tamper of the embedded
// file (or an accidental version bump) fails this gate.
func TestVendoredJS_EmbeddedBytesArePinnedVersions(t *testing.T) {
	cases := []struct {
		file, wantSHA384 string
	}{
		{"vendored/htmx.min.js", pinnedHtmxSHA384},
		{"vendored/alpine.min.js", pinnedAlpineSHA384},
	}
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			b, err := vendoredJSFS.ReadFile(tc.file)
			if err != nil {
				t.Fatalf("embedded %s missing: %v", tc.file, err)
			}
			if len(b) == 0 {
				t.Fatalf("embedded %s is empty", tc.file)
			}
			if got := sha384B64(b); got != tc.wantSHA384 {
				t.Errorf("%s sha384 = %q, want pinned %q — the committed bytes are not the pinned upstream release",
					tc.file, got, tc.wantSHA384)
			}
		})
	}
}

// TestVendoredJS_ServesSameOriginBytes boots the handler exactly as main.go
// wires it (an EXACT /assets/js/<lib> route) and asserts a GET returns 200,
// a non-empty JS body matching the embedded bytes, a JS content-type, and the
// immutable long-cache header. This is the "the vendored asset is actually
// served over our own origin" verification.
func TestVendoredJS_ServesSameOriginBytes(t *testing.T) {
	mux := http.NewServeMux()
	mux.Handle("GET /assets/js/htmx.min.js", VendoredJS())
	mux.Handle("GET /assets/js/alpine.min.js", VendoredJS())
	srv := httptest.NewServer(mux)
	defer srv.Close()

	for _, lib := range []string{"htmx.min.js", "alpine.min.js"} {
		t.Run(lib, func(t *testing.T) {
			resp, err := http.Get(srv.URL + "/assets/js/" + lib)
			if err != nil {
				t.Fatalf("GET %s: %v", lib, err)
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("GET %s status = %d, want 200", lib, resp.StatusCode)
			}
			want, _ := vendoredJSFS.ReadFile("vendored/" + lib)
			got, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatalf("read %s body: %v", lib, err)
			}
			if len(got) == 0 {
				t.Fatalf("GET %s returned an empty body", lib)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("GET %s body does not match the embedded pinned bytes", lib)
			}
			if ct := resp.Header.Get("Content-Type"); ct != "text/javascript; charset=utf-8" {
				t.Errorf("GET %s Content-Type = %q, want text/javascript; charset=utf-8", lib, ct)
			}
			// #5449: fixed unversioned URLs must not be immutable.
			cc := resp.Header.Get("Cache-Control")
			if cc != "public, max-age=3600" || strings.Contains(cc, "immutable") {
				t.Errorf("GET %s Cache-Control = %q, want short max-age without immutable", lib, cc)
			}
			etag := resp.Header.Get("ETag")
			if etag == "" {
				t.Fatalf("GET %s missing ETag", lib)
			}
			req, _ := http.NewRequest(http.MethodGet, srv.URL+"/assets/js/"+lib, nil)
			req.Header.Set("If-None-Match", etag)
			resp2, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("revalidate %s: %v", lib, err)
			}
			defer func() { _ = resp2.Body.Close() }()
			if resp2.StatusCode != http.StatusNotModified {
				t.Errorf("revalidate %s status = %d, want 304", lib, resp2.StatusCode)
			}
			if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
				t.Errorf("GET %s missing X-Content-Type-Options: nosniff", lib)
			}
		})
	}
}

// TestVendoredJS_UnknownNameNotFound asserts the handler serves ONLY the
// closed vendoredJSNames set — any other name (including a traversal attempt)
// 404s, so the handler can never be coerced into reading an arbitrary embedded
// or on-disk path.
func TestVendoredJS_UnknownNameNotFound(t *testing.T) {
	h := VendoredJS()
	for _, path := range []string{
		"/assets/js/evil.min.js",
		"/assets/js/../../secret",
		"/assets/js/htmx.min.js.bak",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s status = %d, want 404 (only the pinned vendored libraries are served)", path, rec.Code)
		}
	}
}
