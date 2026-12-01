// Package outbox implements the transactional-outbox pattern: the
// producer-side half of reliable cross-service event delivery (#4562).
//
// # The problem it closes
//
// The generated service publishes domain events INSIDE the same write
// transaction that mutates the business row. That is the correct default,
// but it leaves a dual-write residual against a fire-and-forget core-NATS
// bus: if the process or connection drops after the transaction commits
// but before the bytes flush, the row is durable yet the announcement is
// lost — an awaiting peer is stranded at a pending state until a manual
// retry. Conversely, bytes that reach the wire just before a commit
// failure become a phantom event for a row that never existed.
//
// The outbox converts that at-most-once path into at-least-once. Instead
// of publishing to the bus inside the transaction, the service ENQUEUES
// the event as a row on the SAME ambient transaction (via
// [EnqueueBus]); the row commits atomically with the business write, so
// it exists if and only if the business change did. A background [Relay]
// then drains committed rows to the transport with bounded retry and
// marks them delivered only once the transport has accepted them.
//
// # The contract this package ships
//
//   - [Record] — one persisted, not-yet-delivered event: an opaque
//     transport triple (subject, payload, headers) plus bookkeeping.
//   - [Store] — persist + drain: Enqueue (on the ambient transaction; one
//     ID names one immutable message, and different content under a pending
//     ID returns [ErrRecordConflict], #5930),
//     Claim (lease pending rows under a fresh lease token), and
//     MarkDelivered / Requeue / Release, which act only on rows still
//     leased under the caller's token (#5439).
//   - [RawPublisher] — the narrow transport seam the relay drives; it
//     publishes stored bytes to a subject WITHOUT re-decoding, preserving
//     the headers captured at enqueue. The substrate ships two
//     implementations: NATSBus.PublishRaw (core NATS, or a PubAck-gated
//     JetStream publish when NATSConfig.JetStream is set) and the
//     in-process eventbus.LocalRawBus, which decodes through a Registry.
//   - [Relay] — polls a Store, publishes each claimed record through a
//     RawPublisher with [github.com/inxpired/hexago-runtime/resilience.Retry]
//     backoff, and marks delivered / requeues per outcome. A requeued
//     record backs off before it is offered to Claim again
//     ([WithRequeueBackoff], #5440), so a record that can never be
//     published does not starve the records behind it. A failure stops
//     the batch and holds later records back until the failed one is
//     retried, which keeps enqueue order across a transient failure
//     ([WithOrderingHold], #5442; see [Relay]).
//   - [EnqueueBus] — a drop-in [github.com/inxpired/hexago-runtime/eventbus.Bus]
//     whose Publish enqueues to a Store instead of hitting the wire, so
//     wiring it in place of the real bus routes every existing publish
//     through the outbox with ZERO change to the generated service.
//   - [MemStore] — an in-memory reference Store used by this package's
//     tests and as the behavioral contract the per-store SQL/Mongo
//     adapters must satisfy (made executable by the
//     outbox/outboxtest suite, which every adapter runs both
//     against in-repo fakes and against a live database in its e2e CI
//     job).
//
// # Per-store adapters
//
//   - [SQLiteStore] — the SQLite-backed Store over the service's own
//     database/sql pool: ambient-tx enqueue via
//     [github.com/inxpired/hexago-runtime/txmanager.SQLTxFor] (the tx of
//     that same *sql.DB only; under another database's tx Enqueue returns
//     [ErrForeignTx] and writes nothing, #5916), a
//     single-statement atomic UPDATE … RETURNING lease claim
//     (single-writer SQLite needs no SKIP LOCKED), and an idempotent
//     boot-time EnsureSchema. Configured via [StoreOption]
//     ([WithStoreLeaseTTL], [WithStoreParkAfter]).
//   - [MySQLStore] — the MySQL-backed Store (MySQL 8+, InnoDB): same
//     ambient-tx enqueue and options; Claim is a short bare-pool
//     transaction whose SELECT … FOR UPDATE SKIP LOCKED lets concurrent
//     relay replicas partition the pending set without blocking or
//     double-serving, followed by a lease UPDATE and commit.
//   - [PostgresStore] — the PostgreSQL-backed Store, built over the
//     pgx-free [PgExecFunc]/[PgQueryFunc]/[PgRows] seams (the generated
//     composition root supplies closures over its *pgxpool.Pool with
//     ambient-tx routing via
//     [github.com/inxpired/hexago-runtime/txmanager.PgxTxFromContext]);
//     Claim is one autocommit UPDATE … FOR UPDATE SKIP LOCKED …
//     RETURNING statement.
//   - [MongoStore] — the MongoDB-backed Store, built over the
//     driver-free [MongoCollectionOps] seam and the [MongoRecordDoc]
//     document shape; Enqueue rides the ambient session (atomic on a
//     replica set; the documented best-effort caveat on single-node
//     Mongo), Claim leases via atomic ascending-_id find-and-modify (a
//     failure part-way returns the documents already leased with the
//     error, #5443), and no schema step is needed (auto-created
//     collection).
//
// # Origin scoping — one table, several binaries (#5734)
//
// A [Record] carries no writer identity by default, so when several
// binaries share one outbox table (every per-context binary of a
// microservices project) any binary's [Relay] can claim any binary's record,
// publish it into its own bus and, when that bus has no subscriber for it,
// delete it as delivered: the event is lost, to the writer's own subscribers
// too. [WithStoreOrigin] scopes a store to ONE writing binary: Enqueue stamps
// the origin (the output-only [Record.Origin] is ignored on write; an existing
// id keeps its first origin), and Claim and [Unparker.ParkedCount] serve only
// records stamped with it plus unstamped legacy ones. [MemStore.ForOrigin]
// is the in-memory model: scoped views over one backing, so one test can run
// two relays over one table. Lease tokens, requeue backoff, the ordering hold
// and parking are unchanged.
//
// An UNSCOPED store (no option) issues no SQL or MongoDB operation that
// names origin and claims every record, exactly as before. Only a scoped
// store's EnsureSchema adds the column (MySQL also an (origin, id) index,
// created by a probe-then-create step that tolerates binaries booting at
// once) or, on MongoDB, stamps [MongoRecordDoc.Origin]. The outbox changes
// durability and timing, never reach: a record is published only by the relay
// of the binary that wrote it, into that binary's bus.
//
// # Delivery guarantee — at-least-once, not exactly-once
//
// A relay may publish a record, crash before marking it delivered, and
// republish it after its lease expires. That duplicate is intentional and
// correct: exactly-once DELIVERY is impossible across a crash boundary.
// Exactly-once PROCESSING comes from pairing this at-least-once delivery
// with idempotent consumers, which the substrate already provides — the
// awaits outcome handler no-ops a redelivered Settled, the derive
// assembler is idempotent via its deterministic target id, and
// [github.com/inxpired/hexago-runtime/idempotency].ConsumerWrap collapses
// duplicates for everything else.
//
// [Record.ID] is NOT a key a consumer can dedup on (#5146). It travels only
// as the [MsgIDHeader] publish header, where a JetStream stream uses it to
// store a crash re-publish once; the subscribe side never puts it into the
// handler's context, and ConsumerWrap's EventKeyFn receives only the
// decoded event. A ConsumerWrap key must therefore come from the event's
// own fields, and it must identify the event OCCURRENCE, not the entity: a
// key built from an entity id alone (EventNamePlusFn over EntityID) treats
// a genuinely new second `book.updated` for the same book as a duplicate
// for the whole TTL and drops it. Include a per-occurrence field — a
// version, an updated-at timestamp, or an event id the producer stamps
// into the payload.
//
// # Retention: delivered rows are deleted, parked rows stay
//
// Nothing prunes the outbox by age. MarkDelivered DELETES a delivered row,
// which is what keeps the table near-empty; there is no GC pass and
// [Record.CreatedAt] drives none. A record parked by [WithStoreParkAfter]
// / [WithParkAfter] (parking is off by default) is never served again and
// is never deleted either: it stays in the table until an operator
// inspects it and removes it or resets its attempts (#5437). Alert on
// parked rows (for example `SELECT count(*) FROM outbox WHERE attempts >=
// <parkAfter>`) rather than assuming they age out. The built-in stores
// also implement the optional [Unparker] (#5593): [Unparker.ParkedCount]
// feeds [WithParkedObserver] and [Relay.Health], [Unparker.Unpark] returns
// parked rows to service, and the relay warns once when a record's
// attempts reach [WithWarnAfterAttempts].
//
// # Scope of this package
//
// This package is the store-agnostic core plus the four per-store
// adapters (SQLite, MySQL, PostgreSQL, MongoDB). The transports that
// implement [RawPublisher] live in eventbus, and the composition
// root that wires them (`hexago init --delivery outbox|jetstream`) is
// generated code.
package outbox
