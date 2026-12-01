package resilience

// The H6 and attempt-budget tests end the caller's context while its call is on
// the wire. A timer or short deadline armed before the call can fire first on a
// loaded host: the ctx pre-check then returns without admitting the call, so a
// probe test reads state=open and a Closed-history test passes without testing
// anything (#5832, #5820). These helpers end the context from the far side of
// the breaker instead, and record that the call got there.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// h6Wire ends the caller's context once a call has reached the peer.
type h6Wire struct {
	b             *Breaker
	end           func()
	reached, held atomic.Bool
}

// hit is called by the base transport or the peer: it records the arrival and
// whether the HalfOpen probe slot was held then, and ends the caller's context.
func (w *h6Wire) hit() {
	w.held.Store(h6ProbeHeld(w.b))
	w.reached.Store(true)
	w.end()
}

// wantReached is the positive control: the call was admitted and got to the peer.
func (w *h6Wire) wantReached(t *testing.T) {
	t.Helper()
	if !w.reached.Load() {
		t.Fatal("the call never reached the peer, so the context did not end mid-call")
	}
}

// wantProbeOnWire is wantReached for a HalfOpen probe: the probe slot was held
// when the context ended.
func (w *h6Wire) wantProbeOnWire(t *testing.T) {
	t.Helper()
	w.wantReached(t)
	if !w.held.Load() {
		t.Fatal("the call reached the peer without holding the probe slot")
	}
}

// stalled is a base transport that reports the arrival, waits for the request
// ctx to end and returns errOf(ctx).
func (w *h6Wire) stalled(errOf func(context.Context) error) http.RoundTripper {
	return roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		w.hit()
		<-r.Context().Done()
		return nil, errOf(r.Context())
	})
}

// server is h6StalledServer whose handler reports the arrival.
func (w *h6Wire) server(t *testing.T) *httptest.Server {
	t.Helper()
	rel := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		w.hit()
		<-rel
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(rel) })
	return srv
}

// unary is a gRPC echo behaviour that reports the arrival and stalls.
func (w *h6Wire) unary(rel chan struct{}) func() (string, error) {
	return func() (string, error) {
		w.hit()
		<-rel
		return "late", nil
	}
}

// h6Expiring is a caller context with a deadline that passes only when the test
// says so: Err is DeadlineExceeded and context.Cause is the given cause from
// then on. Its Deadline is a minute away, so nothing reads it as already past.
type h6Expiring struct {
	context.Context // a WithCancelCause ctx, which answers context.Cause
	deadline        time.Time
	done            chan struct{}
	expired         atomic.Bool
}

func (c *h6Expiring) Deadline() (time.Time, bool) { return c.deadline, true }
func (c *h6Expiring) Done() <-chan struct{}       { return c.done }
func (c *h6Expiring) Err() error {
	if c.expired.Load() {
		return context.DeadlineExceeded
	}
	return nil
}

// h6NewExpiring returns the context and the func that expires it. A nil cause
// means context.DeadlineExceeded, as with context.WithTimeout.
func h6NewExpiring(t *testing.T, cause error) (context.Context, func()) {
	t.Helper()
	if cause == nil {
		cause = context.DeadlineExceeded
	}
	inner, cancel := context.WithCancelCause(context.Background())
	c := &h6Expiring{Context: inner, deadline: time.Now().Add(time.Minute), done: make(chan struct{})}
	var once sync.Once
	expire := func() {
		once.Do(func() {
			cancel(cause)
			c.expired.Store(true)
			close(c.done)
		})
	}
	t.Cleanup(expire)
	return c, expire
}

// TestH6ExpiringContext_5832 pins the fake against the real thing: before
// expiry it is live, after it Err, Cause and a derived context read as an
// expired context.WithTimeoutCause does.
func TestH6ExpiringContext_5832(t *testing.T) {
	for _, cause := range []error{nil, context.Canceled} {
		real, stop := context.WithTimeoutCause(context.Background(), 0, cause)
		defer stop()
		<-real.Done()
		fake, expire := h6NewExpiring(t, cause)
		child, cancel := context.WithCancel(fake)
		defer cancel()
		if fake.Err() != nil || context.Cause(fake) != nil || child.Err() != nil {
			t.Fatalf("cause %v: the context is not live before expiry", cause)
		}
		expire()
		<-child.Done()
		for name, ctx := range map[string]context.Context{"parent": fake, "child": child} {
			if !errors.Is(ctx.Err(), real.Err()) || !errors.Is(context.Cause(ctx), context.Cause(real)) {
				t.Errorf("cause %v, %s: Err=%v Cause=%v, want %v and %v", cause, name, ctx.Err(), context.Cause(ctx), real.Err(), context.Cause(real))
			}
		}
	}
}
