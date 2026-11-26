package eventbus

import (
	"errors"
	"fmt"
	"time"
)

// ErrRetryLater is the outcome a [Handler] returns when it has NOT
// processed the event yet and nothing failed: the delivery should
// simply be attempted again later. Every error built by [RetryLater]
// matches it via errors.Is.
//
// The canonical producer is
// github.com/inxpired/hexago-runtime/idempotency.ConsumerWrap: when a
// duplicate delivery finds another holder's in-flight lease (a slow
// first attempt, or a crashed one whose lease has not expired yet), it
// returns RetryLater instead of nil, so the duplicate is never mistaken
// for "done" (#5116).
//
// How each transport treats it:
//
//   - JetStream durable consumers ([NATSConfig.JetStream]): the message is
//     Nak'd with a delay — the largest [RetryLaterError.Delay] in the
//     error, at least 1s and at most 1h, NOT clamped to AckWait —
//     instead of being Acked. Each nak spends one delivery of the
//     consumer's MaxDeliver budget, so waiting out an in-flight lease
//     costs one or two deliveries. Logged at Debug, not Error.
//   - Core NATS: there is no redelivery to ask for, so the outcome is
//     discarded like any other error, but logged at Debug.
//   - [LocalBus]: a direct publisher has no redelivery either.
//     [LocalBus.Publish] drops RetryLater outcomes from the joined error
//     it returns, so an in-process publisher sees nil for an in-flight
//     duplicate, exactly as before #5116.
//   - [LocalRawBus] (the outbox relay's in-process transport): the relay
//     DOES redeliver, so [LocalRawBus.PublishRaw] returns a RetryLater
//     carrying the largest hint, and the relay requeues the record for
//     that long instead of marking it delivered (#5587).
//
// A retry-later from one handler redelivers the message to EVERY handler
// bound to the subject (the transport cannot redeliver to one handler).
// Sibling handlers must therefore be idempotent; wrap each one in
// ConsumerWrap with its own key.
var ErrRetryLater = errors.New("eventbus: retry later")

// RetryLaterError carries a redelivery hint. It unwraps to
// [ErrRetryLater]. Build one with [RetryLater].
type RetryLaterError struct {
	// Delay is how long the handler expects to wait before a new
	// attempt can make progress (for ConsumerWrap: the remaining
	// in-flight lease). Zero means unknown; the JetStream transport then
	// uses a short fallback delay.
	Delay time.Duration
}

// Error implements error.
func (e *RetryLaterError) Error() string {
	if e.Delay > 0 {
		return fmt.Sprintf("eventbus: retry later (after %s)", e.Delay)
	}
	return ErrRetryLater.Error()
}

// Unwrap returns [ErrRetryLater], so errors.Is(err, ErrRetryLater) holds
// for every RetryLaterError.
func (e *RetryLaterError) Unwrap() error { return ErrRetryLater }

// RetryLater returns a [*RetryLaterError] with the given delay hint. A
// negative delay is treated as zero (unknown).
func RetryLater(delay time.Duration) error {
	return &RetryLaterError{Delay: max(delay, 0)}
}

// retryLaterDelay walks err (including errors.Join trees) and returns the
// largest [RetryLaterError.Delay] it carries. ok is false when err holds
// no retry-later outcome at all.
func retryLaterDelay(err error) (delay time.Duration, ok bool) {
	if err == nil {
		return 0, false
	}
	var rl *RetryLaterError
	if errors.As(err, &rl) {
		delay, ok = rl.Delay, true
	} else if errors.Is(err, ErrRetryLater) {
		ok = true
	}
	if multi, isMulti := err.(interface{ Unwrap() []error }); isMulti {
		for _, e := range multi.Unwrap() {
			if d, found := retryLaterDelay(e); found {
				ok = true
				delay = max(delay, d)
			}
		}
	}
	return delay, ok
}

// onlyRetryLater reports whether err is non-nil and EVERY leaf outcome
// it carries is a retry-later — i.e. nothing actually failed. Used to log
// a deferred dispatch at Debug instead of Error and to keep the trace
// span out of the error state.
func onlyRetryLater(err error) bool {
	if err == nil {
		return false
	}
	if multi, isMulti := err.(interface{ Unwrap() []error }); isMulti {
		errs := multi.Unwrap()
		if len(errs) == 0 {
			return false
		}
		for _, e := range errs {
			if !onlyRetryLater(e) {
				return false
			}
		}
		return true
	}
	return errors.Is(err, ErrRetryLater)
}

// withoutRetryLater returns err with every retry-later leaf removed: nil
// when nothing else remains, the remaining errors joined otherwise.
// LocalBus uses it so an in-process publisher never sees a retry-later
// outcome it cannot act on.
func withoutRetryLater(err error) error {
	if _, has := retryLaterDelay(err); !has {
		return err // nothing to strip: keep the error value byte-identical
	}
	if multi, isMulti := err.(interface{ Unwrap() []error }); isMulti {
		var kept []error
		for _, e := range multi.Unwrap() {
			if k := withoutRetryLater(e); k != nil {
				kept = append(kept, k)
			}
		}
		return errors.Join(kept...)
	}
	if errors.Is(err, ErrRetryLater) {
		return nil
	}
	return err
}
