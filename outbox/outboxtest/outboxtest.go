// Package outboxtest is the executable behavioral contract for
// [outbox.Store] implementations. [Run] drives one store through the
// same teeth the in-memory reference store ([outbox.MemStore]) passes —
// ambient-transaction atomicity (enqueue-on-commit, nothing-on-
// rollback), ascending-ID bounded claims, lease hide/expiry/re-claim,
// terminal + idempotent MarkDelivered, Requeue attempt-bumping,
// lease ownership (a stale or empty lease token marks, requeues and
// releases nothing, #5439), Requeue's next-attempt backoff (#5440),
// Release without an attempt (#5442), one immutable record per ID (an
// identical re-enqueue changes nothing, a different one returns
// [outbox.ErrRecordConflict], a delivered ID is accepted again, #5930),
// header/payload round-trips, concurrent-claim
// no-double-serve, and (when the harness supplies origin-scoped stores,
// [Harness.NewScopedStores]) origin isolation — a scoped store claims only
// its own binary's records plus unstamped legacy ones, never another
// binary's (#5734) — and (when the harness supplies a transaction on another
// database, [Harness.WithForeignTx]) transaction ownership: an enqueue joins
// only a transaction of the store's own database (#5916) — so every
// per-store adapter (SQLite/MySQL/Postgres/Mongo) proves the identical
// semantics, both against in-repo fakes and against a live database in the
// store's e2e CI job.
//
// Like view/conformancetest, this package exists to be IMPORTED
// by test code (including the e2e harness projects the generator
// scaffolds, which resolve it through their hexago replace directive);
// it is not a production dependency and is excluded from the coverage
// gate for the same reason.
package outboxtest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/outbox"
)

// Harness adapts one Store implementation to the contract suite.
type Harness struct {
	// NewStore returns an EMPTY store (no pending, leased, or parked
	// records) whose claim lease window is leaseTTL. For database-backed
	// adapters this typically means ensuring the schema and clearing the
	// outbox table before constructing the store.
	NewStore func(t *testing.T, leaseTTL time.Duration) outbox.Store

	// WithTx runs fn inside ONE business transaction against the same
	// backing database s writes to — commit on nil, roll back on error.
	// For the MemStore reference this is MemStore.WithTx; for real
	// adapters it is the matching txmanager's WithTransaction, so the
	// suite proves the enqueue genuinely joins the ambient transaction.
	WithTx func(ctx context.Context, s outbox.Store, fn func(ctx context.Context) error) error

	// NewParkingStore is optional: when non-nil it returns an EMPTY
	// store that parks records once Attempts reaches parkAfter, and the
	// suite adds the poison-record tooth. Nil skips that tooth (for
	// stores without parking support).
	NewParkingStore func(t *testing.T, leaseTTL time.Duration, parkAfter int) outbox.Store

	// NewScopedStores is optional: when non-nil it returns three stores over
	// ONE EMPTY backing (the same table or collection), each with claim lease
	// window leaseTTL and, when parkAfter > 0, that park threshold: scopedA
	// built with outbox.WithStoreOrigin(originA), scopedB with
	// outbox.WithStoreOrigin(originB), and unscoped with no origin option at
	// all. The unscoped store is also how the suite writes LEGACY rows: what
	// an unscoped store enqueues is byte-for-byte what a runtime from before
	// origin scoping wrote. The suite then adds the origin teeth: isolation
	// (A's records are invisible to B's Claim and ParkedCount), legacy rows
	// claimable by a scoped store, an unscoped store claiming every origin,
	// and a re-enqueue keeping the first origin. Nil skips them (for stores
	// without origin scoping) unless [Harness.RequireScoped] demands them.
	NewScopedStores func(t *testing.T, leaseTTL time.Duration, parkAfter int, originA, originB string) (scopedA, scopedB, unscoped outbox.Store)

	// RequireScoped makes Run FAIL when the origin teeth did not all run:
	// [Harness.NewScopedStores] is nil, or fewer of them executed than the
	// suite defines. Every live harness of an in-repo adapter sets it, so a
	// harness that forgets to inject the scoped stores (or a tooth that
	// silently skips) can never pass as proof of isolation.
	RequireScoped bool

	// WithForeignTx is optional: when non-nil it runs fn inside ONE
	// transaction on a database OTHER than the one s writes to — commit on
	// nil, roll back on error — scoped into the ctx it is given the way the
	// adapter's transaction manager scopes it, so it nests with
	// [Harness.WithTx] in either order. The suite then adds the ownership
	// teeth (#5916): under the foreign transaction alone Enqueue returns
	// [outbox.ErrForeignTx] and writes nothing; a transaction of the store's
	// own database is joined even below the foreign one, and survives the
	// foreign one's rollback when it is the inner of the two. Nil skips them
	// (for stores that do not check which database owns a transaction).
	WithForeignTx func(ctx context.Context, s outbox.Store, fn func(ctx context.Context) error) error
}

// longTTL is the lease window for teeth that must observe a still-live
// lease: long enough that a loaded CI host cannot let it expire
// mid-assertion.
const longTTL = 5 * time.Minute

// shortTTL is the lease window for teeth that wait out an expiry; the
// wait is shortTTL plus slack, so keep it small.
const shortTTL = 250 * time.Millisecond

// errRollback forces the harness WithTx to roll back.
var errRollback = errors.New("outboxtest: forced rollback")

// rec builds a Record with a microsecond-precision CreatedAt (every
// store encodes times at microsecond precision, so round-trip equality
// holds exactly).
func rec(id, subject string, payload []byte, headers map[string]string) outbox.Record {
	return outbox.Record{
		ID:        id,
		Subject:   subject,
		Payload:   payload,
		Headers:   headers,
		CreatedAt: time.Now().UTC().Truncate(time.Microsecond),
	}
}

// Run drives the full Store contract against h. Every tooth uses a
// fresh, empty store; database-backed harnesses reuse one database and
// clear the table per NewStore call — a database no OTHER concurrent
// test touches: the live e2e toothes give each t.Parallel sibling its
// own throwaway database, because a shared `outbox` table lets a
// sibling's relay lease this suite's rows and this suite's per-tooth
// clear erase the sibling's (hexago #4627).
//
// When any tooth fails, Run logs the host's /proc/loadavg once, so a
// red on a CPU-starved CI runner is distinguishable from a real store
// bug at the gate (the teeth themselves carry no wall-clock window a
// scheduling delay can break: lease-hide teeth use a 5-minute lease and
// lease-expiry teeth sleep past the TTL).
func Run(t *testing.T, h Harness) {
	ctx := context.Background()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("outboxtest: host load at failure (/proc/loadavg): %s", hostLoad())
		}
	})

	t.Run("EnqueueInTxCommitPersistsAndRoundTrips", func(t *testing.T) {
		s := h.NewStore(t, longTTL)
		want := rec("otx-0001", "book.created", []byte(`{"id":"b1"}`),
			map[string]string{"traceparent": "00-abc-def-01", "tenant": "t1"})
		if err := h.WithTx(ctx, s, func(ctx context.Context) error {
			return s.Enqueue(ctx, want)
		}); err != nil {
			t.Fatalf("WithTx(enqueue): %v", err)
		}
		got, err := s.Claim(ctx, 10)
		if err != nil {
			t.Fatalf("Claim: %v", err)
		}
		if len(got) != 1 {
			t.Fatalf("committed enqueue: Claim returned %d records, want 1", len(got))
		}
		assertRecordEqual(t, got[0], want)
	})

	t.Run("EnqueueInTxRollbackDiscards", func(t *testing.T) {
		s := h.NewStore(t, longTTL)
		err := h.WithTx(ctx, s, func(ctx context.Context) error {
			if err := s.Enqueue(ctx, rec("otx-0002", "book.created", []byte("x"), nil)); err != nil {
				return err
			}
			return errRollback
		})
		if err == nil {
			t.Fatal("WithTx should surface the rollback error")
		}
		got, err := s.Claim(ctx, 10)
		if err != nil {
			t.Fatalf("Claim: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("rolled-back enqueue left %d records, want 0 (atomicity broken)", len(got))
		}
	})

	t.Run("EnqueueOutsideTxAutoCommits", func(t *testing.T) {
		s := h.NewStore(t, longTTL)
		want := rec("otx-0003", "book.updated", []byte("payload"), nil)
		if err := s.Enqueue(ctx, want); err != nil {
			t.Fatalf("Enqueue: %v", err)
		}
		got, err := s.Claim(ctx, 10)
		if err != nil {
			t.Fatalf("Claim: %v", err)
		}
		if len(got) != 1 {
			t.Fatalf("auto-commit enqueue: Claim returned %d records, want 1", len(got))
		}
		assertRecordEqual(t, got[0], want) // nil headers + payload round-trip
	})

	t.Run("ClaimOrdersByIDBounded", func(t *testing.T) {
		s := h.NewStore(t, longTTL)
		for _, id := range []string{"otx-0103", "otx-0101", "otx-0102"} {
			if err := s.Enqueue(ctx, rec(id, "e", []byte("p"), nil)); err != nil {
				t.Fatalf("Enqueue %s: %v", id, err)
			}
		}
		got, err := s.Claim(ctx, 2)
		if err != nil {
			t.Fatalf("Claim: %v", err)
		}
		if len(got) != 2 || got[0].ID != "otx-0101" || got[1].ID != "otx-0102" {
			t.Fatalf("Claim(2) = %v, want the two lowest IDs ascending (otx-0101, otx-0102)", ids(got))
		}
		rest, err := s.Claim(ctx, 10)
		if err != nil {
			t.Fatalf("Claim rest: %v", err)
		}
		if len(rest) != 1 || rest[0].ID != "otx-0103" {
			t.Fatalf("second Claim = %v, want just otx-0103", ids(rest))
		}
	})

	t.Run("ClaimNeverExceedsLimit", func(t *testing.T) {
		// #5728: one claim statement must never lease more rows than its
		// LIMIT. Exact counts: five rows claimed 1, 2, 2 leave nothing.
		s := h.NewStore(t, longTTL)
		for i := 1; i <= 5; i++ {
			id := "otx-" + string(rune('0'+i))
			if err := s.Enqueue(ctx, rec(id, "e", []byte("p"), nil)); err != nil {
				t.Fatalf("Enqueue %s: %v", id, err)
			}
		}
		seen := map[string]bool{}
		for _, n := range []int{1, 2, 2} {
			got, err := s.Claim(ctx, n)
			if err != nil {
				t.Fatalf("Claim(%d): %v", n, err)
			}
			if len(got) != n {
				t.Fatalf("Claim(%d) returned %d records %v, want exactly %d", n, len(got), ids(got), n)
			}
			for _, r := range got {
				seen[r.ID] = true
			}
		}
		if len(seen) != 5 {
			t.Fatalf("claims covered %d distinct ids, want 5", len(seen))
		}
		rest, err := s.Claim(ctx, 2)
		if err != nil {
			t.Fatalf("fourth Claim: %v", err)
		}
		if len(rest) != 0 {
			t.Fatalf("fourth Claim returned %v, want nothing", ids(rest))
		}
	})
	t.Run("ClaimHidesWithinLease", func(t *testing.T) {
		s := h.NewStore(t, longTTL)
		if err := s.Enqueue(ctx, rec("otx-0201", "e", []byte("p"), nil)); err != nil {
			t.Fatalf("Enqueue: %v", err)
		}
		if _, err := s.Claim(ctx, 1); err != nil {
			t.Fatalf("first Claim: %v", err)
		}
		again, err := s.Claim(ctx, 1)
		if err != nil {
			t.Fatalf("second Claim: %v", err)
		}
		if len(again) != 0 {
			t.Fatalf("leased record re-served within its lease: %v", ids(again))
		}
	})

	t.Run("ClaimReclaimsAfterLeaseExpiry", func(t *testing.T) {
		s := h.NewStore(t, shortTTL)
		if err := s.Enqueue(ctx, rec("otx-0301", "e", []byte("p"), nil)); err != nil {
			t.Fatalf("Enqueue: %v", err)
		}
		first, err := s.Claim(ctx, 1)
		if err != nil || len(first) != 1 {
			t.Fatalf("first Claim = (%v, %v), want the record", ids(first), err)
		}
		// Wait for the CONDITION (the lease has expired in the store's wall
		// clock), not a fixed budget. time.Sleep counts monotonic time while
		// leased_until is wall-clock micros, and the two diverge: on the WSL2
		// CI host, hv_utils TimeSync slews the wall clock hard after a boot —
		// measured 1.18 s of wall time per 2.00 s monotonic — so a 400 ms
		// sleep saw ~240 ms of wall time, the lease had not expired, and the
		// second Claim returned nothing (main@72663a2b attempt 2). Poll,
		// bounded: the contract is "an expired lease is re-claimable",
		// eventually, not "within 150 ms of slack on a stable clock".
		time.Sleep(shortTTL)
		second := waitForReclaim(t, ctx, s, "otx-0301")
		if second[0].Attempts != first[0].Attempts {
			t.Fatalf("lease expiry must not bump Attempts (got %d, was %d)", second[0].Attempts, first[0].Attempts)
		}
	})

	t.Run("ClaimNonPositiveAndEmptyStore", func(t *testing.T) {
		s := h.NewStore(t, longTTL)
		if got, err := s.Claim(ctx, 0); err != nil || len(got) != 0 {
			t.Fatalf("Claim(0) = (%v, %v), want empty + nil error", ids(got), err)
		}
		if got, err := s.Claim(ctx, 5); err != nil || len(got) != 0 {
			t.Fatalf("Claim on empty store = (%v, %v), want empty + nil error", ids(got), err)
		}
	})

	t.Run("MarkDeliveredTerminalAndIdempotent", func(t *testing.T) {
		s := h.NewStore(t, shortTTL)
		if err := s.Enqueue(ctx, rec("otx-0401", "e", []byte("p"), nil)); err != nil {
			t.Fatalf("Enqueue: %v", err)
		}
		claimedAt := time.Now()
		got, err := s.Claim(ctx, 1)
		if err != nil || len(got) != 1 {
			t.Fatalf("Claim = (%v, %v), want the record", ids(got), err)
		}
		tok := got[0].LeaseToken
		if err := s.MarkDelivered(ctx, tok, []string{"otx-0401"}); err != nil {
			t.Fatalf("MarkDelivered: %v", err)
		}
		// Terminal even after the old lease would have expired. A delivered
		// row offers no condition to poll, so wait until the WALL clock — the
		// clock the store stamps leases in — is past the old lease; a
		// monotonic sleep can be far shorter in wall time under time-sync
		// slew (see waitForReclaim), which would make this negative
		// assertion pass vacuously.
		waitWallClockPast(t, claimedAt.Add(shortTTL+150*time.Millisecond), 10*time.Second)
		if again, err := s.Claim(ctx, 10); err != nil || len(again) != 0 {
			t.Fatalf("delivered record re-served: (%v, %v)", ids(again), err)
		}
		// Idempotent: already-delivered + unknown ids are ignored.
		if err := s.MarkDelivered(ctx, tok, []string{"otx-0401", "no-such-id"}); err != nil {
			t.Fatalf("re-MarkDelivered: %v", err)
		}
		if err := s.MarkDelivered(ctx, tok, nil); err != nil {
			t.Fatalf("MarkDelivered(nil): %v", err)
		}
	})

	t.Run("RequeueClearsLeaseAndBumpsAttempts", func(t *testing.T) {
		s := h.NewStore(t, longTTL)
		if err := s.Enqueue(ctx, rec("otx-0501", "e", []byte("p"), nil)); err != nil {
			t.Fatalf("Enqueue: %v", err)
		}
		got, err := s.Claim(ctx, 1)
		if err != nil || len(got) != 1 || got[0].Attempts != 0 {
			t.Fatalf("Claim = (%v, %v), want the record at Attempts=0", got, err)
		}
		if err := s.Requeue(ctx, got[0].LeaseToken, []string{"otx-0501"}, 0); err != nil {
			t.Fatalf("Requeue: %v", err)
		}
		again, err := s.Claim(ctx, 1)
		if err != nil {
			t.Fatalf("Claim after Requeue: %v", err)
		}
		if len(again) != 1 || again[0].ID != "otx-0501" {
			t.Fatalf("requeued record not immediately claimable: %v", ids(again))
		}
		if again[0].Attempts != 1 {
			t.Fatalf("Requeue must bump Attempts to 1, got %d", again[0].Attempts)
		}
		if err := s.Requeue(ctx, again[0].LeaseToken, nil, 0); err != nil {
			t.Fatalf("Requeue(nil): %v", err)
		}
	})

	t.Run("RequeueRetryAfterHidesUntilDue", func(t *testing.T) {
		// #5440: a requeued record's leased_until is its next-attempt
		// time, so a record that keeps failing is not re-served ahead of
		// newer ones on every drain.
		s := h.NewStore(t, longTTL)
		for _, id := range []string{"otx-0551", "otx-0552"} {
			if err := s.Enqueue(ctx, rec(id, "e", []byte("p"), nil)); err != nil {
				t.Fatalf("Enqueue %s: %v", id, err)
			}
		}
		got, err := s.Claim(ctx, 2)
		if err != nil || len(got) != 2 {
			t.Fatalf("Claim = (%v, %v), want both records", ids(got), err)
		}
		tok := got[0].LeaseToken
		if err := s.Requeue(ctx, tok, []string{"otx-0551"}, longTTL); err != nil {
			t.Fatalf("Requeue(long backoff): %v", err)
		}
		if err := s.Requeue(ctx, tok, []string{"otx-0552"}, shortTTL); err != nil {
			t.Fatalf("Requeue(short backoff): %v", err)
		}
		// otx-0551 is due only after longTTL; otx-0552 after shortTTL —
		// waitForReclaim fails if it is served anything else first.
		time.Sleep(shortTTL)
		again := waitForReclaim(t, ctx, s, "otx-0552")
		if again[0].Attempts != 1 {
			t.Fatalf("Attempts = %d, want 1 after one Requeue", again[0].Attempts)
		}
		if rest, err := s.Claim(ctx, 10); err != nil || len(rest) != 0 {
			t.Fatalf("Claim = (%v, %v), want nothing: otx-0551 is not due for %s", ids(rest), err, longTTL)
		}
	})

	t.Run("RequeueUnknownAndDeliveredIgnored", func(t *testing.T) {
		s := h.NewStore(t, longTTL)
		if err := s.Requeue(ctx, "no-such-token", []string{"no-such-id"}, 0); err != nil {
			t.Fatalf("Requeue(unknown): %v", err)
		}
		if err := s.Enqueue(ctx, rec("otx-0601", "e", []byte("p"), nil)); err != nil {
			t.Fatalf("Enqueue: %v", err)
		}
		got, err := s.Claim(ctx, 1)
		if err != nil || len(got) != 1 {
			t.Fatalf("Claim = (%v, %v), want the record", ids(got), err)
		}
		if err := s.MarkDelivered(ctx, got[0].LeaseToken, []string{"otx-0601"}); err != nil {
			t.Fatalf("MarkDelivered: %v", err)
		}
		if err := s.Requeue(ctx, got[0].LeaseToken, []string{"otx-0601"}, 0); err != nil {
			t.Fatalf("Requeue(delivered): %v", err)
		}
		if got, err := s.Claim(ctx, 10); err != nil || len(got) != 0 {
			t.Fatalf("requeue of a delivered id resurrected it: (%v, %v)", ids(got), err)
		}
	})

	// --- Lease ownership (#5439) -------------------------------------
	// MarkDelivered and Requeue act only on rows still leased under the
	// caller's token. A relay whose lease expired mid-batch, and whose
	// rows another claim has since taken, must not delete them, reset
	// the new owner's lease, or inflate Attempts.

	t.Run("ClaimStampsDistinctLeaseTokens", func(t *testing.T) {
		s := h.NewStore(t, shortTTL)
		for _, id := range []string{"otx-1001", "otx-1002"} {
			if err := s.Enqueue(ctx, rec(id, "e", []byte("p"), nil)); err != nil {
				t.Fatalf("Enqueue %s: %v", id, err)
			}
		}
		first, err := s.Claim(ctx, 2)
		if err != nil || len(first) != 2 {
			t.Fatalf("Claim = (%v, %v), want both records", ids(first), err)
		}
		if first[0].LeaseToken == "" || first[0].LeaseToken != first[1].LeaseToken {
			t.Fatalf("one claim's records carry tokens %q and %q, want one shared non-empty token",
				first[0].LeaseToken, first[1].LeaseToken)
		}
		time.Sleep(shortTTL)
		second := waitForReclaim(t, ctx, s, "otx-1001")
		if second[0].LeaseToken == "" || second[0].LeaseToken == first[0].LeaseToken {
			t.Fatalf("re-claim token %q, want a fresh non-empty token (first claim's was %q)",
				second[0].LeaseToken, first[0].LeaseToken)
		}
	})

	t.Run("MarkDeliveredWithStaleTokenIsNoOp", func(t *testing.T) {
		s := h.NewStore(t, shortTTL)
		if err := s.Enqueue(ctx, rec("otx-1101", "e", []byte("p"), nil)); err != nil {
			t.Fatalf("Enqueue: %v", err)
		}
		first, err := s.Claim(ctx, 1)
		if err != nil || len(first) != 1 {
			t.Fatalf("Claim = (%v, %v), want the record", ids(first), err)
		}
		time.Sleep(shortTTL)
		second := waitForReclaim(t, ctx, s, "otx-1101")
		// The first claimer's lease expired and the row was re-claimed:
		// its late MarkDelivered must not delete the new owner's row.
		if err := s.MarkDelivered(ctx, first[0].LeaseToken, []string{"otx-1101"}); err != nil {
			t.Fatalf("stale MarkDelivered: %v", err)
		}
		if err := s.Requeue(ctx, second[0].LeaseToken, []string{"otx-1101"}, 0); err != nil {
			t.Fatalf("owner Requeue: %v", err)
		}
		got, err := s.Claim(ctx, 1)
		if err != nil {
			t.Fatalf("Claim after owner Requeue: %v", err)
		}
		if len(got) != 1 || got[0].ID != "otx-1101" {
			t.Fatalf("Claim = %v, want otx-1101: a stale-token MarkDelivered deleted the re-claimed row", ids(got))
		}
		if got[0].Attempts != 1 {
			t.Fatalf("Attempts = %d, want 1 (the owner's one Requeue)", got[0].Attempts)
		}
	})

	t.Run("RequeueWithStaleTokenDoesNotBump", func(t *testing.T) {
		s := h.NewStore(t, shortTTL)
		if err := s.Enqueue(ctx, rec("otx-1201", "e", []byte("p"), nil)); err != nil {
			t.Fatalf("Enqueue: %v", err)
		}
		first, err := s.Claim(ctx, 1)
		if err != nil || len(first) != 1 {
			t.Fatalf("Claim = (%v, %v), want the record", ids(first), err)
		}
		time.Sleep(shortTTL)
		second := waitForReclaim(t, ctx, s, "otx-1201")
		if err := s.Requeue(ctx, first[0].LeaseToken, []string{"otx-1201"}, 0); err != nil {
			t.Fatalf("stale Requeue: %v", err)
		}
		if err := s.Requeue(ctx, second[0].LeaseToken, []string{"otx-1201"}, 0); err != nil {
			t.Fatalf("owner Requeue: %v", err)
		}
		got, err := s.Claim(ctx, 1)
		if err != nil || len(got) != 1 {
			t.Fatalf("Claim after owner Requeue = (%v, %v), want the record", ids(got), err)
		}
		if got[0].Attempts != 1 {
			t.Fatalf("Attempts = %d, want exactly 1: a stale-token Requeue bumped the new owner's row", got[0].Attempts)
		}
	})

	t.Run("RequeueWithStaleTokenLeavesOwnerLease", func(t *testing.T) {
		s := h.NewStore(t, shortTTL)
		if err := s.Enqueue(ctx, rec("otx-1301", "e", []byte("p"), nil)); err != nil {
			t.Fatalf("Enqueue: %v", err)
		}
		first, err := s.Claim(ctx, 1)
		if err != nil || len(first) != 1 {
			t.Fatalf("Claim = (%v, %v), want the record", ids(first), err)
		}
		time.Sleep(shortTTL)
		second := waitForReclaim(t, ctx, s, "otx-1301")
		markedAt := time.Now()
		if err := s.Requeue(ctx, first[0].LeaseToken, []string{"otx-1301"}, 0); err != nil {
			t.Fatalf("stale Requeue: %v", err)
		}
		// The owner's token must still hold the row: had the stale
		// Requeue cleared it, this MarkDelivered would match nothing and
		// the row would come back once the lease lapses.
		if err := s.MarkDelivered(ctx, second[0].LeaseToken, []string{"otx-1301"}); err != nil {
			t.Fatalf("owner MarkDelivered: %v", err)
		}
		waitWallClockPast(t, markedAt.Add(shortTTL+150*time.Millisecond), 10*time.Second)
		if got, err := s.Claim(ctx, 10); err != nil || len(got) != 0 {
			t.Fatalf("Claim = (%v, %v), want nothing: a stale-token Requeue took the row from its owner", ids(got), err)
		}
	})

	t.Run("ReleaseReturnsTheRecordWithoutAnAttempt", func(t *testing.T) {
		// #5442: the relay releases the records of a batch it did not try
		// to publish; they must not accrue an attempt (or a backoff) for
		// another record's failure.
		s := h.NewStore(t, longTTL)
		if err := s.Enqueue(ctx, rec("otx-1601", "e", []byte("p"), nil)); err != nil {
			t.Fatalf("Enqueue: %v", err)
		}
		got, err := s.Claim(ctx, 1)
		if err != nil || len(got) != 1 {
			t.Fatalf("Claim = (%v, %v), want the record", ids(got), err)
		}
		if err := s.Release(ctx, got[0].LeaseToken, []string{"otx-1601", "no-such-id"}); err != nil {
			t.Fatalf("Release: %v", err)
		}
		again, err := s.Claim(ctx, 1)
		if err != nil || len(again) != 1 || again[0].ID != "otx-1601" {
			t.Fatalf("Claim after Release = (%v, %v), want the record at once despite the long lease", ids(again), err)
		}
		if again[0].Attempts != 0 {
			t.Fatalf("Attempts = %d after Release, want 0", again[0].Attempts)
		}
		if err := s.Release(ctx, again[0].LeaseToken, nil); err != nil {
			t.Fatalf("Release(nil): %v", err)
		}
	})

	t.Run("ReleaseWithStaleTokenLeavesOwnerLease", func(t *testing.T) {
		s := h.NewStore(t, shortTTL)
		if err := s.Enqueue(ctx, rec("otx-1701", "e", []byte("p"), nil)); err != nil {
			t.Fatalf("Enqueue: %v", err)
		}
		first, err := s.Claim(ctx, 1)
		if err != nil || len(first) != 1 {
			t.Fatalf("Claim = (%v, %v), want the record", ids(first), err)
		}
		time.Sleep(shortTTL)
		second := waitForReclaim(t, ctx, s, "otx-1701")
		markedAt := time.Now()
		if err := s.Release(ctx, first[0].LeaseToken, []string{"otx-1701"}); err != nil {
			t.Fatalf("stale Release: %v", err)
		}
		if err := s.MarkDelivered(ctx, second[0].LeaseToken, []string{"otx-1701"}); err != nil {
			t.Fatalf("owner MarkDelivered: %v", err)
		}
		waitWallClockPast(t, markedAt.Add(shortTTL+150*time.Millisecond), 10*time.Second)
		if got, err := s.Claim(ctx, 10); err != nil || len(got) != 0 {
			t.Fatalf("Claim = (%v, %v), want nothing: a stale-token Release took the row from its owner", ids(got), err)
		}
	})

	t.Run("EmptyLeaseTokenIsNoOp", func(t *testing.T) {
		s := h.NewStore(t, longTTL)
		if err := s.Enqueue(ctx, rec("otx-1401", "e", []byte("p"), nil)); err != nil {
			t.Fatalf("Enqueue: %v", err)
		}
		// An unclaimed row carries the empty "never claimed" token; an
		// empty token must not match it.
		if err := s.Requeue(ctx, "", []string{"otx-1401"}, 0); err != nil {
			t.Fatalf("Requeue(empty token): %v", err)
		}
		if err := s.MarkDelivered(ctx, "", []string{"otx-1401"}); err != nil {
			t.Fatalf("MarkDelivered(empty token): %v", err)
		}
		got, err := s.Claim(ctx, 1)
		if err != nil || len(got) != 1 {
			t.Fatalf("Claim = (%v, %v), want the record (an empty-token MarkDelivered deleted it)", ids(got), err)
		}
		if got[0].Attempts != 0 {
			t.Fatalf("Attempts = %d, want 0 (an empty-token Requeue bumped it)", got[0].Attempts)
		}
		// Leased now (long lease): an empty-token Release must not free it.
		if err := s.Release(ctx, "", []string{"otx-1401"}); err != nil {
			t.Fatalf("Release(empty token): %v", err)
		}
		if again, err := s.Claim(ctx, 1); err != nil || len(again) != 0 {
			t.Fatalf("Claim = (%v, %v), want nothing: an empty-token Release freed a leased row", ids(again), err)
		}
	})

	runImmutableRecordTeeth(t, h)

	t.Run("ConcurrentClaimNoDoubleServe", func(t *testing.T) {
		s := h.NewStore(t, longTTL)
		const total, claimers, batch = 20, 4, 5
		for i := range total {
			id := "otx-08" + string(rune('0'+i/10)) + string(rune('0'+i%10))
			if err := s.Enqueue(ctx, rec(id, "e", []byte("p"), nil)); err != nil {
				t.Fatalf("Enqueue %s: %v", id, err)
			}
		}
		var (
			mu     sync.Mutex
			seen   = make(map[string]int, total)
			wg     sync.WaitGroup
			errs   = make([]error, claimers)
			counts = make([]int, claimers)
		)
		for i := range claimers {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				got, err := s.Claim(ctx, batch)
				if err != nil {
					errs[i] = err
					return
				}
				counts[i] = len(got)
				mu.Lock()
				for _, r := range got {
					seen[r.ID]++
				}
				mu.Unlock()
			}(i)
		}
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("claimer %d: %v", i, err)
			}
		}
		for id, n := range seen {
			if n > 1 {
				t.Fatalf("record %s served to %d concurrent claimers (double-publish)", id, n)
			}
		}
		// Drain the remainder single-threaded: every record must be served
		// exactly once overall.
		rest, err := s.Claim(ctx, total)
		if err != nil {
			t.Fatalf("drain Claim: %v", err)
		}
		for _, r := range rest {
			if seen[r.ID] > 0 {
				t.Fatalf("record %s served again after a concurrent claim leased it", r.ID)
			}
			seen[r.ID]++
		}
		if len(seen) != total {
			t.Fatalf("served %d distinct records, want all %d", len(seen), total)
		}
	})

	runForeignTxTeeth(t, h)
	runOriginTeeth(t, h)

	if h.NewParkingStore != nil {
		t.Run("ParkAfterStopsServingPoisonRecord", func(t *testing.T) {
			const parkAfter = 2
			s := h.NewParkingStore(t, longTTL, parkAfter)
			if err := s.Enqueue(ctx, rec("otx-0901", "e", []byte("p"), nil)); err != nil {
				t.Fatalf("Enqueue: %v", err)
			}
			for i := range parkAfter {
				got, err := s.Claim(ctx, 1)
				if err != nil || len(got) != 1 {
					t.Fatalf("attempt %d Claim = (%v, %v), want the record", i, ids(got), err)
				}
				if err := s.Requeue(ctx, got[0].LeaseToken, []string{"otx-0901"}, 0); err != nil {
					t.Fatalf("attempt %d Requeue: %v", i, err)
				}
			}
			got, err := s.Claim(ctx, 1)
			if err != nil {
				t.Fatalf("post-park Claim: %v", err)
			}
			if len(got) != 0 {
				t.Fatalf("poison record still served after %d attempts (parking broken): %v", parkAfter, ids(got))
			}
		})

		t.Run("UnparkReturnsParkedRecordsToService", func(t *testing.T) {
			const parkAfter = 2
			s := h.NewParkingStore(t, longTTL, parkAfter)
			u, ok := s.(outbox.Unparker)
			if !ok {
				t.Skip("store does not implement the optional outbox.Unparker")
			}
			for _, id := range []string{"otx-1001", "otx-1002", "otx-1003"} {
				if err := s.Enqueue(ctx, rec(id, "e", []byte("p"), nil)); err != nil {
					t.Fatalf("Enqueue %s: %v", id, err)
				}
			}
			// Park 1001 and 1002 (two failed attempts each); 1003 stays live.
			for i := range parkAfter {
				got, err := s.Claim(ctx, 2)
				if err != nil || len(got) != 2 {
					t.Fatalf("attempt %d Claim = (%v, %v), want the two poison records", i, ids(got), err)
				}
				if err := s.Requeue(ctx, got[0].LeaseToken, ids(got), 0); err != nil {
					t.Fatalf("attempt %d Requeue: %v", i, err)
				}
			}
			// ParkedCount is optional on a MongoStore (its ops value may not
			// implement MongoCollectionCounter): when the store cannot
			// count, the count assertions are skipped — never failed — and
			// Unpark is still proven through Claim.
			counted := true
			wantParked := func(stage string, want int) {
				t.Helper()
				if !counted {
					return
				}
				n, err := u.ParkedCount(ctx)
				if errors.Is(err, outbox.ErrParkedCountUnsupported) {
					counted = false
					return
				}
				if err != nil || n != want {
					t.Fatalf("%s: ParkedCount = (%d, %v), want %d", stage, n, err, want)
				}
			}
			wantParked("after parking", 2)

			// Unknown ids, a live (non-parked) id and an empty list change nothing.
			if err := u.Unpark(ctx, nil); err != nil {
				t.Fatalf("Unpark(nil): %v", err)
			}
			if err := u.Unpark(ctx, []string{"otx-nope"}); err != nil {
				t.Fatalf("Unpark(unknown): %v", err)
			}
			live, err := s.Claim(ctx, 5) // leases 1003 under a live lease
			if err != nil || len(live) != 1 || live[0].ID != "otx-1003" {
				t.Fatalf("Claim of the live record = (%v, %v), want [otx-1003]", ids(live), err)
			}
			if err := u.Unpark(ctx, []string{"otx-1003"}); err != nil {
				t.Fatalf("Unpark(live id): %v", err)
			}
			if again, err := s.Claim(ctx, 5); err != nil || len(again) != 0 {
				t.Fatalf("Unpark of a live record re-served it: (%v, %v) — it must only touch parked rows", ids(again), err)
			}
			wantParked("after no-op Unparks", 2)

			// Unpark one: it is claimable again with its attempts reset.
			if err := u.Unpark(ctx, []string{"otx-1001"}); err != nil {
				t.Fatalf("Unpark: %v", err)
			}
			wantParked("after Unpark", 1)
			got, err := s.Claim(ctx, 5)
			if err != nil || len(got) != 1 || got[0].ID != "otx-1001" {
				t.Fatalf("Claim after Unpark = (%v, %v), want only [otx-1001]", ids(got), err)
			}
			if got[0].Attempts != 0 {
				t.Fatalf("unparked record Attempts = %d, want 0 (reset)", got[0].Attempts)
			}
			if !counted {
				t.Skip("store cannot count parked rows (outbox.ErrParkedCountUnsupported): Unpark verified through Claim only")
			}
		})
	}
}

// runImmutableRecordTeeth runs the one-ID-one-message teeth (#5930): while a
// record is pending, its ID accepts only the same subject, payload and
// headers again.
func runImmutableRecordTeeth(t *testing.T, h Harness) {
	t.Helper()
	ctx := context.Background()
	base := func(id string) outbox.Record {
		return rec(id, "e", []byte("v1"), map[string]string{"k": "v1"})
	}
	changed := func(r outbox.Record) outbox.Record {
		r.Payload = []byte("v2")
		return r
	}
	mustEnqueue := func(t *testing.T, ctx context.Context, s outbox.Store, r outbox.Record) {
		t.Helper()
		if err := s.Enqueue(ctx, r); err != nil {
			t.Fatalf("Enqueue %s: %v", r.ID, err)
		}
	}
	claimOne := func(t *testing.T, s outbox.Store) outbox.Record {
		t.Helper()
		got, err := s.Claim(ctx, 10)
		if err != nil || len(got) != 1 {
			t.Fatalf("Claim = (%v, %v), want exactly one record", ids(got), err)
		}
		return got[0]
	}

	t.Run("ConflictingReEnqueueKeepsClaimedRecord", func(t *testing.T) {
		// Claim, re-enqueue, acknowledge: a store that replaced the record
		// here would delete the second message unsent.
		s := h.NewStore(t, longTTL)
		first := base("otx-1501")
		mustEnqueue(t, ctx, s, first)
		claimed := claimOne(t, s)
		if err := s.Enqueue(ctx, changed(first)); !errors.Is(err, outbox.ErrRecordConflict) {
			t.Fatalf("re-Enqueue with a new payload = %v, want outbox.ErrRecordConflict", err)
		}
		// The refused write left the claimer's lease in force.
		if err := s.Requeue(ctx, claimed.LeaseToken, []string{first.ID}, 0); err != nil {
			t.Fatalf("Requeue: %v", err)
		}
		got := claimOne(t, s)
		assertRecordEqual(t, got, first)
		if err := s.MarkDelivered(ctx, got.LeaseToken, []string{first.ID}); err != nil {
			t.Fatalf("MarkDelivered: %v", err)
		}
		wantClaimed(t, ctx, s)
	})

	t.Run("ReEnqueueConflictsOnEachField", func(t *testing.T) {
		for name, change := range map[string]func(*outbox.Record){
			"subject":         func(r *outbox.Record) { r.Subject = "e2" },
			"payload":         func(r *outbox.Record) { r.Payload = []byte("v2") },
			"header value":    func(r *outbox.Record) { r.Headers = map[string]string{"k": "v2"} },
			"header added":    func(r *outbox.Record) { r.Headers = map[string]string{"k": "v1", "l": "v1"} },
			"headers dropped": func(r *outbox.Record) { r.Headers = nil },
		} {
			t.Run(name, func(t *testing.T) {
				s := h.NewStore(t, longTTL)
				first := base("otx-1511")
				mustEnqueue(t, ctx, s, first)
				second := first
				change(&second)
				if err := s.Enqueue(ctx, second); !errors.Is(err, outbox.ErrRecordConflict) {
					t.Fatalf("re-Enqueue = %v, want outbox.ErrRecordConflict", err)
				}
				assertRecordEqual(t, claimOne(t, s), first)
			})
		}
	})

	t.Run("IdenticalReEnqueueKeepsFirstRecordAndLease", func(t *testing.T) {
		s := h.NewStore(t, longTTL)
		first := base("otx-1521")
		mustEnqueue(t, ctx, s, first)
		claimed := claimOne(t, s)
		retry := first
		retry.CreatedAt = first.CreatedAt.Add(time.Hour)
		retry.Attempts = 7
		mustEnqueue(t, ctx, s, retry)
		wantClaimed(t, ctx, s) // still leased
		if err := s.Requeue(ctx, claimed.LeaseToken, []string{first.ID}, 0); err != nil {
			t.Fatalf("Requeue: %v", err)
		}
		got := claimOne(t, s)
		assertRecordEqual(t, got, first) // the first CreatedAt
		if got.Attempts != 1 {
			t.Fatalf("Attempts = %d, want 1: a retry must not overwrite the count", got.Attempts)
		}
	})

	t.Run("IdenticalReEnqueueTreatsNilAndEmptyAlike", func(t *testing.T) {
		s := h.NewStore(t, longTTL)
		first := rec("otx-1531", "e", nil, nil)
		mustEnqueue(t, ctx, s, first)
		retry := first
		retry.Payload, retry.Headers = []byte{}, map[string]string{}
		mustEnqueue(t, ctx, s, retry)
		claimOne(t, s)
	})

	t.Run("ConflictInTxRollsTheTransactionBack", func(t *testing.T) {
		s := h.NewStore(t, longTTL)
		first := base("otx-1541")
		mustEnqueue(t, ctx, s, first)
		err := h.WithTx(ctx, s, func(ctx context.Context) error {
			if err := s.Enqueue(ctx, base("otx-1542")); err != nil {
				return err
			}
			return s.Enqueue(ctx, changed(first))
		})
		if !errors.Is(err, outbox.ErrRecordConflict) {
			t.Fatalf("WithTx = %v, want outbox.ErrRecordConflict", err)
		}
		assertRecordEqual(t, claimOne(t, s), first)
	})

	t.Run("ReEnqueueWithinOneTx", func(t *testing.T) {
		s := h.NewStore(t, longTTL)
		doomed := base("otx-1551")
		err := h.WithTx(ctx, s, func(ctx context.Context) error {
			if err := s.Enqueue(ctx, doomed); err != nil {
				return err
			}
			return s.Enqueue(ctx, changed(doomed))
		})
		if !errors.Is(err, outbox.ErrRecordConflict) {
			t.Fatalf("WithTx(two contents) = %v, want outbox.ErrRecordConflict", err)
		}
		wantClaimed(t, ctx, s)
		kept := base("otx-1552")
		if err := h.WithTx(ctx, s, func(ctx context.Context) error {
			if err := s.Enqueue(ctx, kept); err != nil {
				return err
			}
			return s.Enqueue(ctx, kept)
		}); err != nil {
			t.Fatalf("WithTx(identical twice): %v", err)
		}
		assertRecordEqual(t, claimOne(t, s), kept)
	})

	t.Run("EnqueueAfterDeliveryIsClaimable", func(t *testing.T) {
		s := h.NewStore(t, longTTL)
		first := base("otx-1561")
		mustEnqueue(t, ctx, s, first)
		claimed := claimOne(t, s)
		if err := s.MarkDelivered(ctx, claimed.LeaseToken, []string{first.ID}); err != nil {
			t.Fatalf("MarkDelivered: %v", err)
		}
		second := changed(first)
		mustEnqueue(t, ctx, s, second)
		got := claimOne(t, s)
		assertRecordEqual(t, got, second)
		if got.Attempts != 0 {
			t.Fatalf("Attempts = %d, want 0 on a new record", got.Attempts)
		}
	})
}

// runForeignTxTeeth runs the transaction-ownership teeth (#5916) when
// [Harness.WithForeignTx] is set.
func runForeignTxTeeth(t *testing.T, h Harness) {
	t.Helper()
	if h.WithForeignTx == nil {
		return
	}
	ctx := context.Background()

	t.Run("ForeignTxOnlyEnqueueIsRefused", func(t *testing.T) {
		s := h.NewStore(t, longTTL)
		var enqueueErr error
		// The foreign transaction COMMITS, so only the refusal can keep the
		// record out.
		if err := h.WithForeignTx(ctx, s, func(ctx context.Context) error {
			enqueueErr = s.Enqueue(ctx, rec("otxf-0001", "e", []byte("p"), nil))
			return nil
		}); err != nil {
			t.Fatalf("WithForeignTx: %v", err)
		}
		if !errors.Is(enqueueErr, outbox.ErrForeignTx) {
			t.Fatalf("Enqueue under another database's tx = %v, want outbox.ErrForeignTx", enqueueErr)
		}
		wantClaimed(t, ctx, s)
	})

	t.Run("OwnTxBelowForeignTxIsJoined", func(t *testing.T) {
		s := h.NewStore(t, longTTL)
		// own(foreign(enqueue)): the record follows the OWN tx's outcome.
		run := func(id string, outcome error) error {
			return h.WithTx(ctx, s, func(ctx context.Context) error {
				if err := h.WithForeignTx(ctx, s, func(ctx context.Context) error {
					return s.Enqueue(ctx, rec(id, "e", []byte("p"), nil))
				}); err != nil {
					return err
				}
				return outcome
			})
		}
		if err := run("otxf-0002", errRollback); !errors.Is(err, errRollback) {
			t.Fatalf("rolled-back own tx = %v, want the forced rollback", err)
		}
		if err := run("otxf-0003", nil); err != nil {
			t.Fatalf("committed own tx: %v", err)
		}
		wantClaimed(t, ctx, s, "otxf-0003")
	})

	t.Run("ForeignRollbackKeepsOwnTxRecord", func(t *testing.T) {
		s := h.NewStore(t, longTTL)
		// foreign(own(enqueue)): the own tx commits on its own.
		err := h.WithForeignTx(ctx, s, func(ctx context.Context) error {
			if err := h.WithTx(ctx, s, func(ctx context.Context) error {
				return s.Enqueue(ctx, rec("otxf-0004", "e", []byte("p"), nil))
			}); err != nil {
				return err
			}
			return errRollback
		})
		if !errors.Is(err, errRollback) {
			t.Fatalf("rolled-back foreign tx = %v, want the forced rollback", err)
		}
		wantClaimed(t, ctx, s, "otxf-0004")
	})

	t.Run("ReenteredOwnTxFollowsTheOuterOwnTx", func(t *testing.T) {
		s := h.NewStore(t, longTTL)
		// own(foreign(own(enqueue))): the inner own call participates in the
		// outer own tx, so the record follows the outer outcome.
		run := func(id string, outcome error) error {
			return h.WithTx(ctx, s, func(ctx context.Context) error {
				if err := h.WithForeignTx(ctx, s, func(ctx context.Context) error {
					return h.WithTx(ctx, s, func(ctx context.Context) error {
						return s.Enqueue(ctx, rec(id, "e", []byte("p"), nil))
					})
				}); err != nil {
					return err
				}
				return outcome
			})
		}
		if err := run("otxf-0005", errRollback); !errors.Is(err, errRollback) {
			t.Fatalf("rolled-back outer own tx = %v, want the forced rollback", err)
		}
		if err := run("otxf-0006", nil); err != nil {
			t.Fatalf("committed outer own tx: %v", err)
		}
		wantClaimed(t, ctx, s, "otxf-0006")
	})
}

// wantClaimed claims up to ten records and fails unless their IDs are
// exactly want.
func wantClaimed(t *testing.T, ctx context.Context, s outbox.Store, want ...string) {
	t.Helper()
	got, err := s.Claim(ctx, 10)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if !slices.Equal(ids(got), want) {
		t.Fatalf("Claim = %v, want %v", ids(got), want)
	}
}

// originTeethCore is how many origin teeth every scoped harness must run
// (the parked-count tooth is optional like the parking teeth: a Mongo ops
// value need not implement the counter).
const originTeethCore = 6

// originRequirementError reports why h fails [Harness.RequireScoped] after
// ran of the core origin teeth executed, or "" when it is satisfied (or not
// required). Kept apart from Run so it can be tested without failing a test.
func originRequirementError(h Harness, ran int) string {
	if !h.RequireScoped {
		return ""
	}
	if h.NewScopedStores == nil {
		return "outboxtest: Harness.RequireScoped is set but NewScopedStores is nil: the origin-isolation teeth cannot run, so this harness proves nothing about #5734"
	}
	if ran != originTeethCore {
		return fmt.Sprintf("outboxtest: %d of %d origin teeth ran: the isolation proof is incomplete", ran, originTeethCore)
	}
	return ""
}

// runOriginTeeth runs the origin-scoping teeth, and enforces
// [Harness.RequireScoped]. The teeth are NOT t.Parallel: a counter proves
// they all executed.
func runOriginTeeth(t *testing.T, h Harness) {
	t.Helper()
	if h.NewScopedStores == nil {
		if msg := originRequirementError(h, 0); msg != "" {
			t.Fatal(msg)
		}
		return
	}
	ctx := context.Background()
	const originA, originB = "ctx-a", "ctx-b"
	ran := 0

	t.Run("OriginScopedClaimIsolation", func(t *testing.T) {
		ran++
		a, b, _ := h.NewScopedStores(t, longTTL, 0, originA, originB)
		// rec.Origin is output only: a caller cannot write a record on
		// another binary's behalf, so "ctx-evil" must not survive Enqueue.
		forged := rec("oiso-0001", "e", []byte("a"), nil)
		forged.Origin = "ctx-evil"
		if err := a.Enqueue(ctx, forged); err != nil {
			t.Fatalf("A Enqueue: %v", err)
		}
		if err := b.Enqueue(ctx, rec("oiso-0002", "e", []byte("b"), nil)); err != nil {
			t.Fatalf("B Enqueue: %v", err)
		}
		// B claims first: it must take only its own record and leave A's.
		gotB, err := b.Claim(ctx, 10)
		if err != nil {
			t.Fatalf("B Claim: %v", err)
		}
		if len(gotB) != 1 || gotB[0].ID != "oiso-0002" || gotB[0].Origin != originB {
			t.Fatalf("B Claim = %v (origin %q), want only oiso-0002 stamped %q: another binary's record was claimed", ids(gotB), originOf(gotB), originB)
		}
		// Another binary's claim must not be able to deliver or free A's rows.
		// This runs BEFORE A's Claim, so a store that honoured B's token (or no
		// token) over A's still-unclaimed id would delete it (A then claims
		// nothing) or bump its Attempts (asserted below), and the step fails.
		if err := b.MarkDelivered(ctx, gotB[0].LeaseToken, []string{"oiso-0001"}); err != nil {
			t.Fatalf("B MarkDelivered(A's id): %v", err)
		}
		if err := b.Requeue(ctx, gotB[0].LeaseToken, []string{"oiso-0001"}, 0); err != nil {
			t.Fatalf("B Requeue(A's id): %v", err)
		}
		gotA, err := a.Claim(ctx, 10)
		if err != nil {
			t.Fatalf("A Claim: %v", err)
		}
		if len(gotA) != 1 || gotA[0].ID != "oiso-0001" || gotA[0].Origin != originA {
			t.Fatalf("A Claim = %v (origin %q), want only oiso-0001 stamped %q (B's claim took it, B's MarkDelivered deleted it, or Enqueue honoured the forged rec.Origin)", ids(gotA), originOf(gotA), originA)
		}
		if gotA[0].Attempts != 0 {
			t.Fatalf("A's oiso-0001 has Attempts = %d, want 0: another binary's Requeue bumped it", gotA[0].Attempts)
		}
		if err := a.MarkDelivered(ctx, gotA[0].LeaseToken, []string{"oiso-0001"}); err != nil {
			t.Fatalf("A MarkDelivered: %v", err)
		}
	})

	t.Run("OriginScopedClaimServesLegacyRows", func(t *testing.T) {
		ran++
		a, b, unscoped := h.NewScopedStores(t, longTTL, 0, originA, originB)
		// An unscoped store writes exactly what a pre-origin runtime wrote.
		if err := unscoped.Enqueue(ctx, rec("oleg-0001", "e", []byte("legacy"), nil)); err != nil {
			t.Fatalf("legacy Enqueue: %v", err)
		}
		got, err := a.Claim(ctx, 10)
		if err != nil {
			t.Fatalf("A Claim: %v", err)
		}
		if len(got) != 1 || got[0].ID != "oleg-0001" || got[0].Origin != "" {
			t.Fatalf("scoped Claim = %v (origin %q), want the unstamped legacy record oleg-0001 with an empty Origin: pending rows at upgrade would be stranded", ids(got), originOf(got))
		}
		if err := a.MarkDelivered(ctx, got[0].LeaseToken, []string{"oleg-0001"}); err != nil {
			t.Fatalf("MarkDelivered: %v", err)
		}
		if again, err := b.Claim(ctx, 10); err != nil || len(again) != 0 {
			t.Fatalf("other scoped store re-served the delivered legacy record: (%v, %v)", ids(again), err)
		}
	})

	t.Run("OriginUnscopedClaimsEveryOrigin", func(t *testing.T) {
		ran++
		a, b, unscoped := h.NewScopedStores(t, longTTL, 0, originA, originB)
		if err := a.Enqueue(ctx, rec("oall-0001", "e", []byte("a"), nil)); err != nil {
			t.Fatalf("A Enqueue: %v", err)
		}
		if err := b.Enqueue(ctx, rec("oall-0002", "e", []byte("b"), nil)); err != nil {
			t.Fatalf("B Enqueue: %v", err)
		}
		if err := unscoped.Enqueue(ctx, rec("oall-0003", "e", []byte("u"), nil)); err != nil {
			t.Fatalf("unscoped Enqueue: %v", err)
		}
		got, err := unscoped.Claim(ctx, 10)
		if err != nil {
			t.Fatalf("unscoped Claim: %v", err)
		}
		if len(got) != 3 || got[0].ID != "oall-0001" || got[1].ID != "oall-0002" || got[2].ID != "oall-0003" {
			t.Fatalf("unscoped Claim = %v, want all three origins' records (today's claim-everything behaviour is the documented back-compat semantic)", ids(got))
		}
	})

	t.Run("OriginReEnqueueKeepsFirstOrigin", func(t *testing.T) {
		ran++
		a, b, unscoped := h.NewScopedStores(t, longTTL, 0, originA, originB)
		first := rec("oren-0001", "e", []byte("first"), nil)
		if err := a.Enqueue(ctx, first); err != nil {
			t.Fatalf("A Enqueue: %v", err)
		}
		// An unscoped retry and another scoped store's retry of the same
		// record are accepted but must not move it to another origin: origin
		// is the writer identity, set once at insert. Different content is
		// refused whichever store sends it (#5930).
		if err := unscoped.Enqueue(ctx, first); err != nil {
			t.Fatalf("unscoped re-Enqueue: %v", err)
		}
		if err := b.Enqueue(ctx, first); err != nil {
			t.Fatalf("B re-Enqueue: %v", err)
		}
		if err := b.Enqueue(ctx, rec("oren-0001", "e", []byte("other"), nil)); !errors.Is(err, outbox.ErrRecordConflict) {
			t.Fatalf("B re-Enqueue with other content = %v, want outbox.ErrRecordConflict", err)
		}
		if got, err := b.Claim(ctx, 10); err != nil || len(got) != 0 {
			t.Fatalf("B Claim = (%v, %v), want nothing: a re-enqueue moved A's record to B's origin", ids(got), err)
		}
		got, err := a.Claim(ctx, 10)
		if err != nil {
			t.Fatalf("A Claim: %v", err)
		}
		if len(got) != 1 || got[0].ID != "oren-0001" || got[0].Origin != originA {
			t.Fatalf("A Claim = %v (origin %q), want oren-0001 still stamped %q", ids(got), originOf(got), originA)
		}
		assertRecordEqual(t, withoutOrigin(got[0]), first) // the first write's fields stand
	})

	t.Run("OriginScopedEnqueueInTxStampsOrigin", func(t *testing.T) {
		// The ambient-transaction enqueue path of a SCOPED store must stamp the
		// store's origin like the autocommit path does: committed through
		// Harness.WithTx, the record belongs to A (B claims nothing) and A's
		// claim reports Origin == originA; a rolled-back one leaves nothing.
		ran++
		a, b, _ := h.NewScopedStores(t, longTTL, 0, originA, originB)
		if err := h.WithTx(ctx, a, func(ctx context.Context) error {
			return a.Enqueue(ctx, rec("otxo-0001", "e", []byte("tx"), nil))
		}); err != nil {
			t.Fatalf("WithTx(scoped A enqueue): %v", err)
		}
		_ = h.WithTx(ctx, a, func(ctx context.Context) error {
			if err := a.Enqueue(ctx, rec("otxo-0002", "e", []byte("rolled-back"), nil)); err != nil {
				t.Errorf("scoped A Enqueue in the rolled-back tx: %v", err)
			}
			return errRollback
		})
		if got, err := b.Claim(ctx, 10); err != nil || len(got) != 0 {
			t.Fatalf("B Claim = (%v, %v), want nothing: A's transactional enqueue was not stamped with A's origin (or a rolled-back one survived)", ids(got), err)
		}
		got, err := a.Claim(ctx, 10)
		if err != nil {
			t.Fatalf("A Claim: %v", err)
		}
		if len(got) != 1 || got[0].ID != "otxo-0001" || got[0].Origin != originA {
			t.Fatalf("A Claim = %v (origin %q), want only otxo-0001 stamped %q", ids(got), originOf(got), originA)
		}
	})

	t.Run("OriginScopedClaimNeverExceedsLimit", func(t *testing.T) {
		// #5728 on the origin-scoped claim statement: it must lease exactly
		// its LIMIT of the rows it may serve (own plus legacy), never more
		// and never another binary's. Three own rows, two legacy rows and
		// two of B's: claims of 1, 2, 2 take exactly the five servable rows.
		ran++
		a, b, unscoped := h.NewScopedStores(t, longTTL, 0, originA, originB)
		servable := map[string]bool{}
		for _, id := range []string{"olim-a1", "olim-a2", "olim-a3"} {
			if err := a.Enqueue(ctx, rec(id, "e", []byte("p"), nil)); err != nil {
				t.Fatalf("A Enqueue %s: %v", id, err)
			}
			servable[id] = true
		}
		for _, id := range []string{"olim-l1", "olim-l2"} {
			if err := unscoped.Enqueue(ctx, rec(id, "e", []byte("p"), nil)); err != nil {
				t.Fatalf("legacy Enqueue %s: %v", id, err)
			}
			servable[id] = true
		}
		for _, id := range []string{"olim-b1", "olim-b2"} {
			if err := b.Enqueue(ctx, rec(id, "e", []byte("p"), nil)); err != nil {
				t.Fatalf("B Enqueue %s: %v", id, err)
			}
		}
		seen := map[string]bool{}
		for _, n := range []int{1, 2, 2} {
			got, err := a.Claim(ctx, n)
			if err != nil {
				t.Fatalf("scoped Claim(%d): %v", n, err)
			}
			if len(got) != n {
				t.Fatalf("scoped Claim(%d) returned %d records %v, want exactly %d", n, len(got), ids(got), n)
			}
			for _, r := range got {
				if !servable[r.ID] {
					t.Fatalf("scoped Claim returned %s, which is another binary's record", r.ID)
				}
				seen[r.ID] = true
			}
		}
		if len(seen) != len(servable) {
			t.Fatalf("scoped claims covered %d distinct ids %v, want %d", len(seen), seen, len(servable))
		}
		rest, err := a.Claim(ctx, 2)
		if err != nil {
			t.Fatalf("fourth scoped Claim: %v", err)
		}
		if len(rest) != 0 {
			t.Fatalf("fourth scoped Claim returned %v, want nothing", ids(rest))
		}
	})

	if msg := originRequirementError(h, ran); msg != "" {
		t.Fatal(msg)
	}

	t.Run("OriginScopedParkedCount", func(t *testing.T) {
		const parkAfter = 2
		a, b, unscoped := h.NewScopedStores(t, longTTL, parkAfter, originA, originB)
		ua, ok := a.(outbox.Unparker)
		ub, okb := b.(outbox.Unparker)
		uu, oku := unscoped.(outbox.Unparker)
		if !ok || !okb || !oku {
			t.Skip("store does not implement the optional outbox.Unparker")
		}
		park := func(s outbox.Store, id string) {
			t.Helper()
			if err := s.Enqueue(ctx, rec(id, "e", []byte("p"), nil)); err != nil {
				t.Fatalf("Enqueue %s: %v", id, err)
			}
			for i := range parkAfter {
				got, err := s.Claim(ctx, 1)
				if err != nil || len(got) != 1 || got[0].ID != id {
					t.Fatalf("attempt %d Claim = (%v, %v), want [%s]", i, ids(got), err, id)
				}
				if err := s.Requeue(ctx, got[0].LeaseToken, []string{id}, 0); err != nil {
					t.Fatalf("attempt %d Requeue: %v", i, err)
				}
			}
		}
		park(a, "opark-0001")
		park(b, "opark-0002")
		na, err := ua.ParkedCount(ctx)
		if errors.Is(err, outbox.ErrParkedCountUnsupported) {
			t.Skip("store cannot count parked rows (outbox.ErrParkedCountUnsupported)")
		}
		nb, errb := ub.ParkedCount(ctx)
		nu, erru := uu.ParkedCount(ctx)
		if err != nil || errb != nil || erru != nil {
			t.Fatalf("ParkedCount errors: A=%v B=%v unscoped=%v", err, errb, erru)
		}
		if na != 1 || nb != 1 || nu != 2 {
			t.Fatalf("ParkedCount A=%d B=%d unscoped=%d, want 1, 1 and 2: a scoped gauge must count only the rows its binary would serve", na, nb, nu)
		}
	})
}

// originOf reports the Origin of the first record, or "-" for none, for
// failure messages.
func originOf(recs []outbox.Record) string {
	if len(recs) == 0 {
		return "-"
	}
	return recs[0].Origin
}

// withoutOrigin returns r with its output-only Origin cleared, so
// assertRecordEqual's field-by-field comparison is unaffected by it.
func withoutOrigin(r outbox.Record) outbox.Record {
	r.Origin = ""
	return r
}

// assertRecordEqual compares the claimable fields of a round-tripped
// record (everything but Attempts, which claim-time semantics own).
func assertRecordEqual(t *testing.T, got, want outbox.Record) {
	t.Helper()
	if got.ID != want.ID {
		t.Fatalf("ID = %q, want %q", got.ID, want.ID)
	}
	if got.Subject != want.Subject {
		t.Fatalf("Subject = %q, want %q", got.Subject, want.Subject)
	}
	if !bytes.Equal(got.Payload, want.Payload) {
		t.Fatalf("Payload = %q, want %q", got.Payload, want.Payload)
	}
	if !reflect.DeepEqual(got.Headers, want.Headers) {
		t.Fatalf("Headers = %#v, want %#v", got.Headers, want.Headers)
	}
	if !got.CreatedAt.Equal(want.CreatedAt) {
		t.Fatalf("CreatedAt = %v, want %v", got.CreatedAt, want.CreatedAt)
	}
}

// ids projects records to their IDs for failure messages.
func ids(recs []outbox.Record) []string {
	out := make([]string, len(recs))
	for i, r := range recs {
		out[i] = r.ID
	}
	return out
}

// hostLoad returns the host's /proc/loadavg line (Linux) for the
// failure diagnostic Run logs, or "n/a" where the file is absent — a
// best-effort read, never a failure of its own.
func hostLoad() string {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return "n/a"
	}
	return strings.TrimSpace(string(b))
}

// reclaimBound caps how long waitForReclaim polls for an expired lease to
// be re-served.
const reclaimBound = 10 * time.Second

// waitForReclaim polls Claim until it re-serves id (the lease expired in
// the store's clock) or reclaimBound elapses, returning the claimed batch.
// A bound, not a sleep: under wall-clock slew the store's notion of "now"
// can trail the monotonic clock by a large fraction, and the only honest
// wait is on the store's own answer.
func waitForReclaim(t *testing.T, ctx context.Context, s outbox.Store, id string) []outbox.Record {
	t.Helper()
	bound := reclaimBound
	deadline := time.Now().Add(bound)
	for {
		got, err := s.Claim(ctx, 1)
		if err != nil {
			t.Fatalf("re-Claim: %v", err)
		}
		if len(got) == 1 && got[0].ID == id {
			return got
		}
		if len(got) != 0 {
			t.Fatalf("re-Claim served %v, want only %s", ids(got), id)
		}
		if time.Now().After(deadline) {
			t.Fatalf("expired lease not re-claimed within %s (store clock never passed leased_until)", bound)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// waitWallClockPast blocks until the wall clock reads later than deadline,
// or the bound elapses. Time values carry a monotonic reading that After
// prefers, so both sides are stripped with Round(0) to compare wall time —
// the clock lease timestamps are stored in.
func waitWallClockPast(t *testing.T, deadline time.Time, bound time.Duration) {
	t.Helper()
	deadline = deadline.Round(0)
	giveUp := time.Now().Add(bound)
	for !time.Now().Round(0).After(deadline) {
		if time.Now().After(giveUp) {
			t.Fatalf("wall clock did not pass %s within %s", deadline.Format(time.RFC3339Nano), bound)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
