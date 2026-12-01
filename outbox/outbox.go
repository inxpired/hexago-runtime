package outbox

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"time"
)

// ErrRecordConflict is returned (wrapped) by [Store.Enqueue] when the outbox
// already holds a pending record with the same ID and a different Subject,
// Payload or Headers (#5930). Nothing is written and the pending record is
// delivered as it was first enqueued. Return the error from the surrounding
// business transaction so the change that produced the second message rolls
// back with it, and give a new message a new ID. [MemStore.WithTx] returns it
// too, at commit, when another writer took the ID in the meantime.
var ErrRecordConflict = errors.New("outbox: a pending record holds this ID with a different subject, payload or headers")

// sameContent reports whether a and b carry one message: equal Subject,
// Payload and Headers, where nil and empty are equal. CreatedAt, Attempts,
// LeaseToken and Origin are bookkeeping and are not compared.
func sameContent(a, b Record) bool {
	return a.Subject == b.Subject && bytes.Equal(a.Payload, b.Payload) && maps.Equal(a.Headers, b.Headers)
}

// Record is one persisted, not-yet-delivered event — an opaque transport
// triple plus the bookkeeping the relay needs. The outbox never inspects
// Payload or the domain meaning of Subject: hexago stores and forwards
// bytes, it does not learn the business domain.
type Record struct {
	// ID is a ULID (see [github.com/inxpired/hexago-runtime/ulid]).
	// It is the broker-side dedup key — the relay stamps it on every
	// publish as [MsgIDHeader], so a JetStream stream stores a crash
	// re-publish of the same record once — but NOT a consumer-side one:
	// the subscribe side never exposes it to the handler, so consumer
	// dedup keys on the event's own fields (see the package doc, #5146).
	// It is also the natural order key: ULIDs are lexicographically
	// sortable by their millisecond timestamp prefix and ulid is
	// strictly increasing within a process (#5458), so ordering rows by
	// ID yields enqueue order for one producer process.
	// One ID names one immutable message: see [Store.Enqueue] (#5930).
	ID string
	// Subject is the transport subject the bytes publish to — the value
	// of the event's EventName(), i.e. the NATS subject. Captured at
	// enqueue so the relay does not need to re-decode the payload to
	// learn where it goes.
	Subject string
	// Payload is the wire bytes — json.Marshal(event) at enqueue time.
	// The relay publishes these bytes verbatim; it never re-marshals, so
	// a struct-shape drift between enqueue and drain cannot alter an
	// already-committed record.
	Payload []byte
	// Headers is the propagation context captured at enqueue (tenant
	// claim, W3C traceparent, request locale (#5438)). The relay
	// re-attaches these to the outbound message so an
	// asynchronously-drained event carries the same tenant/trace/locale
	// it would have carried on a synchronous in-transaction publish. The
	// request deadline is NOT captured (#5117): an absolute deadline
	// relayed after it passed would fail the delivery permanently.
	Headers map[string]string
	// CreatedAt is the enqueue timestamp (UTC), kept for diagnostics
	// (the age of a stuck or parked row). Nothing orders or prunes by it:
	// Claim orders by ID, and MarkDelivered deletes a delivered row
	// outright — there is no retention GC (#5437).
	CreatedAt time.Time
	// Attempts counts how many times the relay has tried and failed to
	// deliver this record. A [Store.Requeue] bumps it; a store may
	// "park" a record whose Attempts crosses a poison threshold so a
	// permanently-failing row stops being re-served (never a silent
	// drop — the row stays durable for operator inspection, and nothing
	// deletes it: it stays until an operator removes it or resets its
	// Attempts, #5437).
	Attempts int
	// LeaseToken is the ownership token [Store.Claim] stamped on this
	// record (#5439): opaque, fresh per Claim call, and shared by every
	// record of one claimed batch. [Store.MarkDelivered] and
	// [Store.Requeue] act only on rows still leased under it, so a relay
	// whose lease expired mid-batch — and whose rows another replica has
	// since re-claimed — cannot delete or requeue the new owner's rows.
	// Enqueue ignores it; it is empty on a record that was never claimed.
	LeaseToken string
	// Origin is the identity of the binary (service) whose store wrote the
	// record, as reported by [Store.Claim] of an origin-scoped store (one
	// built with [WithStoreOrigin] or [MemStore.ForOrigin]): the origin the
	// writer's own store stamped at Enqueue, or "" for a record written by an
	// unscoped store or before origin scoping existed (a "legacy" record,
	// which every scoped store may claim). It is OUTPUT ONLY: Enqueue ignores
	// it and always stamps its own store's origin, so no caller can write a
	// record on another binary's behalf, and an unscoped store neither writes
	// nor reads the column (it leaves Origin empty on what it claims).
	Origin string
}

// Store persists and drains outbox records.
//
// Enqueue writes on the AMBIENT transaction — the same store transaction
// that carries the business write, taken from the context: the
// database/sql stores read it back via
// [github.com/inxpired/hexago-runtime/txmanager.SQLTxFor], the composition
// root's PostgreSQL closures via
// [github.com/inxpired/hexago-runtime/txmanager.PgxTxFromContext], and the
// MongoDB driver reads its session from the context itself. This is what
// makes the enqueue atomic with the business change: if the business
// transaction rolls back, the record never exists; if it commits, exactly
// one record exists.
//
// "The same store transaction" includes the same database. The
// database/sql stores use only the tx of their own *sql.DB
// ([github.com/inxpired/hexago-runtime/txmanager.SQLTxFor]) and answer
// [ErrForeignTx] when ctx carries only another database's tx (#5916).
//
// Claim, MarkDelivered, and Requeue run on the bare pool in their own
// short transactions — they are the relay's drain-side operations and are
// independent of any business transaction.
//
// A Store must be safe for concurrent use: an Enqueue on a request
// goroutine may run while the relay goroutine Claims/Marks, and multiple
// relay replicas may Claim concurrently (leasing prevents double-publish).
//
// Lease ownership (#5439): every Claim stamps a fresh lease token on the
// rows it leases and returns it in [Record.LeaseToken]; MarkDelivered and
// Requeue take that token and touch only rows still leased under it. A
// lease is never renewed, so a relay that outlives its lease (a broker
// brown-out stretching one batch past the lease TTL) may find its rows
// re-claimed by another replica: its late MarkDelivered/Requeue then
// match nothing — they neither delete the new owner's rows nor reset its
// lease and inflate Attempts. (The late relay's publish itself still
// happened: that duplicate is the at-least-once residual, which
// JetStream's Nats-Msg-Id dedup and consumer idempotency absorb.)
type Store interface {
	// Enqueue persists rec on the ambient transaction in ctx. It returns
	// an error on a store failure or an ID conflict; a successful Enqueue
	// that later rolls back with its business transaction is not an error
	// here (the rollback simply erases the row).
	//
	// One ID names one immutable message (#5930). While a record with
	// rec.ID is pending (not yet delivered), enqueueing the same Subject,
	// Payload and Headers again succeeds and changes nothing: the first
	// record stays, with its CreatedAt, Attempts, lease and origin.
	// Enqueueing different content changes nothing either and returns an
	// error wrapping [ErrRecordConflict]. Replacing a pending record is not
	// supported: a relay that had already claimed it would acknowledge the
	// replacement away unsent, and a broker that deduplicates on the ID
	// ([MsgIDHeader]) would drop it.
	//
	// Once a record has been delivered the store accepts its ID again, as a
	// new record, and Claim serves it. The store keeps no trace of delivered
	// records, so it cannot detect that reuse: do not reuse IDs, since a
	// deduplicating broker drops the second message inside its window while
	// the relay marks it delivered.
	Enqueue(ctx context.Context, rec Record) error
	// Claim leases up to n pending (undelivered, unleased-or-lease-
	// expired) records and returns them in ascending ID order (roughly
	// enqueue order). Leased records are hidden from other Claim calls
	// until the lease expires, so concurrent relays never double-publish
	// the same record within the lease window; a crashed relay's lease
	// expires and its records are re-claimed (at-least-once, never
	// at-most-once). Returns an empty slice (not an error) when nothing
	// is pending. Every returned record carries this call's fresh
	// [Record.LeaseToken]. A store that leases record by record may fail
	// part-way: it then returns the records it already leased TOGETHER
	// with the error (#5443), and the caller delivers them — discarding
	// them would leave them hidden until their lease expires.
	Claim(ctx context.Context, n int) ([]Record, error)
	// MarkDelivered terminally removes the records with these ids that
	// are still leased under leaseToken — delivery succeeded, they will
	// never be re-served. Ids that do not exist (e.g. already delivered
	// on a prior attempt) or are no longer leased under leaseToken (the
	// lease expired and another claim took the row) are ignored, so
	// MarkDelivered is idempotent. An empty leaseToken or no ids is a
	// no-op.
	MarkDelivered(ctx context.Context, leaseToken string, ids []string) error
	// Requeue releases the ids still leased under leaseToken (clearing
	// the token), bumps their Attempts, and hides them from Claim until
	// retryAfter has passed on the store's clock (#5440): leased_until
	// doubles as the next-attempt time. retryAfter <= 0 makes them
	// claimable again on the next drain. Called when a publish attempt
	// failed; the records stay durable. Ids that do not exist or are no
	// longer leased under leaseToken are ignored; an empty leaseToken or
	// no ids is a no-op.
	Requeue(ctx context.Context, leaseToken string, ids []string, retryAfter time.Duration) error
	// Release hands back the ids still leased under leaseToken WITHOUT
	// counting an attempt (#5442): it clears the lease and its token so
	// they are claimable again on the next drain, leaving Attempts
	// untouched. The relay calls it for the records of a batch it did not
	// try to publish (it stopped at an earlier failure, or is shutting
	// down), so an innocent record never accrues attempts — or backoff —
	// for another record's failure. Ids that do not exist or are no
	// longer leased under leaseToken are ignored; an empty leaseToken or
	// no ids is a no-op.
	Release(ctx context.Context, leaseToken string, ids []string) error
}

// RawPublisher is the narrow transport seam the [Relay] drives. It
// publishes already-serialized bytes to a subject WITHOUT re-decoding
// them, re-attaching the headers captured at enqueue. Keeping the relay
// at this transport level (rather than round-tripping
// Registry.Decode → Bus.Publish → re-marshal) preserves the enqueue-time
// headers byte-for-byte.
//
// eventbus ships the implementations: NATSBus.PublishRaw publishes
// core NATS (or, opt-in, to a JetStream stream whose PubAck gates
// MarkDelivered), and eventbus.LocalRawBus decodes through a Registry for
// the in-process case. This package defines the seam and tests the relay
// against a fake.
type RawPublisher interface {
	// PublishRaw sends payload to subject with headers attached. A
	// non-nil error means the transport did not accept the bytes; the
	// relay treats that as a failed attempt (retry, then Requeue) and
	// does NOT mark the record delivered.
	PublishRaw(ctx context.Context, subject string, payload []byte, headers map[string]string) error
}
