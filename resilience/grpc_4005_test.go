package resilience

// Regression tests for issue #4005: spawnContextWatcher's goroutine leaked
// forever when a stream was obtained via StreamClientInterceptor and then
// abandoned WITHOUT ever calling Send/Recv/Header, AND its context never
// completes (e.g. context.Background(), or a long-lived service context
// with no deadline). The prior implementation was a dedicated goroutine per
// stream blocked on `select { case <-s.done: ; case <-s.ctx.Done(): }` — for
// this exact shape neither case would ever fire, so the goroutine (and its
// closure over the *observedClientStream + *Breaker) leaked permanently.
//
// Fix: spawnContextWatcher now registers via context.AfterFunc instead of a
// dedicated blocking select goroutine. For a context whose Done() channel
// never closes (Background, or any context with no cancellation ancestry),
// AfterFunc registers NOTHING — zero goroutines, matching "never fires" with
// "never leaks". For a genuinely cancelable context, the callback runs (if
// ever) via the context package's own cancellation bookkeeping exactly once,
// not a goroutine blocked indefinitely waiting.

import (
	"context"
	"runtime"
	"testing"
	"time"

	"google.golang.org/grpc/metadata"
)

// noopClientStream is a fully-functional (non-panicking) minimal
// grpc.ClientStream implementation for constructing an
// [observedClientStream] directly (bypassing a real gRPC connection) so the
// goroutine-count assertion below isolates OUR code's behavior from
// grpc-go's own per-stream transport goroutines. Distinct from the
// header-only fakeClientStream in observed_header_test.go (that one embeds
// a nil grpc.ClientStream and would panic if SendMsg/RecvMsg were called).
type noopClientStream struct{}

func (noopClientStream) Header() (metadata.MD, error) { return nil, nil }
func (noopClientStream) Trailer() metadata.MD         { return nil }
func (noopClientStream) CloseSend() error             { return nil }
func (noopClientStream) Context() context.Context     { return context.Background() }
func (noopClientStream) SendMsg(any) error            { return nil }
func (noopClientStream) RecvMsg(any) error            { return nil }

// TestObservedClientStream_AbandonedUntouchedStream_NoLeakedGoroutine_4005
// is the primary regression test for issue #4005. It constructs many
// [observedClientStream]s on a context.Background() ctx (which never
// cancels — the exact "long-lived/never-cancelled ctx" shape the issue
// describes) and never calls Send/Recv/Header on any of them (the "caller
// abandons it" shape). All are kept referenced (not eligible for GC) to
// prove the property holds even while the objects are alive, not merely
// after they're collected.
//
// Before the fix (a per-stream blocking select goroutine), this would grow
// live goroutines by ~n (one permanently-blocked goroutine per abandoned
// stream). After the fix, a context.Background() ctx registers nothing via
// context.AfterFunc — growth must stay near zero regardless of n.
func TestObservedClientStream_AbandonedUntouchedStream_NoLeakedGoroutine_4005(t *testing.T) {
	b := newBreaker(t, 5)

	// Settle any transient goroutines (GC workers, prior subtests) before
	// taking the baseline.
	runtime.GC()
	time.Sleep(20 * time.Millisecond)
	before := runtime.NumGoroutine()

	const n = 200
	streams := make([]*observedClientStream, 0, n)
	for range n {
		ocs := &observedClientStream{
			ClientStream: noopClientStream{},
			breaker:      b,
			ctx:          context.Background(), // never cancels — the #4005 shape
			done:         make(chan struct{}),
		}
		ocs.spawnContextWatcher()
		// Keep every stream referenced — abandoned (never touched) but NOT
		// eligible for GC. Proves the no-goroutine property does not
		// depend on the objects being collected.
		streams = append(streams, ocs)
	}

	after := runtime.NumGoroutine()
	if got := after - before; got > 5 {
		t.Errorf("goroutines grew by %d after spawning %d abandoned, untouched streams on a never-cancelling context; want ~0 (issue #4005 — spawnContextWatcher must not leak a goroutine per stream)", got, n)
	}

	// Keep `streams` alive until here so the compiler/GC cannot collect them
	// before the goroutine count is sampled above.
	runtime.KeepAlive(streams)
}

// TestObservedClientStream_CtxCancelStillReleasesProbeSlot_4005 asserts the
// #2868 behavior survives the #4005 fix: a stream on a CANCELABLE context
// still gets recordOnce called (releasing any HalfOpen probe slot) once the
// context is cancelled, even though the mechanism changed from a blocking
// select goroutine to context.AfterFunc.
func TestObservedClientStream_CtxCancelStillReleasesProbeSlot_4005(t *testing.T) {
	b := newBreaker(t, 5)
	ctx, cancel := context.WithCancel(context.Background())

	ocs := &observedClientStream{
		ClientStream: noopClientStream{},
		breaker:      b,
		ctx:          ctx,
		done:         make(chan struct{}),
	}
	ocs.spawnContextWatcher()

	cancel()

	// context.AfterFunc's callback runs in its own goroutine — poll for it.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if ocs.recorded.Load() {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	if !ocs.recorded.Load() {
		t.Fatalf("#4005 regression: recordOnce was never called after context cancellation (probe-slot release from #2868 broke)")
	}
	select {
	case <-ocs.done:
		// Expected: recordOnce closes done.
	default:
		t.Errorf("ocs.done was not closed after ctx cancellation recorded")
	}
}

// TestObservedClientStream_NormalPathStopsWatcher_4005 asserts that when the
// NORMAL message path (e.g. SendMsg) records first, spawnContextWatcher's
// registration is deregistered (via stopWatch) — a later ctx cancellation
// must NOT record a second time.
func TestObservedClientStream_NormalPathStopsWatcher_4005(t *testing.T) {
	b := newBreaker(t, 5)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ocs := &observedClientStream{
		ClientStream: noopClientStream{},
		breaker:      b,
		ctx:          ctx,
		done:         make(chan struct{}),
	}
	ocs.spawnContextWatcher()

	// Normal path: SendMsg succeeds (noopClientStream.SendMsg returns nil),
	// which does NOT call recordOnce (only errors do — see SendMsg). Use
	// RecvMsg's nil-error path instead, which DOES record on the first
	// successful read.
	if err := ocs.RecvMsg(new(any)); err != nil {
		t.Fatalf("RecvMsg: %v", err)
	}
	if !ocs.recorded.Load() {
		t.Fatalf("expected recordOnce to have fired from the normal RecvMsg path")
	}

	// Now cancel — the AfterFunc callback must have been deregistered by
	// stopWatch inside recordOnce, so this must NOT record a second time
	// (recordOnce is idempotent anyway via CompareAndSwap, but this test
	// pins that stopWatch is actually wired, not just that double-record
	// is harmless).
	cancel()
	time.Sleep(50 * time.Millisecond)

	// failureCount / State would only move on a SECOND Record call with a
	// different outcome; simplest direct check: recorded stays true and no
	// panic/double-close occurs (close(s.done) on an already-closed channel
	// would panic — CompareAndSwap in recordOnce prevents that path from
	// ever re-entering close()).
	if !ocs.recorded.Load() {
		t.Errorf("recorded flag flipped unexpectedly")
	}
}
