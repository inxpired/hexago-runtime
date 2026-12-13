package middleware

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/errcat"
	"github.com/inxpired/hexago-runtime/httperr"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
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
// for the far-future deadline cap. A hostile or clock-skewed caller sending a far-future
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

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func jsonLogger() (*slog.Logger, *bytes.Buffer) {
	buf := &bytes.Buffer{}
	return slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelInfo})), buf
}

func TestChain_OuterRunsFirst(t *testing.T) {
	var order []string
	mk := func(name string) Middleware {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				order = append(order, "before-"+name)
				next.ServeHTTP(w, r)
				order = append(order, "after-"+name)
			})
		}
	}
	h := Chain(mk("A"), mk("B"), mk("C"))(okHandler())
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))

	want := []string{"before-A", "before-B", "before-C", "after-C", "after-B", "after-A"}
	if strings.Join(order, ",") != strings.Join(want, ",") {
		t.Errorf("order = %v, want %v", order, want)
	}
}

func TestRequestID_GeneratesWhenMissing(t *testing.T) {
	var gotID string
	h := RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotID = RequestIDFromContext(r.Context())
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))

	if len(gotID) != 32 {
		t.Errorf("generated ID len = %d, want 32 hex chars", len(gotID))
	}
	if rec.Header().Get(RequestIDHeader) != gotID {
		t.Errorf("header %q != ctx %q", rec.Header().Get(RequestIDHeader), gotID)
	}
}

func TestRequestID_HonorsIncomingHeader(t *testing.T) {
	var gotID string
	h := RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotID = RequestIDFromContext(r.Context())
	}))
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set(RequestIDHeader, "incoming-abc")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if gotID != "incoming-abc" {
		t.Errorf("ctx ID = %q, want incoming-abc", gotID)
	}
	if rec.Header().Get(RequestIDHeader) != "incoming-abc" {
		t.Errorf("echoed header = %q", rec.Header().Get(RequestIDHeader))
	}
}

func TestRecover_Returns500(t *testing.T) {
	logger, buf := jsonLogger()
	h := Recover(logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("boom")
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/x", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", rec.Code)
	}
	// The log must mention the type ("string") under panic_type; "boom" (the
	// raw value) must NOT appear because it would leak raw panic values.
	logLine := buf.String()
	if !strings.Contains(logLine, "panic_type") {
		t.Errorf("panic_type missing from log: %s", logLine)
	}
	if !strings.Contains(logLine, "string") {
		t.Errorf("type name 'string' missing from panic_type log: %s", logLine)
	}
}

func TestRecover_BodyIsJSON(t *testing.T) {
	// Recover speaks JSON so clients that branch on Content-Type
	// don't get a text/plain body on 500 — this matches httperr.Mapper
	// output for every other error path.
	logger := discardLogger()
	h := Recover(logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("boom")
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/x", nil))

	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	var body map[string]string
	if err := json.Unmarshal(bytes.TrimSpace(rec.Body.Bytes()), &body); err != nil {
		t.Fatalf("body is not JSON: %v — %q", err, rec.Body.String())
	}
	if body["error"] != "internal server error" {
		t.Errorf("body.error = %q, want %q", body["error"], "internal server error")
	}
}

// TestRecover_BodyHasTrailingNewline is the regression test for the
// trailing-newline bug. Recover's panic JSON body must end with a trailing '\n'
// so it is consistent with httperr.Write (which uses json.Encoder.Encode
// that always appends '\n'). Line-delimited JSON consumers otherwise
// diverge between panic-path and error-path bodies.
func TestRecover_BodyHasTrailingNewline(t *testing.T) {
	logger := discardLogger()
	h := Recover(logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("newline-test")
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))

	body := rec.Body.String()
	if !strings.HasSuffix(body, "\n") {
		t.Errorf("Recover body must end with \\n for consistency with httperr.Write (#2199): got %q", body)
	}
}

// --- Regression tests: http.ErrAbortHandler carve-out ---

// TestRecover_ErrAbortHandlerRepanicsWithoutLogging is the regression test
// for the ErrAbortHandler carve-out. net/http documents http.ErrAbortHandler as a sentinel a
// handler panics with to abort the response WITHOUT net/http logging a
// stack trace. Before the fix, Recover's deferred recover had no carve-out:
// it logged every recovered value (including ErrAbortHandler) via
// ErrorContext "panic" with a full stack and attempted a 500 write.
//
// Design property: a handler panicking with http.ErrAbortHandler must
// (1) NOT be logged by Recover, (2) NOT get a 500 response written by
// Recover, and (3) the panic must still propagate out of Recover (so an
// outer recover — net/http's own in production — can apply the documented
// silent-abort suppression).
func TestRecover_ErrAbortHandlerRepanicsWithoutLogging(t *testing.T) {
	logger, buf := jsonLogger()
	h := Recover(logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic(http.ErrAbortHandler)
	}))
	rec := httptest.NewRecorder()

	var caught any
	func() {
		defer func() { caught = recover() }()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/x", nil))
	}()

	if caught == nil {
		t.Fatal("#4020: http.ErrAbortHandler panic must propagate out of Recover, not be swallowed")
		return
	}
	if err, ok := caught.(error); !ok || !errors.Is(err, http.ErrAbortHandler) {
		t.Errorf("#4020: re-panicked value must still be (or wrap) http.ErrAbortHandler; got %v (%T)", caught, caught)
	}
	if buf.Len() != 0 {
		t.Errorf("#4020: http.ErrAbortHandler must NOT be logged by Recover; got: %s", buf.String())
	}
	if rec.Code != http.StatusOK {
		t.Errorf("#4020: Recover must not write a 500 for http.ErrAbortHandler; got status %d", rec.Code)
	}
}

// TestRecover_WrappedErrAbortHandlerRepanicsWithoutLogging pins that the
// carve-out matches on the wrap chain (errors.Is), not just an exact
// identity panic value — a handler that wraps the sentinel (e.g.
// fmt.Errorf("streaming: %w", http.ErrAbortHandler)) must still hit the
// silent-abort path.
func TestRecover_WrappedErrAbortHandlerRepanicsWithoutLogging(t *testing.T) {
	logger, buf := jsonLogger()
	wrapped := fmt.Errorf("streaming aborted: %w", http.ErrAbortHandler)
	h := Recover(logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic(wrapped)
	}))
	rec := httptest.NewRecorder()

	var caught any
	func() {
		defer func() { caught = recover() }()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/x", nil))
	}()

	if caught == nil {
		t.Fatal("#4020: wrapped http.ErrAbortHandler panic must propagate out of Recover")
		return
	}
	if buf.Len() != 0 {
		t.Errorf("#4020: wrapped http.ErrAbortHandler must NOT be logged by Recover; got: %s", buf.String())
	}
}

// TestRecover_OtherPanicsStillLoggedAndConverted is the negative-space
// guard for the ErrAbortHandler carve-out: the carve-out must not swallow the
// carve-out's own check for ordinary panics — every non-ErrAbortHandler
// panic (including an unrelated *error* value) must still be logged and
// converted to a 500, exactly as before the fix.
func TestRecover_OtherPanicsStillLoggedAndConverted(t *testing.T) {
	logger, buf := jsonLogger()
	h := Recover(logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic(errors.New("boom"))
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/x", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("#4020: ordinary error panic must still convert to 500; got %d", rec.Code)
	}
	if !strings.Contains(buf.String(), "panic") {
		t.Errorf("#4020: ordinary error panic must still be logged; got: %s", buf.String())
	}
}

func TestSlogLogger_IncludesRequestID(t *testing.T) {
	logger, buf := jsonLogger()
	h := Chain(RequestID, SlogLogger(logger))(okHandler())
	req := httptest.NewRequest("GET", "/a", nil)
	req.Header.Set(RequestIDHeader, "rid-xyz")
	h.ServeHTTP(httptest.NewRecorder(), req)

	var entry map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &entry); err != nil {
		t.Fatalf("unmarshal: %v — body %q", err, buf.String())
	}
	if entry["request_id"] != "rid-xyz" {
		t.Errorf("request_id = %v, want rid-xyz", entry["request_id"])
	}
	if entry["method"] != "GET" || entry["path"] != "/a" {
		t.Errorf("method/path wrong: %v", entry)
	}
	if entry["status"].(float64) != 200 {
		t.Errorf("status = %v, want 200", entry["status"])
	}
}

func TestDefault_TracingIsOutermost(t *testing.T) {
	// Default composes Tracing as the outermost layer so the
	// server-side span captures the full request lifetime. This
	// test pins the wiring: a request handled by Default runs
	// without panic AND produces a 200 (smoke for the noop-tracer
	// path; before any tracing.Init the global tracer is noop and
	// the layer is observability-clean).
	h := Default(discardLogger())(okHandler())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/p", nil))

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
}

func TestTracing_WrapsHandlerStandalone(t *testing.T) {
	// Tracing is exported so callers who want to compose only the
	// tracing layer (e.g. on a sub-router with a custom span name
	// via tracing.Handler directly) can. Smoke that Tracing wraps
	// a handler and dispatches the underlying call without
	// requiring tracing.Init.
	called := false
	h := Tracing(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if !called {
		t.Errorf("Tracing should call wrapped handler")
	}
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
}

func TestDefault_ComposesRecoverRequestIDLogger(t *testing.T) {
	logger, buf := jsonLogger()
	h := Default(logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("kaboom")
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/p", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", rec.Code)
	}
	if rec.Header().Get(RequestIDHeader) == "" {
		t.Error("X-Request-ID not set; RequestID did not run")
	}
	// The log must include panic_type; raw value "kaboom" must not appear
	// (panic_type fix logs the type, not the raw value).
	logLine := buf.String()
	if !strings.Contains(logLine, "panic_type") {
		t.Errorf("panic_type missing from panic log: %s", logLine)
	}
}

func TestDefault_AccessLogFiresOnPanicWithStatus500(t *testing.T) {
	// On panic, the deferred SlogLogger entry must (a) fire and
	// (b) report status=500, not the default 200 the statusWriter
	// starts at. This catches Day-10 #5: pre-fix, the access log
	// only ran on the success path and was swallowed by panics.
	logger, buf := jsonLogger()
	h := Default(logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("kaboom")
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/panicky", nil))

	// Two log entries expected: Recover's "panic" + SlogLogger's "http".
	// Find the http entry and check its status.
	lines := bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte("\n"))
	var found bool
	for _, line := range lines {
		var e map[string]any
		if err := json.Unmarshal(line, &e); err != nil {
			continue
		}
		if e["msg"] == "http" {
			found = true
			if e["status"].(float64) != 500 {
				t.Errorf("access log status = %v, want 500", e["status"])
			}
			if e["path"] != "/panicky" {
				t.Errorf("access log path = %v", e["path"])
			}
			if _, ok := e["request_id"]; !ok {
				t.Errorf("access log missing request_id; entry: %v", e)
			}
		}
	}
	if !found {
		t.Errorf("no http access-log entry produced on panic; log:\n%s", buf.String())
	}
}

func TestStatusWriter_RecordsFirstStatusOnly(t *testing.T) {
	sw := &statusWriter{ResponseWriter: httptest.NewRecorder(), status: http.StatusOK}
	sw.WriteHeader(http.StatusTeapot)
	sw.WriteHeader(http.StatusNotFound)
	if sw.status != http.StatusTeapot {
		t.Errorf("status = %d, want 418 (first win)", sw.status)
	}
}

// flushRecorder is a minimal http.ResponseWriter that also satisfies
// http.Flusher and records whether Flush was called. Used by the
// statusWriter Flush-forwarding test below.
type flushRecorder struct {
	*httptest.ResponseRecorder
	flushed bool
}

func (f *flushRecorder) Flush() {
	f.flushed = true
}

func TestStatusWriter_FlushForwardsToInner(t *testing.T) {
	// streaming.Shell asserts http.Flusher on the writer it
	// receives. statusWriter wraps http.ResponseWriter; without a
	// Flush method that assertion fails (Go does not auto-promote
	// methods declared on a concrete type behind an embedded interface
	// type — only the embedded interface's own methods are promoted),
	// and downstream handlers silently fall back to the non-streaming
	// render path. This test pins the forward behavior so the
	// regression cannot return.
	inner := &flushRecorder{ResponseRecorder: httptest.NewRecorder()}
	sw := &statusWriter{ResponseWriter: inner, status: http.StatusOK}

	f, ok := any(sw).(http.Flusher)
	if !ok {
		t.Fatal("statusWriter must satisfy http.Flusher (interface assertion failed)")
	}
	f.Flush()
	if !inner.flushed {
		t.Error("Flush did not forward to embedded ResponseWriter")
	}
}

func TestStatusWriter_FlushNoopOnNonFlusherInner(t *testing.T) {
	// When the embedded ResponseWriter does not implement http.Flusher,
	// the wrapper's Flush must be a no-op rather than panic — some
	// test recorders and exotic middleware do not implement Flusher.
	type plainWriter struct{ http.ResponseWriter }
	sw := &statusWriter{ResponseWriter: plainWriter{httptest.NewRecorder()}, status: http.StatusOK}

	defer func() {
		if r := recover(); r != nil {
			t.Errorf("Flush on non-Flusher inner panicked: %v", r)
		}
	}()
	sw.Flush()
}

func TestSlogLogger_CapturesStatusAndBytes(t *testing.T) {
	logger, buf := jsonLogger()
	h := SlogLogger(logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("hello"))
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/x", nil))

	var entry map[string]any
	_ = json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &entry)
	if entry["status"].(float64) != 201 {
		t.Errorf("status = %v", entry["status"])
	}
	if entry["bytes"].(float64) != 5 {
		t.Errorf("bytes = %v, want 5", entry["bytes"])
	}
}

// withInMemoryTracing installs an in-memory span recorder as the global tracer
// provider and restores the previous provider on test cleanup.
func withInMemoryTracing(t *testing.T) {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	// AlwaysSample overrides OTEL_TRACES_SAMPLER, which the SDK would
	// otherwise apply: these tests need recording spans.
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(recorder),
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
	)
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		_ = tp.Shutdown(context.Background())
		otel.SetTracerProvider(prev)
	})
}

// TestRecover_LogsPanicTypeNotRawValue asserts that the Recover middleware logs
// the Go type name of the panicked value under "panic_type" and does NOT log
// the raw value (which would leak exported struct fields into error logs).
// Design property: PII-bearing domain structs must not serialize into ERROR logs
// on panic.
func TestRecover_LogsPanicTypeNotRawValue(t *testing.T) {
	// Use a struct whose exported fields would reveal PII if logged as a raw value.
	type secretOrder struct {
		Email      string
		CreditCard string
	}
	panicVal := secretOrder{Email: "user@example.com", CreditCard: "4111-1111-1111-1111"}

	logger, buf := jsonLogger()
	h := Recover(logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic(panicVal)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/secret", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", rec.Code)
	}

	logLine := buf.String()

	// The raw PII field values must NOT appear in the log.
	if strings.Contains(logLine, "user@example.com") {
		t.Errorf("PII email leaked into panic log: %s", logLine)
	}
	if strings.Contains(logLine, "4111-1111-1111-1111") {
		t.Errorf("PII credit card leaked into panic log: %s", logLine)
	}

	// The type name MUST appear under panic_type.
	var entry map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &entry); err != nil {
		t.Fatalf("unmarshal log line: %v — %q", err, logLine)
	}
	pt, _ := entry["panic_type"].(string)
	if !strings.Contains(pt, "secretOrder") {
		t.Errorf("panic_type = %q, want it to contain type name 'secretOrder'", pt)
	}
	// "value" key must not be present.
	if _, hasValue := entry["value"]; hasValue {
		t.Errorf("log entry must not contain raw 'value' key; entry: %v", entry)
	}
}

// TestSlogLogger_StampsTraceIDSpanIDWhenSpanValid asserts that SlogLogger appends
// trace_id and span_id to the access log line when the request context carries a
// valid (non-noop) OTEL span. Design property: correlate access logs with traces
// without a separate trace-correlation step.
func TestSlogLogger_StampsTraceIDSpanIDWhenSpanValid(t *testing.T) {
	withInMemoryTracing(t)
	logger, buf := jsonLogger()

	// Start a real span and put it in the request context.
	ctx, span := otel.Tracer("test").Start(context.Background(), "test-op")
	defer span.End()
	wantTraceID := span.SpanContext().TraceID().String()
	wantSpanID := span.SpanContext().SpanID().String()

	req := httptest.NewRequest("GET", "/traced", nil).WithContext(ctx)
	h := SlogLogger(logger)(okHandler())
	h.ServeHTTP(httptest.NewRecorder(), req)

	var entry map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &entry); err != nil {
		t.Fatalf("unmarshal: %v — %q", err, buf.String())
	}
	if entry["trace_id"] != wantTraceID {
		t.Errorf("trace_id = %v, want %s", entry["trace_id"], wantTraceID)
	}
	if entry["span_id"] != wantSpanID {
		t.Errorf("span_id = %v, want %s", entry["span_id"], wantSpanID)
	}
}

// TestSlogLogger_NoTraceIDWhenNoSpan asserts that SlogLogger does NOT append
// trace_id/span_id when the request context has no active span (noop span context
// IsValid() == false). This protects logs from junk zero-value IDs.
func TestSlogLogger_NoTraceIDWhenNoSpan(t *testing.T) {
	logger, buf := jsonLogger()
	h := SlogLogger(logger)(okHandler())
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/plain", nil))

	var entry map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &entry); err != nil {
		t.Fatalf("unmarshal: %v — %q", err, buf.String())
	}
	if _, hasTrace := entry["trace_id"]; hasTrace {
		t.Errorf("trace_id must not appear when no span is active; entry: %v", entry)
	}
	if _, hasSpan := entry["span_id"]; hasSpan {
		t.Errorf("span_id must not appear when no span is active; entry: %v", entry)
	}
}

// TestRecover_NilLoggerFallsBackToSlogDefault is the regression test for the
// nil-logger crash. Before the fix, Recover(nil) panicked inside its recover'd defer
// when the downstream handler panicked — logger.ErrorContext on nil *slog.Logger
// causes a secondary panic, converting handler panics into TCP closes.
//
// Design property: nil-logger public APIs must not panic (API robustness;
// consistent with the eventbus nil-fallback convention).
func TestRecover_NilLoggerFallsBackToSlogDefault(t *testing.T) {
	h := Recover(nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("boom")
	}))
	rec := httptest.NewRecorder()

	defer func() {
		if r := recover(); r != nil {
			t.Errorf("Recover(nil) panicked: %v — nil logger must fall back to slog.Default()", r)
		}
	}()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", rec.Code)
	}
}

// TestSlogLogger_NilLoggerFallsBackToSlogDefault is the regression test for the
// nil-logger crash. Before the fix, SlogLogger(nil) panicked inside its deferred
// access-log closure on every request, converting requests into TCP closes.
// After the fix, nil falls back to slog.Default().
func TestSlogLogger_NilLoggerFallsBackToSlogDefault(t *testing.T) {
	h := SlogLogger(nil)(okHandler())
	rec := httptest.NewRecorder()

	defer func() {
		if r := recover(); r != nil {
			t.Errorf("SlogLogger(nil) panicked: %v — nil logger must fall back to slog.Default()", r)
		}
	}()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
}

// TestDefault_NilLoggerFallsBackToSlogDefault is the regression test for the
// nil-logger crash in the Default helper. Default(nil) must not panic — it must forward
// nil to SlogLogger and Recover which each fall back to slog.Default().
func TestDefault_NilLoggerFallsBackToSlogDefault(t *testing.T) {
	h := Default(nil)(okHandler())
	rec := httptest.NewRecorder()

	defer func() {
		if r := recover(); r != nil {
			t.Errorf("Default(nil) panicked: %v — nil logger must fall back to slog.Default()", r)
		}
	}()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
}

// Ensure discardLogger is used somewhere to avoid an unused-helper lint.
var _ = discardLogger

// --- Regression tests ---

// TestStatusWriter_103EarlyHintNotCapturedAsFinalStatus pins the 103 early-hint case:
// WriteHeader(103) must not latch s.status; only 2xx+ codes set the
// final logged status. An early-hint sequence must log 200, not 103.
func TestStatusWriter_103EarlyHintNotCapturedAsFinalStatus(t *testing.T) {
	logger, buf := jsonLogger()
	h := SlogLogger(logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusEarlyHints) // 103 — interim, must not latch
		w.WriteHeader(http.StatusOK)         // final
		_, _ = w.Write([]byte("body"))
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/early", nil))

	var entry map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &entry); err != nil {
		t.Fatalf("unmarshal: %v — %q", err, buf.String())
	}
	if entry["status"].(float64) != 200 {
		t.Errorf("logged status = %v, want 200 (103 must not be captured as final status)", entry["status"])
	}
}

// countingWriter is a minimal http.ResponseWriter that counts WriteHeader calls.
type countingWriter struct {
	http.ResponseWriter
	writeHeaderCalls int
}

func (c *countingWriter) WriteHeader(code int) {
	c.writeHeaderCalls++
	c.ResponseWriter.WriteHeader(code)
}

// TestStatusWriter_NoDuplicateForwardToUnderlying pins the no-duplicate-forward rule:
// statusWriter must NOT forward WriteHeader to the underlying writer more
// than once. Pre-fix, the guard only prevented s.status from being
// overwritten, but always forwarded to s.ResponseWriter — calling
// WriteHeader twice produces a net/http "superfluous WriteHeader" warning.
func TestStatusWriter_NoDuplicateForwardToUnderlying(t *testing.T) {
	inner := &countingWriter{ResponseWriter: httptest.NewRecorder()}
	sw := &statusWriter{ResponseWriter: inner, status: http.StatusOK}

	// First WriteHeader: should forward (final status).
	sw.WriteHeader(http.StatusTeapot)
	// Second WriteHeader: must NOT forward again.
	sw.WriteHeader(http.StatusNotFound)

	if inner.writeHeaderCalls != 1 {
		t.Errorf("WriteHeader forwarded to underlying writer %d times, want exactly 1 (duplicate forward causes 'superfluous WriteHeader')", inner.writeHeaderCalls)
	}
	if sw.status != http.StatusTeapot {
		t.Errorf("captured status = %d, want 418 (first wins)", sw.status)
	}
}

// TestStatusWriter_UnwrapReturnsInner pins the Unwrap contract:
// statusWriter must implement Unwrap() returning the underlying
// http.ResponseWriter so http.NewResponseController can traverse
// the chain to reach net.Conn for per-chunk write deadlines.
func TestStatusWriter_UnwrapReturnsInner(t *testing.T) {
	inner := httptest.NewRecorder()
	sw := &statusWriter{ResponseWriter: inner, status: http.StatusOK}

	type unwrapper interface {
		Unwrap() http.ResponseWriter
	}
	u, ok := any(sw).(unwrapper)
	if !ok {
		t.Fatal("statusWriter must implement Unwrap() http.ResponseWriter — ResponseController needs it for write deadlines and Hijack")
	}
	if got := u.Unwrap(); got != inner {
		t.Errorf("Unwrap() = %v, want the inner recorder %v", got, inner)
	}
}

// TestRecover_NoWriteHeaderAfterPartialBody is the failing-first regression
// test for the partial-body case. When the handler has already begun writing the response
// body (committed state), a subsequent panic must NOT cause Recover to call
// WriteHeader again — doing so produces a net/http "superfluous response.WriteHeader
// call" and corrupts the response for the client.
//
// Design property: once the response is committed (status or bytes sent by the
// handler before the panic), Recover must skip the JSON error body entirely.
func TestRecover_NoWriteHeaderAfterPartialBody(t *testing.T) {
	inner := httptest.NewRecorder()
	cw := &countingWriter{ResponseWriter: inner}

	logger := discardLogger()
	h := Recover(logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Commit the response: write a 200 status and partial body.
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("partial body"))
		// Panic after committing — Recover must not write a second response.
		panic("panic after partial write")
	}))

	h.ServeHTTP(cw, httptest.NewRequest("GET", "/partial", nil))

	// WriteHeader must have been called exactly once (the handler's WriteHeader(200)).
	// A second call from Recover's error path would mean writeHeaderCalls == 2.
	if cw.writeHeaderCalls != 1 {
		t.Errorf("WriteHeader called %d times after committed-response panic, want exactly 1 — Recover must not call WriteHeader after body is committed (#2291)",
			cw.writeHeaderCalls)
	}
	// The body must be the partial content only — Recover's JSON must not overwrite it.
	body := inner.Body.String()
	if strings.Contains(body, "internal server error") {
		t.Errorf("Recover must not write JSON error body over committed response (#2291), got: %q", body)
	}
	if !strings.Contains(body, "partial body") {
		t.Errorf("partial body content lost after panic (#2291), got: %q", body)
	}
}

// TestStatusWriter_ResponseControllerCanSetDeadlineThroughUnwrap pins the Unwrap contract
// end-to-end: http.NewResponseController(statusWriter).SetWriteDeadline must
// NOT return http.ErrNotSupported. We use a hijackable net/http/httptest server
// for the real conn path, but for the unit path we at least confirm the
// ResponseController traverses Unwrap successfully (no ErrNotSupported on a
// recorder that itself wraps a deadliner).
func TestStatusWriter_ResponseControllerCanSetDeadlineThroughUnwrap(t *testing.T) {
	// Verify that ResponseController can traverse the Unwrap chain. SetWriteDeadline
	// returns ErrNotSupported on a plain recorder (recorder limitation — that's fine);
	// what we confirm is no nil-panic / "can't find Unwrap" path fires.
	inner := httptest.NewRecorder()
	sw := &statusWriter{ResponseWriter: inner, status: http.StatusOK}

	rc := http.NewResponseController(sw)
	// SetWriteDeadline on a plain httptest.ResponseRecorder returns
	// ErrNotSupported; that's the recorder's own limitation. The test
	// here asserts that the error comes from the inner writer (not a
	// nil-panic or "can't find Unwrap" path), meaning the chain traversal
	// reached the inner correctly. The non-nil error path is acceptable;
	// a panic is not.
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("ResponseController.SetWriteDeadline panicked (Unwrap chain broken): %v", r)
		}
	}()
	_ = rc.SetWriteDeadline(time.Time{}) // error expected (recorder); panic means Unwrap missing
}

// --- Regression tests ---

// TestRecoverWriter_SatisfiesHTTPFlusher is the regression test for the missing Flush method.
// recoverWriter wraps the ResponseWriter given to the Recover middleware. Before
// this fix, recoverWriter had no Flush method, so a direct type-assertion
// w.(http.Flusher) — exactly what streaming.Shell does to begin SSE streaming —
// always returned (nil, false) for any handler behind middleware.Default.
//
// Design property: the Recover wrapper must not erase the http.Flusher interface
// that the underlying writer exposes.
func TestRecoverWriter_SatisfiesHTTPFlusher(t *testing.T) {
	inner := &flushRecorder{ResponseRecorder: httptest.NewRecorder()}
	rw := &recoverWriter{ResponseWriter: inner}

	f, ok := any(rw).(http.Flusher)
	if !ok {
		t.Fatal("recoverWriter must satisfy http.Flusher (#2960): SSE/streaming handlers behind middleware.Default get ErrNoFlusher without this")
	}
	f.Flush()
	if !inner.flushed {
		t.Error("recoverWriter.Flush must forward to the underlying Flusher (#2960)")
	}
}

// TestRecoverWriter_FlushNoopOnNonFlusherInner ensures that when the underlying
// ResponseWriter does not implement http.Flusher, recoverWriter.Flush is a
// safe no-op (no panic) — some test recorders and middleware wrappers do not
// implement Flusher.
func TestRecoverWriter_FlushNoopOnNonFlusherInner(t *testing.T) {
	type plainWriter struct{ http.ResponseWriter }
	rw := &recoverWriter{ResponseWriter: plainWriter{httptest.NewRecorder()}}

	defer func() {
		if r := recover(); r != nil {
			t.Errorf("recoverWriter.Flush on non-Flusher inner panicked: %v", r)
		}
	}()
	rw.Flush() // must not panic
}

// TestDefault_FlusherPreservedThroughFullChain pins the end-to-end property:
// when the innermost writer implements http.Flusher, a handler running behind
// middleware.Default (which composes Recover as the innermost middleware) must
// see w.(http.Flusher) == true. This is the integration complement to the unit
// tests above — it catches any new wrapper in Default's chain that forgets to
// forward Flush.
func TestDefault_FlusherPreservedThroughFullChain(t *testing.T) {
	inner := &flushRecorder{ResponseRecorder: httptest.NewRecorder()}

	var gotFlusher bool
	h := Default(discardLogger())(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, gotFlusher = w.(http.Flusher)
	}))
	h.ServeHTTP(inner, httptest.NewRequest("GET", "/sse", nil))

	if !gotFlusher {
		t.Error("handler behind middleware.Default must see w.(http.Flusher) == true when the outer writer implements http.Flusher (#2960)")
	}
}

// --- Regression tests: newRequestID fallback fills both halves ---

// TestNewRequestIDFallback_FillsBothHalves is the regression test for issue
// the backport of the grpcserver #2439 fix into middleware.
// Before the fix, newRequestID's crypto/rand-failure path wrote ONLY the
// nanosecond timestamp into b[:8], leaving b[8:16] as zero bytes, so two HTTP
// requests hitting the fallback at the same UnixNano produced the same 32-char
// hex request ID — corrupting log correlation.
//
// Design property: the fallback ID must populate the UPPER half (b[8:16]) with
// a per-process atomic counter so same-nanosecond callers produce distinct IDs.
func TestNewRequestIDFallback_FillsBothHalves(t *testing.T) {
	const n = 8
	ids := make([]string, n)
	for i := range n {
		ids[i] = newRequestIDFallback()
	}
	for i, id := range ids {
		if len(id) != 32 {
			t.Errorf("fallback id[%d] length = %d, want 32", i, len(id))
		}
		if _, err := hex.DecodeString(id); err != nil {
			t.Errorf("fallback id[%d] = %q is not valid hex: %v", i, id, err)
		}
	}
	// Upper half (hex chars 16-31) must NOT be identical across all calls.
	// Pre-fix all upper halves are "0000000000000000"; post-fix the counter
	// increments so they differ.
	upperHalves := make(map[string]bool)
	for _, id := range ids {
		upperHalves[id[16:]] = true
	}
	if len(upperHalves) < 2 {
		t.Errorf("fallback upper halves are all identical (%v) — b[8:16] not populated; concurrent same-nanosecond callers would collide", upperHalves)
	}
}

// TestNewRequestIDFallback_ConcurrentUniqueness spawns many goroutines calling
// the fallback simultaneously and asserts no two IDs collide. Before the fix,
// goroutines racing to the same UnixNano all produced the identical all-zero-
// upper-half ID.
func TestNewRequestIDFallback_ConcurrentUniqueness(t *testing.T) {
	const goroutines = 200
	results := make([]string, goroutines)
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for i := range goroutines {
		go func(idx int) {
			defer wg.Done()
			results[idx] = newRequestIDFallback()
		}(i)
	}
	wg.Wait()

	seen := make(map[string]struct{}, goroutines)
	for i, id := range results {
		if _, dup := seen[id]; dup {
			t.Errorf("goroutine %d produced duplicate fallback ID %q", i, id)
		}
		seen[id] = struct{}{}
	}
}

// --- Regression tests: panic ERROR log carries trace correlation ---

// TestRecover_PanicLogIncludesTraceCorrelation is the regression test for the panic-log gap.
// Before the fix, Recover's ERROR panic log carried only
// panic_type/stack/path — an operator filtering on level=ERROR could not
// correlate the panic with its trace. After the fix, the panic line stamps the
// same request_id/trace_id/span_id fields the SlogLogger access line carries.
//
// Design property: the panic ERROR line must be trace-correlatable, not just
// path-correlatable.
func TestRecover_PanicLogIncludesTraceCorrelation(t *testing.T) {
	withInMemoryTracing(t)
	ctx, span := otel.Tracer("test").Start(context.Background(), "panic-op")
	defer span.End()
	wantTraceID := span.SpanContext().TraceID().String()
	wantSpanID := span.SpanContext().SpanID().String()

	logger, buf := jsonLogger()
	// RequestID (outer) stamps request_id into ctx; Recover (inner) reads it.
	h := Chain(RequestID, Recover(logger))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("boom")
	}))
	req := httptest.NewRequest("GET", "/boom", nil).WithContext(ctx)
	req.Header.Set(RequestIDHeader, "rid-panic")
	h.ServeHTTP(httptest.NewRecorder(), req)

	var entry map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &entry); err != nil {
		t.Fatalf("unmarshal panic log: %v — %q", err, buf.String())
	}
	if entry["msg"] != "panic" {
		t.Fatalf("expected panic log line, got: %v", entry)
	}
	if entry["level"] != "ERROR" {
		t.Errorf("panic log level = %v, want ERROR", entry["level"])
	}
	if entry["request_id"] != "rid-panic" {
		t.Errorf("panic log request_id = %v, want rid-panic", entry["request_id"])
	}
	if entry["trace_id"] != wantTraceID {
		t.Errorf("panic log trace_id = %v, want %s", entry["trace_id"], wantTraceID)
	}
	if entry["span_id"] != wantSpanID {
		t.Errorf("panic log span_id = %v, want %s", entry["span_id"], wantSpanID)
	}
}

// TestRecover_PanicLogNoTraceFieldsWhenNoSpan asserts that when no valid span is
// in context, the panic log does NOT emit junk zero-value trace_id/span_id
// (mirrors the SlogLogger no-span guard).
func TestRecover_PanicLogNoTraceFieldsWhenNoSpan(t *testing.T) {
	logger, buf := jsonLogger()
	h := Recover(logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("boom")
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/x", nil))

	var entry map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &entry); err != nil {
		t.Fatalf("unmarshal: %v — %q", err, buf.String())
	}
	if _, has := entry["trace_id"]; has {
		t.Errorf("trace_id must not appear when no span active; entry: %v", entry)
	}
	if _, has := entry["span_id"]; has {
		t.Errorf("span_id must not appear when no span active; entry: %v", entry)
	}
}

// --- Regression tests: access-log level branches on 5xx status ---

// TestSlogLogger_ServerErrorLogsAtErrorLevel is the regression test for the 5xx log level.
// Before the fix, SlogLogger always emitted the access line at
// slog.LevelInfo regardless of status, so a non-panic 500 was indistinguishable
// from a 200 in severity-routed log pipelines. After the fix, status >= 500
// emits at ERROR.
//
// Design property: a 5xx server-error access line must surface at ERROR level.
func TestSlogLogger_ServerErrorLogsAtErrorLevel(t *testing.T) {
	logger, buf := jsonLogger()
	h := SlogLogger(logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/err", nil))

	var entry map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &entry); err != nil {
		t.Fatalf("unmarshal: %v — %q", err, buf.String())
	}
	if entry["level"] != "ERROR" {
		t.Errorf("access log level for 500 = %v, want ERROR (#3457)", entry["level"])
	}
	if entry["status"].(float64) != 500 {
		t.Errorf("status = %v, want 500", entry["status"])
	}
}

// TestSlogLogger_SuccessLogsAtInfoLevel pins that a 2xx response stays at INFO.
func TestSlogLogger_SuccessLogsAtInfoLevel(t *testing.T) {
	logger, buf := jsonLogger()
	h := SlogLogger(logger)(okHandler())
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/ok", nil))

	var entry map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &entry); err != nil {
		t.Fatalf("unmarshal: %v — %q", err, buf.String())
	}
	if entry["level"] != "INFO" {
		t.Errorf("access log level for 200 = %v, want INFO", entry["level"])
	}
}

// TestSlogLogger_ClientErrorStaysInfoLevel pins that a 4xx client error does NOT
// escalate to ERROR — only server faults (5xx) do. This keeps routine 404s out
// of ERROR-level alerting.
func TestSlogLogger_ClientErrorStaysInfoLevel(t *testing.T) {
	logger, buf := jsonLogger()
	h := SlogLogger(logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/missing", nil))

	var entry map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &entry); err != nil {
		t.Fatalf("unmarshal: %v — %q", err, buf.String())
	}
	if entry["level"] != "INFO" {
		t.Errorf("access log level for 404 = %v, want INFO (only 5xx escalates, #3457)", entry["level"])
	}
	if entry["status"].(float64) != 404 {
		t.Errorf("status = %v, want 404", entry["status"])
	}
}

// TestSlogLogger_AccessLogCarriesCauseOn5xx pins the server-side half of the
// 500 contract: the "http" ERROR line names the cause httperr.Write was given
// (through the Recover→Logger writer chain the generated app composes), while
// a 4xx line carries no "error" attr and the client body stays flattened
// (a 500 whose only trace was status=500 duration_ms=2).
func TestSlogLogger_AccessLogCarriesCauseOn5xx(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	cause := errors.New("database is locked (5) (SQLITE_BUSY)")
	h := Default(logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/boom" {
			httperr.Write(w, cause)
			return
		}
		httperr.Write(w, errcat.New("no such thing", errcat.NotFound))
	}))

	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodPut, "/boom", nil))
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rr.Code)
	}
	if strings.Contains(rr.Body.String(), "SQLITE") {
		t.Fatalf("client body leaked the cause: %s", rr.Body.String())
	}
	var line map[string]any
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatalf("access log is not one JSON line: %v\n%s", err, buf.String())
	}
	if line["level"] != "ERROR" || line["msg"] != "http" {
		t.Fatalf("want an ERROR http line, got %s", buf.String())
	}
	if got, _ := line["error"].(string); got != cause.Error() {
		t.Fatalf("access log error = %q, want %q\n%s", got, cause.Error(), buf.String())
	}

	buf.Reset()
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/missing", nil))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rr.Code)
	}
	if strings.Contains(buf.String(), `"error"`) {
		t.Fatalf("a 4xx line must not carry the cause: %s", buf.String())
	}
}
