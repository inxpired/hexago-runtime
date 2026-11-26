package eventbus

import (
	"context"
	"log/slog"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
)

// maxDeadlineRelative is the upper bound on the relative deadline accepted
// from the [DeadlineHeader]. A publisher whose system clock is wrong or
// who injects a far-future timestamp could otherwise pin consumer work
// items effectively forever, exhausting goroutine/connection budgets.
//
// 24 hours is consistent with the longest-lived background-job patterns
// in the codebase and well above the 5-minute inter-service token TTL
// ([intersvcauth.DefaultTokenTTL]) — it is generous enough for legitimate
// long-running consumers while still bounding malicious values. Adjust via
// a hand-written bus wrapper if your workload needs a longer horizon.
const maxDeadlineRelative = 24 * time.Hour

// DeadlineHeader is the NATS message header carrying the publisher's
// context deadline as int64 nanoseconds since the Unix epoch.
//
// When [NATSBus.Publish] is called with a context that has a
// deadline, the publisher writes this header. The subscriber-side
// message handler reads it and applies [context.WithDeadline] before
// dispatching to subscribed handlers, so cross-service request flows
// preserve their total-time budget across pub/sub hops.
//
// Wire format: a single absolute deadline as int64 nanoseconds since
// Unix epoch. Absent header = no propagated deadline. Unparseable header
// = log warning, treat as absent (the publish proceeds unsynchronized
// rather than fail). Either way the consumer still bounds the dispatch
// with its own [NATSConfig.HandlerTimeout] (#5420): the handler ctx
// expires at the earlier of the two.
//
// Trust assumption: publisher + consumer system clocks are NTP-synced
// (the production-realistic baseline for distributed systems). Clock
// skew of seconds is tolerable; sub-second skew is invisible. The
// alternative (relative duration + sender wall-clock at publish)
// gives the same answer in practice but is messier on the wire.
const DeadlineHeader = "X-Hexago-Deadline-Unix-Nano"

// injectDeadline writes [DeadlineHeader] into headers when ctx has a
// deadline. No-op when ctx has no deadline (the canonical case for
// fire-and-forget publishes where the originating request didn't set
// a budget).
func injectDeadline(ctx context.Context, headers nats.Header) {
	if dl, ok := ctx.Deadline(); ok {
		headers.Set(DeadlineHeader, strconv.FormatInt(dl.UnixNano(), 10))
	}
}

// extractDeadline parses [DeadlineHeader] out of headers and returns
// a context derived from parent that carries the same absolute
// deadline. The returned cancel func MUST be called by the caller
// (typically via defer) to release deadline-tracker resources —
// matching [context.WithDeadline]'s contract.
//
// Behavior:
//   - Header absent: returns parent + a no-op cancel. Same as the
//     pre-deadline-propagation behavior.
//   - Header present + parseable: returns context.WithDeadline(parent, t)
//   - its cancel. If t is in the past, the returned context is
//     already cancelled (correct fail-fast semantics for stale
//     messages).
//   - Header present + unparseable: log warning + return parent + a
//     no-op cancel. Treat as absent rather than fail; corrupted
//     headers shouldn't block legitimate dispatch.
func extractDeadline(parent context.Context, headers nats.Header, logger *slog.Logger) (context.Context, context.CancelFunc) {
	raw := headers.Get(DeadlineHeader)
	if raw == "" {
		return parent, func() {}
	}
	nsec, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		if logger != nil {
			logger.Warn("eventbus: invalid deadline header — treating as no deadline",
				"header", DeadlineHeader,
				"value", raw,
				"err", err,
			)
		}
		return parent, func() {}
	}
	dl := time.Unix(0, nsec)
	// Cap far-future timestamps so a hostile publisher cannot
	// pin consumer goroutines effectively forever. If the claimed deadline
	// is more than maxDeadlineRelative from now, clamp it to now + max.
	// Legitimate consumers running long-lived jobs should stay well under
	// 24 hours; clamping only fires on clearly-unreasonable values.
	if cap := time.Now().Add(maxDeadlineRelative); dl.After(cap) {
		if logger != nil {
			logger.Warn("eventbus: deadline exceeds maximum relative window — clamping",
				"header", DeadlineHeader,
				"claimed", dl,
				"capped_to", cap,
			)
		}
		dl = cap
	}
	return context.WithDeadline(parent, dl)
}
