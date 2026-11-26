// Package writeguard is the application write-guard port that services
// generated with `write_guard: true` consult INSIDE their own write
// transaction (hexago #5489).
//
// A generated entity service whose spec sets `write_guard: true` calls
// [Before] as the FIRST statement of the transaction closure of its Create,
// Update and Delete methods (before any generated read, sequence allocation
// or persist — the lock-first point), and [After] immediately after the
// persist and before any event publish or parent recompute. Both hooks get
// the closure's ctx, so repositories and services called with it join the
// same transaction, and a non-nil error from either hook is the closure's
// error: a real [txmanager] rolls the write back. The error is returned to
// the caller UNWRAPPED, so errors.Is identity and the errcat category (and
// with it the HTTP status / gRPC code) survive.
//
// A service built without a guard (a nil [Guard]) is unguarded and behaves
// exactly as a service generated without the flag. The composition root
// passes a fail-closed [Deferred] instead: it refuses every guarded write
// with [ErrNotInstalled] until [Deferred.Install] hands it the real guard,
// which may be built from the very services it guards.
//
// Retries: a TxManager that re-runs the closure (Mongo's
// session.WithTransaction) hands every attempt a fresh [*Write] whose State
// is nil and whose Command is the caller's command snapshot. Keep per-write
// state in [Write.State]; side effects outside the transaction may repeat.
//
// [txmanager]: https://pkg.go.dev/github.com/inxpired/hexago-runtime/txmanager
package writeguard

import (
	"context"
	"fmt"
	"sync/atomic"

	"github.com/inxpired/hexago-runtime/errcat"
)

// Op names the guarded write a [Write] describes. The closed v1 set is
// [OpCreate], [OpUpdate] and [OpDelete].
type Op string

const (
	// OpCreate marks a generated Create<Entity> write.
	OpCreate Op = "create"
	// OpUpdate marks a generated Update<Entity> write.
	OpUpdate Op = "update"
	// OpDelete marks a generated Delete<Entity> write.
	OpDelete Op = "delete"
)

// Write describes ONE ATTEMPT of one generated single-record write. The
// service builds a fresh *Write inside its WithTransaction closure, so a
// TxManager that re-runs the closure hands every attempt a new one: State
// starts nil on every attempt and Command is the same snapshot each time.
type Write struct {
	// Context is the bounded context of the entity (paths.Layout.Context);
	// "" for a single-context project.
	Context string
	// Entity is the spec entity name, e.g. "Floor".
	Entity string
	// Op is the guarded write.
	Op Op
	// ID is the caller's cmd.ID in BeforeWrite ("" when the service will
	// generate it, or when the spec declares no id field), and the
	// persisted id in AfterWrite.
	ID string
	// Command is the input-port command AS THE CALLER SENT IT — a snapshot
	// taken before the transaction, identical on every attempt:
	// inputport.Create<E>Command, Update<E>Command or Delete<E>Command.
	//
	// It predates every value the service fills in itself, so in BeforeWrite
	// (and in AfterWrite) those fields hold what the CLIENT posted, not what
	// is persisted, and are untrusted: the session identity of an `auto_fill`
	// authn field (created_by, owner stamps), the other `auto_fill` values
	// (ulid / uuid / slug / sequence) and the generated id, `default:` fills,
	// `resolve_from:` fields (copied from the referenced row inside the
	// transaction), and on Update an encrypted field the edit form left blank
	// and the soft-delete field (both reinstated from the stored row). Key a
	// lock or a count on a client-chosen reference the service validates
	// (a ref id such as RoomID, checked against its repository before the
	// transaction), or decide in AfterWrite from Result, which carries the
	// persisted values.
	Command any
	// Result is nil in BeforeWrite. In AfterWrite it is the
	// *inputport.<E>Response for Create and Update, and nil for Delete.
	Result any
	// State is guard-owned per-attempt state: set it in BeforeWrite, read it
	// in AfterWrite. It is nil at the start of every attempt.
	State any
}

// Guard is the write-guard port. ctx carries the write's transaction
// (repositories and services called with it join that transaction). A
// non-nil error aborts the write and is returned to the caller unwrapped.
// Implementations dispatch on (Write.Context, Write.Entity, Write.Op): one
// guard serves every flagged entity of a composition root.
type Guard interface {
	// BeforeWrite runs as the FIRST statement of the service call's
	// transaction, before any generated read or write inside it (the
	// lock-first point). A refusal skips the persist and AfterWrite.
	BeforeWrite(ctx context.Context, w *Write) error
	// AfterWrite runs after the persist (storage errors already mapped) and
	// before any event publish or parent recompute, on the same
	// transaction; a refusal rolls the write back on a real TxManager.
	AfterWrite(ctx context.Context, w *Write) error
}

// ErrNotInstalled is returned by a [Deferred] whose [Deferred.Install] has
// not run yet: guarded writes are refused (errcat.Internal → HTTP 500) until
// the composition root installs the real guard.
var ErrNotInstalled = errcat.New("writeguard: no write guard installed; guarded writes are refused until main.go calls Install", errcat.Internal)

// ErrReentrant is returned by [Before] when ctx is already inside a
// write-guard hook: a guard that writes through a guarded service would
// recurse, so that write is refused (errcat.Internal → HTTP 500). A guard
// that must write uses repositories directly.
var ErrReentrant = errcat.New("writeguard: a write-guard hook wrote through a guarded service", errcat.Internal)

// hookKey marks a ctx handed to a hook, so a guarded write made with it is
// detected as re-entrant.
type hookKey struct{}

// Before is what generated services call as the first statement of their
// write transaction. A nil g is an unguarded service and returns nil (no
// guard configured behaves exactly as an unflagged service). A ctx already
// inside a hook is refused with [ErrReentrant]. Otherwise it returns
// g.BeforeWrite's error unchanged, calling it with ctx marked as a hook ctx.
func Before(ctx context.Context, g Guard, w *Write) error {
	if g == nil {
		return nil
	}
	if ctx.Value(hookKey{}) != nil {
		return fmt.Errorf("%w (%s)", ErrReentrant, describe(w))
	}
	return g.BeforeWrite(context.WithValue(ctx, hookKey{}, struct{}{}), w)
}

// After is the AfterWrite twin of [Before]: a nil g returns nil, and
// otherwise g.AfterWrite's error is returned unchanged, called with ctx
// marked as a hook ctx.
func After(ctx context.Context, g Guard, w *Write) error {
	if g == nil {
		return nil
	}
	return g.AfterWrite(context.WithValue(ctx, hookKey{}, struct{}{}), w)
}

// describe renders w for an error message; nil-safe.
func describe(w *Write) string {
	if w == nil {
		return "unknown write"
	}
	if w.Context == "" {
		return fmt.Sprintf("%s %s", w.Op, w.Entity)
	}
	return fmt.Sprintf("%s %s.%s", w.Op, w.Context, w.Entity)
}

// Deferred is a [Guard] installed AFTER the services it guards exist: a
// guard that reads through those services cannot be built before them. It
// is fail-closed — both hooks return [ErrNotInstalled] until
// [Deferred.Install] runs — and safe for concurrent use. Build one with
// [NewDeferred].
type Deferred struct {
	p atomic.Pointer[installed]
}

// installed boxes the guard so atomic.Pointer can publish it.
type installed struct {
	g Guard
}

// NewDeferred returns a fail-closed [Deferred] with no guard installed.
func NewDeferred() *Deferred {
	return &Deferred{}
}

// Install hands d the real guard g; every later hook call forwards to it.
// Call it once, before serving AND before any event subscriber, outbox relay
// or other consumer starts writing: until Install runs, every guarded write
// fails with [ErrNotInstalled], so a backlog replayed by a consumer started
// earlier fails too (and may be nacked or dead-lettered). Install panics on
// a nil g, on g == d (a Deferred forwarding to itself would recurse
// forever), and on a second call: the installed guard never changes after
// the first Install.
//
// Only that DIRECT self-install is detected. Installing Deferreds into each
// other (d1.Install(d2) then d2.Install(d1)), or g wrapping d inside another
// Guard, is accepted and recurses without bound on the first hook call —
// avoiding such a cycle is the composition root's job. A Deferred that
// forwards to a different, acyclic Deferred is legitimate.
func (d *Deferred) Install(g Guard) {
	if g == nil {
		panic("writeguard: Deferred.Install(nil): install a real guard")
	}
	if self, ok := g.(*Deferred); ok && self == d {
		panic("writeguard: Deferred.Install(d) on itself: the guard would forward to itself forever")
	}
	if !d.p.CompareAndSwap(nil, &installed{g: g}) {
		panic("writeguard: Deferred.Install called twice: the installed guard cannot be replaced")
	}
}

// BeforeWrite forwards to the installed guard, or returns [ErrNotInstalled]
// (wrapped with the write it refused) when [Deferred.Install] has not run.
func (d *Deferred) BeforeWrite(ctx context.Context, w *Write) error {
	in := d.p.Load()
	if in == nil {
		return fmt.Errorf("%w (%s)", ErrNotInstalled, describe(w))
	}
	return in.g.BeforeWrite(ctx, w)
}

// AfterWrite forwards to the installed guard, or returns [ErrNotInstalled]
// (wrapped with the write it refused) when [Deferred.Install] has not run.
func (d *Deferred) AfterWrite(ctx context.Context, w *Write) error {
	in := d.p.Load()
	if in == nil {
		return fmt.Errorf("%w (%s)", ErrNotInstalled, describe(w))
	}
	return in.g.AfterWrite(ctx, w)
}
