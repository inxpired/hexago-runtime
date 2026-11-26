package htmx_test

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/htmx"
)

// TestTarget pins the HX-Target accessor: empty when unset, the header
// value otherwise.
func TestTarget(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	if got := htmx.Target(r); got != "" {
		t.Errorf("Target with no header = %q; want \"\"", got)
	}
	r.Header.Set("HX-Target", "#list")
	if got := htmx.Target(r); got != "#list" {
		t.Errorf("Target = %q; want #list", got)
	}
}

var hexTokenRE = regexp.MustCompile(`^[0-9a-f]{32}$`)

// TestCSRFIssueMiddleware_IssuesOnSafeMethods pins the double-submit
// cookie contract: a safe method with no existing cookie gets a fresh
// 128-bit hex token cookie with the JS-readable / Strict attributes;
// an existing cookie is left alone; unsafe methods never issue; and the
// next handler always runs. The Secure attribute is tested separately in
// TestCSRFIssueMiddleware_SecureAttribute.
func TestCSRFIssueMiddleware_IssuesOnSafeMethods(t *testing.T) {
	called := false
	h := htmx.CSRFIssueMiddleware("htmx-csrf")(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) { called = true }))

	// GET, no cookie → fresh cookie issued.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if !called {
		t.Fatal("next handler must run")
	}
	cks := rec.Result().Cookies()
	if len(cks) != 1 {
		t.Fatalf("want exactly 1 issued cookie; got %d", len(cks))
	}
	ck := cks[0]
	if ck.Name != "htmx-csrf" || !hexTokenRE.MatchString(ck.Value) {
		t.Errorf("cookie = %s=%q; want htmx-csrf=<32 hex>", ck.Name, ck.Value)
	}
	if ck.HttpOnly {
		t.Error("CSRF cookie must be JS-readable (HttpOnly=false)")
	}
	if ck.SameSite != http.SameSiteStrictMode || ck.Path != "/" {
		t.Errorf("cookie attrs wrong: SameSite=%v Path=%q", ck.SameSite, ck.Path)
	}

	// GET with an existing cookie → no new cookie.
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: "htmx-csrf", Value: "preexisting"})
	h.ServeHTTP(rec, req)
	if len(rec.Result().Cookies()) != 0 {
		t.Error("must not reissue when a cookie already exists")
	}

	// POST → no cookie issued (only GET/HEAD/OPTIONS issue).
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))
	if len(rec.Result().Cookies()) != 0 {
		t.Error("unsafe method must not issue a CSRF cookie")
	}
}

// TestCSRFIssueMiddleware_SecureAttribute verifies that the Secure flag on
// the issued CSRF cookie tracks the transport, not a hardcoded true (#1332):
//   - plain HTTP (r.TLS == nil, no X-Forwarded-Proto) → Secure=false
//   - TLS connection (r.TLS != nil) → Secure=true
//   - Reverse-proxy HTTPS (X-Forwarded-Proto: https) → Secure=true
func TestCSRFIssueMiddleware_SecureAttribute(t *testing.T) {
	h := htmx.CSRFIssueMiddleware("htmx-csrf")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))

	// Plain HTTP — r.TLS == nil, no X-Forwarded-Proto header.
	t.Run("plain HTTP → Secure=false", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		// Confirm neither TLS state nor proxy header is set.
		if req.TLS != nil {
			t.Fatal("precondition: r.TLS must be nil for plain-HTTP test")
		}
		h.ServeHTTP(rec, req)
		cks := rec.Result().Cookies()
		if len(cks) != 1 {
			t.Fatalf("want 1 cookie; got %d", len(cks))
		}
		if cks[0].Secure {
			t.Error("plain-HTTP request must produce Secure=false on the CSRF cookie")
		}
	})

	// TLS connection — r.TLS is populated.
	t.Run("TLS connection → Secure=true", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.TLS = &tls.ConnectionState{} // non-nil signals TLS
		h.ServeHTTP(rec, req)
		cks := rec.Result().Cookies()
		if len(cks) != 1 {
			t.Fatalf("want 1 cookie; got %d", len(cks))
		}
		if !cks[0].Secure {
			t.Error("TLS request must produce Secure=true on the CSRF cookie")
		}
	})

	// Reverse-proxy HTTPS — X-Forwarded-Proto: https, r.TLS == nil.
	t.Run("X-Forwarded-Proto: https → Secure=true", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("X-Forwarded-Proto", "https")
		h.ServeHTTP(rec, req)
		cks := rec.Result().Cookies()
		if len(cks) != 1 {
			t.Fatalf("want 1 cookie; got %d", len(cks))
		}
		if !cks[0].Secure {
			t.Error("X-Forwarded-Proto: https must produce Secure=true on the CSRF cookie")
		}
	})
}

// TestCSRFIssueMiddleware_CacheControl verifies Cache-Control hardening on the
// fresh-cookie branch (#1671 P1): a response that sets a freshly-minted token
// must carry "Cache-Control: private, no-store" so intermediaries cannot cache
// and replay it to a different client. Branches that do NOT issue a fresh cookie
// (cookie-already-present, unsafe method) must NOT add the header.
func TestCSRFIssueMiddleware_CacheControl(t *testing.T) {
	h := htmx.CSRFIssueMiddleware("htmx-csrf")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))

	// Fresh-cookie branch: GET with no cookie → Cache-Control must be set.
	t.Run("fresh cookie → Cache-Control: private, no-store", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		h.ServeHTTP(rec, req)
		cks := rec.Result().Cookies()
		if len(cks) != 1 {
			t.Fatalf("precondition: want 1 fresh cookie; got %d", len(cks))
		}
		if got := rec.Header().Get("Cache-Control"); got != "private, no-store" {
			t.Errorf("fresh-cookie branch: Cache-Control = %q; want \"private, no-store\"", got)
		}
	})

	// No-op branch: GET with existing cookie → no Cache-Control set by middleware.
	t.Run("existing cookie → no Cache-Control added", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.AddCookie(&http.Cookie{Name: "htmx-csrf", Value: "preexisting"})
		h.ServeHTTP(rec, req)
		if got := rec.Header().Get("Cache-Control"); got != "" {
			t.Errorf("no-op branch: unexpected Cache-Control = %q; want \"\"", got)
		}
	})

	// Unsafe method: POST → no cookie issued, no Cache-Control set.
	t.Run("unsafe method → no Cache-Control added", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))
		if got := rec.Header().Get("Cache-Control"); got != "" {
			t.Errorf("unsafe-method branch: unexpected Cache-Control = %q; want \"\"", got)
		}
	})
}

// TestCSRFIssueMiddleware_SecureAttributeUppercase verifies that the Secure
// flag on the issued CSRF cookie is set correctly when a reverse proxy sends
// the X-Forwarded-Proto value in uppercase (e.g. "HTTPS" as emitted by some
// AWS ALB and Apache configurations). This is a sibling of the lowercase test
// in TestCSRFIssueMiddleware_SecureAttribute (#1671 P2).
func TestCSRFIssueMiddleware_SecureAttributeUppercase(t *testing.T) {
	h := htmx.CSRFIssueMiddleware("htmx-csrf")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))

	// X-Forwarded-Proto: HTTPS (uppercase) — AWS ALB style.
	t.Run("X-Forwarded-Proto: HTTPS (uppercase) → Secure=true", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("X-Forwarded-Proto", "HTTPS")
		h.ServeHTTP(rec, req)
		cks := rec.Result().Cookies()
		if len(cks) != 1 {
			t.Fatalf("want 1 cookie; got %d", len(cks))
		}
		if !cks[0].Secure {
			t.Error("X-Forwarded-Proto: HTTPS (uppercase) must produce Secure=true on the CSRF cookie")
		}
	})

	// X-Forwarded-Proto: Http (mixed case) — also normalised.
	t.Run("X-Forwarded-Proto: Http (mixed case) → Secure=false", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("X-Forwarded-Proto", "Http")
		h.ServeHTTP(rec, req)
		cks := rec.Result().Cookies()
		if len(cks) != 1 {
			t.Fatalf("want 1 cookie; got %d", len(cks))
		}
		if cks[0].Secure {
			t.Error("X-Forwarded-Proto: Http (non-https) must produce Secure=false on the CSRF cookie")
		}
	})
}

// =============================================================================
// #2456: CSRFIssueMiddlewareWithOpts — trusted-proxy CIDR allowlist.
// isSecureRequest() trusts X-Forwarded-Proto unconditionally; with a
// TrustedProxyCIDRs list the middleware only honours the header from known
// proxy IPs, preventing a privileged MitM from downgrading the Secure flag.
// =============================================================================

// TestCSRFIssueMiddlewareWithOpts_TrustedCIDR asserts that when
// TrustedProxyCIDRs is configured, X-Forwarded-Proto: https produces
// Secure=true ONLY when the request comes from a trusted proxy IP (#2456).
func TestCSRFIssueMiddlewareWithOpts_TrustedCIDR(t *testing.T) {
	opts := htmx.CSRFIssueOpts{
		TrustedProxyCIDRs: []string{"127.0.0.1/32", "10.0.0.0/8"},
	}
	h := htmx.CSRFIssueMiddlewareWithOpts("htmx-csrf", opts)(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))

	// Request from trusted proxy (127.0.0.1) with X-Forwarded-Proto: https
	// → Secure=true.
	t.Run("trusted proxy → Secure=true", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("X-Forwarded-Proto", "https")
		h.ServeHTTP(rec, req)
		cks := rec.Result().Cookies()
		if len(cks) != 1 {
			t.Fatalf("want 1 cookie; got %d", len(cks))
		}
		if !cks[0].Secure {
			t.Error("trusted proxy with X-Forwarded-Proto: https must produce Secure=true (#2456)")
		}
	})

	// Request from untrusted IP (192.168.1.1) with X-Forwarded-Proto: https
	// → X-Forwarded-Proto must NOT be trusted → Secure=false.
	t.Run("untrusted proxy → Secure=false despite XFP: https", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = "192.168.1.1:12345"
		req.Header.Set("X-Forwarded-Proto", "https")
		h.ServeHTTP(rec, req)
		cks := rec.Result().Cookies()
		if len(cks) != 1 {
			t.Fatalf("want 1 cookie; got %d", len(cks))
		}
		if cks[0].Secure {
			t.Error("untrusted proxy must NOT produce Secure=true via X-Forwarded-Proto: https (#2456)")
		}
	})

	// Request from a 10.x.x.x IP (in the trusted /8 range) → Secure=true.
	t.Run("10.x.x.x in trusted CIDR → Secure=true", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = "10.2.3.4:56789"
		req.Header.Set("X-Forwarded-Proto", "https")
		h.ServeHTTP(rec, req)
		cks := rec.Result().Cookies()
		if len(cks) != 1 {
			t.Fatalf("want 1 cookie; got %d", len(cks))
		}
		if !cks[0].Secure {
			t.Error("IP in trusted CIDR with X-Forwarded-Proto: https must produce Secure=true (#2456)")
		}
	})
}

// TestCSRFIssueMiddlewareWithOpts_EmptyCIDRBehavesLikeBase asserts that
// CSRFIssueMiddlewareWithOpts with no TrustedProxyCIDRs behaves identically
// to CSRFIssueMiddleware (unconditional X-Forwarded-Proto trust — backward
// compatible default).
func TestCSRFIssueMiddlewareWithOpts_EmptyCIDRBehavesLikeBase(t *testing.T) {
	h := htmx.CSRFIssueMiddlewareWithOpts("htmx-csrf", htmx.CSRFIssueOpts{})(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))

	// Any remote addr with X-Forwarded-Proto: https → Secure=true (no filter).
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "203.0.113.1:9999" // routable public IP (not in any standard internal range)
	req.Header.Set("X-Forwarded-Proto", "https")
	h.ServeHTTP(rec, req)
	cks := rec.Result().Cookies()
	if len(cks) != 1 {
		t.Fatalf("want 1 cookie; got %d", len(cks))
	}
	if !cks[0].Secure {
		t.Error("empty TrustedProxyCIDRs must trust X-Forwarded-Proto unconditionally (#2456)")
	}
}

// TestCSRFConfigScript pins the inline-script contract: it embeds the
// header + cookie names, never contains a script-closing sequence, and
// jsSingleQuote escapes a backslash/quote in a non-default cookie name.
func TestCSRFConfigScript(t *testing.T) {
	s := htmx.CSRFConfigScript("htmx-csrf")
	if !strings.Contains(s, "HX-CSRF-Token") || !strings.Contains(s, "htmx-csrf") {
		t.Errorf("script must embed header + cookie name; got %q", s)
	}
	if strings.Contains(s, "</script>") {
		t.Error("script body must never contain </script>")
	}
	if !strings.Contains(s, "htmx:configRequest") {
		t.Error("script must hook htmx:configRequest")
	}
	// Non-default name with a single quote and backslash:
	// - jsRegexpEscape escapes \ to \\
	// - jsSingleQuote then escapes ' to \' and each \ to \\
	// Net result for "a'b\c" → regex "a'b\\c" → JS literal "a\'b\\\\c".
	weird := htmx.CSRFConfigScript("a'b\\c")
	if !strings.Contains(weird, `a\'b\\\\c`) {
		t.Errorf("jsRegexpEscape+jsSingleQuote must escape ' and \\ ; got %q", weird)
	}
}

// TestCSRFConfigScript_AttachesToDocumentNotBody pins the head-safety
// fix: the configRequest listener MUST attach to
// `document`, never to `document.body`. The generated shell drops this
// <script> in <head>, where document.body is still null at parse time, so
// document.body.addEventListener threw "Cannot read properties of null" —
// the listener never registered, HX-CSRF-Token was never sent, and every
// unsafe htmx request (including every UI delete) got 403. document is
// non-null in <head> and htmx:configRequest bubbles to it, so attaching to
// document makes the listener fire regardless of script placement.
func TestCSRFConfigScript_AttachesToDocumentNotBody(t *testing.T) {
	s := htmx.CSRFConfigScript("htmx-csrf")
	if strings.Contains(s, "document.body.addEventListener") {
		t.Errorf("CSRF script must NOT bind to document.body (null in <head> → TypeError → every UI delete 403); got %q", s)
	}
	if !strings.Contains(s, "document.addEventListener('htmx:configRequest'") {
		t.Errorf("CSRF script must attach the configRequest listener to `document` (head-safe); got %q", s)
	}
}
