package outbox

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"sync"
	"time"
)

// DefaultLeaseTTL is the lease window [MemStore.Claim] applies to a
// claimed record when [WithLeaseTTL] is not given: how long a claimed row
// is hidden from other Claim calls before it is considered abandoned
// (e.g. by a crashed relay) and re-served.
const DefaultLeaseTTL = 30 * time.Second

// MemStore is an in-memory reference [Store]. It is the behavioral
// contract the per-store SQL/Mongo adapters must satisfy, and
// the fake the relay + EnqueueBus tests drive. It is safe for concurrent
// use.
//
// It is NOT for production delivery — it holds records in process memory,
// so a restart loses anything not yet drained (the whole point of the
// outbox is durability across a restart). Real deployments wire a
// per-store adapter backed by the service's own database.
//
// An origin-scoped VIEW of the same backing rows is obtained with
// [MemStore.ForOrigin]: it models what a [WithStoreOrigin] adapter does, so
// one deterministic test can run two relays over one table.
type MemStore struct {
	*memBacking
	// origin is this view's writer identity ("" = unscoped: claims every
	// record and stamps none).
	origin    string
	leaseTTL  time.Duration
	parkAfter int
	// now is the clock, overridable in tests for deterministic lease
	// expiry. Production uses time.Now.
	now func() time.Time
}

// memBacking is the row storage the views of one [MemStore] share: the lock
// and the rows. Lease TTL, park threshold and clock stay per view (they are
// configuration, and the in-package tests drive each view's clock).
type memBacking struct {
	mu   sync.Mutex
	rows []*memRow
	byID map[string]*memRow
}

// memRow is one stored record plus the drain-side bookkeeping the Store
// interface hides from callers.
type memRow struct {
	rec Record
	// origin is the writer identity stamped at insert (set once, like the
	// adapters' column); a re-enqueue of a pending ID never changes the row.
	origin      string
	delivered   bool
	leasedUntil time.Time
	// leaseToken is the token of the Claim that holds (or last held) the
	// lease; "" when never claimed or requeued.
	leaseToken string
}

// memTx is the buffer [MemStore.WithTx] accumulates enqueues into so they
// become visible only on commit — the in-memory stand-in for the
// per-store ambient database transaction the real adapters get from
// txmanager.
type memTx struct {
	buf []memTxRec
}

// memTxRec is one buffered enqueue: the record plus the origin of the view
// that enqueued it (a view's enqueue inside another view's WithTx joins the
// transaction but keeps its own origin).
type memTxRec struct {
	rec    Record
	origin string
}

// memTxKey keys a [memTx] in a context by BACKING identity, so a WithTx on
// one store does not capture enqueues meant for another store, while a
// WithTx on one view and an Enqueue on another view of the same backing join
// the same in-memory transaction.
type memTxKey struct{ b *memBacking }

var _ Store = (*MemStore)(nil)

// MemOption configures a [MemStore] at construction.
type MemOption func(*MemStore)

// WithLeaseTTL sets how long [MemStore.Claim] leases a record before it is
// eligible for re-claim. A non-positive d is ignored (the default
// [DefaultLeaseTTL] stands).
func WithLeaseTTL(d time.Duration) MemOption {
	return func(s *MemStore) {
		if d > 0 {
			s.leaseTTL = d
		}
	}
}

// WithParkAfter parks a record once its Attempts reaches n: a parked
// record is never returned by [MemStore.Claim] again, so a
// permanently-failing ("poison") record stops being re-served rather than
// looping forever. The row stays in the store for operator inspection —
// parking is never a silent drop, and nothing ever removes a parked row
// (#5437). n <= 0 (the default) disables parking.
func WithParkAfter(n int) MemOption {
	return func(s *MemStore) { s.parkAfter = n }
}

// NewMemStore builds an empty in-memory [Store].
func NewMemStore(opts ...MemOption) *MemStore {
	s := &MemStore{
		memBacking: &memBacking{byID: make(map[string]*memRow)},
		leaseTTL:   DefaultLeaseTTL,
		now:        time.Now,
	}
	for _, o := range opts {
		o(s)
	}
	return s
}

// ForOrigin returns an origin-scoped view of the same backing rows (shared
// lock, rows and in-memory transaction scope), the in-memory model of a
// store built with [WithStoreOrigin]: its Enqueue stamps id (ignoring
// [Record.Origin]) and its Claim and ParkedCount see only records stamped id
// plus unstamped legacy ones. id "" returns an UNSCOPED view (claims
// everything, stamps nothing). Lease TTL, park threshold and clock are
// copied from the receiver at the time of the call; set a view's clock on
// the view. It panics on an id [WithStoreOrigin] would reject.
func (s *MemStore) ForOrigin(id string) *MemStore {
	if err := validateOrigin(id); err != nil {
		panic(err.Error())
	}
	return &MemStore{
		memBacking: s.memBacking,
		origin:     id,
		leaseTTL:   s.leaseTTL,
		parkAfter:  s.parkAfter,
		now:        s.now,
	}
}

// visibleLocked reports whether row is in this view's claim scope: every row
// for an unscoped view, own and legacy rows for a scoped one.
func (s *MemStore) visibleLocked(row *memRow) bool {
	return s.origin == "" || row.origin == "" || row.origin == s.origin
}

// WithTx runs fn inside an in-memory transaction scope for this store.
// Records Enqueued (via [MemStore.Enqueue], including through an
// [EnqueueBus] wired to this store) during fn are buffered and become
// visible to [MemStore.Claim] only if fn returns nil; a non-nil error —
// or a panic — discards them. The buffer is applied all or nothing: when
// another writer has meanwhile taken one of its IDs with different content,
// WithTx stores none of them and returns an error wrapping
// [ErrRecordConflict].
//
// This models the atomicity the real SQL/Mongo adapters get for free from
// their ambient database transaction: enqueue-on-commit, nothing-on-
// rollback. A business handler wraps its writes and its publishes in one
// WithTx so the outbox record exists if and only if the business change
// committed. A WithTx scope is single-goroutine, like a database
// transaction.
func (s *MemStore) WithTx(ctx context.Context, fn func(ctx context.Context) error) error {
	tx := &memTx{}
	ctx = context.WithValue(ctx, memTxKey{s.memBacking}, tx)
	if err := fn(ctx); err != nil {
		return err // buffer discarded — rollback
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.IndexFunc(tx.buf, func(b memTxRec) bool { return s.conflictsLocked(b.rec) }); i >= 0 {
		return fmt.Errorf("outbox: commit %s: %w", tx.buf[i].rec.ID, ErrRecordConflict)
	}
	for _, b := range tx.buf {
		s.insertLocked(b.rec, b.origin)
	}
	return nil
}

// Enqueue persists rec. When ctx carries a [WithTx] scope for this store,
// rec is buffered and committed only when that scope returns nil;
// otherwise it is written immediately (auto-commit). The store keeps its
// own copy of Payload and Headers. Re-enqueueing a pending ID follows the
// [Store] rule: identical content changes nothing, different content (from
// the pending record, or from one buffered in the same scope) returns an
// error wrapping [ErrRecordConflict] (#5930). It fails in no other way.
func (s *MemStore) Enqueue(ctx context.Context, rec Record) error {
	rec = cloneRecord(rec)
	tx, inTx := ctx.Value(memTxKey{s.memBacking}).(*memTx)
	s.mu.Lock()
	defer s.mu.Unlock()
	conflict := s.conflictsLocked(rec)
	if inTx && !conflict {
		conflict = slices.ContainsFunc(tx.buf, func(b memTxRec) bool {
			return b.rec.ID == rec.ID && !sameContent(b.rec, rec)
		})
	}
	if conflict {
		return fmt.Errorf("outbox: enqueue %s: %w", rec.ID, ErrRecordConflict)
	}
	if inTx {
		tx.buf = append(tx.buf, memTxRec{rec: rec, origin: s.origin})
		return nil
	}
	s.insertLocked(rec, s.origin)
	return nil
}

// cloneRecord copies rec's Payload and Headers (nil stays nil), so a caller
// that reuses its buffers cannot change a stored record.
func cloneRecord(rec Record) Record {
	rec.Payload = bytes.Clone(rec.Payload)
	rec.Headers = maps.Clone(rec.Headers)
	return rec
}

// conflictsLocked reports whether a pending record holds rec's ID with other
// content. A delivered row no longer holds its ID. Caller holds s.mu.
func (s *MemStore) conflictsLocked(rec Record) bool {
	row, ok := s.byID[rec.ID]
	return ok && !row.delivered && !sameContent(row.rec, rec)
}

// insertLocked adds rec stamped with origin. A pending row with the ID stays
// untouched (the caller has checked that the content matches); a delivered
// one is replaced by a fresh row, as on the adapters, which delete a
// delivered row. rec.Origin is output-only and discarded here. Caller holds
// s.mu.
func (s *MemStore) insertLocked(rec Record, origin string) {
	rec.Origin = ""
	if row, ok := s.byID[rec.ID]; ok {
		if row.delivered {
			*row = memRow{rec: rec, origin: origin}
		}
		return
	}
	row := &memRow{rec: rec, origin: origin}
	s.rows = append(s.rows, row)
	s.byID[rec.ID] = row
}

// Claim leases up to n undelivered, unleased-or-lease-expired,
// non-parked records (of this view's origin plus legacy unstamped ones when
// the view is scoped, see [MemStore.ForOrigin]) under a fresh lease token and returns them in
// ascending ID order, each carrying that token in [Record.LeaseToken].
// Returns an empty slice when nothing is claimable.
func (s *MemStore) Claim(_ context.Context, n int) ([]Record, error) {
	if n <= 0 {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()

	var candidates []*memRow
	for _, row := range s.rows {
		if row.delivered {
			continue
		}
		if !s.visibleLocked(row) {
			continue // another binary's record (origin-scoped view)
		}
		if s.parkAfter > 0 && row.rec.Attempts >= s.parkAfter {
			continue
		}
		if row.leasedUntil.After(now) {
			continue // still leased by another claimer
		}
		candidates = append(candidates, row)
	}
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].rec.ID < candidates[j].rec.ID
	})
	if len(candidates) > n {
		candidates = candidates[:n]
	}

	leaseUntil := now.Add(s.leaseTTL)
	token := newLeaseToken()
	out := make([]Record, 0, len(candidates))
	for _, row := range candidates {
		row.leasedUntil = leaseUntil
		row.leaseToken = token
		rec := cloneRecord(row.rec)
		rec.LeaseToken = token
		if s.origin != "" {
			rec.Origin = row.origin // reported by scoped views only
		}
		out = append(out, rec)
	}
	return out, nil
}

// MarkDelivered terminally marks delivered the records with these ids
// that are still leased under leaseToken; they are never re-served.
// Unknown ids, and ids no longer leased under leaseToken, are ignored
// (idempotent); an empty leaseToken is a no-op.
func (s *MemStore) MarkDelivered(_ context.Context, leaseToken string, ids []string) error {
	if leaseToken == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range ids {
		if row, ok := s.byID[id]; ok && row.leaseToken == leaseToken {
			row.delivered = true
		}
	}
	return nil
}

// Release clears the lease and its token on the ids still leased under
// leaseToken without bumping Attempts, so they are claimable on the next
// drain (#5442). Delivered, unknown, or no-longer-owned ids are ignored;
// an empty leaseToken is a no-op.
func (s *MemStore) Release(_ context.Context, leaseToken string, ids []string) error {
	if leaseToken == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range ids {
		if row, ok := s.byID[id]; ok && !row.delivered && row.leaseToken == leaseToken {
			row.leasedUntil = time.Time{}
			row.leaseToken = ""
		}
	}
	return nil
}

// Requeue releases the ids still leased under leaseToken (clearing the
// token), bumps their Attempts, and hides them until retryAfter has
// passed (retryAfter <= 0: claimable on the next drain). Delivered,
// unknown, or no-longer-owned ids are ignored; an empty leaseToken is a
// no-op.
func (s *MemStore) Requeue(_ context.Context, leaseToken string, ids []string, retryAfter time.Duration) error {
	if leaseToken == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var until time.Time
	if retryAfter > 0 {
		until = s.now().Add(retryAfter)
	}
	for _, id := range ids {
		if row, ok := s.byID[id]; ok && !row.delivered && row.leaseToken == leaseToken {
			row.leasedUntil = until
			row.leaseToken = ""
			row.rec.Attempts++
		}
	}
	return nil
}
