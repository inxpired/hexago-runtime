package resilience

// H6 round 2: a caller cancel whose cause wraps DeadlineExceeded, the stream
// creation panic guard, and the fake-clock probe helpers the honest
// "released with no verdict" assertions need (a real 20ms cooldown lets a
// poll re-issue the probe and mask a leak or a FAILURE verdict).

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// h6FakeHalfOpen returns a threshold-1 breaker with a 30s cooldown on a
// frozen clock, tripped and advanced so the next admission is the HalfOpen
// probe. Nothing re-issues a probe or reopens on its own.
func h6FakeHalfOpen(t *testing.T) *Breaker {
	t.Helper()
	clock := time.Unix(7000, 0)
	b, err := NewBreaker(BreakerConfig{FailureThreshold: 1, RollingWindow: time.Second, Cooldown: 30 * time.Second, now: func() time.Time { return clock }})
	if err != nil {
		t.Fatal(err)
	}
	tok, err := b.AllowToken()
	if err != nil {
		t.Fatal(err)
	}
	b.RecordToken(tok, false)
	clock = clock.Add(31 * time.Second)
	return b
}

func h6ProbeHeld(b *Breaker) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.probeInFlight
}

// h6WaitProbeReleased waits (without calling AllowToken) for the probe slot to
// be released, then asserts HalfOpen with a free slot.
func h6WaitProbeReleased(t *testing.T, b *Breaker, what string) {
	t.Helper()
	for dl := time.Now().Add(2 * time.Second); time.Now().Before(dl) && h6ProbeHeld(b); time.Sleep(2 * time.Millisecond) {
	}
	if h6ProbeHeld(b) {
		t.Fatalf("%s: the probe slot was never released", what)
	}
	if got := b.State(); got != StateHalfOpen {
		t.Fatalf("%s: state=%v, want half_open (no verdict)", what, got)
	}
}

// Round 2 finding 1: errgroup-style cancel, cause wraps DeadlineExceeded.
func TestH6_HTTP_CallerCancelWithDeadlineKindCauseIsNeutral(t *testing.T) {
	cause := fmt.Errorf("sibling call: %w", context.DeadlineExceeded)
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(cause)
	if got := classifyHTTP(ctx, nil, cause); got != outcomeNeutral {
		t.Errorf("classifyHTTP = %v, want neutral", got)
	}
	// Transport parity: grpc-go reports ctx.Err() as Canceled.
	if got := classifyGRPC(ctx, status.Error(codes.Canceled, "context canceled")); got != outcomeNeutral {
		t.Errorf("classifyGRPC = %v, want neutral", got)
	}
	// A peer timeout under a PLAIN cancel is not the cause: still failure.
	plain, cancelPlain := context.WithCancel(context.Background())
	cancelPlain()
	if got := classifyHTTP(plain, nil, cause); got != outcomeFailure {
		t.Errorf("plain cancel + DE error = %v, want failure", got)
	}
}

// The sibling cancel arrives while the probe is in flight, not on a timer: a
// cancel armed with time.AfterFunc(10ms) could fire before RoundTrip reached the
// breaker on a saturated host (CI load 50 and more), and then the ctx pre-check
// returns without admitting the call, the lazy Open to HalfOpen move never
// happens and the test read "state=open" for a call that never started
// (issue #5820). The base transport therefore cancels the request's context
// itself, once the breaker has admitted the probe and the call is on the wire,
// and records that the probe was held at that moment: the positive control that
// the call reached the breaker at all.
func TestH6_HTTP_SiblingTimeoutCauseKeepsProbeFree(t *testing.T) {
	cause := fmt.Errorf("sibling call: %w", context.DeadlineExceeded)
	b := h6FakeHalfOpen(t)
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	onWire, heldOnWire := false, false
	base := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		onWire, heldOnWire = true, h6ProbeHeld(b)
		cancel(cause) // errgroup-style: a sibling's timeout cancels the group's context
		<-r.Context().Done()
		return nil, context.Cause(r.Context())
	})
	_ = h6Do(HTTPTransport(b, nil, base), h6HTTPReq(t, ctx, http.MethodGet))
	if !onWire || !heldOnWire {
		t.Fatalf("the call reached the wire = %v with the probe held = %v: the cancel did not arrive mid-probe", onWire, heldOnWire)
	}
	h6WaitProbeReleased(t, b, "errgroup-style cancel")
}

// Round 2 finding 2: a panic while creating the stream must settle the token.
func TestH6_Stream_CreationPanicReleasesProbe(t *testing.T) {
	b := h6FakeHalfOpen(t)
	func() {
		defer func() { _ = recover() }()
		_, _ = StreamClientInterceptor(b, nil)(context.Background(), &grpc.StreamDesc{}, nil, "/svc/S",
			func(context.Context, *grpc.StreamDesc, *grpc.ClientConn, string, ...grpc.CallOption) (grpc.ClientStream, error) {
				panic("inner interceptor")
			})
	}()
	if h6ProbeHeld(b) {
		t.Fatal("probe slot leaked by the stream-creation panic")
	}
	if got := b.State(); got != StateOpen {
		t.Fatalf("state=%v, want open (a panic is a failure, like the unary path)", got)
	}
}

// Round 2 finding 3 (honest rewrite of the SendMsg io.EOF watcher subtest):
// the verdict is read before any AllowToken call and the cooldown cannot
// re-issue the probe.
func TestH6_Stream_SendEOFHoldsProbeUntilWatcherReleases(t *testing.T) {
	b := h6FakeHalfOpen(t)
	ctx, cancel := context.WithCancel(context.Background())
	cs, err := openFakeStream(ctx, b, &fakeStream{send: func() error { return io.EOF }})
	if err != nil {
		t.Fatal(err)
	}
	if err := cs.SendMsg("x"); !errors.Is(err, io.EOF) {
		t.Fatalf("SendMsg err=%v", err)
	}
	if got := b.State(); got != StateHalfOpen {
		t.Fatalf("SendMsg io.EOF settled the probe: state=%v", got)
	}
	if !h6ProbeHeld(b) {
		t.Fatal("SendMsg io.EOF released the probe early")
	}
	cancel()
	h6WaitProbeReleased(t, b, "watcher release after SendMsg io.EOF")
}
