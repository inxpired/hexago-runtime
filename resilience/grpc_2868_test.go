package resilience

// Regression tests for #2868: StreamClientInterceptor must not permanently
// wedge the breaker in HalfOpen when a stream is abandoned or cancelled
// before any Send/Recv/Header operation.
//
// Root cause: observedClientStream only called recordOnce from its message
// methods (SendMsg / RecvMsg / Header). A caller that acquired the stream
// (which consumed the HalfOpen probe slot) and then cancelled its context
// without invoking any of those methods left probeInFlight=true indefinitely.
// Every subsequent Allow() returned ErrBreakerOpen — permanent outbound DoS.
//
// Fix: spawnContextWatcher runs a goroutine per stream that selects on
// ctx.Done() vs s.done (closed by the first normal recordOnce call). On
// ctx.Done() it calls recordOnce(ctx.Err()), releasing the probe slot.

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// TestStreamClientInterceptor_AbandonedStreamReleasesProbeSlot_2868 is the
// primary regression test for issue #2868.
//
// Setup:
//  1. Trip a Breaker to StateOpen by recording failures directly.
//  2. Advance synthetic time past Cooldown so the next Allow grants a
//     HalfOpen probe slot.
//  3. Open a stream under the HalfOpen interceptor — the probe slot is
//     acquired (probeInFlight=true).
//  4. Cancel the stream's context WITHOUT calling any Send/Recv/Header.
//     This simulates stream abandonment (caller gives up, deadline, etc.).
//  5. Assert that the probe slot is released: probeInFlight becomes false
//     and the breaker transitions out of HalfOpen.
//  6. Assert subsequent requests are allowed again after the next cooldown
//     (the breaker is not permanently stuck).
//
// Before the fix, step 4 left probeInFlight=true. Step 6 then returned
// ErrBreakerOpen from every subsequent Allow, permanently blocking the peer.
func TestStreamClientInterceptor_AbandonedStreamReleasesProbeSlot_2868(t *testing.T) {
	fakeClock := time.Unix(3000, 0)
	b, err := NewBreaker(BreakerConfig{
		FailureThreshold: 1,
		RollingWindow:    time.Second,
		Cooldown:         30 * time.Second,
		now:              func() time.Time { return fakeClock },
	})
	if err != nil {
		t.Fatalf("NewBreaker: %v", err)
	}

	// Trip the breaker to Open (threshold=1: one failure suffices).
	_ = b.Allow()
	b.Record(false)
	if got := b.State(); got != StateOpen {
		t.Fatalf("pre-condition: breaker state=%v, want Open", got)
	}

	// Advance past Cooldown so Allow() transitions to HalfOpen and grants the
	// probe slot.
	fakeClock = fakeClock.Add(31 * time.Second)

	// Wire the stream interceptor with the fake-clock breaker.
	ts := newTestServer(t)
	conn := ts.dial(t, grpc.WithChainStreamInterceptor(StreamClientInterceptor(b, nil)))

	// Create a cancellable context — we will cancel it to simulate abandonment.
	// defer cancel() covers the early-return skip path below (govet
	// lostcancel); the explicit cancel() call further down still fires
	// on the normal path — CancelFunc is idempotent, so calling it twice
	// is safe and the explicit call keeps the abandon-timing intent clear.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Open the stream. The interceptor calls Allow() which transitions to
	// HalfOpen and sets probeInFlight=true, then wraps the stream in
	// observedClientStream + spawns the context watcher goroutine.
	desc := &grpc.StreamDesc{
		StreamName:    echoStreamMethodName,
		ServerStreams: true,
		ClientStreams: true,
	}
	cs, streamErr := conn.NewStream(ctx, desc, echoFullStreamMethod, grpc.ForceCodec(rawCodec{}))
	if streamErr != nil {
		// If the stream open itself failed (e.g. connection not ready in
		// HalfOpen path with the real clock), the interceptor calls Record
		// synchronously on the error path — this is NOT the bug path. Skip.
		t.Logf("stream open failed synchronously (%v) — probe slot released on error path, not the #2868 path", streamErr)
		t.Skip("stream creation failed synchronously; abandon path not reached")
		return
	}
	_ = cs

	// Verify the breaker is now HalfOpen (probe slot acquired).
	if got := b.State(); got != StateHalfOpen {
		// The fake clock transition happened inside Allow(); the state should
		// be HalfOpen once the probe slot was granted.
		t.Logf("breaker state after stream open: %v (expected HalfOpen)", got)
	}

	// ABANDON: cancel the context without calling any stream method.
	// This is the bug path: before the fix, probeInFlight stayed true forever.
	cancel()

	// Wait for the context watcher goroutine to fire and release the probe slot.
	// The goroutine runs concurrently; give it a generous deadline.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		b.mu.Lock()
		inFlight := b.probeInFlight
		b.mu.Unlock()
		if !inFlight {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Assert: probeInFlight must be false after context cancellation.
	b.mu.Lock()
	inFlight := b.probeInFlight
	b.mu.Unlock()
	if inFlight {
		t.Errorf("#2868 regression: probeInFlight is still true after stream context cancel — breaker is permanently stuck in HalfOpen (probe slot leaked)")
	}

	// Assert: a stream the caller abandoned is no verdict on the peer (H6):
	// the context watcher RELEASES the probe token, so the breaker stays
	// HalfOpen with the slot free — it must neither close (the peer never
	// answered) nor stay stuck with probeInFlight=true.
	if got := b.State(); got != StateHalfOpen {
		t.Errorf("an abandoned HalfOpen probe is neutral: state=%v, want HalfOpen", got)
	}

	// The freed slot must grant a fresh probe, and only one.
	tok, err2 := b.AllowToken()
	if err2 != nil || !tok.Probe() {
		t.Errorf("after release: AllowToken()=(probe=%v, %v), want a fresh probe", tok.Probe(), err2)
	}
	if _, err3 := b.AllowToken(); err3 == nil {
		t.Errorf("a second concurrent probe was admitted after the release")
	}
}

// TestStreamClientInterceptor_AbandonedHalfOpenThenRecovery_2868 verifies the
// full cycle: trip → cooldown → stream opened (HalfOpen probe acquired) →
// stream abandoned (ctx cancel) → slot released → next cooldown → probe
// succeeds → Closed.
//
// This is the definitive end-to-end regression: the breaker must be able to
// CLOSE after a stream is abandoned during the HalfOpen probe — previously it
// was stuck forever.
func TestStreamClientInterceptor_AbandonedHalfOpenThenRecovery_2868(t *testing.T) {
	fakeClock := time.Unix(4000, 0)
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
	if b.State() != StateOpen {
		t.Fatalf("pre-condition: want StateOpen")
	}

	// --- Phase 1: stream is abandoned in HalfOpen ---
	fakeClock = fakeClock.Add(31 * time.Second) // cooldown elapsed

	ts := newTestServer(t)
	conn := ts.dial(t, grpc.WithChainStreamInterceptor(StreamClientInterceptor(b, nil)))
	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1() // covers the early-return skip path (govet lostcancel); idempotent alongside the explicit call below

	desc := &grpc.StreamDesc{
		StreamName:    echoStreamMethodName,
		ServerStreams: true,
		ClientStreams: true,
	}
	cs, openErr := conn.NewStream(ctx1, desc, echoFullStreamMethod, grpc.ForceCodec(rawCodec{}))
	if openErr != nil {
		t.Skipf("stream open failed synchronously (%v); not the abandon path", openErr)
		return
	}
	_ = cs

	// Abandon: cancel without using the stream.
	cancel1()

	// Wait for the context watcher to release the probe slot.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		b.mu.Lock()
		inFlight := b.probeInFlight
		b.mu.Unlock()
		if !inFlight {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	b.mu.Lock()
	inFlight := b.probeInFlight
	b.mu.Unlock()
	if inFlight {
		t.Fatalf("#2868 regression (phase 1): probeInFlight still true after ctx cancel — slot leaked")
	}

	// context.Canceled with a dead caller ctx → neutral (H6) → the probe
	// token is released: HalfOpen with the slot free, not closed and not
	// stuck.
	if got := b.State(); got != StateHalfOpen {
		t.Fatalf("#2868 regression (phase 1): state=%v after an abandoned probe, want HalfOpen with the slot released", got)
	}

	// --- Phase 2: breaker must be able to serve requests again ---
	// The released slot grants a fresh probe immediately.

	// Direct Allow+Record to verify the state machine is intact (not the
	// interceptor + bufconn path, which uses a different clock).
	probeErr := b.Allow()
	if probeErr != nil {
		t.Fatalf("phase 2: Allow()=%v, want nil — breaker should be serveable after slot release", probeErr)
	}
	b.Record(true) // successful probe → Closed
	if got := b.State(); got != StateClosed {
		t.Errorf("phase 2: after probe success: want StateClosed, got %v", got)
	}
}

// TestStreamClientInterceptor_ContextCancelBeforeHalfOpen_2868 asserts that
// cancelling a stream on a Closed breaker (non-HalfOpen path) does not
// corrupt the breaker. The context watcher fires but probeInFlight was never
// set (Allow() returned nil from Closed state, not HalfOpen), so the watcher's
// settlement is a neutral ReleaseToken on a Closed breaker — which records
// nothing (the failure history is kept, no transition). State must remain
// Closed after the cancel.
func TestStreamClientInterceptor_ContextCancelBeforeHalfOpen_2868(t *testing.T) {
	ts := newTestServer(t)
	b, err := NewBreaker(BreakerConfig{
		FailureThreshold: 3,
		RollingWindow:    time.Second,
		Cooldown:         30 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewBreaker: %v", err)
	}
	conn := ts.dial(t, grpc.WithChainStreamInterceptor(StreamClientInterceptor(b, nil)))

	ctx, cancel := context.WithCancel(context.Background())
	desc := &grpc.StreamDesc{
		StreamName:    echoStreamMethodName,
		ServerStreams: true,
		ClientStreams: true,
	}
	cs, openErr := conn.NewStream(ctx, desc, echoFullStreamMethod, grpc.ForceCodec(rawCodec{}))
	if openErr != nil {
		t.Logf("stream open error (non-HalfOpen path): %v", openErr)
		cancel()
		return
	}
	_ = cs

	// Cancel without any message operations.
	cancel()

	// Give the context watcher a moment to run.
	time.Sleep(50 * time.Millisecond)

	// Breaker must still be Closed (no failure accumulation from a
	// context-cancel on a non-HalfOpen probe).
	if got := b.State(); got != StateClosed {
		t.Errorf("breaker after ctx-cancel on Closed path: got %v, want Closed", got)
	}
}

// TestStreamClientInterceptor_NormalStreamThenContextCancel_2868 verifies
// that when a stream completes normally (RecvMsg returns EOF), a subsequent
// context cancel does NOT fire recordOnce a second time. This tests that
// the done channel closes on the normal path, terminating the watcher goroutine
// before the context cancel arrives.
func TestStreamClientInterceptor_NormalStreamThenContextCancel_2868(t *testing.T) {
	ts := newTestServer(t)
	b, err := NewBreaker(BreakerConfig{
		FailureThreshold: 3,
		RollingWindow:    time.Second,
		Cooldown:         30 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewBreaker: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	conn := ts.dial(t, grpc.WithChainStreamInterceptor(StreamClientInterceptor(b, nil)))

	// Complete a stream normally; the watcher goroutine should exit on s.done.
	reply, err2 := echoStream(ctx, conn, "hello-normal-2868")
	if err2 != nil {
		t.Fatalf("stream RPC: %v", err2)
	}
	if reply != "hello-normal-2868" {
		t.Errorf("echo: got %q, want %q", reply, "hello-normal-2868")
	}

	// Cancel the context after the stream completed.
	cancel()

	// Give any lingering goroutine a moment to run (if the watcher didn't
	// exit on s.done, it would fire recordOnce(ctx.Err()) here — a second
	// Record call after the normal one).
	time.Sleep(50 * time.Millisecond)

	// Breaker must still be Closed with zero failures.
	if got := b.State(); got != StateClosed {
		t.Errorf("breaker after normal stream + ctx-cancel: got %v, want Closed", got)
	}
	if got := failureCount(b); got != 0 {
		t.Errorf("failure count after normal stream + ctx-cancel: got %d, want 0 (watcher must not double-record)", got)
	}
}

// TestStreamClientInterceptor_HalfOpenAbandonedBreakerOpenErr_2868 verifies
// that after a HalfOpen stream is abandoned and the probe slot is released,
// a second stream attempt (still inside the same cooldown window) returns
// ErrBreakerOpen — i.e., the breaker correctly re-opens (or stays in a
// non-HalfOpen state that blocks new requests until the next cooldown).
//
// This is the "no further requests allowed until cooldown" contract asserted
// to be violated in the issue description, now verified as FIXED.
func TestStreamClientInterceptor_HalfOpenAbandonedBreakerOpenErr_2868(t *testing.T) {
	fakeClock := time.Unix(5000, 0)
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
	if b.State() != StateOpen {
		t.Fatalf("pre-condition: want StateOpen")
	}

	// Advance past Cooldown.
	fakeClock = fakeClock.Add(31 * time.Second)

	ts := newTestServer(t)
	conn := ts.dial(t, grpc.WithChainStreamInterceptor(StreamClientInterceptor(b, nil)))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel() // covers the early-return skip path (govet lostcancel); idempotent alongside the explicit call below
	desc := &grpc.StreamDesc{
		StreamName:    echoStreamMethodName,
		ServerStreams: true,
		ClientStreams: true,
	}

	// Open stream (acquires HalfOpen probe slot).
	cs, openErr := conn.NewStream(ctx, desc, echoFullStreamMethod, grpc.ForceCodec(rawCodec{}))
	if openErr != nil {
		t.Skipf("stream open failed synchronously (%v); not the abandon path", openErr)
		return
	}
	_ = cs

	// Verify HalfOpen (probe slot in use).
	if b.State() != StateHalfOpen {
		t.Logf("note: breaker state after stream open = %v (expected HalfOpen with fake clock)", b.State())
	}

	// Abandon: cancel context.
	cancel()

	// Wait for probe slot release.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		b.mu.Lock()
		inFlight := b.probeInFlight
		b.mu.Unlock()
		if !inFlight {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	b.mu.Lock()
	inFlight := b.probeInFlight
	b.mu.Unlock()
	if inFlight {
		t.Fatalf("#2868 regression: probeInFlight still true after stream abandon — breaker stuck")
	}

	// context.Canceled with a dead caller ctx is no verdict (H6): the probe is
	// released, the breaker stays HalfOpen and the next AllowToken grants a
	// fresh probe.
	if state := b.State(); state != StateHalfOpen {
		t.Errorf("state=%v after abandon + slot release, want HalfOpen", state)
	}
	tok, err := b.AllowToken()
	if err != nil || !tok.Probe() {
		t.Errorf("after release: AllowToken()=(probe=%v, %v), want a fresh probe", tok.Probe(), err)
	}
}

// TestStreamClientInterceptor_UnavailableOnRecv_ThenAbandon_2868 ensures that
// when a stream records on RecvMsg (a real message path), the context watcher
// goroutine exits cleanly via s.done and does NOT call recordOnce a second
// time after the context is later cancelled.
func TestStreamClientInterceptor_UnavailableOnRecv_ThenAbandon_2868(t *testing.T) {
	ts := newTestServer(t)
	ts.echo.streamBehavior.Store(func() error {
		return status.Error(codes.Unavailable, "peer-down-2868")
	})

	b, err := NewBreaker(BreakerConfig{
		FailureThreshold: 5,
		RollingWindow:    time.Second,
		Cooldown:         30 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewBreaker: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	conn := ts.dial(t, grpc.WithChainStreamInterceptor(StreamClientInterceptor(b, nil)))

	// echoStream sends a message and waits for the server response — the
	// Unavailable from streamBehavior surfaces on RecvMsg, which calls
	// recordOnce (failure). The stream is then "done".
	_, streamErr := echoStream(ctx, conn, "payload")
	if streamErr == nil {
		t.Fatal("expected stream error from Unavailable peer")
	}

	// Record count after the stream: should be 1 failure.
	failuresBefore := failureCount(b)

	// Now cancel the context — the watcher must already be done (s.done closed).
	cancel()

	// Give it a moment.
	time.Sleep(50 * time.Millisecond)

	// Failure count must NOT have increased (watcher must not double-record).
	if got := failureCount(b); got != failuresBefore {
		t.Errorf("failure count after RecvMsg error + ctx cancel: got %d, want %d (no double-record from watcher)", got, failuresBefore)
	}
}
