package outbox

import (
	"crypto/rand"
	"fmt"
	"strings"
	"time"
	"unicode"
)

// storeConfig is the tuning shared by every per-store adapter
// (SQLite/MySQL/Postgres/Mongo): the claim lease window, the
// poison-record parking threshold, and the clock (overridable in tests;
// production uses time.Now). The MemStore reference keeps its own
// [MemOption] family (it predates the adapters and adds WithTx-style
// concerns); the adapters all share [StoreOption] so the composition
// root wires the same tuning knobs whatever the project's database is.
type storeConfig struct {
	leaseTTL  time.Duration
	parkAfter int
	now       func() time.Time
	// origin is the writer identity of an origin-scoped store ("" =
	// unscoped, today's claim-everything behaviour); see [WithStoreOrigin].
	origin string
}

// defaultStoreConfig returns the adapter defaults: [DefaultLeaseTTL],
// parking disabled, the wall clock.
func defaultStoreConfig() storeConfig {
	return storeConfig{leaseTTL: DefaultLeaseTTL, now: time.Now}
}

// StoreOption configures a per-store adapter (SQLite/MySQL/Postgres/
// Mongo) at construction. The same option values work with every
// adapter constructor, so the composition root's tuning is
// database-agnostic.
type StoreOption func(*storeConfig)

// WithStoreLeaseTTL sets how long a claimed record stays hidden from
// other Claim calls before it is considered abandoned and re-served —
// the adapter counterpart of the MemStore's [WithLeaseTTL]. A
// non-positive d is ignored (the default [DefaultLeaseTTL] stands).
func WithStoreLeaseTTL(d time.Duration) StoreOption {
	return func(c *storeConfig) {
		if d > 0 {
			c.leaseTTL = d
		}
	}
}

// WithStoreParkAfter parks a record once its Attempts reaches n: Claim
// stops serving it, so a permanently-failing ("poison") record cannot
// loop forever — the adapter counterpart of the MemStore's
// [WithParkAfter]. The row stays in the store for operator inspection
// (parking is never a silent drop) and nothing ever deletes it: it stays
// until an operator removes it or resets its attempts column (#5437).
// n <= 0 (the default) disables parking.
func WithStoreParkAfter(n int) StoreOption {
	return func(c *storeConfig) { c.parkAfter = n }
}

// maxOriginBytes caps a [WithStoreOrigin] identity: the width of the MySQL
// origin column (VARCHAR(191)) is the binding limit, and 128 leaves room
// for any real "<app>-<context>" service name.
const maxOriginBytes = 128

// WithStoreOrigin scopes the store to ONE writing binary (service). Every
// record the store enqueues is stamped with id, and its Claim serves only
// records stamped id plus the unstamped "legacy" ones (written by an
// unscoped store or before this option existed), so the relay of one binary
// never claims — and, on a bus that does not reach the record's consumers,
// silently deletes — another binary's records (#5734: several per-context
// binaries sharing one outbox table). ParkedCount counts the same set, so
// each binary's gauge reports the rows it would serve. Lease tokens, parking,
// requeue and unpark are unchanged.
//
// id is a stable SERVICE identity, not a replica id: all replicas of one
// binary share it and keep partitioning through the lease exactly as before.
// There is deliberately no environment-variable override: an env override is
// how two binaries end up sharing one origin by copy-paste. Renaming an
// origin strands its pending rows (they stay pending, never lost).
//
// An empty id means unscoped and is today's behaviour: the store writes and
// reads no origin at all (its SQL is byte-identical to a pre-origin runtime)
// and claims every record. A scoped store adds an origin column (SQL: the
// adapter's EnsureSchema probes and ALTERs it in place, and on MySQL also
// adds an (origin, id) index) or field (MongoDB) at boot; an unscoped store
// never needs it, and an unscoped writer's rows simply take the column
// default "".
//
// It panics at construction (a bad literal fails the boot, not the first
// enqueue) when id is longer than 128 bytes, has leading or trailing
// whitespace, or contains a control character.
func WithStoreOrigin(id string) StoreOption {
	if err := validateOrigin(id); err != nil {
		panic(err.Error())
	}
	return func(c *storeConfig) { c.origin = id }
}

// validateOrigin enforces the [WithStoreOrigin] identity rules.
func validateOrigin(id string) error {
	if len(id) > maxOriginBytes {
		return fmt.Errorf("outbox: WithStoreOrigin: origin is %d bytes, the limit is %d; use the short service name", len(id), maxOriginBytes)
	}
	if strings.TrimSpace(id) != id {
		return fmt.Errorf("outbox: WithStoreOrigin: origin %q has leading or trailing whitespace; use the exact service name", id)
	}
	for _, r := range id {
		if unicode.IsControl(r) {
			return fmt.Errorf("outbox: WithStoreOrigin: origin %q contains a control character; use a printable service name", id)
		}
	}
	return nil
}

// retryAt is the leased_until value a Requeue writes: now+retryAfter in
// unix microseconds, or 0 ("claimable now") for a non-positive retryAfter
// (#5440).
func (c storeConfig) retryAt(retryAfter time.Duration) int64 {
	if retryAfter <= 0 {
		return 0
	}
	return c.now().Add(retryAfter).UnixMicro()
}

// newLeaseToken returns a fresh, unguessable lease token for one Claim
// call (#5439): 26 base32 characters from crypto/rand, so it fits every
// adapter's lease_token column (MySQL's is VARCHAR(64)) and never
// collides with another claim's token or with the empty string a
// never-claimed (or requeued) row carries.
func newLeaseToken() string { return rand.Text() }
