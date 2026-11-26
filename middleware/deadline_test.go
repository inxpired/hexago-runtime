package middleware

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestDeadlineFromHeader_FutureDeadlineApplied asserts that a parseable
// X-Deadline-Ms header in the future results in a context deadline
// approximately equal to the header value.
func TestDeadlineFromHeader_FutureDeadlineApplied(t *testing.T) {
	const headerName = "X-Deadline-Ms"

	// Use a deadline 500ms in the future.
	want := time.Now().Add(500 * time.Millisecond)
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
		t.Fatal("context deadline not set when X-Deadline-Ms header present")
	}
	// Allow 50ms tolerance for test execution time.
	diff := gotDeadline.Sub(want).Abs()
	if diff > 50*time.Millisecond {
		t.Errorf("deadline mismatch: got %v, want ~%v (diff=%v)", gotDeadline, want, diff)
	}
}

// TestDeadlineFromHeader_FallbackApplied asserts that when the header
// is absent and fallback > 0, the context gets a deadline of
// approximately time.Now() + fallback.
func TestDeadlineFromHeader_FallbackApplied(t *testing.T) {
	const headerName = "X-Deadline-Ms"
	const fallback = 200 * time.Millisecond

	mw := DeadlineFromHeader(headerName, fallback)
	var gotDeadline time.Time
	var deadlineSet bool
	handler := mw(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		gotDeadline, deadlineSet = r.Context().Deadline()
	}))

	before := time.Now()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	// No X-Deadline-Ms header.
	handler.ServeHTTP(httptest.NewRecorder(), req)

	if !deadlineSet {
		t.Fatal("context deadline not set when fallback > 0 and header absent")
	}
	// The deadline should be within (before+fallback, before+fallback+50ms).
	wantMin := before.Add(fallback)
	wantMax := wantMin.Add(100 * time.Millisecond)
	if gotDeadline.Before(wantMin) || gotDeadline.After(wantMax) {
		t.Errorf("fallback deadline: got %v, want in [%v, %v]", gotDeadline, wantMin, wantMax)
	}
}

// TestDeadlineFromHeader_AbsentHeaderNoFallbackIsNoop asserts that
// when the header is absent and fallback == 0, the request context
// is passed through unchanged (no deadline set).
func TestDeadlineFromHeader_AbsentHeaderNoFallbackIsNoop(t *testing.T) {
	const headerName = "X-Deadline-Ms"

	mw := DeadlineFromHeader(headerName, 0)
	var deadlineSet bool
	handler := mw(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, deadlineSet = r.Context().Deadline()
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	handler.ServeHTTP(httptest.NewRecorder(), req)

	if deadlineSet {
		t.Error("context deadline should not be set when header absent and fallback=0")
	}
}

// TestDeadlineFromHeader_UnparseableHeaderFallsBack asserts that an
// unparseable header value triggers the fallback when fallback > 0,
// rather than rejecting the request or applying no deadline.
func TestDeadlineFromHeader_UnparseableHeaderFallsBack(t *testing.T) {
	const headerName = "X-Deadline-Ms"
	const fallback = 100 * time.Millisecond

	mw := DeadlineFromHeader(headerName, fallback)
	var deadlineSet bool
	handler := mw(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, deadlineSet = r.Context().Deadline()
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(headerName, "not-a-number")
	handler.ServeHTTP(httptest.NewRecorder(), req)

	if !deadlineSet {
		t.Error("context deadline should be set via fallback when header is unparseable and fallback > 0")
	}
}

// TestDeadlineFromHeader_UnparseableHeaderNoFallbackIsNoop asserts
// that an unparseable header with no fallback leaves the context
// unchanged (no deadline) and the request is not rejected.
func TestDeadlineFromHeader_UnparseableHeaderNoFallbackIsNoop(t *testing.T) {
	const headerName = "X-Deadline-Ms"

	mw := DeadlineFromHeader(headerName, 0)
	handlerCalled := false
	var deadlineSet bool
	handler := mw(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		handlerCalled = true
		_, deadlineSet = r.Context().Deadline()
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(headerName, "bad-value")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if !handlerCalled {
		t.Error("handler must be called even when header is unparseable and fallback=0")
	}
	if deadlineSet {
		t.Error("context deadline should not be set when header is unparseable and fallback=0")
	}
	if rec.Code != http.StatusOK {
		t.Errorf("status: got %d, want 200", rec.Code)
	}
}

// TestDeadlineFromHeader_PastDeadlineImmediatelyCancelled asserts that
// a deadline value that is already in the past results in an
// immediately-cancelled context (Deadline() returns a time in the past
// and Done() is already closed when the handler runs).
func TestDeadlineFromHeader_PastDeadlineImmediatelyCancelled(t *testing.T) {
	const headerName = "X-Deadline-Ms"

	// Use a deadline 1 second in the past.
	past := time.Now().Add(-1 * time.Second)
	header := fmt.Sprintf("%d", past.UnixMilli())

	mw := DeadlineFromHeader(headerName, 0)
	var ctxErr error
	handler := mw(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		// A past deadline means the context is already done on entry.
		ctxErr = r.Context().Err()
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(headerName, header)
	handler.ServeHTTP(httptest.NewRecorder(), req)

	if ctxErr == nil {
		t.Error("past deadline: expected context to be cancelled (Err != nil); got nil")
	}
}

// TestDeadlineFromHeader_HandlerReceivesDeadline_Approx500ms is the
// acceptance-level test from the issue spec: build a request with
// X-Deadline-Ms set ~500ms from now, pass through the middleware, and
// assert the handler context has a deadline ~500ms from now.
func TestDeadlineFromHeader_HandlerReceivesDeadline_Approx500ms(t *testing.T) {
	const headerName = "X-Deadline-Ms"

	// Pin a reference instant and compute the expected deadline.
	refNow := time.Now()
	wantDeadline := refNow.Add(500 * time.Millisecond)
	header := fmt.Sprintf("%d", wantDeadline.UnixMilli())

	mw := DeadlineFromHeader(headerName, 0)
	var gotDeadline time.Time
	var deadlineOK bool
	handler := mw(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		gotDeadline, deadlineOK = r.Context().Deadline()
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(headerName, header)
	handler.ServeHTTP(httptest.NewRecorder(), req)

	if !deadlineOK {
		t.Fatal("X-Deadline-Ms set to ~500ms from now: handler context has no deadline")
	}
	// Check that the deadline is within ±100ms of the expected value.
	diff := gotDeadline.Sub(wantDeadline).Abs()
	if diff > 100*time.Millisecond {
		t.Errorf("deadline ~500ms from now: got %v, want ~%v (diff=%v)", gotDeadline, wantDeadline, diff)
	}
}
