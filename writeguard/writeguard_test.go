package writeguard_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/inxpired/hexago-runtime/errcat"
	"github.com/inxpired/hexago-runtime/writeguard"
)

// recordingGuard records every hook call and returns the configured errors.
// before/after, when set, run inside the hook (with the hook's ctx).
type recordingGuard struct {
	mu          sync.Mutex
	beforeCalls []*writeguard.Write
	afterCalls  []*writeguard.Write
	beforeErr   error
	afterErr    error
	before      func(ctx context.Context, w *writeguard.Write) error
	after       func(ctx context.Context, w *writeguard.Write) error
}

func (g *recordingGuard) BeforeWrite(ctx context.Context, w *writeguard.Write) error {
	g.mu.Lock()
	g.beforeCalls = append(g.beforeCalls, w)
	g.mu.Unlock()
	if g.before != nil {
		return g.before(ctx, w)
	}
	return g.beforeErr
}

func (g *recordingGuard) AfterWrite(ctx context.Context, w *writeguard.Write) error {
	g.mu.Lock()
	g.afterCalls = append(g.afterCalls, w)
	g.mu.Unlock()
	if g.after != nil {
		return g.after(ctx, w)
	}
	return g.afterErr
}

func (g *recordingGuard) counts() (before, after int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.beforeCalls), len(g.afterCalls)
}

func newWrite(op writeguard.Op) *writeguard.Write {
	return &writeguard.Write{Context: "plan", Entity: "Floor", Op: op, ID: "f1"}
}

// TestNilGuardIsUnguarded pins the issue's "no guard configured behaves
// exactly as today": a nil Guard is a no-op for both hooks. Positive control:
// a recording guard is called exactly once per hook, so the helpers do reach
// a non-nil guard.
func TestNilGuardIsUnguarded(t *testing.T) {
	ctx := context.Background()
	w := newWrite(writeguard.OpCreate)
	if err := writeguard.Before(ctx, nil, w); err != nil {
		t.Fatalf("Before(nil guard) = %v, want nil", err)
	}
	if err := writeguard.After(ctx, nil, w); err != nil {
		t.Fatalf("After(nil guard) = %v, want nil", err)
	}

	rec := &recordingGuard{}
	if err := writeguard.Before(ctx, rec, w); err != nil {
		t.Fatalf("Before(rec) = %v, want nil", err)
	}
	if err := writeguard.After(ctx, rec, w); err != nil {
		t.Fatalf("After(rec) = %v, want nil", err)
	}
	b, a := rec.counts()
	if b != 1 || a != 1 {
		t.Fatalf("recording guard calls = (before %d, after %d), want (1, 1)", b, a)
	}
	if rec.beforeCalls[0] != w || rec.afterCalls[0] != w {
		t.Fatalf("hooks must receive the caller's *Write pointer unchanged")
	}
}

// TestHookCtxJoinsCallerCtx pins the same-transaction property at the helper
// level: the ctx a hook receives is derived from the caller's ctx, so a
// transaction scoped into ctx by a TxManager is visible to the guard.
func TestHookCtxJoinsCallerCtx(t *testing.T) {
	type txKey struct{}
	ctx := context.WithValue(context.Background(), txKey{}, "tx-1")
	var seenBefore, seenAfter any
	rec := &recordingGuard{
		before: func(hctx context.Context, _ *writeguard.Write) error {
			seenBefore = hctx.Value(txKey{})
			return nil
		},
		after: func(hctx context.Context, _ *writeguard.Write) error {
			seenAfter = hctx.Value(txKey{})
			return nil
		},
	}
	w := newWrite(writeguard.OpUpdate)
	if err := writeguard.Before(ctx, rec, w); err != nil {
		t.Fatalf("Before: %v", err)
	}
	if err := writeguard.After(ctx, rec, w); err != nil {
		t.Fatalf("After: %v", err)
	}
	if seenBefore != "tx-1" || seenAfter != "tx-1" {
		t.Fatalf("hook ctx lost the caller's values: before=%v after=%v, want tx-1", seenBefore, seenAfter)
	}
}

// TestDeferredNotInstalledFailsClosed pins deny-by-default at the
// composition root: before Install, both hooks refuse with ErrNotInstalled
// (errcat.Internal → 500). Mutation "return nil when unset" turns it red.
// Positive control: after Install, both hooks forward the SAME *Write
// pointer to the installed guard.
func TestDeferredNotInstalledFailsClosed(t *testing.T) {
	ctx := context.Background()
	d := writeguard.NewDeferred()
	w := newWrite(writeguard.OpDelete)

	for name, err := range map[string]error{
		"BeforeWrite": d.BeforeWrite(ctx, w),
		"AfterWrite":  d.AfterWrite(ctx, w),
		"Before":      writeguard.Before(ctx, d, w),
		"After":       writeguard.After(ctx, d, w),
	} {
		if !errors.Is(err, writeguard.ErrNotInstalled) {
			t.Fatalf("%s before Install = %v, want ErrNotInstalled", name, err)
		}
		if got := errcat.CategoryOf(err); got != errcat.Internal {
			t.Fatalf("%s before Install: category %v, want internal", name, got)
		}
		if !strings.Contains(err.Error(), "delete plan.Floor") {
			t.Fatalf("%s before Install: error %q does not name the refused write", name, err)
		}
	}

	rec := &recordingGuard{}
	d.Install(rec)
	if err := d.BeforeWrite(ctx, w); err != nil {
		t.Fatalf("BeforeWrite after Install = %v, want nil", err)
	}
	if err := d.AfterWrite(ctx, w); err != nil {
		t.Fatalf("AfterWrite after Install = %v, want nil", err)
	}
	b, a := rec.counts()
	if b != 1 || a != 1 {
		t.Fatalf("installed guard calls = (before %d, after %d), want (1, 1)", b, a)
	}
	if rec.beforeCalls[0] != w || rec.afterCalls[0] != w {
		t.Fatalf("Deferred must forward the same *Write pointer")
	}
}

// mustPanic runs f and fails the test unless it panics with a message
// containing want.
func mustPanic(t *testing.T, name, want string, f func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("%s: expected a panic, got none", name)
			return
		}
		if msg := fmt.Sprint(r); !strings.Contains(msg, want) {
			t.Fatalf("%s: panic %q does not contain %q", name, msg, want)
		}
	}()
	f()
}

// TestInstallPanics pins the three Install refusals: a nil guard, the
// Deferred itself, and a second Install. Deleting any branch turns the
// matching case red.
func TestInstallPanics(t *testing.T) {
	mustPanic(t, "nil guard", "Install(nil)", func() {
		writeguard.NewDeferred().Install(nil)
	})
	mustPanic(t, "self", "on itself", func() {
		d := writeguard.NewDeferred()
		d.Install(d)
	})

	d := writeguard.NewDeferred()
	first := &recordingGuard{}
	d.Install(first)
	mustPanic(t, "second Install", "called twice", func() {
		d.Install(&recordingGuard{})
	})
	// The second Install must not have replaced the first guard.
	if err := d.BeforeWrite(context.Background(), newWrite(writeguard.OpCreate)); err != nil {
		t.Fatalf("BeforeWrite after the refused second Install: %v", err)
	}
	if b, _ := first.counts(); b != 1 {
		t.Fatalf("first guard calls = %d, want 1 (the refused Install replaced it)", b)
	}

	// A DIFFERENT Deferred is a legitimate guard, not a self-install.
	outer, inner := writeguard.NewDeferred(), writeguard.NewDeferred()
	outer.Install(inner)
	if err := outer.BeforeWrite(context.Background(), newWrite(writeguard.OpCreate)); !errors.Is(err, writeguard.ErrNotInstalled) {
		t.Fatalf("outer forwarding to an uninstalled inner Deferred = %v, want ErrNotInstalled", err)
	}
}

// TestErrorsReturnedUnwrapped pins that a guard's refusal reaches the caller
// as the guard's own error value — identity (errors.Is and ==) and errcat
// category intact — through Before, After and a Deferred. Mutation "wrap with
// fmt.Errorf(\"%v\")" breaks both identity and category.
func TestErrorsReturnedUnwrapped(t *testing.T) {
	ctx := context.Background()
	refuseBefore := errcat.New("plan: entrance must be on the lowest floor", errcat.BadRequest)
	refuseAfter := errcat.New("plan: opening exceeds ceiling", errcat.Invalid)
	rec := &recordingGuard{beforeErr: refuseBefore, afterErr: refuseAfter}
	d := writeguard.NewDeferred()
	d.Install(rec)

	cases := []struct {
		name string
		got  error
		want error
		cat  errcat.Category
	}{
		{"Before", writeguard.Before(ctx, rec, newWrite(writeguard.OpCreate)), refuseBefore, errcat.BadRequest},
		{"After", writeguard.After(ctx, rec, newWrite(writeguard.OpCreate)), refuseAfter, errcat.Invalid},
		{"Before via Deferred", writeguard.Before(ctx, d, newWrite(writeguard.OpUpdate)), refuseBefore, errcat.BadRequest},
		{"After via Deferred", writeguard.After(ctx, d, newWrite(writeguard.OpUpdate)), refuseAfter, errcat.Invalid},
	}
	for _, c := range cases {
		if c.got != c.want { //nolint:errorlint // identity IS the property under test
			t.Fatalf("%s: got %v, want the guard's own error value", c.name, c.got)
		}
		if !errors.Is(c.got, c.want) {
			t.Fatalf("%s: errors.Is identity lost: %v", c.name, c.got)
		}
		if cat := errcat.CategoryOf(c.got); cat != c.cat {
			t.Fatalf("%s: category %v, want %v", c.name, cat, c.cat)
		}
	}
}

// TestReentrantRefused pins that a guarded write made with a hook's ctx is
// refused with ErrReentrant, from either hook. Mutations "drop the ctx check"
// and "drop the hook marking" both turn it red. Positive control: the same
// nested Before with a fresh ctx reaches the guard and succeeds.
func TestReentrantRefused(t *testing.T) {
	inner := &recordingGuard{}
	var fromBefore, fromAfter, fresh error
	outer := &recordingGuard{
		before: func(hctx context.Context, _ *writeguard.Write) error {
			fromBefore = writeguard.Before(hctx, inner, &writeguard.Write{Entity: "Room", Op: writeguard.OpCreate})
			fresh = writeguard.Before(context.Background(), inner, &writeguard.Write{Entity: "Room", Op: writeguard.OpCreate})
			return nil
		},
		after: func(hctx context.Context, _ *writeguard.Write) error {
			fromAfter = writeguard.Before(hctx, inner, &writeguard.Write{Context: "plan", Entity: "Room", Op: writeguard.OpUpdate})
			return nil
		},
	}
	ctx := context.Background()
	w := newWrite(writeguard.OpUpdate)
	if err := writeguard.Before(ctx, outer, w); err != nil {
		t.Fatalf("outer Before: %v", err)
	}
	if err := writeguard.After(ctx, outer, w); err != nil {
		t.Fatalf("outer After: %v", err)
	}

	if !errors.Is(fromBefore, writeguard.ErrReentrant) {
		t.Fatalf("Before with a BeforeWrite hook ctx = %v, want ErrReentrant", fromBefore)
	}
	if !strings.Contains(fromBefore.Error(), "create Room") {
		t.Fatalf("re-entrancy error %q does not name the refused write", fromBefore)
	}
	if !errors.Is(fromAfter, writeguard.ErrReentrant) {
		t.Fatalf("Before with an AfterWrite hook ctx = %v, want ErrReentrant", fromAfter)
	}
	if !strings.Contains(fromAfter.Error(), "update plan.Room") {
		t.Fatalf("re-entrancy error %q does not name the context-qualified write", fromAfter)
	}
	if got := errcat.CategoryOf(fromBefore); got != errcat.Internal {
		t.Fatalf("ErrReentrant category %v, want internal", got)
	}
	if fresh != nil {
		t.Fatalf("Before with a fresh ctx = %v, want nil (positive control)", fresh)
	}
	if b, _ := inner.counts(); b != 1 {
		t.Fatalf("inner guard BeforeWrite calls = %d, want 1 (only the fresh-ctx call reaches it)", b)
	}

	// A nil *Write still yields a readable refusal instead of a panic.
	hookCtx := context.Background()
	probe := &recordingGuard{before: func(hctx context.Context, _ *writeguard.Write) error {
		hookCtx = hctx
		return nil
	}}
	if err := writeguard.Before(context.Background(), probe, nil); err != nil {
		t.Fatalf("Before(nil write): %v", err)
	}
	if err := writeguard.Before(hookCtx, inner, nil); !errors.Is(err, writeguard.ErrReentrant) || !strings.Contains(err.Error(), "unknown write") {
		t.Fatalf("re-entrant Before(nil write) = %v, want ErrReentrant naming an unknown write", err)
	}
}

// TestInstallRacesCalls drives Install concurrently with BeforeWrite and
// AfterWrite (run under -race in CI). Every call must either refuse with
// ErrNotInstalled or reach the installed guard — never return nil without
// the guard seeing the write, and never return any other error.
func TestInstallRacesCalls(t *testing.T) {
	const callers = 64
	d := writeguard.NewDeferred()
	var reached atomic.Int64
	rec := &recordingGuard{
		before: func(context.Context, *writeguard.Write) error { reached.Add(1); return nil },
		after:  func(context.Context, *writeguard.Write) error { reached.Add(1); return nil },
	}

	var (
		wg       sync.WaitGroup
		start    = make(chan struct{})
		okCount  atomic.Int64
		refusals atomic.Int64
		other    = make(chan error, 2*callers)
	)
	for i := range callers {
		wg.Go(func() {
			<-start
			w := newWrite(writeguard.OpCreate)
			var err error
			if i%2 == 0 {
				err = d.BeforeWrite(context.Background(), w)
			} else {
				err = d.AfterWrite(context.Background(), w)
			}
			switch {
			case err == nil:
				okCount.Add(1)
			case errors.Is(err, writeguard.ErrNotInstalled):
				refusals.Add(1)
			default:
				other <- err
			}
		})
	}
	wg.Go(func() {
		<-start
		d.Install(rec)
	})
	close(start)
	wg.Wait()
	close(other)

	for err := range other {
		t.Errorf("concurrent hook returned an unexpected error: %v", err)
	}
	if okCount.Load()+refusals.Load() != callers {
		t.Fatalf("ok %d + refusals %d != %d callers", okCount.Load(), refusals.Load(), callers)
	}
	if okCount.Load() != reached.Load() {
		t.Fatalf("%d calls returned nil but the installed guard saw %d: a nil return bypassed the guard", okCount.Load(), reached.Load())
	}
	// After the race, the guard is installed for good.
	if err := d.BeforeWrite(context.Background(), newWrite(writeguard.OpCreate)); err != nil {
		t.Fatalf("BeforeWrite after the race = %v, want nil", err)
	}
}

// TestOpValuesPinned pins the Op wire values guards switch on.
func TestOpValuesPinned(t *testing.T) {
	for op, want := range map[writeguard.Op]string{
		writeguard.OpCreate: "create",
		writeguard.OpUpdate: "update",
		writeguard.OpDelete: "delete",
	} {
		if string(op) != want {
			t.Fatalf("Op %q, want %q", op, want)
		}
	}
}
