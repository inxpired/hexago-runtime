package resilience

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// Unit tests for the H6 verdict machinery in outcome.go and its gRPC
// classifier. The transport-level behaviour tests are in
// outcome_h6_test.go / outcome_h6_http_test.go.

// ctxState is one caller-ctx situation the classifier tables run against.
type ctxState struct {
	name string
	mk   func(t *testing.T) context.Context
}

func ctxStates() []ctxState {
	return []ctxState{
		{"alive", func(*testing.T) context.Context { return context.Background() }},
		{"far-deadline", func(t *testing.T) context.Context {
			c, cancel := context.WithTimeout(context.Background(), time.Hour)
			t.Cleanup(cancel)
			return c
		}},
		{"canceled", func(*testing.T) context.Context {
			c, cancel := context.WithCancel(context.Background())
			cancel()
			return c
		}},
		{"deadline-fired", func(t *testing.T) context.Context {
			c, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			t.Cleanup(cancel)
			return c
		}},
		{"deadline-passed-timer-lagging", func(*testing.T) context.Context {
			return laggingDeadlineCtx{Context: context.Background(), deadline: time.Now().Add(-time.Second)}
		}},
	}
}

func TestOutcome_ZeroValueIsFailure(t *testing.T) {
	var o outcome
	if o != outcomeFailure {
		t.Fatalf("zero outcome = %v, want failure (fail-safe)", o)
	}
	for o, want := range map[outcome]string{outcomeFailure: "failure", outcomeSuccess: "success", outcomeNeutral: "neutral"} {
		if o.String() != want {
			t.Errorf("%d.String() = %q, want %q", o, o.String(), want)
		}
	}
}

// TestClassifyGRPC_Table runs every decision-table row against every caller
// ctx state (T25).
func TestClassifyGRPC_Table(t *testing.T) {
	const (
		F = outcomeFailure
		S = outcomeSuccess
		N = outcomeNeutral
	)
	// want order: alive, far-deadline, canceled, deadline-fired, lagging.
	rows := []struct {
		name string
		err  error
		want [5]outcome
	}{
		{"nil", nil, [5]outcome{S, S, S, S, S}},
		{"InvalidArgument", status.Error(codes.InvalidArgument, "x"), [5]outcome{S, S, S, S, S}},
		{"NotFound", status.Error(codes.NotFound, "x"), [5]outcome{S, S, S, S, S}},
		{"PermissionDenied", status.Error(codes.PermissionDenied, "x"), [5]outcome{S, S, S, S, S}},
		{"Unauthenticated", status.Error(codes.Unauthenticated, "x"), [5]outcome{S, S, N, N, N}},
		{"status Canceled", status.Error(codes.Canceled, "x"), [5]outcome{F, F, N, N, F}},
		{"raw context.Canceled", context.Canceled, [5]outcome{F, F, N, N, F}},
		{"wrapped context.Canceled", fmt.Errorf("w: %w", context.Canceled), [5]outcome{F, F, N, N, F}},
		{"status DeadlineExceeded", status.Error(codes.DeadlineExceeded, "x"), [5]outcome{F, F, N, N, N}},
		{"raw context.DeadlineExceeded", context.DeadlineExceeded, [5]outcome{F, F, N, N, N}},
		{"Unavailable", status.Error(codes.Unavailable, "x"), [5]outcome{F, F, F, F, F}},
		{"ResourceExhausted", status.Error(codes.ResourceExhausted, "x"), [5]outcome{F, F, F, F, F}},
		{"Internal", status.Error(codes.Internal, "x"), [5]outcome{F, F, F, F, F}},
		{"Unknown", status.Error(codes.Unknown, "x"), [5]outcome{F, F, F, F, F}},
		{"Aborted", status.Error(codes.Aborted, "x"), [5]outcome{F, F, F, F, F}},
		{"DataLoss", status.Error(codes.DataLoss, "x"), [5]outcome{F, F, F, F, F}},
		{"Unimplemented", status.Error(codes.Unimplemented, "x"), [5]outcome{F, F, F, F, F}},
		{"plain error", errors.New("boom"), [5]outcome{F, F, F, F, F}},
	}
	// "canceled" for a DeadlineExceeded error is the kind mismatch row
	// (T12): an explicit cancel with no passed deadline is not the
	// caller's deadline expiring, so DE stays a failure there; patch it in.
	for i := range rows {
		switch rows[i].name {
		case "status DeadlineExceeded", "raw context.DeadlineExceeded":
			rows[i].want[2] = F
		}
	}
	states := ctxStates()
	for _, r := range rows {
		for i, st := range states {
			t.Run(r.name+"/"+st.name, func(t *testing.T) {
				if got := classifyGRPC(st.mk(t), r.err); got != r.want[i] {
					t.Errorf("classifyGRPC(%s, %v) = %v, want %v", st.name, r.err, got, r.want[i])
				}
			})
		}
	}
}

// T12: an explicit cancel plus a DeadlineExceeded error, deadline not
// passed, is a kind mismatch: failure. The converse, a Canceled error under
// a ctx whose deadline timer has fired, is neutral (any dead ctx is the
// caller hanging up); with only a lagging deadline (Err still nil) a
// Canceled is not attributed to the caller.
func TestClassifyGRPC_KindMismatch(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if got := classifyGRPC(canceled, status.Error(codes.DeadlineExceeded, "x")); got != outcomeFailure {
		t.Errorf("explicit cancel + DE = %v, want failure", got)
	}
	expired, cancel2 := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel2()
	if got := classifyGRPC(expired, status.Error(codes.Canceled, "x")); got != outcomeNeutral {
		t.Errorf("fired deadline + Canceled = %v, want neutral", got)
	}
}

// TestIsCallerError_CanceledIsNotACallerError pins the Q1 ruling.
func TestIsCallerError_CanceledIsNotACallerError(t *testing.T) {
	if isCallerError(codes.Canceled) {
		t.Fatal("codes.Canceled must be judged by the caller's ctx, not be a caller error")
	}
}

func TestVerdictFold_Table(t *testing.T) {
	const (
		F = outcomeFailure
		S = outcomeSuccess
		N = outcomeNeutral
	)
	cases := []struct {
		name string
		in   []outcome
		want outcome
	}{
		{"F", []outcome{F}, F},
		{"F,N", []outcome{F, N}, F},
		{"N,F", []outcome{N, F}, F},
		{"N", []outcome{N}, N},
		{"empty", nil, N},
		{"F,S", []outcome{F, S}, S},
		{"S,F", []outcome{S, F}, F},
		{"S,N", []outcome{S, N}, S},
		{"F,N,N", []outcome{F, N, N}, F},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var f verdictFold
			for _, o := range c.in {
				f.observe(o)
			}
			if got := f.final(); got != c.want {
				t.Errorf("fold(%v) = %v, want %v", c.in, got, c.want)
			}
		})
	}
}

// TestSettle_ThreeWay: success records true, failure records false, neutral
// releases, and the zero outcome is a failure.
func TestSettle_ThreeWay(t *testing.T) {
	t.Run("success resets closed history", func(t *testing.T) {
		b := h6Breaker(t, 5, time.Minute)
		a, _ := b.AllowToken()
		b.RecordToken(a, false)
		tok, _ := b.AllowToken()
		settle(b, tok, outcomeSuccess)
		if got := failureCount(b); got != 0 {
			t.Fatalf("failures=%d, want 0", got)
		}
	})
	t.Run("failure counts", func(t *testing.T) {
		b := h6Breaker(t, 5, time.Minute)
		tok, _ := b.AllowToken()
		settle(b, tok, outcomeFailure)
		if got := failureCount(b); got != 1 {
			t.Fatalf("failures=%d, want 1", got)
		}
	})
	t.Run("zero outcome counts as failure", func(t *testing.T) {
		b := h6Breaker(t, 5, time.Minute)
		tok, _ := b.AllowToken()
		var o outcome
		settle(b, tok, o)
		if got := failureCount(b); got != 1 {
			t.Fatalf("failures=%d, want 1", got)
		}
	})
	t.Run("neutral leaves history alone", func(t *testing.T) {
		b := h6Breaker(t, 5, time.Minute)
		a, _ := b.AllowToken()
		b.RecordToken(a, false)
		tok, _ := b.AllowToken()
		settle(b, tok, outcomeNeutral)
		if got := failureCount(b); got != 1 {
			t.Fatalf("failures=%d, want 1", got)
		}
	})
}

// ---- fake invoker / stream harnesses (no network) ----

// withIdempotencyKey opts a unary call into attempt >= 2 retry.
func withIdempotencyKey(ctx context.Context) context.Context {
	return metadata.AppendToOutgoingContext(ctx, "idempotency-key", "k")
}

// invokeUnary drives UnaryClientInterceptor with a fake invoker.
func invokeUnary(ctx context.Context, b *Breaker, r *Retry, inv grpc.UnaryInvoker) error {
	return UnaryClientInterceptor(b, r)(ctx, "/svc/M", nil, nil, nil, inv)
}

// T11: the verdict is taken when the wire call returns, before a later
// cancel can launder it.
func TestH6_Unary_VerdictBeforeCancel(t *testing.T) {
	t.Run("Unavailable then cancel is a failure", func(t *testing.T) {
		b := h6Breaker(t, 2, time.Minute)
		ctx, cancel := context.WithCancel(context.Background())
		_ = invokeUnary(ctx, b, nil, func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
			cancel()
			return status.Error(codes.Unavailable, "down")
		})
		if got := failureCount(b); got != 1 {
			t.Fatalf("failures=%d, want 1", got)
		}
	})
	t.Run("InvalidArgument then cancel is a success", func(t *testing.T) {
		b := h6Breaker(t, 2, time.Minute)
		tok, _ := b.AllowToken()
		b.RecordToken(tok, false)
		ctx, cancel := context.WithCancel(context.Background())
		_ = invokeUnary(ctx, b, nil, func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
			cancel()
			return status.Error(codes.InvalidArgument, "bad")
		})
		if got := failureCount(b); got != 0 {
			t.Fatalf("failures=%d, want 0 (peer answered)", got)
		}
		if b.State() != StateClosed {
			t.Fatalf("state=%v, want closed: a FAILURE verdict trips this threshold-2 breaker and clears the count too", b.State())
		}
	})
}

// T13 (fold-only variant): the guard cannot see the deadline pass INSIDE
// attempt 2, so the fold alone must keep attempt 1's failure.
func TestH6_Unary_FoldAloneKeepsPeerFailure(t *testing.T) {
	b := h6Breaker(t, 1, 20*time.Millisecond)
	h6Trip(t, b)
	r, err := NewRetry(RetryConfig{Retryable: GRPCRetryable, MaxAttempts: 3, BaseBackoff: time.Millisecond, BackoffCap: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	ctx = withIdempotencyKey(ctx)
	var n int
	callErr := invokeUnary(ctx, b, r, func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
		n++
		if n == 1 {
			return status.Error(codes.Unavailable, "down")
		}
		<-ctx.Done() // attempt 2 is cut mid-flight by the caller's deadline
		return status.Error(codes.DeadlineExceeded, "caller deadline")
	})
	if status.Code(callErr) != codes.DeadlineExceeded {
		t.Fatalf("err=%v, want attempt 2's DeadlineExceeded (its real last wire error)", callErr)
	}
	if got := b.State(); got != StateOpen {
		t.Fatalf("state=%v, want open (attempt 1's failure must stand)", got)
	}
}

// T17: after a sick attempt 1, the idempotency gate stops the retry; the
// verdict is attempt 1's failure and the sentinel never surfaces.
func TestH6_Unary_IdempotencyGateKeepsFailureAndHidesSentinel(t *testing.T) {
	b := h6Breaker(t, 2, time.Minute)
	r, err := NewRetry(RetryConfig{Retryable: GRPCRetryable, MaxAttempts: 3, BaseBackoff: time.Millisecond, BackoffCap: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	var n int
	callErr := invokeUnary(context.Background(), b, r, func(context.Context, string, any, any, *grpc.ClientConn, ...grpc.CallOption) error {
		n++
		return status.Error(codes.Unavailable, "down")
	})
	if status.Code(callErr) != codes.Unavailable || errors.Is(callErr, errGRPCMethodNotRetryable) || errors.Is(callErr, errCallerBudgetSpent) {
		t.Fatalf("err=%v, want attempt 1's Unavailable, not a sentinel", callErr)
	}
	if n != 1 || failureCount(b) != 1 {
		t.Fatalf("invocations=%d failures=%d, want 1 and 1", n, failureCount(b))
	}
}

// The spent-budget guard: a deadline that passes between Retry.Do's check and
// the attempt (ctx.Err() still nil) never starts attempt 2, and the sentinel
// never surfaces.
func TestH6_Unary_SpentBudgetGuardStopsRetry(t *testing.T) {
	b := h6Breaker(t, 5, time.Minute)
	r, err := NewRetry(RetryConfig{Retryable: GRPCRetryable, MaxAttempts: 3, BaseBackoff: time.Millisecond, BackoffCap: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	window := newH6WindowCtx()
	r.sleep = func(context.Context, time.Duration) error { *window.reads = 2; return nil }
	ctx := withIdempotencyKey(window)
	var n int
	callErr := invokeUnary(ctx, b, r, func(context.Context, string, any, any, *grpc.ClientConn, ...grpc.CallOption) error {
		n++
		return status.Error(codes.Unavailable, "down")
	})
	if n != 1 {
		t.Fatalf("invocations=%d, want 1", n)
	}
	if *window.reads != 0 {
		t.Fatalf("reads left=%d: Retry.Do stopped the retry, the attempt guard never ran", *window.reads)
	}
	if status.Code(callErr) != codes.Unavailable {
		t.Fatalf("err=%v, want attempt 1's Unavailable", callErr)
	}
	if got := failureCount(b); got != 1 {
		t.Fatalf("failures=%d, want 1", got)
	}
}

// A call no attempt of which produced a verdict (cut off by the caller)
// releases its token.
func TestH6_Unary_NoVerdictReleasesToken(t *testing.T) {
	b := h6Breaker(t, 1, 20*time.Millisecond)
	h6Trip(t, b)
	ctx, cancel := context.WithCancel(context.Background())
	_ = invokeUnary(ctx, b, nil, func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
		cancel()
		return status.Error(codes.Canceled, "context canceled")
	})
	h6WantNeutralProbe(t, b, "unary cancelled probe")
}

// T28: cancels can neither fail the breaker open nor close it.
func TestH6_Adversary_CancelsNeitherTripNorClose(t *testing.T) {
	t.Run("closed: 1000 cancels interleaved with 2 genuine failures", func(t *testing.T) {
		b := h6Breaker(t, 2, time.Minute)
		cancelCall := func() {
			ctx, cancel := context.WithCancel(context.Background())
			_ = invokeUnary(ctx, b, nil, func(context.Context, string, any, any, *grpc.ClientConn, ...grpc.CallOption) error {
				cancel()
				return context.Canceled
			})
		}
		genuine := func() {
			_ = invokeUnary(context.Background(), b, nil, func(context.Context, string, any, any, *grpc.ClientConn, ...grpc.CallOption) error {
				return status.Error(codes.Unavailable, "down")
			})
		}
		for range 500 {
			cancelCall()
		}
		genuine()
		if b.State() != StateClosed {
			t.Fatalf("one failure tripped a threshold-2 breaker: %v", b.State())
		}
		for range 500 {
			cancelCall()
		}
		if b.State() != StateClosed || failureCount(b) != 1 {
			t.Fatalf("cancels disturbed the breaker: state=%v failures=%d", b.State(), failureCount(b))
		}
		genuine()
		if b.State() != StateOpen {
			t.Fatalf("second genuine failure must trip: %v", b.State())
		}
	})
	t.Run("half-open: 500 cancel cycles never close it, one admission at a time", func(t *testing.T) {
		b := h6Breaker(t, 1, 20*time.Millisecond)
		h6Trip(t, b)
		for i := range 500 {
			ctx, cancel := context.WithCancel(context.Background())
			_ = invokeUnary(ctx, b, nil, func(context.Context, string, any, any, *grpc.ClientConn, ...grpc.CallOption) error {
				if _, err := b.AllowToken(); !errors.Is(err, ErrBreakerOpen) {
					t.Errorf("cycle %d: a second admission was granted while the probe was in flight", i)
				}
				cancel()
				return context.Canceled
			})
			if b.State() != StateHalfOpen {
				t.Fatalf("cycle %d: state=%v, want half_open", i, b.State())
			}
		}
		h6WantNeutralProbe(t, b, "after 500 cancel cycles")
	})
}

// ---- streams (T21, T22) ----

// fakeStream is a grpc.ClientStream with scripted SendMsg / RecvMsg results.
type fakeStream struct {
	grpc.ClientStream
	send func() error
	recv func() error
}

func (f *fakeStream) SendMsg(any) error { return f.send() }
func (f *fakeStream) RecvMsg(any) error { return f.recv() }

func openFakeStream(ctx context.Context, b *Breaker, fs *fakeStream) (grpc.ClientStream, error) {
	return StreamClientInterceptor(b, nil)(ctx, &grpc.StreamDesc{}, nil, "/svc/S",
		func(context.Context, *grpc.StreamDesc, *grpc.ClientConn, string, ...grpc.CallOption) (grpc.ClientStream, error) {
			return fs, nil
		})
}

// T21: SendMsg's io.EOF means "read the real status with RecvMsg": it is not
// recorded itself.
func TestH6_Stream_SendEOFDefersToRecvStatus(t *testing.T) {
	t.Run("later InvalidArgument is a success", func(t *testing.T) {
		b := h6Breaker(t, 2, time.Minute)
		tok, _ := b.AllowToken()
		b.RecordToken(tok, false)
		cs, err := openFakeStream(context.Background(), b, &fakeStream{
			send: func() error { return io.EOF },
			recv: func() error { return status.Error(codes.InvalidArgument, "bad") },
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := cs.SendMsg("x"); !errors.Is(err, io.EOF) {
			t.Fatalf("SendMsg err=%v, want io.EOF passed through", err)
		}
		if got := failureCount(b); got != 1 {
			t.Fatalf("SendMsg io.EOF was recorded: failures=%d, want 1 untouched", got)
		}
		_ = cs.RecvMsg(new(string))
		if got := failureCount(b); got != 0 {
			t.Fatalf("failures=%d, want 0 (the peer's InvalidArgument is a success)", got)
		}
		if b.State() != StateClosed {
			t.Fatalf("state=%v, want closed: a FAILURE verdict trips this threshold-2 breaker and clears the count too", b.State())
		}
	})
	t.Run("later Unavailable is a failure", func(t *testing.T) {
		b := h6Breaker(t, 2, time.Minute)
		cs, _ := openFakeStream(context.Background(), b, &fakeStream{
			send: func() error { return io.EOF },
			recv: func() error { return status.Error(codes.Unavailable, "down") },
		})
		_ = cs.SendMsg("x")
		// SendMsg io.EOF is not a verdict: the real status is on RecvMsg. A
		// nonzero count here means io.EOF itself was recorded, so the final
		// ==1 below could pass without RecvMsg's Unavailable being counted.
		if got := failureCount(b); got != 0 {
			t.Fatalf("SendMsg io.EOF was recorded: failures=%d, want 0", got)
		}
		_ = cs.RecvMsg(new(string))
		if got := failureCount(b); got != 1 {
			t.Fatalf("failures=%d, want 1", got)
		}
	})
	t.Run("a real send error is recorded", func(t *testing.T) {
		b := h6Breaker(t, 2, time.Minute)
		cs, _ := openFakeStream(context.Background(), b, &fakeStream{
			send: func() error { return status.Error(codes.Unavailable, "down") },
		})
		_ = cs.SendMsg("x")
		if got := failureCount(b); got != 1 {
			t.Fatalf("failures=%d, want 1", got)
		}
	})
}

// T22: the ctx watcher racing RecvMsg settles exactly once and never leaks
// the probe slot: afterwards the breaker is either Closed (Recv won with the
// peer's answer) or HalfOpen with the slot free (the watcher won).
func TestH6_Stream_WatcherRacingRecvSettlesOnce(t *testing.T) {
	b, clk := newTestBreaker(t, BreakerConfig{FailureThreshold: 1, RollingWindow: time.Minute, Cooldown: time.Second})
	for i := range 1000 {
		tok, err := b.AllowToken()
		if err != nil {
			t.Fatalf("iteration %d: %v", i, err)
		}
		b.RecordToken(tok, false) // Open
		clk.advance(2 * time.Second)

		ctx, cancel := context.WithCancel(context.Background())
		cs, err := openFakeStream(ctx, b, &fakeStream{recv: func() error { return status.Error(codes.InvalidArgument, "ok") }})
		if err != nil {
			t.Fatalf("iteration %d: %v", i, err)
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); cancel() }()
		go func() { defer wg.Done(); _ = cs.RecvMsg(new(string)) }()
		wg.Wait()
		// The watcher runs in its own goroutine; let it finish.
		for j := 0; j < 200 && b.State() == StateHalfOpen; j++ {
			if p, err := b.AllowToken(); err == nil { // slot free: released
				b.ReleaseToken(p)
				break
			}
			time.Sleep(time.Millisecond)
		}
		switch b.State() {
		case StateClosed:
		case StateHalfOpen:
			p, err := b.AllowToken()
			if err != nil || !p.Probe() {
				t.Fatalf("iteration %d: the probe slot leaked (err=%v)", i, err)
			}
			b.RecordToken(p, true)
		default:
			t.Fatalf("iteration %d: state=%v", i, b.State())
		}
		if b.State() != StateClosed {
			t.Fatalf("iteration %d: state=%v, want closed", i, b.State())
		}
	}
}
