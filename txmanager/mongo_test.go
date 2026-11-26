package txmanager

import (
	"context"
	"errors"
	"testing"
)

// fakeMongoRunner emulates the generated project's closure over
// mongo's client.StartSession + session.WithTransaction: it runs fn
// with a session-bound context, records commit/abort like
// session.WithTransaction + a deferred EndSession would, and
// re-propagates fn errors / panics unchanged.
type fakeMongoRunner struct {
	committed bool
	aborted   bool
	invoked   bool
	starts    int // number of session.WithTransaction invocations (begin count)
}

func (r *fakeMongoRunner) run(ctx context.Context, fn func(ctx context.Context) error) (err error) {
	r.invoked = true
	r.starts++
	// session.WithTransaction passes a session-bound context; a panic
	// unwinds with the session still uncommitted, so the deferred
	// EndSession aborts (mirrored here) and the panic re-propagates.
	defer func() {
		if p := recover(); p != nil {
			r.aborted = true
			panic(p)
		}
	}()
	if ferr := fn(ctx); ferr != nil {
		r.aborted = true
		return ferr
	}
	r.committed = true
	return nil
}

// TestNewMongoTxManager_NilRunnerPanics pins the fail-loud constructor
// contract (a nil runner is an operator misconfig).
func TestNewMongoTxManager_NilRunnerPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("NewMongoTxManager(nil) must panic")
		}
	}()
	_ = NewMongoTxManager(nil)
}

// TestMongoTxManager_CommitsOnNil pins commit-on-nil and that the
// session marker is visible to adapters (MongoSessionActive) inside
// the transaction and absent outside it.
func TestMongoTxManager_CommitsOnNil(t *testing.T) {
	if MongoSessionActive(context.Background()) {
		t.Fatal("MongoSessionActive must be false outside a transaction")
	}
	r := &fakeMongoRunner{}
	m := NewMongoTxManager(r.run)
	err := m.WithTransaction(context.Background(), func(ctx context.Context) error {
		if !MongoSessionActive(ctx) {
			t.Error("MongoSessionActive must be true inside the transaction")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithTransaction: %v", err)
	}
	if !r.committed || r.aborted {
		t.Errorf("want committed; got committed=%v aborted=%v", r.committed, r.aborted)
	}
}

// TestMongoTxManager_AbortsAndPropagatesError pins abort-on-error and
// that the fn error is returned unchanged (so the runner aborts).
func TestMongoTxManager_AbortsAndPropagatesError(t *testing.T) {
	r := &fakeMongoRunner{}
	m := NewMongoTxManager(r.run)
	want := errors.New("write failed mid-txn")
	got := m.WithTransaction(context.Background(), func(context.Context) error { return want })
	if !errors.Is(got, want) {
		t.Errorf("fn error must propagate unchanged; got %v want %v", got, want)
	}
	if r.committed || !r.aborted {
		t.Errorf("want aborted; got committed=%v aborted=%v", r.committed, r.aborted)
	}
}

// TestMongoTxManager_PanicAbortsAndRepanics pins the panic contract:
// the transaction is aborted and the panic re-propagates.
func TestMongoTxManager_PanicAbortsAndRepanics(t *testing.T) {
	r := &fakeMongoRunner{}
	m := NewMongoTxManager(r.run)
	defer func() {
		if recover() == nil {
			t.Error("panic in fn must re-propagate")
		}
		if !r.aborted || r.committed {
			t.Errorf("panic must abort; got committed=%v aborted=%v", r.committed, r.aborted)
		}
	}()
	_ = m.WithTransaction(context.Background(), func(context.Context) error {
		panic("boom")
	})
}

// TestMongoTxManager_PreCancelledCtxShortCircuits pins the #986-style
// contract: a pre-cancelled context returns ctx.Err() and the runner
// (session open) is never invoked.
func TestMongoTxManager_PreCancelledCtxShortCircuits(t *testing.T) {
	r := &fakeMongoRunner{}
	m := NewMongoTxManager(r.run)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := m.WithTransaction(ctx, func(context.Context) error {
		t.Fatal("fn must not run on a pre-cancelled context")
		return nil
	}); !errors.Is(err, context.Canceled) {
		t.Errorf("want context.Canceled; got %v", err)
	}
	if r.invoked {
		t.Error("runner (session open) must not be invoked on a pre-cancelled context")
	}
}

// ---------------------------------------------------------------------------
// Nesting (#1745) — participate-when-nested for Mongo.
//
// Property: a nested WithTransaction must NOT open a second session
// (the runner is invoked exactly once for the outermost call). The
// nested fn must still observe MongoSessionActive == true, so its
// collection ops join the outer session, and the single outer session
// commits once.
// ---------------------------------------------------------------------------

func TestMongoTxManager_NestedDoesNotReOpenSession(t *testing.T) {
	r := &fakeMongoRunner{}
	m := NewMongoTxManager(r.run)
	err := m.WithTransaction(context.Background(), func(outerCtx context.Context) error {
		if !MongoSessionActive(outerCtx) {
			t.Fatal("outer call must mark the session active")
		}
		// Simulate two generated service calls nested under the outer session.
		for range 2 {
			if nerr := m.WithTransaction(outerCtx, func(innerCtx context.Context) error {
				if !MongoSessionActive(innerCtx) {
					t.Error("nested call must still observe an active session (joins the outer one)")
				}
				return nil
			}); nerr != nil {
				t.Fatalf("nested WithTransaction returned error: %v", nerr)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("outer WithTransaction returned error: %v", err)
	}
	if r.starts != 1 {
		t.Fatalf("nesting must open exactly one session, runner started %d times", r.starts)
	}
	if !r.committed || r.aborted {
		t.Fatalf("the single outer session must commit once; got committed=%v aborted=%v", r.committed, r.aborted)
	}
}

// Property: an inner participant's error aborts the WHOLE Mongo
// transaction (flat participation, no savepoints) — one session, abort,
// no commit, and the error reaches the outermost caller unchanged.
func TestMongoTxManager_NestedInnerErrorAbortsWholeTx(t *testing.T) {
	r := &fakeMongoRunner{}
	m := NewMongoTxManager(r.run)
	want := errors.New("inner mongo service failed")
	got := m.WithTransaction(context.Background(), func(outerCtx context.Context) error {
		return m.WithTransaction(outerCtx, func(context.Context) error { return want })
	})
	if !errors.Is(got, want) {
		t.Fatalf("inner error must propagate to the outermost caller unchanged, got %v", got)
	}
	if r.starts != 1 {
		t.Fatalf("nesting must open exactly one session, runner started %d times", r.starts)
	}
	if r.committed || !r.aborted {
		t.Fatalf("an inner error must abort the whole session (no commit); got committed=%v aborted=%v", r.committed, r.aborted)
	}
}

// ---------------------------------------------------------------------------
// Regression — #2924: inert recover-then-re-panic removed; runner owns
// the session-abort guarantee on panic.
//
// Contract: when fn panics, the panic propagates through the runner so
// the runner's own deferred EndSession (modelled by fakeMongoRunner.run
// recover → abort) fires before the panic unwinds further.  The
// framework itself does NOT add a recover layer around the runner call
// — the abort guarantee is the runner's, not the framework's.
// ---------------------------------------------------------------------------

// TestMongoTxManager_PanicReachesRunner_2924 pins that the runner is the
// owner of the abort-on-panic guarantee: when fn panics the runner sees
// the panic (and aborts the session) before the panic reaches the
// outermost caller.  A recover at the runner layer (as a real
// session.WithTransaction + deferred EndSession would do) is sufficient
// to leave the session in an aborted state; no framework-level
// recover-then-re-panic is needed or present (#2924).
func TestMongoTxManager_PanicReachesRunner_2924(t *testing.T) {
	// runnerSawPanic records whether the runner's own recover fired.
	var runnerSawPanic bool

	// runnerThatRecords is like fakeMongoRunner.run but explicitly checks
	// it is the first (and only) recover site — the framework must NOT
	// intercept the panic before the runner can.
	runnerThatRecords := func(ctx context.Context, fn func(ctx context.Context) error) (err error) {
		defer func() {
			if p := recover(); p != nil {
				runnerSawPanic = true
				// Do NOT re-panic: a well-behaved runner that handles the
				// panic internally (abort session, swallow) is valid.  The
				// framework must not double-recover here.
			}
		}()
		return fn(ctx)
	}

	m := NewMongoTxManager(runnerThatRecords)
	// The runner swallows the panic, so WithTransaction returns nil here
	// (the runner converted it to a silent no-error exit — unusual but
	// valid according to the MongoTxRunner contract, and what lets us
	// confirm the runner fired first).
	_ = m.WithTransaction(context.Background(), func(context.Context) error {
		panic("regression-2924")
	})
	if !runnerSawPanic {
		t.Error("runner must be the first recover site for a panic from fn (#2924)")
	}
}

// Property: sibling sequential Mongo calls after an outer commit each
// open a fresh session — participation is scoped to the live session.
func TestMongoTxManager_SiblingCallsAfterCommitOpenFreshSession(t *testing.T) {
	r := &fakeMongoRunner{}
	m := NewMongoTxManager(r.run)
	for i := range 3 {
		if err := m.WithTransaction(context.Background(), func(context.Context) error { return nil }); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	if r.starts != 3 {
		t.Fatalf("three independent outermost calls must each open a session, got starts=%d", r.starts)
	}
}
