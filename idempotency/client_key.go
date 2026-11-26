package idempotency

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// clientKeyNamespace prefixes every store key built from a key a CLIENT
// chose — the HTTP Idempotency-Key header and the gRPC idempotency-key
// metadata, after their principal scoping — so client keys and event
// consumer keys never share a store entry (#5586).
//
// Before the partition one flat namespace held both. An unauthenticated
// client sending `Idempotency-Key: payment.settled:p-123` and getting any
// non-transient answer (a 401 included) completed the very key
// [ConsumerWrap] with [EventNamePlusFn] dedupes that event by, so the
// consumer skipped it as already processed; holding the request open kept
// the key in flight and deferred every delivery until JetStream gave up.
//
// Within the namespace the parts are tagged and length-framed
// ([clientKey.storeKey], #5561), so no two client keys share an entry.
//
// The namespace starts with a NUL byte. A client key cannot contain one
// ([isValidKey]), and neither consumer key builder can start with one:
// an EventNamePlusFn key starts with the event name, a
// [ConsumerWrapNamed] key with its non-empty, NUL-free name. A custom
// [EventKeyFn] must not return a key starting with a NUL byte. HTTP and
// gRPC share the client namespace, as they shared the flat one: a key
// sent over either transport still dedupes against the other.
const clientKeyNamespace = "\x00client\x00"

// legacyProbeLease is the lease [beginClientKey] takes while it checks the
// pre-partition key. It is aborted at once; the short life only bounds
// what a crash between the check and the abort leaves behind.
const legacyProbeLease = time.Second

// clientKey is a key a client chose, with the principal scoping the
// transport added to it. At most one of user and caller is set.
type clientKey struct {
	// user is the authenticated user ID HTTPMiddleware scoped the key to
	// ([authn.UserIDFromContext]); "" when the request had none.
	user string
	// caller is the intersvcauth calling service the gRPC interceptors
	// scoped the key to; "" when the call had none.
	caller string
	// key is the raw key the client sent (screened by [isValidKey]).
	key string
	// scope is the gRPC end-user scope token folded into the key
	// ([GRPCUserScopeMetadataKey], #4202); "" when none.
	scope string
}

// storeKey returns the store key for k: the client namespace followed by
// every non-empty part, each tagged with its role and framed by its byte
// length (#5561).
//
// The encoding is injective: two keys that differ in any part never share
// a store entry. The NUL-joined shape it replaces was not — a caller-less
// call with raw key "svc-c" and scope token "k", an UNBOUND call from
// caller svc-c with raw key "k" and a request from HTTP user "svc-c" with
// key "k" all spelled "svc-c\x00k", so whichever came first made the
// others' handlers never run (409 / AlreadyExists for the TTL). The
// framing needs no screening of the parts: a user ID or a caller name may
// carry any byte.
//
// An HTTP user and an intersvc caller are different principals, so they
// are tagged apart; an unscoped key is the same over both transports, so
// a key sent over either still dedupes against the other.
func (k clientKey) storeKey() string {
	var b strings.Builder
	b.Grow(len(clientKeyNamespace) + len(k.user) + len(k.caller) + len(k.key) + len(k.scope) + 32)
	b.WriteString(clientKeyNamespace)
	frame := func(tag byte, part string) {
		b.WriteByte(tag)
		b.WriteString(strconv.Itoa(len(part)))
		b.WriteByte(':')
		b.WriteString(part)
	}
	if k.user != "" {
		frame('u', k.user)
	}
	if k.caller != "" {
		frame('c', k.caller)
	}
	frame('k', k.key)
	if k.scope != "" {
		frame('t', k.scope)
	}
	return b.String()
}

// legacy returns k in its pre-#5586 shape: the parts joined with NUL, in
// the order user | caller, key, scope. It is what a request recorded
// before the partition was stored under, and [beginClientKey] probes it
// for principal-scoped keys once per fresh key. The shape is not
// injective (see [clientKey.storeKey]) and it is still WRITTEN: a
// [ConsumerWrapNamed] record is name\x00eventKey, so a principal named
// like a handler, sending the event's dedup key, spells a consumer record
// for as long as consumers run. [beginClientKey] therefore does not probe
// it for a principal named like a handler built in this process (#5588).
func (k clientKey) legacy() string {
	parts := make([]string, 0, 3)
	if k.user != "" {
		parts = append(parts, k.user)
	}
	if k.caller != "" {
		parts = append(parts, k.caller)
	}
	parts = append(parts, k.key)
	if k.scope != "" {
		parts = append(parts, k.scope)
	}
	return strings.Join(parts, "\x00")
}

// beginClientKey is [TwoPhaseStore.Begin] for a client key: it begins on
// k's partitioned store key and, when that lease is acquired, checks k's
// pre-#5586 shape ([clientKey.legacy]) once, so a request recorded before
// the upgrade still dedupes (#5586, #5588):
//
//   - nothing live under the legacy key: the probe's own lease is aborted
//     and the partitioned lease is returned (StateAcquired, its Token);
//   - the legacy key in flight or completed: the partitioned lease is
//     aborted and the legacy state (with its RetryAfter or Result) is
//     returned, so the caller answers the duplicate exactly as before the
//     upgrade: 409 / AlreadyExists, or the replay of a principal-bound
//     client replay record to its principal only. A completed record with
//     no payload is what every build before #5430 recorded a client key
//     as (a Mark), so it counts too; an in-flight lease is a pre-upgrade
//     replica's request during a rolling deploy.
//
// The check runs once per fresh client key and only for a key scoped to
// an authenticated principal (a user or an intersvc caller). It is skipped
// for an unauthenticated key (#5588): that key's legacy shape is the raw
// client-chosen string (plus, for gRPC, a client-chosen scope token),
// which is exactly what an EventNamePlusFn consumer key looks like, so the
// probe was an event-existence oracle for any anonymous client and its
// lease held a not-yet-processed consumer key in flight. An anonymous
// request recorded before the upgrade therefore runs again if retried
// within one record TTL of the upgrade.
//
// It is also skipped for a principal named like a handler
// [ConsumerWrapNamed] has built in this process
// ([principalShadowsConsumer], #5588). A ConsumerWrapNamed record is
// name\x00eventKey, and consumers keep writing that shape, so a user or
// calling service called name, sending the event's dedup key, would be
// answered 409 / AlreadyExists from the consumer's completed record or
// in-flight lease (an existence oracle on event IDs that never ages out),
// and the probe's lease would hold a not-yet-processed consumer key. Such a
// principal's request recorded before the upgrade runs again if retried
// within one record TTL.
//
// Residual: the registry only knows handlers built in THIS process. A
// ConsumerWrapNamed handler that runs only in another process sharing the
// store (a separate worker binary), or one built after this process took
// traffic, does not stop the probe, so a principal named like it still
// reaches its records through the legacy shape. That needs a principal ID
// equal to a handler name: an end user who chooses their own ID (a
// username or an email as the authenticated subject), or a calling service
// named like a handler. Generated projects authenticate users by the user
// entity's opaque ID and services by the names the operator configures,
// and wrap no handler with ConsumerWrapNamed, so they are not exposed. The
// same holds for a [ConsumerWrap] whose custom [EventKeyFn] returns keys
// of the form principal\x00key. For a principal
// that is probed, the probe's lease on an unused legacy key lives from its
// Begin to the Abort that follows, [legacyProbeLease] at most if the
// process dies in between: a consumer delivery whose Begin lands in that
// window is deferred (retry later), never skipped. The [TwoPhaseStore]
// contract has no read-only lookup, so the probe cannot avoid it.
func beginClientKey(ctx context.Context, tp TwoPhaseStore, k clientKey, ttl time.Duration) (BeginResult, error) {
	key, legacyKey := k.storeKey(), k.legacy()
	res, err := tp.Begin(ctx, key, ttl)
	if err != nil || res.State != StateAcquired {
		return res, err
	}
	principal := k.user
	if principal == "" {
		principal = k.caller
	}
	// A legacy shape inside the live client namespace (a principal ID that
	// begins with NUL) can never be a pre-#5586 record of a sane principal;
	// probing it would read or lease another principal's current client key.
	if principal == "" || principalShadowsConsumer(principal) || strings.HasPrefix(legacyKey, clientKeyNamespace) {
		return res, nil
	}
	legacy, err := tp.Begin(ctx, legacyKey, legacyProbeLease)
	if err != nil {
		_ = tp.Abort(ctx, key, res.Token)
		return BeginResult{}, err
	}
	switch legacy.State {
	case StateAcquired:
		_ = tp.Abort(ctx, legacyKey, legacy.Token)
		return res, nil
	case StateInFlight, StateCompleted:
		_ = tp.Abort(ctx, key, res.Token)
		return BeginResult{State: legacy.State, RetryAfter: legacy.RetryAfter, Result: legacy.Result}, nil
	default:
		_ = tp.Abort(ctx, key, res.Token)
		return BeginResult{}, fmt.Errorf("idempotency: unexpected Begin state %s for a legacy client key", legacy.State)
	}
}
