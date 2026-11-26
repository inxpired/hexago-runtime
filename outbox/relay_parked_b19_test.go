package outbox

import (
	"bytes"
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// relay_parked_b19_test.go — B19 review R1 on #5593: warn-once only after the
// requeue lands, a parked-row COUNT that costs nothing without a consumer and
// never stalls Run, and a Health that tells "cannot count" from "count failed".

// countingStore wraps a Store with an Unparker whose ParkedCount is scripted.
type countingStore struct {
	Store
	calls atomic.Int32
	count func(ctx context.Context) (int, error)
}

func (c *countingStore) Unpark(context.Context, []string) error { return nil }

func (c *countingStore) ParkedCount(ctx context.Context) (int, error) {
	c.calls.Add(1)
	if c.count == nil {
		return 0, nil
	}
	return c.count(ctx)
}

// TestRelay_RefreshParkedSkipsTheCountWithoutAnObserver: the periodic COUNT
// exists only to feed the gauge observer; without one it is pure load.
func TestRelay_RefreshParkedSkipsTheCountWithoutAnObserver(t *testing.T) {
	st := &countingStore{Store: NewMemStore(WithParkAfter(1))}
	r := NewRelay(st, &fakePublisher{})
	r.refreshParked(context.Background())
	if got := st.calls.Load(); got != 0 {
		t.Fatalf("refreshParked issued %d ParkedCount call(s) with no observer registered, want 0", got)
	}
}

// TestRelay_RefreshParkedBoundsTheCount: the COUNT runs under a deadline of at
// most DefaultParkedRefresh, so a slow store cannot hold the poll loop.
func TestRelay_RefreshParkedBoundsTheCount(t *testing.T) {
	var deadline time.Time
	var hasDeadline bool
	st := &countingStore{Store: NewMemStore(WithParkAfter(1)), count: func(ctx context.Context) (int, error) {
		deadline, hasDeadline = ctx.Deadline()
		return 0, nil
	}}
	r := NewRelay(st, &fakePublisher{}, WithParkedObserver(func(int) {}))
	start := time.Now()
	r.refreshParked(context.Background())
	if !hasDeadline {
		t.Fatal("ParkedCount ran on a context with no deadline")
	}
	if d := deadline.Sub(start); d > DefaultParkedRefresh+time.Second {
		t.Fatalf("ParkedCount deadline is %v away, want at most DefaultParkedRefresh (%v)", d, DefaultParkedRefresh)
	}
}

// TestRelay_RunIsNotBlockedByASlowParkedCount: a ParkedCount that hangs must
// not stop the relay from delivering newly enqueued records.
func TestRelay_RunIsNotBlockedByASlowParkedCount(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	st := &countingStore{Store: NewMemStore(), count: func(ctx context.Context) (int, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return 0, ctx.Err()
	}}
	pub := &fakePublisher{}
	r := NewRelay(st, pub, WithPollInterval(5*time.Millisecond), WithParkedObserver(func(int) {}))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = r.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })

	for st.calls.Load() == 0 { // Run is now inside the (hanging) COUNT
		time.Sleep(time.Millisecond)
	}
	if err := st.Enqueue(ctx, Record{ID: "late-1", Subject: "s"}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for publishedCount(pub) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("a record enqueued while ParkedCount hangs was not delivered: Run is blocked on the COUNT")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestRelay_HealthDistinguishesACountFailureFromUnsupported: a transient
// ParkedCount failure must not read as "this store cannot count".
func TestRelay_HealthDistinguishesACountFailureFromUnsupported(t *testing.T) {
	boom := errors.New("db down")
	st := &countingStore{Store: NewMemStore(), count: func(context.Context) (int, error) { return 0, boom }}
	r := NewRelay(st, &fakePublisher{})
	h := r.Health(context.Background())
	if !h.ParkedSupported || !errors.Is(h.ParkedErr, boom) {
		t.Fatalf("Health = %+v after a transient count failure, want ParkedSupported true with ParkedErr %v", h, boom)
	}

	unsupported := &countingStore{Store: NewMemStore(), count: func(context.Context) (int, error) { return 0, ErrParkedCountUnsupported }}
	if h := NewRelay(unsupported, &fakePublisher{}).Health(context.Background()); h.ParkedSupported {
		t.Fatalf("Health = %+v for ErrParkedCountUnsupported, want ParkedSupported false", h)
	}
}

// failFirstRequeueStore fails its first Requeue without delegating.
type failFirstRequeueStore struct {
	Store
	failed atomic.Bool
}

func (f *failFirstRequeueStore) Requeue(ctx context.Context, token string, ids []string, d time.Duration) error {
	if f.failed.CompareAndSwap(false, true) {
		return errors.New("requeue: db down")
	}
	return f.Store.Requeue(ctx, token, ids, d)
}

// TestRelay_WarnsOnlyWhenTheRequeueLands: the threshold warning is logged once
// the new attempt count is persisted; a failed requeue (the record is
// re-claimed and re-fails at the same count) must not double-fire it.
func TestRelay_WarnsOnlyWhenTheRequeueLands(t *testing.T) {
	var buf bytes.Buffer
	st := &failFirstRequeueStore{Store: NewMemStore(WithLeaseTTL(time.Millisecond))}
	r := failingRelay(t, st, WithLogger(warnLogger(&buf)), WithWarnAfterAttempts(1))
	ctx := context.Background()

	r.drainAll(ctx) // publish fails, Requeue fails: nothing persisted
	if got := warnCount(buf.String()); got != 0 {
		t.Fatalf("warned %d time(s) although the requeue did not land\n%s", got, buf.String())
	}
	time.Sleep(5 * time.Millisecond) // the lease lapses
	r.drainAll(ctx)                  // same attempt count, Requeue lands
	if got := warnCount(buf.String()); got != 1 {
		t.Fatalf("threshold warnings = %d, want exactly 1\n%s", got, buf.String())
	}
}

func publishedCount(p *fakePublisher) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.calls)
}
