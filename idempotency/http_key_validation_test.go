package idempotency

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestIsValidKey_AcceptsLegalKeys asserts that well-formed idempotency keys
// (UUID, ULID, short ASCII, printable Unicode) pass validation.
//
// Design property: isValidKey must not reject any key a well-behaved client
// would generate under normal use.
func TestIsValidKey_AcceptsLegalKeys(t *testing.T) {
	cases := []struct {
		name string
		key  string
	}{
		{"uuid-v4", "550e8400-e29b-41d4-a716-446655440000"},
		{"ulid", "01ARZ3NDEKTSV4RRFFQ69G5FAV"},
		{"short-ascii", "abc123"},
		{"255-bytes", strings.Repeat("a", 255)},
		{"stripe-like", "idem_01234567890abcdef"},
		{"with-hyphens", "order-abc-def-xyz"},
		{"printable-symbols", "key!@#$%^&*()"},
		{"printable-unicode", "café-key"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !isValidKey(tc.key) {
				t.Errorf("isValidKey(%q) = false, want true (must accept well-formed key)", tc.key)
			}
		})
	}
}

// TestIsValidKey_RejectsLongKeys is the RED-before-GREEN regression test for
// issue #2753 (store-fill DoS via oversized Idempotency-Key). Before the fix,
// r.Header.Get(HTTPHeader) was used verbatim — a 256-byte (or 1 MB) key was
// stored without any length check, enabling an authenticated caller to fill
// the backing store.
//
// Design property: keys longer than maxKeyLen (255 bytes) MUST be rejected.
func TestIsValidKey_RejectsLongKeys(t *testing.T) {
	cases := []struct {
		name string
		key  string
	}{
		{"256-bytes", strings.Repeat("a", 256)},
		{"1kb", strings.Repeat("x", 1024)},
		{"1mb", strings.Repeat("z", 1<<20)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if isValidKey(tc.key) {
				t.Errorf("isValidKey(len=%d) = true, want false (must reject oversized key)", len(tc.key))
			}
		})
	}
}

// TestIsValidKey_RejectsControlChars is the RED-before-GREEN regression test
// for issue #2753 (binary-key footgun). Before the fix, control bytes
// (NUL, LF, CR, etc.) were stored verbatim and could:
//   - Confuse Redis key semantics (NUL is a key terminator in some clients)
//   - Craft collisions with the principal-scope separator (uid+"\x00"+key)
//   - Break SQL LIKE/equality comparisons in DB-backed stores
//
// Design property: any key containing a control character MUST be rejected.
func TestIsValidKey_RejectsControlChars(t *testing.T) {
	cases := []struct {
		name string
		key  string
	}{
		{"nul-byte", "key\x00value"},
		{"nul-only", "\x00"},
		{"newline", "key\nvalue"},
		{"carriage-return", "key\rvalue"},
		{"tab", "key\tvalue"},
		{"bel", "key\x07value"},
		{"del", "key\x7fvalue"},
		{"c1-control", "key\x80value"},
		{"c1-range-top", "key\x9fvalue"},
		{"nul-prefix-collision", "\x00collision"},
		{"nul-uid-separator", "user-A\x00order-123"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if isValidKey(tc.key) {
				t.Errorf("isValidKey(%q) = true, want false (must reject control chars)", tc.key)
			}
		})
	}
}

// TestIsValidKey_RejectsFormatChars is the RED-before-GREEN regression test
// for issue #3303 (silent idempotency-key dedup divergence via invisible
// Unicode Cf-category format characters). Before the fix, isValidKey only
// rejected C0/C1 control characters and DEL — format characters such as
// U+FEFF (BOM), U+200B (zero-width space), and U+00AD (soft hyphen) passed
// utf8.ValidRune and were accepted. A client that accidentally prepended a
// UTF-8 BOM to "order-123" produced a byte-distinct key that mapped to a
// SEPARATE store entry — both nominally-identical requests received
// firstTime=true and both executed, silently defeating dedup.
//
// Keys are constructed from explicit code points so the source stays pure
// ASCII: an invisible literal in source is unreviewable and easily mangled
// by editors/gofmt.
//
// Design property: any key containing a Unicode Cf-category (format) rune —
// invisible characters that cannot legitimately appear in an idempotency key —
// MUST be rejected so two keys differing only by an unseen format rune cannot
// diverge into distinct store entries.
func TestIsValidKey_RejectsFormatChars(t *testing.T) {
	cases := []struct {
		name string
		r    rune
	}{
		{"bom U+FEFF", 0xFEFF},
		{"zero-width-space U+200B", 0x200B},
		{"zero-width-joiner U+200D", 0x200D},
		{"soft-hyphen U+00AD", 0x00AD},
		{"left-to-right-mark U+200E", 0x200E},
		{"word-joiner U+2060", 0x2060},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Same defect whether the format rune is a prefix, an interior
			// character, or a suffix — assert all three positions.
			for _, key := range []string{
				string(tc.r) + "order-123",
				"order" + string(tc.r) + "123",
				"order-123" + string(tc.r),
			} {
				if isValidKey(key) {
					t.Errorf("isValidKey(%q) [U+%04X] = true, want false (must reject invisible Cf-category format chars, #3303)", key, tc.r)
				}
			}
		})
	}
}

// TestIsValidKey_RejectsInvalidUTF8 asserts that keys with invalid UTF-8
// byte sequences are rejected. Invalid UTF-8 can cause unpredictable
// behavior in backends that assume valid string encoding.
func TestIsValidKey_RejectsInvalidUTF8(t *testing.T) {
	cases := []struct {
		name string
		key  string
	}{
		{"lone-continuation-byte", "key\x80value"},
		{"overlong-encoding", "key\xc0\x80value"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if isValidKey(tc.key) {
				t.Errorf("isValidKey(%q) = true, want false (must reject invalid UTF-8)", tc.key)
			}
		})
	}
}

// TestHTTPMiddleware_LongKeyRejectedWith400 is the end-to-end regression test
// for issue #2753. The middleware must return 400 Bad Request for an
// oversized Idempotency-Key header value and must NOT forward the request to
// the wrapped handler or record the key in the store.
//
// Design property: a key longer than maxKeyLen (255 bytes) MUST be rejected
// at the middleware boundary — the store MUST remain empty.
func TestHTTPMiddleware_LongKeyRejectedWith400(t *testing.T) {
	store := NewMemoryStore()
	mw := HTTPMiddleware(store, time.Hour)
	handlerCalled := false
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		handlerCalled = true
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodPost, "/api/test", nil)
	req.Header.Set(HTTPHeader, strings.Repeat("a", 256)) // one byte over the limit
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("oversized key: status=%d want 400", rec.Code)
	}
	if handlerCalled {
		t.Errorf("handler must NOT be called for an oversized key")
	}
	if got := store.Len(); got != 0 {
		t.Errorf("store must remain empty for an oversized key; Len=%d", got)
	}
	// Response must be the documented JSON error shape.
	body := rec.Body.String()
	if !strings.Contains(body, `"error":"invalid idempotency key"`) {
		t.Errorf("body = %q, want JSON with 'invalid idempotency key'", body)
	}
}

// TestHTTPMiddleware_ControlCharKeyRejectedWith400 asserts that the middleware
// returns 400 for a key containing a NUL byte and does NOT store the key.
// A NUL byte in the raw Idempotency-Key could craft a collision with the
// principal-scope separator (uid+"\x00"+key) used by the auth-scoped path.
func TestHTTPMiddleware_ControlCharKeyRejectedWith400(t *testing.T) {
	store := NewMemoryStore()
	mw := HTTPMiddleware(store, time.Hour)
	handlerCalled := false
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		handlerCalled = true
		w.WriteHeader(http.StatusOK)
	}))

	cases := []struct {
		name string
		key  string
	}{
		{"nul-byte", "order\x00inject"},
		{"newline", "order\ninjected-header: value"},
		{"carriage-return", "order\r\ninject"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handlerCalled = false
			req := httptest.NewRequest(http.MethodPost, "/api/test", nil)
			req.Header.Set(HTTPHeader, tc.key)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != http.StatusBadRequest {
				t.Errorf("[%s] status=%d want 400", tc.name, rec.Code)
			}
			if handlerCalled {
				t.Errorf("[%s] handler must NOT be called for a control-char key", tc.name)
			}
			if got := store.Len(); got != 0 {
				t.Errorf("[%s] store must remain empty; Len=%d", tc.name, got)
			}
		})
	}
}

// TestHTTPMiddleware_ExactMaxLenKeyAccepted asserts the boundary: a key of
// exactly maxKeyLen (255) bytes is accepted and processed normally.
func TestHTTPMiddleware_ExactMaxLenKeyAccepted(t *testing.T) {
	store := NewMemoryStore()
	mw := HTTPMiddleware(store, time.Hour)
	handlerCalled := false
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		handlerCalled = true
		w.WriteHeader(http.StatusCreated)
	}))

	req := httptest.NewRequest(http.MethodPost, "/api/test", nil)
	req.Header.Set(HTTPHeader, strings.Repeat("b", maxKeyLen)) // exactly at the limit
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Errorf("key at max len: status=%d want 201", rec.Code)
	}
	if !handlerCalled {
		t.Errorf("handler must be called for a key at exactly maxKeyLen")
	}
	if got := store.Len(); got != 1 {
		t.Errorf("store.Len=%d want 1 (key must be recorded)", got)
	}
}

// TestHTTPMiddleware_InvalidKeyResponseHasNosniff asserts that the 400
// response for an invalid key also carries X-Content-Type-Options: nosniff,
// consistent with the other error responses from the middleware.
func TestHTTPMiddleware_InvalidKeyResponseHasNosniff(t *testing.T) {
	store := NewMemoryStore()
	mw := HTTPMiddleware(store, time.Hour)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodPost, "/api/test", nil)
	req.Header.Set(HTTPHeader, strings.Repeat("a", 256))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	got := rec.Header().Get("X-Content-Type-Options")
	if got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}
	ct := rec.Header().Get("Content-Type")
	if ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
}
