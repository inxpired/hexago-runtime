package idempotency

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// TwoPhaseStore is an optional extension to [Store] that tells an
// IN-FLIGHT key from a COMPLETED one (#5116). [Store.Mark] records a key
// BEFORE the work runs and cannot say whether that work finished, so a
// duplicate that sees the mark has to guess "done" — and a crash
// mid-handler then turns every redelivery into a silent skip. A
// TwoPhaseStore records a short in-flight LEASE first and promotes it to
// a completed recording only after the work succeeded:
//
//   - [TwoPhaseStore.Begin] — inspect key atomically; take a lease when
//     nothing live is recorded.
//   - [TwoPhaseStore.Complete] — compare-and-set the caller's lease to a
//     completed recording that lives for the dedup TTL.
//   - [TwoPhaseStore.Abort] — compare-and-delete the caller's lease after
//     a failure, so the next attempt runs at once.
//
// [ConsumerWrap] prefers this contract whenever the store implements it:
// a duplicate that meets a live lease returns
// github.com/inxpired/hexago-runtime/eventbus.RetryLater (a delayed
// JetStream nak) instead of nil, and a crashed holder's lease simply
// expires, after which the next redelivery runs the handler. Stores
// without it keep the [Fencer]/[Releaser] behaviour byte-for-byte.
//
// The built-in [MemoryStore] and
// `idempotency/redisstore.Store` both implement TwoPhaseStore.
// Legacy recordings written by [Store.Mark] / [Fencer.MarkFenced] read as
// [StateCompleted] with a nil Result, and a legacy Mark against a lease
// or completed recording returns firstTime=false, so old and new
// replicas interoperate during a rolling deploy.
//
// Implementations MUST be safe for concurrent use and MUST make each
// method atomic with respect to the others on the same key.
type TwoPhaseStore interface {
	// Begin atomically inspects key.
	//   - Nothing live recorded: write an in-flight lease that lives for
	//     lease (0 = no expiry), owned by a fresh token; return
	//     [StateAcquired] with Token set.
	//   - A live lease: return [StateInFlight] with RetryAfter set to the
	//     lease's remaining life (0 = unknown or no expiry).
	//   - A completed recording: return [StateCompleted] with Result set
	//     to the bytes given to Complete (nil when none). A legacy
	//     Mark/MarkFenced value counts as completed with a nil Result.
	// A ctx that is already Done returns ctx.Err() without recording.
	Begin(ctx context.Context, key string, lease time.Duration) (BeginResult, error)

	// Complete promotes the caller's lease (or an absent key whose lease
	// expired with no re-acquire) to a completed recording that lives
	// for ttl (0 = no expiry) and stores result (may be nil). It returns
	// [ErrLeaseLost] when another holder's lease or a completed
	// recording is present. Caller-ctx cancellation must NOT prevent it:
	// implementations use a detached, bounded context, the same rule as
	// [Releaser.Unmark] (#1984).
	Complete(ctx context.Context, key, token string, result []byte, ttl time.Duration) error

	// Abort releases the caller's lease (compare-and-delete). It is a
	// no-op when token does not own the key, or when token is empty, and
	// ignores ctx cancellation like Complete.
	Abort(ctx context.Context, key, token string) error
}

// KeyState is the outcome of [TwoPhaseStore.Begin].
type KeyState int

const (
	// StateAcquired means the caller now holds the in-flight lease and
	// must run the work, then Complete or Abort.
	StateAcquired KeyState = iota + 1
	// StateInFlight means another holder's lease is live: the work may
	// still be running (or its holder crashed and the lease has not
	// expired yet). Retry after BeginResult.RetryAfter.
	StateInFlight
	// StateCompleted means the work already succeeded within the dedup
	// window. BeginResult.Result carries what Complete stored.
	StateCompleted
)

// String returns the state's lower-case name ("acquired", "in-flight",
// "completed"), or "KeyState(n)" for an unknown value.
func (s KeyState) String() string {
	switch s {
	case StateAcquired:
		return "acquired"
	case StateInFlight:
		return "in-flight"
	case StateCompleted:
		return "completed"
	default:
		return fmt.Sprintf("KeyState(%d)", int(s))
	}
}

// BeginResult is what [TwoPhaseStore.Begin] reports.
type BeginResult struct {
	// State is the key's state as Begin found it (and, for
	// StateAcquired, left it).
	State KeyState
	// Token identifies the caller's lease (StateAcquired only). Present
	// it to Complete or Abort. Treat it as a capability: never log or
	// expose it.
	Token string
	// RetryAfter is the remaining life of another holder's lease
	// (StateInFlight only); zero means unknown or no expiry.
	RetryAfter time.Duration
	// Result is the payload stored by Complete (StateCompleted only); nil
	// when none was stored or the recording is a legacy mark.
	Result []byte
}

// ErrLeaseLost is returned by [TwoPhaseStore.Complete] when the caller no
// longer owns the key: its lease expired and another holder re-acquired
// it, or a completed recording is already present.
var ErrLeaseLost = errors.New("idempotency: lease lost")

// memPhase records what kind of entry a [MemoryStore] map value is. The
// zero value is a legacy Mark/MarkFenced recording.
type memPhase uint8

const (
	memPhaseLegacy memPhase = iota
	memPhaseInFlight
	memPhaseCompleted
)

// Begin satisfies [TwoPhaseStore.Begin].
func (s *MemoryStore) Begin(ctx context.Context, key string, lease time.Duration) (BeginResult, error) {
	if err := ctx.Err(); err != nil {
		return BeginResult{}, err
	}
	token, err := newFenceToken()
	if err != nil {
		return BeginResult{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if e, ok := s.entries[key]; ok && e.live(now) {
		switch e.phase {
		case memPhaseInFlight:
			var retryAfter time.Duration
			if !e.expiry.IsZero() {
				retryAfter = e.expiry.Sub(now)
			}
			return BeginResult{State: StateInFlight, RetryAfter: retryAfter}, nil
		case memPhaseCompleted:
			return BeginResult{State: StateCompleted, Result: cloneResult(e.result)}, nil
		default:
			// A legacy Mark/MarkFenced recording: done, no payload.
			return BeginResult{State: StateCompleted}, nil
		}
	}
	s.entries[key] = memEntry{expiry: expiryAt(now, lease), token: token, phase: memPhaseInFlight}
	return BeginResult{State: StateAcquired, Token: token}, nil
}

// Complete satisfies [TwoPhaseStore.Complete]. The map write is
// non-blocking, so ctx is intentionally ignored (see the interface doc).
func (s *MemoryStore) Complete(_ context.Context, key, token string, result []byte, ttl time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if e, ok := s.entries[key]; ok && e.live(now) {
		if e.phase != memPhaseInFlight || token == "" || e.token != token {
			return ErrLeaseLost
		}
	}
	s.entries[key] = memEntry{expiry: expiryAt(now, ttl), phase: memPhaseCompleted, result: cloneResult(result)}
	return nil
}

// Abort satisfies [TwoPhaseStore.Abort]. ctx is intentionally ignored.
func (s *MemoryStore) Abort(_ context.Context, key, token string) error {
	if token == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.entries[key]; ok && e.phase == memPhaseInFlight && e.token == token {
		delete(s.entries, key)
	}
	return nil
}

// live reports whether e has not expired at now (a zero expiry never
// expires).
func (e memEntry) live(now time.Time) bool {
	return e.expiry.IsZero() || now.Before(e.expiry)
}

// expiryAt converts a TTL/lease into an absolute expiry; d <= 0 means
// never (the zero time).
func expiryAt(now time.Time, d time.Duration) time.Time {
	if d <= 0 {
		return time.Time{}
	}
	return now.Add(d)
}

// cloneResult copies a stored payload so callers can never alias the
// store's memory. Empty payloads read back as nil.
func cloneResult(b []byte) []byte {
	if len(b) == 0 {
		return nil
	}
	return append([]byte(nil), b...)
}

var _ TwoPhaseStore = (*MemoryStore)(nil)
