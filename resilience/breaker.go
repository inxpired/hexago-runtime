// Package resilience provides per-target resilience primitives:
// a circuit breaker FSM and a bounded-retry helper. Both are
// transport-neutral, with HTTP and gRPC integration ([HTTPTransport] and
// the gRPC client interceptors) in the same package.
//
// # Design
//
// Two thin concerns, separately constructable so callers compose
// them as their dependency-call shape requires:
//
//   - [Breaker] — one per (callee service name). Closed → counts
//     consecutive failures within a rolling window; trips Open after
//     [BreakerConfig.FailureThreshold] failures. Open → fail-fast
//     with [ErrBreakerOpen] for [BreakerConfig.Cooldown]. HalfOpen →
//     a single concurrent probe call decides whether to close
//     (success) or re-open for another full Cooldown (failure).
//   - [Retry] — bounded retry with full-jitter exponential backoff,
//     ctx-aware, with a pluggable [RetryConfig.Retryable] classifier.
//     Default classifier excludes [ErrBreakerOpen] (peer is sick;
//     retry won't help) and [context.DeadlineExceeded] (caller's
//     budget is gone).
//
// # errcat categorization
//
// [ErrBreakerOpen] is `errcat.Unavailable`-categorized so HTTP
// adapters translate to 503 and gRPC adapters translate to
// codes.Unavailable consistently. Peers receiving such an error
// can treat it as retryable (they're not the source of the fault),
// in contrast to, say, an `errcat.BadRequest` which is permanent.
//
// # Concurrent safety
//
// [Breaker] is safe to share across goroutines — typical wiring is
// one Breaker per peer, shared by every call site to that peer.
// [Retry] holds no mutable state across calls; one shared instance
// per call site is fine.
//
// # Token-correlated admissions (#5446)
//
// [Breaker.AllowToken] hands out a [Token] that carries the breaker's
// generation at admission; [Breaker.RecordToken] reports the outcome of
// exactly that admission. The generation moves on every state transition
// and on every HalfOpen probe grant (including the re-issue of an
// abandoned probe, #5445), so a result from an earlier epoch is ignored:
// a slow call admitted while Closed that finishes after the breaker has
// tripped and entered HalfOpen can no longer close the breaker ahead of
// the real probe. [Breaker.ReleaseToken] gives an admission back with no
// verdict. The uncorrelated [Breaker.Allow] / [Breaker.Record] pair and
// [Breaker.AllowWithStateBefore] remain for existing callers, unchanged
// in behaviour, but are deprecated.
package resilience

import (
	"errors"
	"sync"
	"time"

	"github.com/inxpired/hexago-runtime/errcat"
)

// State enumerates the breaker's three states.
type State int

const (
	// StateClosed — the normal serving state. Calls flow through;
	// failures are counted toward [BreakerConfig.FailureThreshold].
	StateClosed State = iota
	// StateOpen — the fail-fast state. [Breaker.AllowToken] returns
	// [ErrBreakerOpen] without calling the underlying dependency.
	// Transitions to StateHalfOpen after [BreakerConfig.Cooldown].
	StateOpen
	// StateHalfOpen — the single-probe state. Exactly one
	// [Breaker.AllowToken] admits (the probe slot, [Token.Probe] true);
	// subsequent admissions return [ErrBreakerOpen] until the probe's
	// [Breaker.RecordToken] outcome closes (on success) or re-opens (on
	// failure) the breaker, or [Breaker.ReleaseToken] frees the slot.
	StateHalfOpen
)

// String returns a stable lowercase label for the state, suitable
// for logs and tests.
func (s State) String() string {
	switch s {
	case StateClosed:
		return "closed"
	case StateOpen:
		return "open"
	case StateHalfOpen:
		return "half_open"
	}
	return "unknown"
}

// Default breaker tunables. Constructor [NewBreaker] applies these
// when the corresponding [BreakerConfig] field is the zero value.
const (
	// DefaultFailureThreshold — N consecutive failures within the
	// rolling window trip the breaker. 5 covers typical short
	// network blips without being so high that a genuinely-sick
	// peer takes 30+s of retries to detect.
	DefaultFailureThreshold = 5
	// DefaultRollingWindow — failures older than this expire (count
	// as zero). 1s matches typical HTTP/gRPC dependency-call timing
	// granularity; longer windows accumulate stale failures from
	// long-past blips.
	DefaultRollingWindow = 1 * time.Second
	// DefaultCooldown — time spent in Open before transitioning to
	// HalfOpen. 30s is the conventional "give the dependency time
	// to recover" baseline; production deployments tune per peer.
	DefaultCooldown = 30 * time.Second
)

// ErrBreakerOpen is the sentinel returned by [Breaker.AllowToken] (and
// the deprecated [Breaker.Allow]) when the breaker is Open (or HalfOpen
// with the probe slot already taken). Categorized as
// `errcat.Unavailable` so transport adapters translate to 503 /
// codes.Unavailable.
//
// Callers check via errors.Is:
//
//	tok, err := breaker.AllowToken()
//	if errors.Is(err, resilience.ErrBreakerOpen) {
//	    // fail-fast path: skip the call, surface to caller as retryable
//	}
//	// ... make the call, then:
//	breaker.RecordToken(tok, success)
var ErrBreakerOpen = errcat.New("circuit breaker open", errcat.Unavailable)

// BreakerConfig configures one [Breaker]. A zero field selects its
// documented default (via [NewBreaker]); a negative field is rejected
// with [ErrInvalidBreakerConfig].
type BreakerConfig struct {
	// FailureThreshold — N consecutive failures within RollingWindow
	// trip Closed → Open. Default [DefaultFailureThreshold] (5).
	// Zero selects the default; negative values are rejected at
	// constructor time ([ErrInvalidBreakerConfig]).
	FailureThreshold int
	// RollingWindow — time window in which FailureThreshold
	// consecutive failures must occur to trip. Default
	// [DefaultRollingWindow] (1s). Failures older than the window
	// count as zero (expiry, not a sliding sum). Zero selects the
	// default; negative values are rejected at constructor time.
	RollingWindow time.Duration
	// Cooldown — time spent in Open before transitioning to
	// HalfOpen. Default [DefaultCooldown] (30s). Zero selects the
	// default; negative values are rejected at constructor time.
	Cooldown time.Duration

	// now injects a deterministic clock for tests. Production
	// callers leave this nil — defaults to [time.Now]. Internal
	// (lowercase) so the public API stays minimal; tests in this
	// package set it directly.
	now func() time.Time
}

// ErrInvalidBreakerConfig is returned by [NewBreaker] when any
// supplied [BreakerConfig] field is structurally invalid (negative
// threshold, zero/negative window or cooldown). Fail-loud at
// construct time — silent default-fallback would hide misconfigured
// production wiring.
var ErrInvalidBreakerConfig = errcat.New("resilience: invalid BreakerConfig", errcat.BadRequest)

// Breaker is the per-target circuit breaker. Concurrent-safe; one
// instance per (callee service name) — operators construct one per
// peer and pass it into the HTTPTransport / gRPC interceptor wrapper
// (see [HTTPTransport]).
type Breaker struct {
	threshold int
	window    time.Duration
	cooldown  time.Duration
	now       func() time.Time

	mu sync.Mutex
	// state — the current FSM state.
	state State
	// failures — timestamps of recent consecutive failures (Closed
	// only). Capped at threshold; older entries are dropped on each
	// Record(false). The window is enforced via timestamp comparison,
	// not a wall-clock-driven goroutine — keeps the Breaker GC-free
	// and idle-cheap.
	failures []time.Time
	// openedAt — wall-clock time the breaker last transitioned to
	// Open. Cooldown is measured from this.
	openedAt time.Time
	// probeInFlight — set true when a HalfOpen probe slot has been
	// handed out to a caller and not yet recorded. Subsequent Allow
	// calls return ErrBreakerOpen until that caller's Record fires.
	probeInFlight bool
	// probeStartedAt — when the current probe slot was handed out.
	// A probe older than Cooldown plus one attempt budget
	// ([probeStaleGrace], #5634) is treated as abandoned (its caller
	// never Recorded, e.g. a call with no deadline hung) and the slot
	// is re-issued to the next caller (#5445).
	probeStartedAt time.Time
	// gen — the admission generation (#5446). Starts at 1 so the zero
	// [Token] never matches, and is bumped on every state transition and
	// on every probe-slot grant or re-grant. [Breaker.RecordToken] and
	// [Breaker.ReleaseToken] ignore a token whose gen differs, which is
	// what keeps a stale result from an earlier epoch out of the FSM.
	gen uint64
}

// Token is the admission ticket [Breaker.AllowToken] hands out (#5446).
// It carries the breaker generation at admission and whether this
// admission holds the HalfOpen probe slot. The zero Token is never
// valid: [Breaker.RecordToken] and [Breaker.ReleaseToken] ignore it.
//
// A Token is a small value; copy it freely. It is only meaningful to the
// [Breaker] that issued it.
type Token struct {
	gen   uint64
	probe bool
}

// Probe reports whether this admission holds the HalfOpen probe slot.
// A probe token MUST be passed to [Breaker.RecordToken] or
// [Breaker.ReleaseToken], or the slot stays taken until it is treated as
// abandoned after [BreakerConfig.Cooldown] plus one attempt budget (#5445,
// #5634). A non-probe (Closed) token MAY be dropped without recording —
// that is how a caller observes the breaker without feeding the failure
// accumulator.
//
// Probe replaces the `stateBefore != StateClosed` rule callers of the
// deprecated [Breaker.AllowWithStateBefore] had to apply by hand.
func (t Token) Probe() bool { return t.probe }

// NewBreaker constructs a [Breaker] from cfg. Empty fields fill
// from documented defaults. Returns [ErrInvalidBreakerConfig] if
// any user-supplied value is structurally invalid (negative
// threshold, zero RollingWindow, etc.) — fail-loud at construct
// time.
//
// Example (production wiring):
//
//	billingBreaker, err := resilience.NewBreaker(resilience.BreakerConfig{
//	    FailureThreshold: 5,
//	    RollingWindow:    time.Second,
//	    Cooldown:         30 * time.Second,
//	})
//	if err != nil {
//	    log.Fatalf("breaker config: %v", err)
//	}
func NewBreaker(cfg BreakerConfig) (*Breaker, error) {
	if cfg.FailureThreshold < 0 {
		return nil, ErrInvalidBreakerConfig
	}
	if cfg.RollingWindow < 0 {
		return nil, ErrInvalidBreakerConfig
	}
	if cfg.Cooldown < 0 {
		return nil, ErrInvalidBreakerConfig
	}
	threshold := cfg.FailureThreshold
	if threshold == 0 {
		threshold = DefaultFailureThreshold
	}
	window := cfg.RollingWindow
	if window == 0 {
		window = DefaultRollingWindow
	}
	cooldown := cfg.Cooldown
	if cooldown == 0 {
		cooldown = DefaultCooldown
	}
	now := cfg.now
	if now == nil {
		now = time.Now
	}
	return &Breaker{
		threshold: threshold,
		window:    window,
		cooldown:  cooldown,
		now:       now,
		state:     StateClosed,
		gen:       1,
	}, nil
}

// AllowToken asks the breaker to admit one call (#5446). It returns
// [ErrBreakerOpen] and the zero [Token] when the call must fail fast
// (Open before the cooldown, or HalfOpen with the probe slot taken), and
// otherwise a Token the caller hands back with exactly one
// [Breaker.RecordToken] (or [Breaker.ReleaseToken]) once the call's
// outcome is known.
//
// When the breaker is Open and the cooldown has elapsed, AllowToken moves
// it to HalfOpen and grants the single probe slot ([Token.Probe] true);
// every other concurrent caller gets [ErrBreakerOpen] until the probe
// reports. That single-flight prevents a thundering herd against a
// still-sick peer. A probe left unrecorded for [BreakerConfig.Cooldown]
// plus one attempt budget ([DefaultRPCTimeout], #5634) is treated as
// abandoned and the slot is re-issued under a new generation, so the
// abandoned token can no longer move the FSM (#5445).
func (b *Breaker) AllowToken() (Token, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, tok, err := b.admitLocked()
	return tok, err
}

// RecordToken reports the outcome of the call admitted with t.
//
// A token from another generation — the breaker changed state, or
// granted or re-granted the probe slot, since t was issued — is IGNORED,
// as is the zero Token. In particular a stale success can no longer close
// a HalfOpen breaker or clear its probe slot, and a stale failure from a
// previous Closed epoch is not counted against the next one (#5446).
//
// For a current token: in Closed, success resets the consecutive-failure
// accumulator and failure counts toward [BreakerConfig.FailureThreshold];
// in HalfOpen (probe tokens only), success closes the breaker and failure
// re-opens it for another full Cooldown.
func (b *Breaker) RecordToken(t Token, success bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if t.gen == 0 || t.gen != b.gen {
		return
	}
	switch b.state {
	case StateClosed:
		b.recordClosedLocked(success)
	case StateHalfOpen:
		if !t.probe {
			return
		}
		b.recordProbeLocked(success)
	case StateOpen:
		// No current-generation token exists in Open: every way into Open
		// moves the generation. Nothing to do.
	}
}

// ReleaseToken gives back an admission WITHOUT a verdict (#5446). For the
// current probe token it frees the HalfOpen probe slot and leaves the
// breaker HalfOpen, so the next [Breaker.AllowToken] grants a fresh probe;
// the released token is invalidated (a later RecordToken with it is
// ignored). For any other token — a Closed admission, a stale or zero
// token — it is a no-op.
//
// Use it when the call produced no information about the peer, so that
// neither a success nor a failure would be honest.
func (b *Breaker) ReleaseToken(t Token) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if t.gen == 0 || t.gen != b.gen || !t.probe || b.state != StateHalfOpen {
		return
	}
	b.probeInFlight = false
	b.bumpLocked()
}

// Allow checks the breaker's current state. Returns [ErrBreakerOpen]
// when the breaker is Open. Returns nil when the call may proceed
// (Closed, or HalfOpen with the single-probe slot still available).
//
// HalfOpen specifically: only ONE concurrent caller gets nil; others
// get [ErrBreakerOpen] until that caller calls [Breaker.Record]. The
// probe slot is the load-bearing single-flight that prevents
// thundering-herd retries against a still-sick peer.
//
// Callers MUST pair every Allow() == nil with exactly one Record(...)
// call so the FSM transitions correctly. As a backstop, a HalfOpen probe
// that has gone unrecorded for [BreakerConfig.Cooldown] plus one attempt
// budget (#5634) is treated as abandoned and the slot is re-issued to the
// next caller, so a hung or leaked probe cannot reject a recovered peer
// indefinitely (#5445).
//
// Deprecated: Allow's admission is not correlated with its outcome, so a
// slow call admitted before a trip can close a later HalfOpen breaker via
// [Breaker.Record] ahead of the real probe (#5446). Use
// [Breaker.AllowToken] and [Breaker.RecordToken].
func (b *Breaker) Allow() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, _, err := b.admitLocked()
	return err
}

// AllowWithStateBefore is an atomic variant of [Breaker.Allow] that
// also returns the breaker's state as observed within the SAME lock
// acquisition that makes the allow decision.
//
// It closed the TOCTOU window in healthz.BreakerCheckWithProbe (issue
// #2126): calling [Breaker.State] then [Breaker.Allow] in two separate
// lock acquisitions lets a concurrent goroutine race between them — it
// can steal the probe slot and call [Breaker.Record] in that window,
// closing the breaker back to StateClosed. The subsequent [Breaker.Allow]
// call then sees a Closed breaker (returns nil), but the caller still
// holds the state-before observation from before the race, causing it to
// call [Breaker.Record](true) on a now-Closed breaker — resetting the
// failure accumulator incorrectly (zombie-HalfOpen).
//
// The return contract mirrors [Breaker.Allow]:
//   - stateBefore is the state observed at the moment the allow decision
//     was made (the same lock acquisition). It may differ from the result
//     of a prior or subsequent [Breaker.State] call.
//   - err is nil when the call may proceed; [ErrBreakerOpen] otherwise.
//
// Callers MUST pair every AllowWithStateBefore returning err == nil with
// exactly one [Breaker.Record] call — with one critical exception:
// when stateBefore == StateClosed, do NOT call Record. The Closed
// path made no state change and no probe slot was granted; calling
// Record(true) in StateClosed would reset the consecutive-failure
// accumulator, silently erasing failures that are accumulating below the
// threshold and preventing the breaker from ever tripping on a degrading
// dependency. For the non-Closed paths (stateBefore == StateOpen or
// StateHalfOpen) the pairing with Record is mandatory, identical to
// [Breaker.Allow].
//
// Deprecated: use [Breaker.AllowToken]. [Token.Probe] is the
// `stateBefore != StateClosed` condition, and [Breaker.RecordToken]
// correlates the outcome with the admission it reports on (#5446).
func (b *Breaker) AllowWithStateBefore() (stateBefore State, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	stateBefore, _, err = b.admitLocked()
	return stateBefore, err
}

// Record reports the outcome of a previously-Allowed call.
// success=true closes the breaker (when in HalfOpen); success=false
// counts toward the failure threshold (when in Closed) or re-opens
// (when in HalfOpen). MUST be called exactly once per Allow() == nil.
//
// Calling Record without a paired Allow() == nil is harmless but
// counts toward / against the FSM as if the call had been allowed.
// Callers should not rely on that — pair them.
//
// Deprecated: Record acts on the breaker's CURRENT state with no link to
// the admission it reports on, so a slow call admitted while Closed that
// finishes during HalfOpen closes the breaker before the real probe
// reports (#5446). Use [Breaker.RecordToken] with the [Token] from
// [Breaker.AllowToken].
func (b *Breaker) Record(success bool) {
	b.mu.Lock()
	defer b.mu.Unlock()

	switch b.state {
	case StateClosed:
		b.recordClosedLocked(success)

	case StateHalfOpen:
		b.recordProbeLocked(success)

	case StateOpen:
		// Defensive: Record while Open without a HalfOpen probe.
		// Shouldn't happen with disciplined Allow/Record pairing
		// but harmless — leave state alone.
	}
}

// admitLocked is the single admission decision behind [Breaker.AllowToken]
// and the deprecated [Breaker.Allow] / [Breaker.AllowWithStateBefore], so
// every path moves the generation the same way. It returns the state
// observed under the lock, the token for an admitted call, and
// [ErrBreakerOpen] (with the zero Token) for a fail-fast. Callers hold
// b.mu.
func (b *Breaker) admitLocked() (stateBefore State, tok Token, err error) {
	stateBefore = b.state
	switch b.state {
	case StateClosed:
		return stateBefore, Token{gen: b.gen}, nil

	case StateOpen:
		// Cooldown elapsed → transition to HalfOpen and hand out the
		// probe slot. The first caller in here wins the slot.
		if b.now().Sub(b.openedAt) >= b.cooldown {
			b.state = StateHalfOpen
			return stateBefore, b.grantProbeLocked(), nil
		}
		return stateBefore, Token{}, ErrBreakerOpen

	case StateHalfOpen:
		// Probe in flight already → fail fast. Without this check,
		// concurrent callers during HalfOpen would all hit the
		// dependency simultaneously — exactly the thundering-herd the
		// breaker exists to prevent. A probe outstanding for Cooldown plus
		// one attempt budget is abandoned (#5445, #5634); its slot is
		// re-issued below.
		if b.probeInFlight && !b.probeStale() {
			return stateBefore, Token{}, ErrBreakerOpen
		}
		// No live probe: the previous one was released with no verdict
		// (ReleaseToken) or abandoned. Hand out a fresh slot under a new
		// generation, so the old token can no longer record.
		return stateBefore, b.grantProbeLocked(), nil
	}
	// Unreachable; defensively fail-fast.
	return stateBefore, Token{}, ErrBreakerOpen
}

// recordClosedLocked applies one outcome while Closed: a success resets
// the consecutive-failure accumulator ("consecutive" failures means a
// single intervening success clears prior failures, regardless of
// window); a failure is appended, expired entries are dropped, and the
// threshold is checked. Callers hold b.mu.
func (b *Breaker) recordClosedLocked(success bool) {
	if success {
		b.failures = b.failures[:0]
		return
	}
	now := b.now()
	b.failures = append(b.failures, now)
	b.failures = pruneExpired(b.failures, now.Add(-b.window))
	if len(b.failures) >= b.threshold {
		b.transitionToOpen(now)
	}
}

// recordProbeLocked applies the HalfOpen probe's verdict: success closes
// the breaker and resets the counters; failure re-opens it for a full
// Cooldown. Both are state transitions and move the generation. Callers
// hold b.mu.
func (b *Breaker) recordProbeLocked(success bool) {
	b.probeInFlight = false
	if success {
		b.state = StateClosed
		b.failures = b.failures[:0]
		b.bumpLocked()
		return
	}
	b.transitionToOpen(b.now())
}

// State returns the current state for observability/testing.
// Snapshots; the breaker may transition between this call and the
// caller's next Allow.
func (b *Breaker) State() State {
	b.mu.Lock()
	defer b.mu.Unlock()
	// State() does NOT itself drive the time-based transition from
	// Open to HalfOpen — that transition is materialized lazily on
	// the next Allow() call. Otherwise State() would have surprising
	// side effects from an observability accessor.
	return b.state
}

// grantProbeLocked hands out the HalfOpen probe slot, stamping its start
// time, and moves the generation so any earlier token — including an
// abandoned probe's (#5445) — can no longer record (#5446). It returns
// the probe token. Callers hold b.mu.
func (b *Breaker) grantProbeLocked() Token {
	b.probeInFlight = true
	b.probeStartedAt = b.now()
	b.bumpLocked()
	return Token{gen: b.gen, probe: true}
}

// bumpLocked advances the admission generation, invalidating every
// outstanding [Token]. Callers hold b.mu.
func (b *Breaker) bumpLocked() { b.gen++ }

// probeStaleGrace is how long past Cooldown an in-flight probe stays live
// (#5634): one attempt budget. A generated client's per-attempt budget
// ([DefaultRPCTimeout]) equals [DefaultCooldown], so a probe to a stalled
// peer reaches its budget at the very instant a Cooldown-only staleness
// test would call it abandoned; a request in that window re-granted the
// slot and the stalled probe's FAILURE was dropped as a stale token,
// leaving the breaker HalfOpen instead of Open. The cost: a genuinely
// leaked probe token blocks HalfOpen for about Cooldown + 30s.
const probeStaleGrace = DefaultRPCTimeout

// probeStale reports whether the in-flight probe has been outstanding for
// at least Cooldown plus [probeStaleGrace] without a Record, i.e. its
// caller hung or leaked the slot. Callers hold b.mu.
func (b *Breaker) probeStale() bool {
	return b.now().Sub(b.probeStartedAt) >= b.cooldown+probeStaleGrace
}

// transitionToOpen moves the breaker into Open with openedAt = at.
// Callers hold b.mu.
func (b *Breaker) transitionToOpen(at time.Time) {
	b.state = StateOpen
	b.openedAt = at
	b.failures = b.failures[:0]
	b.probeInFlight = false
	b.bumpLocked()
}

// pruneExpired returns failures with timestamps strictly after
// cutoff. Allocation-free in the common path (in-place rewrite);
// returns a slice referencing the same backing array.
func pruneExpired(failures []time.Time, cutoff time.Time) []time.Time {
	if len(failures) == 0 {
		return failures
	}
	first := 0
	for i, ts := range failures {
		if ts.After(cutoff) {
			first = i
			break
		}
		// Past the loop end without finding any kept entry → all
		// expired.
		first = i + 1
	}
	if first == 0 {
		return failures
	}
	if first >= len(failures) {
		return failures[:0]
	}
	return failures[first:]
}

// Compile-time assertion that ErrBreakerOpen is errors.Is-able as
// itself — the documented sentinel-comparison contract. Cheap to
// keep; catches accidental changes to the sentinel's type.
var _ = errors.Is(ErrBreakerOpen, ErrBreakerOpen)
