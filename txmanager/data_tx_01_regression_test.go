package txmanager

import (
	"context"
	"testing"
)

// data_tx_01_regression_test.go — regression test for #2162 (data-tx-01):
// mongoTxManager.WithTransaction originally had NEITHER a framework-level
// recover NOR any guarantee that a panic from fn would reach the runner's
// own cleanup — a panic from fn could leak the Mongo session.
//
// Current contract (post #2924 — see [mongoTxManager.WithTransaction]'s
// "Panic contract" godoc and mongo_test.go's #2924 regression section):
// WithTransaction adds NO recover layer of its own. A panic from fn
// propagates UNCHANGED through m.run's closure straight into the runner
// (naiveMongoRunner.run below), whose OWN deferred EndSession-equivalent is
// the sole owner of the session-abort guarantee — there is no
// framework-level recover-then-re-panic to remove or restore; a no-op one
// would be functionally inert w.r.t. unwinding order and was deliberately
// deleted (#2924). This test still exercises the #2162 property end to end:
// a panic from fn must reach the runner's cleanup, and the ORIGINAL panic
// value must still reach the outermost caller.
//
// naiveMongoRunner is a MongoTxRunner with its OWN recover — the runner is
// the ONLY recover site in this call chain (mirrors a real
// session.WithTransaction + deferred EndSession). It records whether abort
// was called (EndSession-equivalent) by checking whether the aborted flag
// was set.
type naiveMongoRunner struct {
	// sessionAborted is set to true if the runner's OWN recover fires on a
	// panic from fn — the runner's cleanup is reachable because WithTransaction
	// lets the panic through unchanged; there is no framework recover to
	// intercept it first.
	sessionAborted bool
}

func (r *naiveMongoRunner) run(ctx context.Context, fn func(ctx context.Context) error) (err error) {
	// This runner has its own deferred EndSession-equivalent — the ONLY
	// recover site in the call chain. On panic, the deferred func fires and
	// sets sessionAborted, then re-panics so the panic keeps propagating to
	// the outermost caller. WithTransaction itself adds no recover of its
	// own (#2924) — fn's panic reaches here unchanged.
	defer func() {
		if p := recover(); p != nil {
			r.sessionAborted = true
			panic(p) // re-panic so the test's defer catches it
		}
	}()
	return fn(ctx)
}

// TestMongoTxManager_FrameworkLevelRecover_AbortsSessionOnPanic is the
// primary regression test for #2162.
//
// Design property: mongoTxManager.WithTransaction must let a panic raised
// by fn propagate UNCHANGED into the runner, so the runner's own deferred
// EndSession/abort (or the runner's recover) fires before the panic
// escapes to upstream middleware. Unlike sqlTxManager and postgresTxManager
// — where the framework's OWN defer-Rollback is load-bearing because the
// framework holds the *sql.Tx directly — mongoTxManager has no resource of
// its own to release; the abort guarantee belongs entirely to the runner
// (see [mongoTxManager.WithTransaction]'s "Panic contract" godoc; a no-op
// framework recover-then-re-panic here would be functionally inert and was
// removed, #2924).
//
// Before the #2162 fix: nothing guaranteed the panic reached the runner at
// all in a shape that let its cleanup fire — the session could leak.
//
// After the fix (current, #2924-simplified form): WithTransaction adds no
// recover layer; fn's panic propagates directly into m.run's closure and
// on into the runner, giving the runner's own deferred cleanup its chance
// to run, and the ORIGINAL panic value still reaches the outermost caller.
func TestMongoTxManager_FrameworkLevelRecover_AbortsSessionOnPanic(t *testing.T) {
	r := &naiveMongoRunner{}
	m := NewMongoTxManager(r.run)

	panicVal := "session-leak-trigger"
	var caught any
	func() {
		defer func() { caught = recover() }()
		_ = m.WithTransaction(context.Background(), func(context.Context) error {
			panic(panicVal)
		})
	}()

	// The panic must have reached the caller unchanged (not swallowed).
	if caught != panicVal {
		t.Errorf("panic value: got %v, want %q; the original panic must reach the outermost caller unchanged", caught, panicVal)
	}

	// The runner's deferred cleanup (session abort) must have fired.
	// This proves fn's panic actually reached the runner's scope so its
	// own defer could execute — the #2162 property.
	if !r.sessionAborted {
		t.Error("runner's session abort (EndSession-equivalent) did not fire; " +
			"a panic from fn must reach the runner's scope so the runner can clean up (#2162)")
	}
}

// TestMongoTxManager_FrameworkLevelRecover_NestedPanicStillPropagates
// asserts that a panic inside a NESTED WithTransaction call (participate-
// when-nested path) also propagates unchanged. Nested calls run fn(ctx)
// directly (no runner invocation, no recover at either the inner or outer
// WithTransaction — neither adds one, #2924) — the nested fn's panic
// unwinds straight through both WithTransaction frames into m.run's
// closure and on into the runner, whose own defer is still the only
// recover site and still gets its chance to abort the session.
func TestMongoTxManager_FrameworkLevelRecover_NestedPanicStillPropagates(t *testing.T) {
	r := &naiveMongoRunner{}
	m := NewMongoTxManager(r.run)

	panicVal := "nested-panic"
	var caught any
	func() {
		defer func() { caught = recover() }()
		_ = m.WithTransaction(context.Background(), func(outerCtx context.Context) error {
			// Nested call — participate-when-nested path.
			return m.WithTransaction(outerCtx, func(context.Context) error {
				panic(panicVal)
			})
		})
	}()

	if caught != panicVal {
		t.Errorf("nested panic value: got %v, want %q; must propagate unchanged", caught, panicVal)
	}
	if !r.sessionAborted {
		t.Error("runner's session abort did not fire on nested panic; the panic must still reach the runner's scope so it can clean up")
	}
}
