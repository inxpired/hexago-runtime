package idempotency

import (
	"container/heap"
	"sync"
	"time"
)

// Replay budget (#5430 follow-up from the B14 security review).
//
// A recorded response costs the store up to ~1.4 MiB (a body of
// [MaxReplayBodyBytes], JSON- and base64-encoded) for the whole TTL, where
// a recorded key used to cost a few hundred bytes. Without a bound, one
// authenticated caller sending fresh keys with large responses filled a
// [MemoryStore] until the process was OOM-killed, or filled Redis until
// every Begin failed. The budget bounds what the idempotency transports
// of one process may have recorded at once:
//
//   - replayBudgetTotal across every caller, and
//   - replayBudgetPerPrincipal per principal (an HTTP end user; a gRPC
//     calling service, or, with [WithGRPCUserReplayBinding], a calling
//     service and the end user a server interceptor authenticated, #5563).
//
// One perPrincipal share of the total is held back for principals that
// have no live record (#5614): principals that already hold records can
// use the total only up to total - perPrincipal, so a new principal's
// first response is recorded even when the busy ones have used all they
// may. The held-back share is a single pool, not one per newcomer: a new
// principal that uses it leaves nothing for the next until records expire.
//
// A response that does not fit is NOT dropped from the completion: the
// key is still completed, with a payload-less "not replayable" record, so
// a same-key retry gets the pre-#5430 duplicate answer (409 /
// codes.AlreadyExists) and the handler never runs twice. Charges are
// released when the record's TTL ends, or at once when the Complete that
// was to write the record fails (B14a second security review, F3): no
// record holds the payload then, and a charge left for the TTL would let
// a store blip during a burst of completions use up the total for every
// principal.
const (
	replayBudgetTotal        = 64 << 20
	replayBudgetPerPrincipal = 4 << 20
	// replayChargeOverhead is charged per record on top of its payload,
	// for the key and the store's bookkeeping, so a flood of small
	// records is bounded too.
	replayChargeOverhead = 256
)

// defaultReplayBudget is the process-wide budget every [HTTPMiddleware]
// and [UnaryServerInterceptor] built without [WithReplayBudget] draws
// from (#5590: the option gives a transport its own budget instead). Each
// captures it when it is built; tests swap it before building one.
var defaultReplayBudget = newReplayBudget(replayBudgetTotal, replayBudgetPerPrincipal, time.Now)

// replayBudget tracks the live replay-record bytes per principal and in
// total. It is safe for concurrent use.
type replayBudget struct {
	mu           sync.Mutex
	total        int64
	perPrincipal int64
	now          func() time.Time
	used         int64
	usage        map[string]*replayUsage
	charges      replayCharges // min-heap on expiry
}

// replayUsage is one principal's live charge total.
type replayUsage struct {
	principal string
	bytes     int64
}

// replayCharge is one recorded payload's charge, released at expires (or
// refunded earlier, see [replayBudget.refund]).
type replayCharge struct {
	usage   *replayUsage
	bytes   int64
	expires time.Time
	// index is the charge's position in replayBudget.charges, -1 when it
	// is not queued (never expires, or already popped or removed).
	index int
	// released is set once the bytes have been given back, so expiry and
	// refund can never both subtract them.
	released bool
}

// newReplayBudget returns a budget of total bytes overall and
// perPrincipal bytes per principal, on clock now.
func newReplayBudget(total, perPrincipal int64, now func() time.Time) *replayBudget {
	return &replayBudget{
		total:        total,
		perPrincipal: perPrincipal,
		now:          now,
		usage:        make(map[string]*replayUsage),
	}
}

// reserve charges a payload of size bytes, live for ttl, to principal and
// returns the charge when it fits both the principal's share and the
// total. On nil nothing is charged and the caller must record no payload.
// A ttl <= 0 (a recording that never expires) is never released, unless
// refunded.
func (b *replayBudget) reserve(principal string, size int, ttl time.Duration) *replayCharge {
	n := int64(size) + replayChargeOverhead
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	b.releaseExpired(now)
	u := b.usage[principal]
	var have int64
	if u != nil {
		have = u.bytes
	}
	if n > b.perPrincipal-have || n > b.limitFor(have)-b.used {
		return nil
	}
	if u == nil {
		u = &replayUsage{principal: principal}
		b.usage[principal] = u
	}
	u.bytes += n
	b.used += n
	c := &replayCharge{usage: u, bytes: n, index: -1}
	if ttl > 0 {
		c.expires = now.Add(ttl)
		heap.Push(&b.charges, c)
	}
	return c
}

// limitFor is the total a principal holding have live bytes may draw the
// process total up to (#5614). A principal with live records ("established")
// may not use the last perPrincipal share of the total, which stays free
// for a principal with none: otherwise total / perPrincipal busy
// principals filled the budget and every other principal's first response
// went unrecorded until their records expired. A budget that cannot hold
// two shares has no headroom to keep (a lone principal must still reach
// its own share), so it keeps the plain total. The test is written as
// total - perPrincipal < perPrincipal, never 2 * perPrincipal: the
// doubling overflows int64 for perPrincipal >= 2^62 (an "unbounded"
// WithReplayBudget(math.MaxInt64, math.MaxInt64)), and the wrapped value
// left an established principal a limit of 0. The subtraction cannot
// overflow because 0 < perPrincipal <= total.
func (b *replayBudget) limitFor(have int64) int64 {
	if have == 0 || b.total-b.perPrincipal < b.perPrincipal {
		return b.total
	}
	return b.total - b.perPrincipal
}

// refund gives c back before its record expires: the Complete that was to
// write the record failed, so nothing holds the payload. A nil c (nothing
// was charged) and a charge already released are no-ops.
func (b *replayBudget) refund(c *replayCharge) {
	if c == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if c.index >= 0 {
		heap.Remove(&b.charges, c.index)
	}
	b.release(c)
}

// releaseExpired returns every charge whose record has expired by now.
// Called with b.mu held.
func (b *replayBudget) releaseExpired(now time.Time) {
	for len(b.charges) > 0 && !b.charges[0].expires.After(now) {
		b.release(heap.Pop(&b.charges).(*replayCharge))
	}
}

// release subtracts c's bytes once. Called with b.mu held.
func (b *replayBudget) release(c *replayCharge) {
	if c.released {
		return
	}
	c.released = true
	c.usage.bytes -= c.bytes
	b.used -= c.bytes
	if c.usage.bytes == 0 {
		delete(b.usage, c.usage.principal)
	}
}

// replayCharges is a container/heap of charges ordered by expiry; each
// charge tracks its own index so a refund can remove it.
type replayCharges []*replayCharge

// Len implements heap.Interface.
func (c replayCharges) Len() int { return len(c) }

// Less implements heap.Interface: the charge that expires first is on top.
func (c replayCharges) Less(i, j int) bool { return c[i].expires.Before(c[j].expires) }

// Swap implements heap.Interface.
func (c replayCharges) Swap(i, j int) {
	c[i], c[j] = c[j], c[i]
	c[i].index = i
	c[j].index = j
}

// Push implements heap.Interface.
func (c *replayCharges) Push(x any) {
	ch := x.(*replayCharge)
	ch.index = len(*c)
	*c = append(*c, ch)
}

// Pop implements heap.Interface.
func (c *replayCharges) Pop() any {
	old := *c
	last := old[len(old)-1]
	old[len(old)-1] = nil
	last.index = -1
	*c = old[:len(old)-1]
	return last
}

// withoutPayload returns rec reduced to a completed-but-not-replayable
// record: the binding, fingerprint and status stay (so the principal's
// retry with another request still gets the "different request" answer),
// the recorded headers, body, message and reply go.
func (rec replayRecord) withoutPayload() replayRecord {
	return replayRecord{V: rec.V, K: rec.K, P: rec.P, FP: rec.FP, S: rec.S, C: rec.C, NR: true}
}

// budgetedPayload encodes rec for [TwoPhaseStore.Complete], charged to
// principal for ttl, and returns the charge (nil when nothing was
// charged). A record the budget cannot hold is completed without its
// payload (see the Replay budget notes above). The caller refunds the
// charge when Complete fails.
func budgetedPayload(budget *replayBudget, principal string, rec replayRecord, ttl time.Duration) ([]byte, *replayCharge) {
	payload := rec.encode()
	if c := budget.reserve(principal, len(payload), ttl); c != nil {
		return payload, c
	}
	return rec.withoutPayload().encode(), nil
}
