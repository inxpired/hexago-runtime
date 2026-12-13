package httperr_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/errcat"
	"github.com/inxpired/hexago-runtime/httperr"
	"github.com/inxpired/hexago-runtime/middleware"
)

var (
	errNotFound     = errcat.New("not found", errcat.NotFound)
	errAlreadyThere = errcat.New("already exists", errcat.Conflict)
	errInvalidName  = errcat.New("invalid name", errcat.BadRequest)
)

func TestStatus_FromCategorisedSentinels(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"not-found", errNotFound, http.StatusNotFound},
		{"conflict", errAlreadyThere, http.StatusConflict},
		{"bad-request", errInvalidName, http.StatusBadRequest},
		{"unauthorized", errcat.New("auth", errcat.Unauthorized), http.StatusUnauthorized},
		{"forbidden", errcat.New("denied", errcat.Forbidden), http.StatusForbidden},
		{"unavailable", errcat.New("breaker open", errcat.Unavailable), http.StatusServiceUnavailable},
		{"invalid (batch invariant) → 422", errcat.New("batch unbalanced", errcat.Invalid), http.StatusUnprocessableEntity},
		{"unmapped → 500", errors.New("boom"), http.StatusInternalServerError},
		{"wrapped sentinel", fmt.Errorf("wrapped: %w", errNotFound), http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := httperr.Status(tc.err); got != tc.want {
				t.Errorf("Status(%v) = %d, want %d", tc.err, got, tc.want)
			}
		})
	}
}

// timeParseErr returns a real *time.ParseError, the error time.Parse yields on
// a malformed time query-param / JSON field (the aggregate decode path).
func timeParseErr() error {
	_, err := time.Parse(time.RFC3339, "not-a-timestamp")
	return err
}

func TestStatus_StdlibDecodeErrorsAlways400(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{"json syntax", &json.SyntaxError{}},
		{"json unmarshal type", &json.UnmarshalTypeError{}},
		{"io.EOF", io.EOF},
		{"io.ErrUnexpectedEOF", io.ErrUnexpectedEOF},
		{"strconv NumError", &strconv.NumError{Func: "ParseInt", Num: "abc", Err: strconv.ErrSyntax}},
		{"wrapped strconv NumError", fmt.Errorf("invalid priority: %w", &strconv.NumError{Func: "ParseInt", Num: "x", Err: strconv.ErrSyntax})},
		{"time ParseError", timeParseErr()},
		{"wrapped time ParseError", fmt.Errorf("invalid since: %w", timeParseErr())},
		{"unknown field message", errors.New(`json: unknown field "stray_field"`)},
		// isClientDecodeError's unknown-field prefix check used to match
		// only the outermost err.Error(); a wrapped unknown-field error whose outer
		// message is "parsing body: json: unknown field …" does NOT start with the
		// prefix, so it fell through to the errcat switch and mapped to 500.
		{"wrapped unknown field", fmt.Errorf("parsing body: %w", errors.New(`json: unknown field "extra"`))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := httperr.Status(tc.err); got != http.StatusBadRequest {
				t.Errorf("Status(%v) = %d, want 400", tc.err, got)
			}
		})
	}
}

// TestStatus_WrappedUnknownFieldIs400 is a targeted regression test for the wrapped unknown-field case.
// json.Decoder.DisallowUnknownFields wraps the "json: unknown field" error in
// caller code (fmt.Errorf("parsing body: %w", ...)). The old string-prefix check
// ran only against err.Error() of the outermost error, so the wrapper message
// "parsing body: json: unknown field …" did not start with the prefix → 500.
// The fix walks the wrap chain so any node whose message starts with the prefix
// is caught → 400.
func TestStatus_WrappedUnknownFieldIs400(t *testing.T) {
	inner := errors.New(`json: unknown field "admin"`)
	cases := []struct {
		name string
		err  error
	}{
		{"direct", inner},
		{"single wrap", fmt.Errorf("parsing body: %w", inner)},
		{"double wrap", fmt.Errorf("handler: %w", fmt.Errorf("parsing body: %w", inner))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := httperr.Status(tc.err); got != http.StatusBadRequest {
				t.Errorf("Status(%v) = %d, want 400 (#2006 regression)", tc.err, got)
			}
		})
	}
}

func TestStatus_MaxBytesError413(t *testing.T) {
	err := &http.MaxBytesError{Limit: 1024}
	if got := httperr.Status(err); got != http.StatusRequestEntityTooLarge {
		t.Errorf("Status(MaxBytesError) = %d, want 413", got)
	}
	wrapped := fmt.Errorf("decoding: %w", err)
	if got := httperr.Status(wrapped); got != http.StatusRequestEntityTooLarge {
		t.Errorf("Status(wrapped MaxBytesError) = %d, want 413", got)
	}
}

func TestStatus_ErrBadRequestMapsTo400(t *testing.T) {
	if got := httperr.Status(httperr.ErrBadRequest); got != http.StatusBadRequest {
		t.Errorf("ErrBadRequest direct → 400, got %d", got)
	}
	wrapped := fmt.Errorf("body id does not match path id: %w", httperr.ErrBadRequest)
	if got := httperr.Status(wrapped); got != http.StatusBadRequest {
		t.Errorf("ErrBadRequest wrapped → 400, got %d", got)
	}
}

func TestStatus_NilIs500(t *testing.T) {
	if got := httperr.Status(nil); got != http.StatusInternalServerError {
		t.Errorf("Status(nil) = %d, want 500", got)
	}
}

// TestWrite_ContextSentinelMessage is the failing-first regression test
// for the context-sentinel message. Write must emit actionable messages for context-cancellation
// and context-deadline errors — NOT the generic "internal server error" that
// errcat.Internal fallback would produce. Status() already maps these correctly
// (499/504); friendlyMessage must match so the body is consistent with the code.
func TestWrite_ContextSentinelMessage(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		wantMsg  string
		wantCode int
	}{
		{
			name:     "context.Canceled direct",
			err:      context.Canceled,
			wantMsg:  "request cancelled",
			wantCode: 499,
		},
		{
			name:     "context.Canceled wrapped",
			err:      fmt.Errorf("fetching order: %w", context.Canceled),
			wantMsg:  "request cancelled",
			wantCode: 499,
		},
		{
			name:     "context.DeadlineExceeded direct",
			err:      context.DeadlineExceeded,
			wantMsg:  "gateway timeout",
			wantCode: http.StatusGatewayTimeout,
		},
		{
			name:     "context.DeadlineExceeded wrapped",
			err:      fmt.Errorf("slow query: %w", context.DeadlineExceeded),
			wantMsg:  "gateway timeout",
			wantCode: http.StatusGatewayTimeout,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			httperr.Write(rec, tc.err)
			if rec.Code != tc.wantCode {
				t.Errorf("status = %d, want %d", rec.Code, tc.wantCode)
			}
			body := rec.Body.String()
			if strings.Contains(body, "internal server error") {
				t.Errorf("context sentinel must not map to 'internal server error', got %q (#2266)", body)
			}
			if !strings.Contains(body, tc.wantMsg) {
				t.Errorf("body = %q, want it to contain %q (#2266)", body, tc.wantMsg)
			}
		})
	}
}

// TestStatus_ContextSentinels guards the context-sentinel mapping: a server-side deadline must
// map to 504 (Gateway Timeout) and a client cancellation to 499 (Client
// Closed Request), not the bare 500 they'd otherwise fall through to.
// Mirrors grpcerr.Code's DeadlineExceeded/Canceled handling so the two
// transports stay in lockstep. errors.Is walks the wrap chain.
func TestStatus_ContextSentinels(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"deadline direct", context.DeadlineExceeded, http.StatusGatewayTimeout},
		{"deadline wrapped", fmt.Errorf("query timed out: %w", context.DeadlineExceeded), http.StatusGatewayTimeout},
		{"canceled direct", context.Canceled, 499},
		{"canceled wrapped", fmt.Errorf("client gone: %w", context.Canceled), 499},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := httperr.Status(tc.err); got != tc.want {
				t.Errorf("Status(%v) = %d, want %d", tc.err, got, tc.want)
			}
		})
	}
}

// TestWrite_InternalErrorBodySanitized guards the internal-error body: an uncategorised
// error (a raw DB-driver string, a bare fmt.Errorf) must NOT echo its
// internals to the client. The status stays 500 and the body collapses
// to a fixed "internal server error" — the raw driver text never appears.
func TestWrite_InternalErrorBodySanitized(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{"mysql access-denied", errors.New("Error 1045: Access denied for user 'app'@'10.0.0.5' (using password: YES)")},
		{"sql closed", errors.New("sql: database is closed")},
		{"wrapped driver", fmt.Errorf("creating order: %w", errors.New("dial tcp 10.0.0.5:3306: connect: connection refused"))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			httperr.Write(rec, tc.err)
			if rec.Code != http.StatusInternalServerError {
				t.Errorf("status = %d, want 500", rec.Code)
			}
			body := rec.Body.String()
			if !strings.Contains(body, "internal server error") {
				t.Errorf("body should be the sanitized message, got %q", body)
			}
			// The raw internals must not leak.
			for _, leak := range []string{"1045", "Access denied", "password", "database is closed", "connection refused", "10.0.0.5"} {
				if strings.Contains(body, leak) {
					t.Errorf("raw internal detail %q leaked into body: %q", leak, body)
				}
			}
		})
	}
}

// TestWrite_CategorisedSentinelKeepsMessage guards the other half of
// a client-visible domain sentinel carries a non-Internal errcat
// category, so its human message must survive verbatim — only Internal
// (crash-class) errors are flattened.
func TestWrite_CategorisedSentinelKeepsMessage(t *testing.T) {
	cases := []struct {
		name    string
		err     error
		wantMsg string
	}{
		{"not-found", errcat.New("order 42: not found", errcat.NotFound), "order 42: not found"},
		{"bad-request", errcat.New("title must be 1-200 chars", errcat.BadRequest), "title must be 1-200 chars"},
		{"wrapped sentinel", fmt.Errorf("looking up %s: %w", "id-7", errNotFound), "not found"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			httperr.Write(rec, tc.err)
			body := rec.Body.String()
			if !strings.Contains(body, tc.wantMsg) {
				t.Errorf("body = %q, want it to contain %q", body, tc.wantMsg)
			}
			if strings.Contains(body, "internal server error") {
				t.Errorf("categorised sentinel should not be flattened: %q", body)
			}
		})
	}
}

func TestWrite_StatusAndJSONShape(t *testing.T) {
	rec := httptest.NewRecorder()
	httperr.Write(rec, errNotFound)
	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", rec.Code)
	}
	if rec.Header().Get("Content-Type") != "application/json" {
		t.Errorf("Content-Type = %q", rec.Header().Get("Content-Type"))
	}
	if !strings.Contains(rec.Body.String(), `"error"`) {
		t.Errorf("body missing error key: %s", rec.Body.String())
	}
}

func TestWrite_EOFBodyIsActionable(t *testing.T) {
	rec := httptest.NewRecorder()
	httperr.Write(rec, io.EOF)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("io.EOF → want 400, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "request body required") {
		t.Errorf("body should substitute friendlier EOF message, got %q", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"error":"EOF"`) {
		t.Errorf("raw EOF token leaked: %q", rec.Body.String())
	}
}

func TestWrite_SyntaxErrorBodyIsGeneric(t *testing.T) {
	rec := httptest.NewRecorder()
	httperr.Write(rec, &json.SyntaxError{})
	if !strings.Contains(rec.Body.String(), "invalid JSON body") {
		t.Errorf("syntax error should map to 'invalid JSON body', got %q", rec.Body.String())
	}
}

func TestWrite_UnmarshalTypeErrorBodyIsGeneric(t *testing.T) {
	rec := httptest.NewRecorder()
	httperr.Write(rec, &json.UnmarshalTypeError{Value: "number", Type: nil, Field: "priority"})
	if !strings.Contains(rec.Body.String(), "type mismatch in request body") {
		t.Errorf("unmarshal-type error should map to 'type mismatch…', got %q", rec.Body.String())
	}
}

func TestWrite_UnknownFieldBodyIsGeneric(t *testing.T) {
	rec := httptest.NewRecorder()
	httperr.Write(rec, errors.New(`json: unknown field "stray_field"`))
	body := rec.Body.String()
	if !strings.Contains(body, `unknown field in request body`) || strings.Contains(body, `stray_field`) {
		t.Errorf("unknown-field body must be the fixed message, without the field name: %q", body)
	}
	if rec.Code != http.StatusBadRequest {
		t.Errorf("unknown-field should be 400, got %d", rec.Code)
	}
}

func TestWrite_MaxBytesErrorBodyIsActionable(t *testing.T) {
	rec := httptest.NewRecorder()
	httperr.Write(rec, &http.MaxBytesError{Limit: 1024})
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("status = %d, want 413", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "request body too large") {
		t.Errorf("body = %q, want 'request body too large'", rec.Body.String())
	}
}

func TestJSONErrors_404IsJSON(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /known", func(w http.ResponseWriter, r *http.Request) {})
	h := httperr.JSONErrors(mux)

	req := httptest.NewRequest("GET", "/unknown-path", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", rec.Code)
	}
	if rec.Header().Get("Content-Type") != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", rec.Header().Get("Content-Type"))
	}
	if !strings.Contains(rec.Body.String(), `"error":"not found"`) {
		t.Errorf("body = %q, want JSON 'not found'", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "page not found") {
		t.Errorf("stdlib plain-text body leaked: %q", rec.Body.String())
	}
}

func TestJSONErrors_405IsJSON(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /resource", func(w http.ResponseWriter, r *http.Request) {})
	h := httperr.JSONErrors(mux)

	req := httptest.NewRequest("POST", "/resource", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"error":"method not allowed"`) {
		t.Errorf("body = %q, want JSON 'method not allowed'", rec.Body.String())
	}
	if allow := rec.Header().Get("Allow"); allow == "" {
		t.Errorf("Allow header lost; stdlib should have set it and wrapper should preserve it")
	}
}

func TestJSONErrors_NormalResponsePassThrough(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ok", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Custom", "yes")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("plain body"))
	})
	h := httperr.JSONErrors(mux)

	req := httptest.NewRequest("GET", "/ok", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d", rec.Code)
	}
	if rec.Body.String() != "plain body" {
		t.Errorf("body = %q, want pass-through", rec.Body.String())
	}
	if rec.Header().Get("X-Custom") != "yes" {
		t.Errorf("custom header lost")
	}
}

// TestJSONErrors_captureWriterUnwrap is the regression test for
// the Unwrap chain. captureWriter must implement Unwrap() http.ResponseWriter
// so http.NewResponseController can traverse the chain to reach net.Conn
// for per-write deadlines. Without Unwrap, SetWriteDeadline returns
// http.ErrNotSupported for streaming handlers behind JSONErrors.
func TestJSONErrors_captureWriterUnwrap(t *testing.T) {
	// Build a handler that wraps w in a ResponseController and calls
	// SetWriteDeadline. Before the fix, this would return ErrNotSupported
	// because captureWriter did not implement Unwrap.
	type unwrapper interface {
		Unwrap() http.ResponseWriter
	}
	mux := http.NewServeMux()
	var gotUnwrap bool
	mux.HandleFunc("GET /stream", func(w http.ResponseWriter, r *http.Request) {
		// The captureWriter is the w we receive here.
		if _, ok := w.(unwrapper); ok {
			gotUnwrap = true
		}
		rc := http.NewResponseController(w)
		// SetWriteDeadline requires Unwrap to reach net.Conn. On a
		// httptest.ResponseRecorder (which doesn't implement
		// SetWriteDeadline), it returns ErrNotSupported whether or not
		// Unwrap exists — so we assert via the interface check above
		// rather than via rc.SetWriteDeadline.
		_ = rc
		w.WriteHeader(http.StatusOK)
	})
	h := httperr.JSONErrors(mux)

	req := httptest.NewRequest("GET", "/stream", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if !gotUnwrap {
		t.Error("captureWriter must implement Unwrap() http.ResponseWriter (#2198)")
	}
}

// TestWrite_UnavailableJoinedWithRawTransportDoesNotLeak guards the joined-transport leak:
// errors.Join(port.ErrUnavailable, rawDialErr) carries errcat.Unavailable
// so it previously fell through the Internal-category guard and emitted
// err.Error() verbatim — which includes the raw transport string (host/IP/
// port, dial details). The fix extracts the categorized sentinel's own
// message so the joined raw half never reaches the client.
func TestWrite_UnavailableJoinedWithRawTransportDoesNotLeak(t *testing.T) {
	errUnavail := errcat.New("widget lookup: remote service unavailable", errcat.Unavailable)
	// Simulate what the outbound HTTP/gRPC client templates do:
	// errors.Join(port.ErrUnavailable, rawErr)
	rawDial := errors.New(`Get "http://widget-svc.internal:8080/widgets/123": dial tcp 10.0.0.5:8080: connect: connection refused`)
	joined := errors.Join(errUnavail, rawDial)

	cases := []struct {
		name    string
		err     error
		wantMsg string
	}{
		{"joined unavailable+raw", joined, "widget lookup: remote service unavailable"},
		{"plain unavailable sentinel", errUnavail, "widget lookup: remote service unavailable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			httperr.Write(rec, tc.err)
			if rec.Code != http.StatusServiceUnavailable {
				t.Errorf("status = %d, want 503", rec.Code)
			}
			body := rec.Body.String()
			if !strings.Contains(body, tc.wantMsg) {
				t.Errorf("body = %q, want it to contain %q", body, tc.wantMsg)
			}
			// The raw transport internals must not leak.
			for _, leak := range []string{"10.0.0.5", "8080", "connection refused", "dial tcp", "widget-svc.internal"} {
				if strings.Contains(body, leak) {
					t.Errorf("raw transport detail %q leaked into body: %q", leak, body)
				}
			}
		})
	}
}

// TestWrite_UnavailableJoinedStatus guards that the HTTP status for a
// joined (unavailable+raw) error is still 503, not 500.
func TestWrite_UnavailableJoinedStatus(t *testing.T) {
	errUnavail := errcat.New("producer down", errcat.Unavailable)
	rawErr := errors.New("dial tcp 192.168.1.100:9090: connection refused")
	joined := errors.Join(errUnavail, rawErr)

	if got := httperr.Status(joined); got != http.StatusServiceUnavailable {
		t.Errorf("Status(joined unavailable) = %d, want 503", got)
	}
}

// TestIsClientDecodeError_JoinedUnknownField is the regression test for
// the joined unknown-field case. isClientDecodeError's "json: unknown field" check previously
// used a manual errors.Unwrap loop that only traverses single-parent chains,
// skipping errors.Join's Unwrap() []error. A joined error where the unknown-
// field node is one of the joined children was incorrectly returned as NOT a
// client decode error (→ 500). walkErrors now traverses the full error graph,
// matching errors.As/errors.Is behaviour.
func TestIsClientDecodeError_JoinedUnknownField(t *testing.T) {
	unknownField := errors.New(`json: unknown field "stray"`)
	otherErr := errors.New("some other validation error")
	joined := errors.Join(unknownField, otherErr)

	cases := []struct {
		name string
		err  error
	}{
		{"direct unknown field", unknownField},
		{"joined: unknownField first", joined},
		{"joined: unknownField second", errors.Join(otherErr, unknownField)},
		{"wrapped join", fmt.Errorf("decode: %w", joined)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := httperr.Status(tc.err); got != http.StatusBadRequest {
				t.Errorf("Status(%v) = %d, want 400 (#2795 regression: errors.Join should be walked)", tc.err, got)
			}
		})
	}
}

// TestJSONErrors_HandlerDomain404KeepsMessage is the regression test for
// the handler-domain 404 message. When a handler registered in the mux calls httperr.Write with a
// domain sentinel (e.g. errNotFound with message "article: not found"), that
// handler-chosen message must reach the client. Previously captureWriter
// intercepted ANY 404 WriteHeader call and replaced the body with the generic
// "not found", clobbering the domain sentinel's specific message. The fix
// checks whether the handler already set Content-Type: application/json before
// WriteHeader — if so, the response is the handler's own and must not be
// intercepted.
func TestJSONErrors_HandlerDomain404KeepsMessage(t *testing.T) {
	domainErr := errcat.New("article: not found", errcat.NotFound)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /articles/{id}", func(w http.ResponseWriter, r *http.Request) {
		// Simulate what generated handlers do: write the domain error.
		httperr.Write(w, domainErr)
	})
	h := httperr.JSONErrors(mux)

	req := httptest.NewRequest("GET", "/articles/99", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "article: not found") {
		t.Errorf("domain sentinel message clobbered: body = %q, want it to contain 'article: not found' (#2972)", body)
	}
	if strings.Contains(body, `"error":"not found"`) && !strings.Contains(body, "article") {
		t.Errorf("generic 'not found' leaked: body = %q (#2972)", body)
	}
}

// TestJSONErrors_HandlerDomain405KeepsMessage mirrors the 404 case for
// method-not-allowed emitted by the handler (not the mux).
func TestJSONErrors_HandlerDomain405KeepsMessage(t *testing.T) {
	domainErr := errcat.New("method not supported for this resource state", errcat.BadRequest)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /orders/{id}", func(w http.ResponseWriter, r *http.Request) {
		// Handler writes a 405 with domain context (unusual but valid).
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusMethodNotAllowed)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": domainErr.Error()})
	})
	h := httperr.JSONErrors(mux)

	req := httptest.NewRequest("GET", "/orders/7", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "method not supported for this resource state") {
		t.Errorf("domain message clobbered: body = %q, want it to contain the specific message (#2972)", body)
	}
}

// TestStatus_ServerDataError is the regression test for server-side data errors.
//
// # Security property asserted
//
// When a server-side outbound adapter wraps a parse error from at-rest data
// via WrapServerData, that error MUST map to HTTP 500 (server fault), NOT 400.
// Without WrapServerData, isClientDecodeError is origin-blind: a *time.ParseError
// produced by parsing a stored timestamp column has the same Go type as one from
// a malformed client query-param, so the untagged path would misattribute
// server-side data corruption to the caller.
//
// The test also verifies that the body is sanitized to "internal server error"
// and does NOT leak the raw stored value, the RFC3339Nano layout string, or any
// other internal detail via err.Error().
func TestStatus_ServerDataError(t *testing.T) {
	// Simulate a *time.ParseError from an SQL adapter parsing a corrupt
	// timestamp column (e.g. SQLite stores timestamps as TEXT).
	_, rawTimeErr := time.Parse(time.RFC3339Nano, "CORRUPT_TIMESTAMP_VALUE_XY7")

	// Simulate a *json.SyntaxError from an SQL adapter unmarshalling a
	// stored JSON column (e.g., a slice column corrupted by a foreign writer).
	someJSONErr := func() error {
		var v any
		return json.Unmarshal([]byte(`{`), &v)
	}()

	cases := []struct {
		name string
		err  error
	}{
		{"WrapServerData(*time.ParseError) → 500", httperr.WrapServerData(rawTimeErr)},
		{"WrapServerData wrapped *time.ParseError) → 500", httperr.WrapServerData(fmt.Errorf("fromDocument: %w", rawTimeErr))},
		{"WrapServerData(*json.SyntaxError) → 500", httperr.WrapServerData(someJSONErr)},
		{"WrapServerData(*json.UnmarshalTypeError) → 500", httperr.WrapServerData(&json.UnmarshalTypeError{Value: "string", Field: "id"})},
		{"WrapServerData(*strconv.NumError) → 500", httperr.WrapServerData(&strconv.NumError{Func: "ParseInt", Num: "STORED_VALUE", Err: strconv.ErrSyntax})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := httperr.Status(tc.err)
			if got != http.StatusInternalServerError {
				t.Errorf("Status(WrapServerData(...)) = %d, want 500 (#2897: server-data error must not be misclassified as client 400)", got)
			}
		})
	}
}

// TestWrite_ServerDataError guards the information-disclosure half of the server-data error case.
//
// # Security property asserted
//
// When a server-side outbound adapter wraps a parse error with WrapServerData,
// Write MUST NOT echo the raw err.Error() string to the response body. The
// stored value (e.g. a corrupt timestamp), the RFC3339Nano layout string, and
// any internal detail in the raw error must all be suppressed. The body must be
// the fixed "internal server error" string.
func TestWrite_ServerDataError(t *testing.T) {
	// Produce a real *time.ParseError whose .Error() includes both the bad
	// value ("CORRUPT_2897") and the RFC3339Nano layout — exactly what would
	// leak to the client without the WrapServerData guard.
	corruptValue := "CORRUPT_2897"
	_, rawTimeErr := time.Parse(time.RFC3339Nano, corruptValue)

	cases := []struct {
		name string
		err  error
	}{
		{"direct WrapServerData", httperr.WrapServerData(rawTimeErr)},
		{"wrapped WrapServerData", fmt.Errorf("fromDocument: %w", httperr.WrapServerData(rawTimeErr))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			httperr.Write(rec, tc.err)

			if rec.Code != http.StatusInternalServerError {
				t.Errorf("status = %d, want 500 (#2897)", rec.Code)
			}
			body := rec.Body.String()
			if !strings.Contains(body, "internal server error") {
				t.Errorf("body = %q, want 'internal server error' (#2897)", body)
			}
			// The raw stored value and format layout must NOT appear in the
			// response body.
			leakMarkers := []string{
				corruptValue,
				time.RFC3339Nano,
				"CORRUPT",
				"parsing time",
			}
			for _, marker := range leakMarkers {
				if strings.Contains(body, marker) {
					t.Errorf("server-data detail %q leaked into response body: %q (#2897 information-disclosure)", marker, body)
				}
			}
		})
	}
}

// TestStatus_ClientDecodeErrorsStillWork ensures the WrapServerData
// guard does NOT break the existing client-decode-error classification: untagged
// *time.ParseError, *json.SyntaxError, *strconv.NumError, and unknown-field errors
// from client input must still map to 400.
func TestStatus_ClientDecodeErrorsStillWork(t *testing.T) {
	_, clientTimeErr := time.Parse(time.RFC3339, "not-a-timestamp")
	cases := []struct {
		name string
		err  error
	}{
		{"untagged *time.ParseError still 400", clientTimeErr},
		{"untagged *json.SyntaxError still 400", &json.SyntaxError{}},
		{"untagged *json.UnmarshalTypeError still 400", &json.UnmarshalTypeError{}},
		{"untagged *strconv.NumError still 400", &strconv.NumError{Func: "ParseInt", Num: "abc", Err: strconv.ErrSyntax}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := httperr.Status(tc.err); got != http.StatusBadRequest {
				t.Errorf("Status(%v) = %d, want 400 (#2897 must not regress client-decode 400 path)", tc.err, got)
			}
		})
	}
}

// TestWrapServerData_NilIsNil ensures WrapServerData(nil) returns nil (no
// allocation on the non-error path, which is the common case in fromDocument).
func TestWrapServerData_NilIsNil(t *testing.T) {
	if got := httperr.WrapServerData(nil); got != nil {
		t.Errorf("WrapServerData(nil) = %v, want nil", got)
	}
}

// TestJSONErrors_StdlibMux404StillIntercepted ensures the handler-domain fix does
// NOT break the primary use-case: stdlib mux no-route 404 must still be
// rewritten to JSON.
func TestJSONErrors_StdlibMux404StillIntercepted(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /known", func(w http.ResponseWriter, r *http.Request) {})
	h := httperr.JSONErrors(mux)

	req := httptest.NewRequest("GET", "/no-such-path", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"error":"not found"`) {
		t.Errorf("stdlib 404 must still become JSON 'not found': body = %q (#2972 regression)", rec.Body.String())
	}
}

func TestJSONErrors_500PassThrough(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /boom", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"existing json"}`))
	})
	h := httperr.JSONErrors(mux)

	req := httptest.NewRequest("GET", "/boom", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d", rec.Code)
	}
	if rec.Body.String() != `{"error":"existing json"}` {
		t.Errorf("5xx body corrupted: %q", rec.Body.String())
	}
}

// TestWrite_RequiredFieldMissingNamesTheField guards the required-field name: a
// required-field error is a categorised sentinel wrapped by a SINGLE linear
// fmt.Errorf("%w: <field>", sentinel). friendlyMessage previously extracted the
// Categorizer and returned its FIXED message ("required field missing"),
// discarding the ": <field>" suffix, so the caller never learned WHICH field
// was missing. categorizedMessage now surfaces the single-wrap suffix.
func TestWrite_RequiredFieldMissingNamesTheField(t *testing.T) {
	// Mirrors the generated inputport.ErrRequiredFieldMissing sentinel.
	sentinel := errcat.New("required field missing", errcat.BadRequest)

	t.Run("single-wrap suffix surfaces the field name", func(t *testing.T) {
		err := fmt.Errorf("%w: title", sentinel)
		rec := httptest.NewRecorder()
		httperr.Write(rec, err)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
		body := rec.Body.String()
		if !strings.Contains(body, "title") {
			t.Errorf("body = %q, want it to name the missing field %q (#3437)", body, "title")
		}
		if !strings.Contains(body, "required field missing") {
			t.Errorf("body = %q, want it to keep the sentinel message", body)
		}
	})

	t.Run("bare sentinel keeps its fixed message", func(t *testing.T) {
		rec := httptest.NewRecorder()
		httperr.Write(rec, sentinel)
		if body := rec.Body.String(); !strings.Contains(body, "required field missing") {
			t.Errorf("body = %q, want the sentinel message", body)
		}
	})

	// A join of the SAME sentinel with a raw transport error must NOT surface
	// the raw half — the joined-transport guarantee must hold for BadRequest too, proving
	// categorizedMessage's single-wrap gate excludes errors.Join.
	t.Run("errors.Join does not leak the raw half", func(t *testing.T) {
		raw := errors.New("dial tcp 10.0.0.9:5432: connection refused")
		rec := httptest.NewRecorder()
		httperr.Write(rec, errors.Join(sentinel, raw))
		body := rec.Body.String()
		if !strings.Contains(body, "required field missing") {
			t.Errorf("body = %q, want the sentinel message", body)
		}
		for _, leak := range []string{"10.0.0.9", "5432", "connection refused", "dial tcp"} {
			if strings.Contains(body, leak) {
				t.Errorf("raw transport detail %q leaked into body: %q", leak, body)
			}
		}
	})

	// A wrap that PREFIXES the sentinel must fall back to the sentinel message
	// (the extra text is not a trusted appended field name).
	t.Run("prefix wrap falls back to sentinel message", func(t *testing.T) {
		err := fmt.Errorf("looking up widget: %w", sentinel)
		rec := httptest.NewRecorder()
		httperr.Write(rec, err)
		body := rec.Body.String()
		if strings.Contains(body, "looking up widget") {
			t.Errorf("prefix text should not surface, body = %q", body)
		}
		if !strings.Contains(body, "required field missing") {
			t.Errorf("body = %q, want the sentinel message", body)
		}
	})
}

// --- Regression test: captureWriter breaks http.Flusher ---

// e2eFlushRecorder wraps httptest.ResponseRecorder and additionally
// implements http.Flusher — the stock ResponseRecorder does not.
type e2eFlushRecorder struct {
	*httptest.ResponseRecorder
	flushed bool
}

func (f *e2eFlushRecorder) Flush() { f.flushed = true }

// TestJSONErrors_PreservesHTTPFlusher is the end-to-end regression
// test, through the exact composition a generated
// project's main.go wires: mw(httperr.JSONErrors(handler)). Before the
// fix, the inner handler saw w.(http.Flusher) == false (captureWriter had
// no Flush method), so streaming.Shell would return ErrNoFlusher
// for every SSE handler behind the default generated REST stack.
//
// RED before fix: gotFlusher == false.
// GREEN after fix: gotFlusher == true, and calling Flush forwards through
// captureWriter to the underlying recorder.
func TestJSONErrors_PreservesHTTPFlusher(t *testing.T) {
	inner := &e2eFlushRecorder{ResponseRecorder: httptest.NewRecorder()}

	var gotFlusher bool
	var flusher http.Flusher
	h := middleware.Default(slog.New(slog.NewTextHandler(io.Discard, nil)))(
		httperr.JSONErrors(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			flusher, gotFlusher = w.(http.Flusher)
			w.WriteHeader(http.StatusOK)
		})),
	)
	h.ServeHTTP(inner, httptest.NewRequest("GET", "/stream", nil))

	if !gotFlusher {
		t.Fatal("#3997: handler behind mw(httperr.JSONErrors(h)) must see w.(http.Flusher) == true")
	}
	flusher.Flush()
	if !inner.flushed {
		t.Error("#3997: Flush must forward through the full captureWriter/middleware chain to the underlying writer")
	}
}

// --- Regression tests: Message must sanitize identically to Write ---

// TestMessage_MirrorsWriteBody guards the exported Message wrapper: for
// every case Write's body sanitization already covers (Internal-flatten,
// stdlib-decode rewrites, categorized-sentinel passthrough), Message(err)
// must return exactly the string Write serialized into the JSON body's
// "error" field — proving Message is not a second, divergent sanitizer.
// Motivated by the generated batch-grid REST/HTMX handlers, which
// call Message directly to sanitize each row's error instead of duplicating
// friendlyMessage's guards in generated code.
func TestMessage_MirrorsWriteBody(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{"raw driver error", errors.New("dial tcp 10.0.0.5:5432: connection refused")},
		{"wrapped raw driver error", fmt.Errorf("probing uniqueness: %w", errors.New("sql: database is closed"))},
		{"categorized conflict sentinel", errAlreadyThere},
		{"categorized bad-request sentinel", errInvalidName},
		{"io.EOF", io.EOF},
		{"context deadline exceeded", context.DeadlineExceeded},
		{"context canceled", context.Canceled},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			httperr.Write(rec, tc.err)
			var body struct {
				Error string `json:"error"`
			}
			if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
				t.Fatalf("decoding Write's body: %v", err)
			}
			if got := httperr.Message(tc.err); got != body.Error {
				t.Errorf("Message(%v) = %q, want it to match Write's body %q", tc.err, got, body.Error)
			}
		})
	}
}

// TestMessage_InternalErrorSanitized is the direct regression teeth:
// a raw driver/connection error routed through Message — the exact shape
// the generated batch-grid handler now applies to a failing unique-
// constraint probe's *BatchRowError.Err — collapses to the generic
// "internal server error" string, and none of the raw detail (host, port,
// driver text) survives.
func TestMessage_InternalErrorSanitized(t *testing.T) {
	raw := errors.New("Error 1045: Access denied for user 'app'@'10.0.0.5' (using password: YES)")
	got := httperr.Message(raw)
	if got != "internal server error" {
		t.Errorf("Message(raw driver error) = %q, want \"internal server error\"", got)
	}
	for _, leak := range []string{"1045", "Access denied", "password", "10.0.0.5"} {
		if strings.Contains(got, leak) {
			t.Errorf("raw internal detail %q leaked into Message() output: %q", leak, got)
		}
	}
}

// TestMessage_CategorizedSentinelKeepsMessage guards the other half: a
// client-visible domain sentinel's message must survive Message() verbatim,
// same as it survives inside Write's body — only Internal (crash-class)
// errors are flattened.
func TestMessage_CategorizedSentinelKeepsMessage(t *testing.T) {
	got := httperr.Message(errAlreadyThere)
	if got != "already exists" {
		t.Errorf("Message(categorized sentinel) = %q, want the sentinel's own message", got)
	}
}

// TestMessage_EveryNonInternalCategoryAvoidsUnreachableFallback is the
// exhaustiveness regression test for the dead-fallback removal. friendlyMessage's final
// line (`return err.Error()`) is unreachable by construction:
// errcat.CategoryOf(err) != errcat.Internal (checked just above it) only
// happens when errors.As(err, &errcat.Categorizer{}) succeeds — and
// errors.As is deterministic, so friendlyMessage's own identical
// errors.As(err, &cat) check (which returns BEFORE the final line) always
// succeeds too in that case.
//
// This test can't exercise the unreachable line directly (that's the
// point — it's provably dead). Instead it pins the invariant the removed
// dead code implicitly depended on: for EVERY currently-declared
// errcat.Category value other than Internal, Message must take the
// categorizedMessage path (never "internal server error", never a panic).
// If a future errcat.Category constant is added without a matching case
// elsewhere in friendlyMessage, this test's list must be extended to
// include it — that discipline is what keeps the invariant genuinely
// defensible.
func TestMessage_EveryNonInternalCategoryAvoidsUnreachableFallback(t *testing.T) {
	nonInternal := []errcat.Category{
		errcat.BadRequest,
		errcat.NotFound,
		errcat.Conflict,
		errcat.Unauthorized,
		errcat.Forbidden,
		errcat.Unavailable,
		errcat.Invalid,
	}
	for _, cat := range nonInternal {
		t.Run(fmt.Sprintf("category=%d", cat), func(t *testing.T) {
			err := errcat.New("categorized sentinel message", cat)
			var got string
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("Message panicked for a currently-declared non-Internal category %d: %v", cat, r)
					}
				}()
				got = httperr.Message(err)
			}()
			if got != "categorized sentinel message" {
				t.Errorf("category %d: Message = %q, want the categorized sentinel message (a wrong category would flatten to \"internal server error\")", cat, got)
			}
		})
	}
}

// recordingWriter is an ErrorRecorder at the bottom of a wrap chain.
type recordingWriter struct {
	*httptest.ResponseRecorder
	got error
}

func (r *recordingWriter) RecordError(err error) { r.got = err }

// plainWrapper is a middleware-style writer that is NOT a recorder but
// exposes the underlying writer through Unwrap, as recoverWriter and
// statusWriter do.
type plainWrapper struct{ http.ResponseWriter }

func (p *plainWrapper) Unwrap() http.ResponseWriter { return p.ResponseWriter }

// TestWrite_RecordsCauseThroughUnwrapChain pins that Write hands the raw
// cause to an ErrorRecorder even when a non-recording wrapper sits between
// the handler and it (the generated app's Recover→Logger order), and that the
// client body still carries only the flattened message.
func TestWrite_RecordsCauseThroughUnwrapChain(t *testing.T) {
	cause := errors.New("database is locked (5) (SQLITE_BUSY)")
	rec := &recordingWriter{ResponseRecorder: httptest.NewRecorder()}
	httperr.Write(&plainWrapper{ResponseWriter: rec}, cause)
	if !errors.Is(rec.got, cause) {
		t.Fatalf("recorder got %v, want the raw cause %v", rec.got, cause)
	}
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if body := rec.Body.String(); strings.Contains(body, "SQLITE") || !strings.Contains(body, "internal server error") {
		t.Fatalf("client body must stay flattened; got %s", body)
	}
}

// TestRecord_NoRecorderIsNoop pins that a chain without a recorder neither
// panics nor changes the response.
func TestRecord_NoRecorderIsNoop(t *testing.T) {
	rr := httptest.NewRecorder()
	httperr.Record(&plainWrapper{ResponseWriter: rr}, errors.New("x"))
	httperr.Record(rr, errors.New("y"))
	if rr.Code != http.StatusOK || rr.Body.Len() != 0 {
		t.Fatalf("Record must not write; got %d %q", rr.Code, rr.Body.String())
	}
}
