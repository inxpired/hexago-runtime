package resilience

// Regression tests for two sweep-2026-08 P1 findings, both in
// UnaryClientInterceptor / StreamClientInterceptor:
//
//   - #4204: UnaryClientInterceptor retried ANY unary RPC purely on
//     GRPCRetryable(err) (transport-fault codes), never checking method
//     safety / an idempotency-key opt-in — unlike the HTTP transport's
//     methodSafeToRetry gate (#4002). A mutating RPC whose response was
//     lost to a transport blip after the server already committed would
//     be blindly replayed, risking double-execution at the peer.
//
//   - #4205: neither interceptor checked ctx.Err() before breaker.Allow(),
//     unlike HTTPTransport.RoundTrip. A dead ctx made retry.Do return
//     ctx.Err() on iteration 1 with ZERO wire I/O, and the then-classifier
//     classified that raw context error as SUCCESS whenever the caller's
//     own ctx was dead — Record(true) then wiped Closed-state failure
//     history or closed a HalfOpen probe on a call that touched nothing.

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// grpcCtxWithIdempotencyKey attaches key as the outgoing
// grpcIdempotencyMetadataKey metadata value — the opt-in
// UnaryClientInterceptor checks via grpcSafeToRetry (issue #4204).
func grpcCtxWithIdempotencyKey(ctx context.Context, key string) context.Context {
	return metadata.AppendToOutgoingContext(ctx, grpcIdempotencyMetadataKey, key)
}

// TestUnaryClientInterceptor_NoRetryWithoutIdempotencyKey_4204 is the
// core regression test for issue #4204: a mutating unary RPC whose
// handler mutates a counter returns Unavailable on the first attempt
// then OK on a would-be second attempt — WITHOUT any idempotency-key
// metadata on the outgoing ctx. Post-fix, the interceptor must NOT
// fire attempt 2: the handler is invoked exactly ONCE, and the
// caller sees attempt 1's Unavailable outcome (not a synthetic OK from
// a blind, unsafe retry).
func TestUnaryClientInterceptor_NoRetryWithoutIdempotencyKey_4204(t *testing.T) {
	ts := newTestServer(t)
	var calls atomic.Int64
	// A "mutating" handler: increments calls (simulating a side effect,
	// e.g. ChargeCard committing a charge) then fails the FIRST call
	// with Unavailable (response lost to a transport blip) and would
	// succeed on any subsequent call.
	ts.echo.behavior.Store(func() (string, error) {
		if calls.Add(1) == 1 {
			return "", status.Error(codes.Unavailable, "peer down (response lost)")
		}
		return "should-not-be-reached", nil
	})
	breaker := newGRPCTestBreaker(t)
	retry := newGRPCTestRetry(t, 2) // MaxAttempts=2 — would retry if unsafe-gate didn't fire
	conn := ts.dial(t, grpc.WithChainUnaryInterceptor(UnaryClientInterceptor(breaker, retry)))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	// Deliberately NO idempotency-key metadata attached.
	_, err := echoUnary(ctx, conn, "charge-card-payload")

	// The interceptor must surface attempt 1's real outcome — Unavailable —
	// not silently succeed via a blind retry.
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("err code: got %v (err=%v), want Unavailable (attempt 1's outcome, no blind retry)", status.Code(err), err)
	}
	// The handler (mutation) must have run EXACTLY ONCE — a second
	// invocation would mean the interceptor double-executed the
	// mutation at the peer.
	if got := ts.echo.unaryCalls.Load(); got != 1 {
		t.Errorf("server unary calls: got %d, want 1 (no unsafe retry without idempotency-key opt-in)", got)
	}
	// Unavailable is a server-sick code — the breaker must still record
	// exactly one failure (method-safety gating doesn't change breaker
	// accounting semantics).
	if got := failureCount(breaker); got != 1 {
		t.Errorf("breaker failure count: got %d, want 1", got)
	}
}

// TestUnaryClientInterceptor_RetryWithIdempotencyKeyOptIn_4204 is the
// converse of the no-opt-in case above: WITH a non-empty idempotency-key
// metadata value, attempt >= 2 IS permitted, and the retry recovers.
func TestUnaryClientInterceptor_RetryWithIdempotencyKeyOptIn_4204(t *testing.T) {
	ts := newTestServer(t)
	var calls atomic.Int64
	ts.echo.behavior.Store(func() (string, error) {
		if calls.Add(1) == 1 {
			return "", status.Error(codes.Unavailable, "peer down (response lost)")
		}
		return "charge-committed", nil
	})
	breaker := newGRPCTestBreaker(t)
	retry := newGRPCTestRetry(t, 2)
	conn := ts.dial(t, grpc.WithChainUnaryInterceptor(UnaryClientInterceptor(breaker, retry)))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ctx = grpcCtxWithIdempotencyKey(ctx, "charge-key-4204")
	resp, err := echoUnary(ctx, conn, "charge-card-payload")
	if err != nil {
		t.Fatalf("RPC: %v (want recovery via opted-in retry)", err)
	}
	if resp != "charge-committed" {
		t.Errorf("resp: got %q, want %q", resp, "charge-committed")
	}
	if got := ts.echo.unaryCalls.Load(); got != 2 {
		t.Errorf("server unary calls: got %d, want 2 (retry fired with opt-in)", got)
	}
	if got := failureCount(breaker); got != 0 {
		t.Errorf("breaker failure count after retry-recovered success: got %d, want 0", got)
	}
}

// TestGRPCSafeToRetry_EmptyKeyValueNotOptedIn_4204 pins that a PRESENT
// but empty-string idempotency-key metadata value does NOT count as an
// opt-in — mirrors http.go's methodSafeToRetry treating an empty
// Idempotency-Key header as "not set".
func TestGRPCSafeToRetry_EmptyKeyValueNotOptedIn_4204(t *testing.T) {
	ctx := grpcCtxWithIdempotencyKey(context.Background(), "")
	if grpcSafeToRetry(ctx) {
		t.Errorf("grpcSafeToRetry with empty-string metadata value = true, want false")
	}
}

// TestGRPCSafeToRetry_NoOutgoingMetadata_4204 pins that a ctx with no
// outgoing metadata at all (the common case for a fresh call) is not
// safe to retry.
func TestGRPCSafeToRetry_NoOutgoingMetadata_4204(t *testing.T) {
	if grpcSafeToRetry(context.Background()) {
		t.Errorf("grpcSafeToRetry(no metadata) = true, want false")
	}
}

// TestUnaryClientInterceptor_DeadCtxDoesNotRecordBreakerSuccess_4205 is
// the core regression test for issue #4205: calling
// UnaryClientInterceptor with an ALREADY-CANCELLED ctx while the
// breaker sits in StateHalfOpen with a probe already granted to some
// OTHER in-flight caller (probeInFlight=true) must NOT touch the
// breaker at all — the invoker is never called, Record is never
// called, and the outstanding probe slot is left exactly as it was
// (not consumed/released by this dead-ctx call).
func TestUnaryClientInterceptor_DeadCtxDoesNotRecordBreakerSuccess_4205(t *testing.T) {
	b, err := NewBreaker(BreakerConfig{
		FailureThreshold: 1,
		RollingWindow:    time.Second,
		Cooldown:         30 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewBreaker: %v", err)
	}

	// Force StateHalfOpen with a probe already granted to a (simulated)
	// other in-flight caller — same direct-manipulation pattern used by
	// TestAllow_HalfOpenNoProbeInFlight in coverage_gaps_test.go (same
	// package).
	b.mu.Lock()
	b.state = StateHalfOpen
	b.probeInFlight = true
	b.mu.Unlock()

	invokerCalls := 0
	invoker := grpc.UnaryInvoker(func(_ context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
		invokerCalls++
		return nil
	})

	interceptor := UnaryClientInterceptor(b, nil)

	// Already-cancelled ctx.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err = interceptor(ctx, "/test.Service/Foo", new(string), new(string), nil, invoker)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled (raw ctx.Err(), pre-check fired before Allow)", err)
	}
	if invokerCalls != 0 {
		t.Errorf("invoker calls = %d, want 0 (dead ctx must not reach the wire)", invokerCalls)
	}
	// The breaker's FSM must be COMPLETELY untouched: still HalfOpen,
	// probeInFlight still true (the pre-existing probe from the OTHER
	// caller was neither released nor double-recorded), zero failures.
	if got := b.State(); got != StateHalfOpen {
		t.Errorf("breaker state = %v, want HalfOpen (untouched)", got)
	}
	b.mu.Lock()
	probeStillInFlight := b.probeInFlight
	b.mu.Unlock()
	if !probeStillInFlight {
		t.Errorf("probeInFlight = false, want true (the outstanding probe slot must not be consumed by the dead-ctx call)")
	}
	if got := failureCount(b); got != 0 {
		t.Errorf("breaker failure count = %d, want 0 (Record never called)", got)
	}
}

// TestUnaryClientInterceptor_DeadCtxOpenBreakerLeavesCooldownUntouched_4205
// covers the StateOpen (not yet HalfOpen) case: a dead ctx call arriving
// AFTER cooldown has elapsed must NOT trigger the lazy Open→HalfOpen
// transition (which only happens inside Allow()) — Allow() is never
// called at all, so the breaker stays Open, preserving the single
// HalfOpen probe for a genuine live-ctx caller.
func TestUnaryClientInterceptor_DeadCtxOpenBreakerLeavesCooldownUntouched_4205(t *testing.T) {
	fakeClock := time.Unix(1000, 0)
	b, err := NewBreaker(BreakerConfig{
		FailureThreshold: 1,
		RollingWindow:    time.Second,
		Cooldown:         30 * time.Second,
		now:              func() time.Time { return fakeClock },
	})
	if err != nil {
		t.Fatalf("NewBreaker: %v", err)
	}
	// Trip to Open.
	_ = b.Allow()
	b.Record(false)
	if got := b.State(); got != StateOpen {
		t.Fatalf("pre-condition: breaker state=%v, want Open", got)
	}
	// Advance past cooldown — a LIVE-ctx Allow() would now grant a
	// HalfOpen probe. A dead-ctx call must never reach that check.
	fakeClock = fakeClock.Add(31 * time.Second)

	interceptor := UnaryClientInterceptor(b, nil)
	invoker := grpc.UnaryInvoker(func(_ context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
		t.Fatal("invoker must not be called for a dead ctx")
		return nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = interceptor(ctx, "/test.Service/Foo", new(string), new(string), nil, invoker)

	if got := b.State(); got != StateOpen {
		t.Errorf("breaker state after dead-ctx call post-cooldown = %v, want Open (lazy HalfOpen transition never evaluated)", got)
	}
}

// TestStreamClientInterceptor_DeadCtxDoesNotRecordBreakerSuccess_4205
// covers the streaming path's ctx pre-check: a dead ctx must return
// ctx.Err() before breaker.Allow() / streamer() are reached, leaving
// the breaker completely untouched.
func TestStreamClientInterceptor_DeadCtxDoesNotRecordBreakerSuccess_4205(t *testing.T) {
	b, err := NewBreaker(BreakerConfig{
		FailureThreshold: 1,
		RollingWindow:    time.Second,
		Cooldown:         30 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewBreaker: %v", err)
	}
	b.mu.Lock()
	b.state = StateHalfOpen
	b.probeInFlight = true
	b.mu.Unlock()

	streamerCalls := 0
	fakeStreamer := grpc.Streamer(func(_ context.Context, _ *grpc.StreamDesc, _ *grpc.ClientConn, _ string, _ ...grpc.CallOption) (grpc.ClientStream, error) {
		streamerCalls++
		return nil, nil
	})

	interceptor := StreamClientInterceptor(b, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err = interceptor(ctx, &grpc.StreamDesc{}, nil, "/test.Service/Foo", fakeStreamer)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	if streamerCalls != 0 {
		t.Errorf("streamer calls = %d, want 0 (dead ctx must not reach the wire)", streamerCalls)
	}
	b.mu.Lock()
	probeStillInFlight := b.probeInFlight
	b.mu.Unlock()
	if !probeStillInFlight {
		t.Error("probeInFlight = false, want true (untouched by dead-ctx stream open)")
	}
	if got := failureCount(b); got != 0 {
		t.Errorf("breaker failure count = %d, want 0", got)
	}
}
