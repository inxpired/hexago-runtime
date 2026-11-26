package middleware

import (
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestRequestID_OversizedInboundIDIsRejected asserts that an inbound
// X-Request-ID header longer than 128 bytes is not echoed. Instead a
// freshly generated ID is used so an attacker cannot stuff arbitrarily
// large strings into structured log entries.
//
// RED before fix: the oversized value was echoed verbatim.
// GREEN after fix: the oversized value is replaced by a fresh generated ID.
func TestRequestID_OversizedInboundIDIsRejected(t *testing.T) {
	var gotCtxID string
	h := RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCtxID = RequestIDFromContext(r.Context())
	}))
	oversized := strings.Repeat("a", requestIDMaxLen+1)
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set(RequestIDHeader, oversized)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	echoed := rec.Header().Get(RequestIDHeader)
	if echoed == oversized {
		t.Errorf("oversized inbound ID was echoed verbatim (len=%d)", len(echoed))
	}
	if gotCtxID == oversized {
		t.Errorf("oversized inbound ID was placed in context verbatim")
	}
	// The fallback should be a non-empty hex string.
	if len(echoed) == 0 {
		t.Errorf("no fallback ID generated")
	}
}

// TestRequestID_InvalidCharInboundIDIsRejected asserts that an inbound
// X-Request-ID containing characters outside [alnum/-/_] is rejected
// and replaced with a fresh generated ID.
//
// RED before fix: the hostile value (e.g. containing spaces/newlines
// for log injection) was echoed verbatim.
// GREEN after fix: it is replaced.
func TestRequestID_InvalidCharInboundIDIsRejected(t *testing.T) {
	cases := []string{
		"id with spaces",
		"id\nwith\nnewlines",
		"id\rwith\rcr",
		"id=with=equals",
		"id<with>brackets",
		"id\"with\"quotes",
	}
	for _, hostile := range cases {
		t.Run(hostile, func(t *testing.T) {
			var gotCtxID string
			h := RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotCtxID = RequestIDFromContext(r.Context())
			}))
			req := httptest.NewRequest("GET", "/", nil)
			req.Header.Set(RequestIDHeader, hostile)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			echoed := rec.Header().Get(RequestIDHeader)
			if echoed == hostile {
				t.Errorf("hostile ID %q was echoed verbatim", hostile)
			}
			if gotCtxID == hostile {
				t.Errorf("hostile ID %q was placed in context verbatim", hostile)
			}
		})
	}
}

// TestRequestID_ValidAlnumDashUnderscoreAccepted asserts that legitimate
// IDs (alnum, hyphens, underscores, within length limit) are still
// accepted and echoed — the guard must not break normal callers.
func TestRequestID_ValidAlnumDashUnderscoreAccepted(t *testing.T) {
	cases := []string{
		"abc123",
		"ABC-def_456",
		strings.Repeat("x", requestIDMaxLen), // exactly at limit
		"01234567890abcdef",
	}
	for _, valid := range cases {
		t.Run(valid, func(t *testing.T) {
			var gotCtxID string
			h := RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotCtxID = RequestIDFromContext(r.Context())
			}))
			req := httptest.NewRequest("GET", "/", nil)
			req.Header.Set(RequestIDHeader, valid)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if gotCtxID != valid {
				t.Errorf("valid ID %q was not honored; got %q", valid, gotCtxID)
			}
			if rec.Header().Get(RequestIDHeader) != valid {
				t.Errorf("valid ID %q not echoed in response header; got %q",
					valid, rec.Header().Get(RequestIDHeader))
			}
		})
	}
}

// TestNewRequestID_NonZeroOnSuccess asserts that newRequestID normally
// returns a non-zero (non-all-zeros) hex string — the crypto/rand path
// produces random bytes. This indirectly validates the non-zero fallback
// contract: the zero ID "00000000000000000000000000000000" must not be
// a valid output under normal conditions.
func TestNewRequestID_NonZeroOnSuccess(t *testing.T) {
	// Generate several IDs; all should be non-zero.
	for i := range 20 {
		id := newRequestID()
		if id == strings.Repeat("0", 32) {
			t.Errorf("iteration %d: newRequestID returned all-zero ID", i)
		}
		if len(id) != 32 {
			t.Errorf("iteration %d: ID length = %d, want 32", i, len(id))
		}
	}
}

// TestRequestIDValid_EmptyIsRejected asserts that an empty inbound ID
// is treated as absent (generates a fresh one) rather than echoed.
func TestRequestIDValid_EmptyIsRejected(t *testing.T) {
	if requestIDValid("") {
		t.Error("requestIDValid(\"\") = true, want false")
	}
}

// TestRequestIDValid_TooLongIsRejected asserts that values longer than
// requestIDMaxLen fail validation.
func TestRequestIDValid_TooLongIsRejected(t *testing.T) {
	s := strings.Repeat("a", requestIDMaxLen+1)
	if requestIDValid(s) {
		t.Errorf("requestIDValid(len=%d) = true, want false", len(s))
	}
}

// TestRequestIDValid_AtLimitIsAccepted asserts that a value of exactly
// requestIDMaxLen bytes passes validation (boundary check).
func TestRequestIDValid_AtLimitIsAccepted(t *testing.T) {
	s := strings.Repeat("a", requestIDMaxLen)
	if !requestIDValid(s) {
		t.Errorf("requestIDValid(len=%d) = false, want true", len(s))
	}
}

// TestDeadlineFromHeader_FarFutureDeadlineIsCapped is the security regression
// for #2793. A hostile or clock-skewed caller sending a far-future
// X-Deadline-Ms value (e.g. math.MaxInt64 milliseconds) must NOT receive an
// effectively-never deadline. The middleware MUST cap it to now+maxDeadlineRelative
// (24 h), symmetrically with the NATS extractDeadline guard.
//
// RED before fix: context.WithDeadline(ctx, time.UnixMilli(math.MaxInt64)) → year
// 292278994, ctx.Done() never fires on the deadline path.
// GREEN after fix: deadline is clamped to ≤ now+24h.
func TestDeadlineFromHeader_FarFutureDeadlineIsCapped(t *testing.T) {
	const headerName = "X-Deadline-Ms"

	// Use math.MaxInt64 milliseconds — year 292278994, clearly hostile.
	hostile := fmt.Sprintf("%d", int64(math.MaxInt64))

	before := time.Now()
	mw := DeadlineFromHeader(headerName, 0)
	var gotDeadline time.Time
	var deadlineSet bool
	handler := mw(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		gotDeadline, deadlineSet = r.Context().Deadline()
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(headerName, hostile)
	handler.ServeHTTP(httptest.NewRecorder(), req)

	if !deadlineSet {
		t.Fatal("#2793: context deadline not set at all for far-future header — expected a capped deadline")
	}

	// The applied deadline must be at most now+maxDeadlineRelative+1s (small
	// timing slack for test execution). It must NOT be anywhere near year 292278994.
	cap := before.Add(maxDeadlineRelative)
	slack := cap.Add(time.Second) // generous 1-second buffer for test execution
	if gotDeadline.After(slack) {
		t.Errorf("#2793: far-future deadline not capped: got %v, want ≤ %v (now+24h+1s)",
			gotDeadline, slack)
	}
}

// TestDeadlineFromHeader_LegitimateNearFutureIsNotCapped asserts that a
// reasonable deadline (e.g. 1 hour from now) is NOT clamped by the
// far-future cap — the cap must only fire on clearly unreasonable values.
func TestDeadlineFromHeader_LegitimateNearFutureIsNotCapped(t *testing.T) {
	const headerName = "X-Deadline-Ms"

	// 1 hour from now is well within the 24h cap.
	want := time.Now().Add(time.Hour)
	header := fmt.Sprintf("%d", want.UnixMilli())

	mw := DeadlineFromHeader(headerName, 0)
	var gotDeadline time.Time
	var deadlineSet bool
	handler := mw(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		gotDeadline, deadlineSet = r.Context().Deadline()
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(headerName, header)
	handler.ServeHTTP(httptest.NewRecorder(), req)

	if !deadlineSet {
		t.Fatal("1h deadline: context deadline should be set")
	}
	// Should be within 100ms of the requested value (not clamped earlier).
	diff := gotDeadline.Sub(want).Abs()
	if diff > 100*time.Millisecond {
		t.Errorf("1h deadline: got %v, want ~%v (diff=%v) — may have been incorrectly clamped",
			gotDeadline, want, diff)
	}
}
