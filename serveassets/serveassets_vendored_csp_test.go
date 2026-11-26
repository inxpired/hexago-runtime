package serveassets

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The CSP build of Alpine (#5085, #5627, phased migration step 1) is vendored
// ADDITIVELY beside the unchanged standard 3.14.9 build. These pins mirror
// serveassets_vendored_test.go for the extra file:
//
//	alpine-csp.min.js = @alpinejs/csp@3.17.4, dist/cdn.min.js, preceded by ONE
//	                    provenance comment line (npm pack, tarball integrity
//	                    sha512-SlRXmqO6kYhnxlg+99etmuzJtE9Lk4QbKjBHqerXzaMflJqoJXdz/SI3IvHJGZ/vRVyC3bR0SSBz40oY7goBeg==)
//
// 3.17.4 was published 2026-09-21, more than the 14-day cooling period before
// the vendoring; 3.17.5 (2026-10-20) was deliberately skipped. The 3.15+ CSP
// build ships a real expression parser, unlike 3.14.9's dotted-path-only one.
//
// Recompute on a version bump (npm pack @alpinejs/csp@<ver>, then):
//
//	openssl dgst -sha384 -binary package/dist/cdn.min.js | openssl base64 -A
const (
	// pinnedAlpineCSPUpstreamSHA384 hashes the npm package's dist/cdn.min.js.
	pinnedAlpineCSPUpstreamSHA384 = "DQd2BgbtOQrdt/JbxcM+wSb8poOHwsG5W2jbbXskj85r7SWPwqpBFgGGR1devM/D"
	// pinnedAlpineCSPUpstreamSHA256 is the same bytes' sha256 (hex).
	pinnedAlpineCSPUpstreamSHA256 = "0d18d7f8d7910e2e0212f0f056b12f50bebc3abb7d88d2f7c7cb4c336fe4519a"
	// pinnedAlpineCSPFileSHA384 hashes the committed file: the provenance
	// line plus the upstream bytes.
	pinnedAlpineCSPFileSHA384 = "3VLQayD6ZzRqL9H+nuAUpKwCwm15bm6pHpS58dUq/nE8u2vgmimCCvpoVSUEQlfk"
)

const alpineCSPFile = "vendored/alpine-csp.min.js"

// readAlpineCSP returns the embedded CSP build and its upstream bytes (the
// committed file minus the single provenance header line).
func readAlpineCSP(t *testing.T) (file, upstream []byte) {
	t.Helper()
	file, err := vendoredJSFS.ReadFile(alpineCSPFile)
	if err != nil {
		t.Fatalf("embedded %s missing: %v", alpineCSPFile, err)
	}
	_, rest, ok := bytes.Cut(file, []byte("\n"))
	if !ok {
		t.Fatalf("%s has no newline after the provenance header", alpineCSPFile)
	}
	return file, rest
}

// TestVendoredAlpineCSP_PinnedBytesAndHeader pins the supply-chain contract of
// the CSP build: the committed file is one provenance comment line (recording
// version, licence, the npm tarball integrity and the upstream sha256/sha384)
// followed by EXACTLY the npm package's dist/cdn.min.js, so the upstream half
// is reproducible from `npm pack @alpinejs/csp@3.17.4`.
func TestVendoredAlpineCSP_PinnedBytesAndHeader(t *testing.T) {
	t.Parallel()
	file, upstream := readAlpineCSP(t)

	if got := sha384B64(file); got != pinnedAlpineCSPFileSHA384 {
		t.Errorf("%s sha384 = %q, want pinned %q", alpineCSPFile, got, pinnedAlpineCSPFileSHA384)
	}
	if got := sha384B64(upstream); got != pinnedAlpineCSPUpstreamSHA384 {
		t.Errorf("%s minus its header line sha384 = %q, want the npm release's %q: the bytes are not @alpinejs/csp@3.17.4 dist/cdn.min.js",
			alpineCSPFile, got, pinnedAlpineCSPUpstreamSHA384)
	}
	sum := sha256.Sum256(upstream)
	if got := hex.EncodeToString(sum[:]); got != pinnedAlpineCSPUpstreamSHA256 {
		t.Errorf("%s minus its header line sha256 = %q, want %q", alpineCSPFile, got, pinnedAlpineCSPUpstreamSHA256)
	}

	header, _, _ := bytes.Cut(file, []byte("\n"))
	for _, want := range []string{
		"/*!", "@alpinejs/csp 3.17.4", "MIT", "Caleb Porzio",
		"sha512-SlRXmqO6kYhnxlg+99etmuzJtE9Lk4QbKjBHqerXzaMflJqoJXdz/SI3IvHJGZ/vRVyC3bR0SSBz40oY7goBeg==",
		"sha256=" + pinnedAlpineCSPUpstreamSHA256,
		"sha384=" + pinnedAlpineCSPUpstreamSHA384,
		"*/",
	} {
		if !strings.Contains(string(header), want) {
			t.Errorf("provenance header lacks %q:\n%s", want, header)
		}
	}
}

// TestVendoredAlpineCSP_IsTheCSPBuild is the behavioural half of the pin: the
// file really is the CSP flavour. The standard build compiles every directive
// expression through the AsyncFunction constructor, which a CSP without
// 'unsafe-eval' blocks (#5085); the CSP build has its own parser and never
// does. The standard build is the positive control, so the absence assertion
// cannot pass vacuously.
func TestVendoredAlpineCSP_IsTheCSPBuild(t *testing.T) {
	t.Parallel()
	const asyncCtor = "getPrototypeOf(async"
	_, csp := readAlpineCSP(t)
	std, err := vendoredJSFS.ReadFile("vendored/alpine.min.js")
	if err != nil {
		t.Fatalf("read standard build: %v", err)
	}
	if !bytes.Contains(std, []byte(asyncCtor)) {
		t.Fatalf("positive control failed: the standard build no longer contains %q, so this test proves nothing", asyncCtor)
	}
	if bytes.Contains(csp, []byte(asyncCtor)) {
		t.Errorf("the CSP build contains %q: it compiles expressions with the AsyncFunction constructor and needs 'unsafe-eval'", asyncCtor)
	}
	if !bytes.Contains(csp, []byte("prohibited in the CSP build")) {
		t.Errorf("the CSP build lacks its own 'prohibited in the CSP build' parser guard messages")
	}
}

// TestVendoredAlpineCSP_ServedAtOwnExactKey boots the handler on an exact route
// for the CSP build and asserts it returns the embedded bytes with the same
// headers as the other vendored libraries, and that the standard build's key
// still returns the STANDARD bytes (the two are never aliased).
func TestVendoredAlpineCSP_ServedAtOwnExactKey(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.Handle("GET /assets/js/alpine-csp.min.js", VendoredJS())
	mux.Handle("GET /assets/js/alpine.min.js", VendoredJS())
	srv := httptest.NewServer(mux)
	defer srv.Close()

	type got struct {
		status int
		header http.Header
		body   []byte
	}
	get := func(name string) got {
		t.Helper()
		resp, err := http.Get(srv.URL + "/assets/js/" + name)
		if err != nil {
			t.Fatalf("GET %s: %v", name, err)
			return got{}
		}
		defer func() { _ = resp.Body.Close() }()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		return got{resp.StatusCode, resp.Header, b}
	}

	file, _ := readAlpineCSP(t)
	csp := get("alpine-csp.min.js")
	if csp.status != http.StatusOK {
		t.Fatalf("GET alpine-csp.min.js status = %d, want 200", csp.status)
	}
	if !bytes.Equal(csp.body, file) {
		t.Errorf("GET alpine-csp.min.js body does not match the embedded CSP build")
	}
	if ct := csp.header.Get("Content-Type"); ct != "text/javascript; charset=utf-8" {
		t.Errorf("Content-Type = %q, want text/javascript; charset=utf-8", ct)
	}
	if cc := csp.header.Get("Cache-Control"); cc != "public, max-age=3600" {
		t.Errorf("Cache-Control = %q, want public, max-age=3600 (never immutable, #5449)", cc)
	}
	if csp.header.Get("ETag") == "" || csp.header.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("missing ETag or nosniff on the CSP build response")
	}

	std, _ := vendoredJSFS.ReadFile("vendored/alpine.min.js")
	stdResp := get("alpine.min.js")
	if !bytes.Equal(stdResp.body, std) {
		t.Errorf("GET alpine.min.js no longer returns the standard 3.14.9 build")
	}
	if bytes.Equal(stdResp.body, csp.body) {
		t.Errorf("alpine.min.js and alpine-csp.min.js are served with identical bytes")
	}
}

// TestVendoredAlpineCSP_ClosedAllowlist asserts the vendored set is exactly the
// three known names: the CSP build is reachable only by its own exact key, and
// near-miss names still 404.
func TestVendoredAlpineCSP_ClosedAllowlist(t *testing.T) {
	t.Parallel()
	want := map[string]bool{"htmx.min.js": true, "alpine.min.js": true, "alpine-csp.min.js": true}
	if len(vendoredJS) != len(want) {
		t.Errorf("vendoredJS has %d entries, want %d: %v", len(vendoredJS), len(want), keysOf(vendoredJS))
	}
	for name := range vendoredJS {
		if !want[name] {
			t.Errorf("unexpected vendored name %q", name)
		}
	}
	h := VendoredJS()
	for _, path := range []string{
		"/assets/js/alpine-csp.js",
		"/assets/js/alpine-csp.min.js.bak",
		"/assets/js/csp.min.js",
		"/assets/js/Alpine-CSP.min.js",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s status = %d, want 404", path, rec.Code)
		}
	}
}

func keysOf(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
