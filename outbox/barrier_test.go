package outbox

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// TestBarrier_ResolveBeforeWaitIsNoOp pins the documented "Resolve with no
// waiter is a no-op" contract: a Resolve that arrives before any Wait has
// registered for that key does not get buffered for a later Wait to pick
// up — the later Wait blocks exactly as if Resolve had never been called,
// and times out on its own ctx. This is what makes a late Settled/Failed
// for an already-abandoned wait harmless (§6.5's timeout→reconcile path).
func TestBarrier_ResolveBeforeWaitIsNoOp(t *testing.T) {
	b := NewBarrier()
	b.Resolve("rec-1", Outcome{Settled: true})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := b.Wait(ctx, "rec-1")
	if err == nil {
		t.Fatalf("Wait after a no-waiter Resolve returned nil error, want timeout")
	}
	if !errors.Is(err, ErrBarrierTimeout) {
		t.Fatalf("Wait error = %v, want errors.Is ErrBarrierTimeout", err)
	}
}

// TestBarrier_ResolveAfterWaitDelivers is the mirror case: a Wait already
// registered receives the Outcome once Resolve is called for its key.
func TestBarrier_ResolveAfterWaitDelivers(t *testing.T) {
	b := NewBarrier()
	started := make(chan struct{})
	result := make(chan Outcome, 1)
	errc := make(chan error, 1)

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		close(started)
		outcome, err := b.Wait(ctx, "rec-2")
		result <- outcome
		errc <- err
	}()

	<-started
	// Wait for the registration itself. The buffered channel makes delivery
	// safe once a waiter EXISTS, but a Resolve that arrives before
	// registration is dropped outright, not buffered (#4808).
	waitForWaitersOnKey(t, b, "rec-2", 1)
	b.Resolve("rec-2", Outcome{Settled: true, Reason: ""})

	if err := <-errc; err != nil {
		t.Fatalf("Wait error = %v, want nil", err)
	}
	got := <-result
	if !got.Settled {
		t.Fatalf("Wait outcome = %+v, want Settled=true", got)
	}
}

// TestBarrier_ResolveRacesWaitRegistration hammers the boundary where
// Resolve is invoked concurrently with Wait's own registration (no sleep),
// asserting Wait still observes the outcome rather than a lost update — the
// "delivered before/around Wait" scenario without an artificial ordering.
func TestBarrier_ResolveRacesWaitRegistration(t *testing.T) {
	for i := range 50 {
		b := NewBarrier()
		var wg sync.WaitGroup
		wg.Add(2)
		var outcome Outcome
		var waitErr error
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			outcome, waitErr = b.Wait(ctx, "race-key")
		}()
		go func() {
			defer wg.Done()
			// Best-effort: give Wait a head start to register so this
			// isn't a guaranteed no-op Resolve; a couple of runtime.Gosched
			// yields via a short sleep is enough without flaking the
			// assertion below (which tolerates the no-op path too).
			time.Sleep(time.Millisecond)
			b.Resolve("race-key", Outcome{Settled: true})
		}()
		wg.Wait()
		// Either Wait genuinely observed Resolve (no error, Settled),
		// or it lost the race to registration and legitimately timed
		// out — both are documented-correct; what must NEVER happen is
		// a panic, deadlock, or a corrupted Outcome value.
		if waitErr == nil && !outcome.Settled {
			t.Fatalf("iteration %d: Wait returned nil error but Settled=false", i)
		}
		if waitErr != nil && !errors.Is(waitErr, ErrBarrierTimeout) {
			t.Fatalf("iteration %d: Wait error = %v, want nil or ErrBarrierTimeout", i, waitErr)
		}
	}
}

// TestBarrier_WaitTimeoutReturnsDistinctError pins the documented timeout
// shape: ctx expiry (no Resolve ever called) returns an error that is both
// the context error and ErrBarrierTimeout.
func TestBarrier_WaitTimeoutReturnsDistinctError(t *testing.T) {
	b := NewBarrier()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()

	outcome, err := b.Wait(ctx, "never-resolved")
	if err == nil {
		t.Fatalf("Wait returned nil error, want timeout")
	}
	if !errors.Is(err, ErrBarrierTimeout) {
		t.Fatalf("Wait error = %v, want errors.Is ErrBarrierTimeout", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Wait error = %v, want errors.Is context.DeadlineExceeded", err)
	}
	if outcome != (Outcome{}) {
		t.Fatalf("Wait outcome on timeout = %+v, want zero value", outcome)
	}
}

// TestBarrier_WaitCtxCancellation pins the cancellation-specific branch of
// the same timeout path: an explicit cancel (not a deadline) unblocks Wait
// with an error wrapping context.Canceled.
func TestBarrier_WaitCtxCancellation(t *testing.T) {
	b := NewBarrier()
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	errc := make(chan error, 1)

	go func() {
		close(started)
		_, err := b.Wait(ctx, "cancel-me")
		errc <- err
	}()

	<-started
	time.Sleep(5 * time.Millisecond)
	cancel()

	err := <-errc
	if !errors.Is(err, ErrBarrierTimeout) {
		t.Fatalf("Wait error = %v, want errors.Is ErrBarrierTimeout", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Wait error = %v, want errors.Is context.Canceled", err)
	}
}

// TestBarrier_ConcurrentWaitersDistinctKeys asserts keys are fully
// independent: N goroutines each Wait on their own key and are resolved
// only by a Resolve naming that exact key — no cross-key leakage or
// blocking.
func TestBarrier_ConcurrentWaitersDistinctKeys(t *testing.T) {
	b := NewBarrier()
	const n = 32
	var wg sync.WaitGroup
	results := make([]Outcome, n)
	errs := make([]error, n)

	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			key := keyFor(i)
			outcome, err := b.Wait(ctx, key)
			results[i] = outcome
			errs[i] = err
		}(i)
	}

	// Wait for every waiter to register, then resolve every key in a
	// scrambled order. See waitForDistinctKeys for why this is not a sleep.
	waitForDistinctKeys(t, b, n)
	for i := n - 1; i >= 0; i-- {
		b.Resolve(keyFor(i), Outcome{Settled: i%2 == 0, Reason: reasonFor(i)})
	}
	wg.Wait()

	for i := range n {
		if errs[i] != nil {
			t.Fatalf("key %d: Wait error = %v, want nil", i, errs[i])
		}
		want := Outcome{Settled: i%2 == 0, Reason: reasonFor(i)}
		if results[i] != want {
			t.Fatalf("key %d: outcome = %+v, want %+v", i, results[i], want)
		}
	}
}

func keyFor(i int) string {
	return "key-" + string(rune('a'+i%26)) + string(rune('0'+i/26))
}

func reasonFor(i int) string {
	if i%2 == 0 {
		return ""
	}
	return "peer declined"
}

// TestBarrier_DoubleResolveIsIdempotent asserts a second Resolve for a key
// already delivered-to (and cleared) is a safe no-op — never a panic, never
// a double-delivery to a fresh Wait on the same key.
func TestBarrier_DoubleResolveIsIdempotent(t *testing.T) {
	b := NewBarrier()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	started := make(chan struct{})
	result := make(chan Outcome, 1)
	go func() {
		close(started)
		outcome, err := b.Wait(ctx, "dup-key")
		if err != nil {
			t.Errorf("Wait error = %v, want nil", err)
		}
		result <- outcome
	}()
	<-started
	waitForWaitersOnKey(t, b, "dup-key", 1)

	b.Resolve("dup-key", Outcome{Settled: true})
	b.Resolve("dup-key", Outcome{Settled: false, Reason: "should never be observed"})

	got := <-result
	if !got.Settled {
		t.Fatalf("outcome = %+v, want the FIRST Resolve's Settled=true", got)
	}

	// The second Resolve must not have left a stale registration that
	// would corrupt a brand new Wait on the same key.
	ctx2, cancel2 := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel2()
	_, err := b.Wait(ctx2, "dup-key")
	if !errors.Is(err, ErrBarrierTimeout) {
		t.Fatalf("Wait after double-Resolve = %v, want timeout (no leaked registration)", err)
	}
}

// TestBarrier_MultipleWaitersSameKeyBothDelivered asserts the documented
// fan-out: two callers Waiting on the SAME key both receive the one
// Resolve's Outcome.
func TestBarrier_MultipleWaitersSameKeyBothDelivered(t *testing.T) {
	b := NewBarrier()
	const waiters = 3
	var wg sync.WaitGroup
	results := make([]Outcome, waiters)
	errs := make([]error, waiters)
	started := make(chan struct{}, waiters)

	for i := range waiters {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			started <- struct{}{}
			outcome, err := b.Wait(ctx, "fan-out-key")
			results[i] = outcome
			errs[i] = err
		}(i)
	}
	for range waiters {
		<-started
	}
	// `started` fires BEFORE Wait registers, so it is not sufficient on its
	// own — wait for the registrations themselves (#4808).
	waitForWaitersOnKey(t, b, "fan-out-key", waiters)
	b.Resolve("fan-out-key", Outcome{Settled: true, Reason: ""})
	wg.Wait()

	for i := range waiters {
		if errs[i] != nil {
			t.Fatalf("waiter %d: error = %v, want nil", i, errs[i])
		}
		if !results[i].Settled {
			t.Fatalf("waiter %d: outcome = %+v, want Settled=true", i, results[i])
		}
	}
}

// TestBarrier_RaceHammer exercises many goroutines concurrently Waiting
// and Resolving across a shared pool of keys, with a mix of genuine
// resolves, timeouts, and cancellations — the concurrency-primitive
// stress case this file's -race -count=5 CI invocation targets.
func TestBarrier_RaceHammer(t *testing.T) {
	b := NewBarrier()
	const (
		goroutines = 64
		keys       = 8
	)
	var wg sync.WaitGroup
	for g := range goroutines {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			key := keyFor(g % keys)
			// A short, varied timeout so some waiters genuinely time
			// out while others race a resolve.
			timeout := time.Duration(1+g%5) * time.Millisecond
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			_, err := b.Wait(ctx, key)
			if err != nil && !errors.Is(err, ErrBarrierTimeout) {
				t.Errorf("goroutine %d: Wait error = %v, want nil or ErrBarrierTimeout", g, err)
			}
		}(g)
	}
	for g := range goroutines * 2 {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			key := keyFor(g % keys)
			b.Resolve(key, Outcome{Settled: g%2 == 0})
		}(g)
	}
	wg.Wait()
}

// waitForDistinctKeys blocks until the barrier holds registered waiters for at
// least n distinct keys, and fails the test if that never happens.
//
// A fixed sleep CANNOT be used for this. Resolve drops the outcome for a key
// with no registered waiter (it reads b.waiters[key], finds nothing, and
// returns), so a Resolve that beats its Wait is lost permanently and that
// waiter blocks until its context deadline. 10 ms was enough for 32 goroutines
// to register on an idle machine and not enough on a loaded CI host: main went
// red on exactly that, reporting `key 12: Wait error = context deadline
// exceeded` (#4808). Waiting for the CONDITION rather than for a duration makes
// the test independent of how busy the scheduler is.
func waitForDistinctKeys(t *testing.T, b *Barrier, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		b.mu.Lock()
		got := len(b.waiters)
		b.mu.Unlock()
		if got >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d of %d distinct keys registered a waiter within 5s — "+
				"the test cannot Resolve yet without the outcome being dropped (#4808)", got, n)
		}
		time.Sleep(200 * time.Microsecond)
	}
}

// waitForWaitersOnKey blocks until key holds at least n registered waiters.
// Same reasoning as waitForDistinctKeys: a Resolve that lands first is dropped.
func waitForWaitersOnKey(t *testing.T, b *Barrier, key string, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		b.mu.Lock()
		got := len(b.waiters[key])
		b.mu.Unlock()
		if got >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("key %q had %d of %d waiters registered within 5s — "+
				"Resolve now would be dropped for the unregistered ones (#4808)", key, got, n)
		}
		time.Sleep(200 * time.Microsecond)
	}
}
