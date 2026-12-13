package grpcerr_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/inxpired/hexago-runtime/errcat"
	"github.com/inxpired/hexago-runtime/grpcerr"
)

func TestCode_FromCategory(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want codes.Code
	}{
		{"not-found", errcat.New("nope", errcat.NotFound), codes.NotFound},
		{"conflict", errcat.New("dup", errcat.Conflict), codes.AlreadyExists},
		{"bad-request", errcat.New("bad", errcat.BadRequest), codes.InvalidArgument},
		{"unauthorized", errcat.New("auth", errcat.Unauthorized), codes.Unauthenticated},
		{"forbidden", errcat.New("denied", errcat.Forbidden), codes.PermissionDenied},
		{"unavailable", errcat.New("breaker open", errcat.Unavailable), codes.Unavailable},
		{"invalid (batch invariant) → InvalidArgument", errcat.New("batch unbalanced", errcat.Invalid), codes.InvalidArgument},
		{"uncategorised → Internal", errors.New("boom"), codes.Internal},
		{"nil → Internal", nil, codes.Internal},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := grpcerr.Code(tc.err); got != tc.want {
				t.Errorf("Code(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// TestCode_ContextSentinels guards the context-sentinel mapping: context.DeadlineExceeded
// and context.Canceled must map to their matching gRPC codes, not codes.Internal.
// Callers rely on these codes to implement correct retry logic — codes.Internal
// (a crash) and codes.DeadlineExceeded (a timeout) have opposite retry semantics.
func TestCode_ContextSentinels(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want codes.Code
	}{
		// Direct sentinels
		{"DeadlineExceeded direct", context.DeadlineExceeded, codes.DeadlineExceeded},
		{"Canceled direct", context.Canceled, codes.Canceled},
		// Wrapped via fmt.Errorf — errors.Is must walk the chain
		{"DeadlineExceeded wrapped", fmt.Errorf("handler timed out: %w", context.DeadlineExceeded), codes.DeadlineExceeded},
		{"Canceled wrapped", fmt.Errorf("request aborted: %w", context.Canceled), codes.Canceled},
		// Guard: existing errcat-categorised errors are not affected by context checks
		{"errcat.NotFound unchanged", errcat.New("not found", errcat.NotFound), codes.NotFound},
		{"errcat.BadRequest unchanged", errcat.New("bad input", errcat.BadRequest), codes.InvalidArgument},
		{"errcat.Unavailable unchanged", errcat.New("circuit open", errcat.Unavailable), codes.Unavailable},
		// Guard: an uncategorised error still falls through to Internal
		{"uncategorised still Internal", errors.New("unexpected"), codes.Internal},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := grpcerr.Code(tc.err); got != tc.want {
				t.Errorf("Code(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestCode_WalksWrappedChain(t *testing.T) {
	sentinel := errcat.New("order: not found", errcat.NotFound)
	wrapped := fmt.Errorf("looking up id=42: %w", sentinel)
	if got := grpcerr.Code(wrapped); got != codes.NotFound {
		t.Errorf("wrapped Code = %v, want NotFound", got)
	}
}

func TestStatus_NilReturnsNil(t *testing.T) {
	// Handlers do `return nil, grpcerr.Status(err)`; nil err must
	// produce nil error, not a status.OK wrapper.
	if got := grpcerr.Status(nil); got != nil {
		t.Errorf("Status(nil) = %v, want nil", got)
	}
}

func TestStatus_PreservesMessage(t *testing.T) {
	err := errcat.New("order 42: not found", errcat.NotFound)
	got := grpcerr.Status(err)
	st, ok := status.FromError(got)
	if !ok {
		t.Fatalf("Status returned non-grpc error: %v", got)
	}
	if st.Code() != codes.NotFound {
		t.Errorf("status code = %v, want NotFound", st.Code())
	}
	if st.Message() != "order 42: not found" {
		t.Errorf("status message = %q, want preserved error message", st.Message())
	}
}

func TestStatus_UncategorisedIsInternal(t *testing.T) {
	got := grpcerr.Status(errors.New("unexpected"))
	st, _ := status.FromError(got)
	if st.Code() != codes.Internal {
		t.Errorf("uncategorised → %v, want Internal", st.Code())
	}
}

// TestStatus_InternalMessageSanitized guards the rule that an uncategorised
// error mapped to codes.Internal must NOT carry its raw message — a
// DB-driver string would otherwise reach the client and the otel span.
// The code stays Internal; the message collapses to "internal server
// error" and the raw detail never appears.
func TestStatus_InternalMessageSanitized(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{"mysql access-denied", errors.New("Error 1045: Access denied for user 'app'@'10.0.0.5' (using password: YES)")},
		{"sql closed", errors.New("sql: database is closed")},
		{"wrapped driver", fmt.Errorf("inserting row: %w", errors.New("dial tcp 10.0.0.5:3306: connect: connection refused"))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := grpcerr.Status(tc.err)
			st, ok := status.FromError(got)
			if !ok {
				t.Fatalf("Status returned non-grpc error: %v", got)
			}
			if st.Code() != codes.Internal {
				t.Errorf("code = %v, want Internal", st.Code())
			}
			if st.Message() != "internal server error" {
				t.Errorf("message = %q, want sanitized 'internal server error'", st.Message())
			}
			for _, leak := range []string{"1045", "Access denied", "password", "database is closed", "connection refused", "10.0.0.5"} {
				if strings.Contains(st.Message(), leak) {
					t.Errorf("raw internal detail %q leaked into status message: %q", leak, st.Message())
				}
			}
		})
	}
}

// TestStatus_UnavailableJoinedWithRawTransportDoesNotLeak guards a leak:
// errors.Join(port.ErrUnavailable, rawDialErr) carries errcat.Unavailable
// so it previously fell through to err.Error() in the non-Internal path —
// emitting the full joined string including host/IP/port detail verbatim.
// The fix extracts the categorized sentinel's own message via errors.As.
func TestStatus_UnavailableJoinedWithRawTransportDoesNotLeak(t *testing.T) {
	errUnavail := errcat.New("widget lookup: remote service unavailable", errcat.Unavailable)
	// Simulate what the outbound gRPC client template does:
	// errors.Join(port.ErrUnavailable, rawErr)
	rawDial := errors.New(`rpc error: code = Unavailable desc = connection to widget-svc.internal:9090 refused`)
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
			got := grpcerr.Status(tc.err)
			st, ok := status.FromError(got)
			if !ok {
				t.Fatalf("Status returned non-grpc error: %v", got)
			}
			if st.Code() != codes.Unavailable {
				t.Errorf("code = %v, want Unavailable", st.Code())
			}
			if !strings.Contains(st.Message(), tc.wantMsg) {
				t.Errorf("message = %q, want it to contain %q", st.Message(), tc.wantMsg)
			}
			// The raw transport internals must not leak.
			for _, leak := range []string{"widget-svc.internal", "9090", "rpc error", "desc = connection"} {
				if strings.Contains(st.Message(), leak) {
					t.Errorf("raw transport detail %q leaked into status message: %q", leak, st.Message())
				}
			}
		})
	}
}

// TestStatus_NonInternalKeepsMessage guards the other half of the sanitising rule: a
// categorised sentinel carries a non-Internal code, so its human message
// survives verbatim. Context sentinels (DeadlineExceeded/Canceled) emit
// fixed safe messages after the fix — tested separately below.
func TestStatus_NonInternalKeepsMessage(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		wantCode codes.Code
		wantMsg  string
	}{
		{"not-found", errcat.New("order 42: not found", errcat.NotFound), codes.NotFound, "order 42: not found"},
		{"bad-request", errcat.New("title must be 1-200 chars", errcat.BadRequest), codes.InvalidArgument, "title must be 1-200 chars"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, ok := status.FromError(grpcerr.Status(tc.err))
			if !ok {
				t.Fatalf("non-grpc error")
			}
			if st.Code() != tc.wantCode {
				t.Errorf("code = %v, want %v", st.Code(), tc.wantCode)
			}
			if !strings.Contains(st.Message(), tc.wantMsg) {
				t.Errorf("message = %q, want it to contain %q", st.Message(), tc.wantMsg)
			}
			if st.Message() == "internal server error" {
				t.Errorf("non-Internal error should not be flattened: %q", st.Message())
			}
		})
	}
}

// TestStatus_ContextSentinelJoinedWithRawTransportDoesNotLeak guards a leak:
// errors.Join(ErrTimeout, rawTransportErr) where ErrTimeout wraps
// context.DeadlineExceeded leaks the full joined string (including host/IP/port)
// through grpcerr.Status when it falls through the errcat.Categorizer guard
// (context sentinels are not errcat.Categorizer values). The fix intercepts
// context.DeadlineExceeded and context.Canceled explicitly and returns fixed
// safe messages: "deadline exceeded" (the gRPC-native term for
// codes.DeadlineExceeded, distinct from httperr's HTTP-semantic "gateway
// timeout") and "request cancelled" (shared with httperr.friendlyMessage's
// 499 message).
func TestStatus_ContextSentinelJoinedWithRawTransportDoesNotLeak(t *testing.T) {
	// Simulate port.ErrTimeout = fmt.Errorf("...: %w", context.DeadlineExceeded)
	errTimeout := fmt.Errorf("rpc: deadline exceeded: %w", context.DeadlineExceeded)
	rawDialErr := errors.New("dial tcp 10.0.0.5:9090: i/o timeout")

	// Simulate port.ErrCanceled = fmt.Errorf("...: %w", context.Canceled)
	errCanceled := fmt.Errorf("rpc: request canceled: %w", context.Canceled)
	rawDialErrCanceled := errors.New("dial tcp 10.0.0.5:9090: operation canceled")

	cases := []struct {
		name     string
		err      error
		wantCode codes.Code
		wantMsg  string
		noLeak   []string
	}{
		{
			name:     "DeadlineExceeded joined with raw transport",
			err:      errors.Join(errTimeout, rawDialErr),
			wantCode: codes.DeadlineExceeded,
			wantMsg:  "deadline exceeded",
			noLeak:   []string{"10.0.0.5", "9090", "i/o timeout", "rpc: deadline exceeded"},
		},
		{
			name:     "DeadlineExceeded direct",
			err:      context.DeadlineExceeded,
			wantCode: codes.DeadlineExceeded,
			wantMsg:  "deadline exceeded",
			noLeak:   nil,
		},
		{
			name:     "DeadlineExceeded wrapped (no join)",
			err:      errTimeout,
			wantCode: codes.DeadlineExceeded,
			wantMsg:  "deadline exceeded",
			noLeak:   []string{"rpc: deadline exceeded"},
		},
		{
			name:     "Canceled joined with raw transport",
			err:      errors.Join(errCanceled, rawDialErrCanceled),
			wantCode: codes.Canceled,
			wantMsg:  "request cancelled",
			noLeak:   []string{"10.0.0.5", "9090", "operation canceled", "rpc: request canceled"},
		},
		{
			name:     "Canceled direct",
			err:      context.Canceled,
			wantCode: codes.Canceled,
			wantMsg:  "request cancelled",
			noLeak:   nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := grpcerr.Status(tc.err)
			st, ok := status.FromError(got)
			if !ok {
				t.Fatalf("Status returned non-grpc error: %v", got)
			}
			if st.Code() != tc.wantCode {
				t.Errorf("code = %v, want %v", st.Code(), tc.wantCode)
			}
			if st.Message() != tc.wantMsg {
				t.Errorf("message = %q, want %q", st.Message(), tc.wantMsg)
			}
			for _, leak := range tc.noLeak {
				if strings.Contains(st.Message(), leak) {
					t.Errorf("transport detail %q leaked into status message: %q", leak, st.Message())
				}
			}
		})
	}
}

// TestStatus_RequiredFieldMissingNamesTheField guards a message gap: gRPC's
// Status previously extracted the Categorizer and returned only its FIXED
// sentinel message (cat.Error()), discarding a single-wrap ": <field>"
// suffix a generated presence check appends via
// fmt.Errorf("%w: <field>", ErrRequiredFieldMissing) — mirroring the exact
// fix already applied to httperr.Write, so gRPC callers get the same
// message detail REST callers do.
func TestStatus_RequiredFieldMissingNamesTheField(t *testing.T) {
	sentinel := errcat.New("required field missing", errcat.BadRequest)

	t.Run("single-wrap suffix surfaces the field name", func(t *testing.T) {
		err := fmt.Errorf("%w: author_id", sentinel)
		got := grpcerr.Status(err)
		st, ok := status.FromError(got)
		if !ok {
			t.Fatalf("Status returned non-grpc error: %v", got)
		}
		if st.Code() != codes.InvalidArgument {
			t.Fatalf("code = %v, want InvalidArgument", st.Code())
		}
		if !strings.Contains(st.Message(), "author_id") {
			t.Errorf("message = %q, want it to name the missing field %q (#3861)", st.Message(), "author_id")
		}
		if !strings.Contains(st.Message(), "required field missing") {
			t.Errorf("message = %q, want it to keep the sentinel message", st.Message())
		}
	})

	t.Run("bare sentinel keeps its fixed message", func(t *testing.T) {
		got := grpcerr.Status(sentinel)
		st, _ := status.FromError(got)
		if st.Message() != "required field missing" {
			t.Errorf("message = %q, want the sentinel message", st.Message())
		}
	})

	// A join of the SAME sentinel with a raw transport error must NOT
	// surface the raw half — the earlier guarantee must hold here too,
	// proving DetailedMessage's single-wrap gate excludes errors.Join.
	t.Run("errors.Join does not leak the raw half", func(t *testing.T) {
		raw := errors.New("dial tcp 10.0.0.9:5432: connection refused")
		got := grpcerr.Status(errors.Join(sentinel, raw))
		st, _ := status.FromError(got)
		if !strings.Contains(st.Message(), "required field missing") {
			t.Errorf("message = %q, want the sentinel message", st.Message())
		}
		for _, leak := range []string{"10.0.0.9", "5432", "connection refused", "dial tcp"} {
			if strings.Contains(st.Message(), leak) {
				t.Errorf("raw transport detail %q leaked into message: %q", leak, st.Message())
			}
		}
	})

	// A wrap that PREFIXES the sentinel must fall back to the sentinel
	// message (the extra text is not a trusted appended field name).
	t.Run("prefix wrap falls back to sentinel message", func(t *testing.T) {
		err := fmt.Errorf("looking up widget: %w", sentinel)
		got := grpcerr.Status(err)
		st, _ := status.FromError(got)
		if st.Message() != "required field missing" {
			t.Errorf("message = %q, want the sentinel message (prefix wraps are excluded)", st.Message())
		}
	})
}

// TestStatus_ContextSentinelCategorizer_Precedence guards that an errcat-categorised
// error retains the Categorizer path and does not fall into the context-sentinel
// guard — i.e. the earlier regression still passes after the fix.
func TestStatus_ContextSentinelCategorizer_Precedence(t *testing.T) {
	// errcat.Unavailable sentinel with a raw dial error, same as the earlier regression.
	errUnavail := errcat.New("widget lookup: remote service unavailable", errcat.Unavailable)
	rawDial := errors.New(`rpc error: code = Unavailable desc = connection to widget-svc.internal:9090 refused`)
	joined := errors.Join(errUnavail, rawDial)

	got := grpcerr.Status(joined)
	st, ok := status.FromError(got)
	if !ok {
		t.Fatalf("Status returned non-grpc error: %v", got)
	}
	if st.Code() != codes.Unavailable {
		t.Errorf("code = %v, want Unavailable", st.Code())
	}
	if st.Message() != "widget lookup: remote service unavailable" {
		t.Errorf("message = %q, want sentinel message", st.Message())
	}
	for _, leak := range []string{"widget-svc.internal", "9090", "rpc error", "desc = connection"} {
		if strings.Contains(st.Message(), leak) {
			t.Errorf("raw transport detail %q leaked: %q", leak, st.Message())
		}
	}
}

// TestStatus_EveryNonInternalCategoryAvoidsUnreachableFallback is the
// exhaustiveness regression test for the unreachable fallback. Status's final line
// (`return status.Error(code, err.Error())`) is unreachable by construction:
// Code(err) != codes.Internal only happens when errcat.CategoryOf(err)
// matches a non-Internal category — which requires errors.As(err,
// &errcat.Categorizer{}) to succeed — and errors.As is deterministic, so
// Status's own identical errors.As(err, &cat) check (which returns BEFORE
// the final line) always succeeds too in that case.
//
// This test can't exercise the unreachable line directly (that's the
// point — it's provably dead). Instead it pins the invariant the removed
// dead code implicitly depended on: for EVERY currently-declared
// errcat.Category value other than Internal, Status must take the
// Categorizer path (a categorized message, never "internal server error",
// never a panic). If a future errcat.Category constant is added without a
// matching grpcerr.Code case, this test's list must be extended to include
// it — that discipline is what keeps the invariant genuinely defensible.
func TestStatus_EveryNonInternalCategoryAvoidsUnreachableFallback(t *testing.T) {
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
			var got error
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("Status panicked for a currently-declared non-Internal category %d: %v", cat, r)
					}
				}()
				got = grpcerr.Status(err)
			}()
			st, ok := status.FromError(got)
			if !ok {
				t.Fatalf("Status returned non-grpc error: %v", got)
			}
			if st.Code() == codes.Internal {
				t.Errorf("category %d: code flattened to Internal, want a non-Internal code", cat)
			}
			if st.Message() != "categorized sentinel message" {
				t.Errorf("category %d: message = %q, want the categorized sentinel message (unreachable fallback would still produce this same message here, but a wrong category would flatten to \"internal server error\")", cat, st.Message())
			}
		})
	}
}
