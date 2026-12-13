package idempotency

// client_legacy_probe_consumer_names_test.go — a revised ruling on the legacy probe. The
// scoped legacy probe dedupes a retry across the upgrade again (a
// payload-less legacy mark or an in-flight lease under the old key is a
// duplicate, as before the H3 screen), and the oracle that screen closed is
// closed instead by skipping the probe whenever the principal is named like
// a handler ConsumerWrapNamed was built with in this process.
//
// The consumer-name registry is process-wide and these tests run in
// parallel, so every name registered here carries the "h4-" prefix, and no
// principal that must still be probed (alice, svc-a, ...) is ever
// registered by any test in the package.

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/inxpired/hexago-runtime/eventbus"
	"github.com/inxpired/hexago-runtime/intersvcauth"
)

// incomingAsCaller returns an incoming gRPC context from intersvc caller with the
// metadata pairs kv.
func incomingAsCaller(caller string, kv ...string) context.Context {
	return metadata.NewIncomingContext(intersvcauth.WithCallerContext(context.Background(), caller), metadata.Pairs(kv...))
}

// TestBeginClientKey_ScopedLegacyMarkDedupesAcrossTheUpgrade: every
// runtime before the change recorded a client key with a payload-less mark, so
// that is what a user-scoped request recorded before the upgrade left under
// its old key. Its retry must get the duplicate answer (409) without
// running the handler, and so must a retry while a pre-upgrade replica
// still holds the old key in flight.
func TestBeginClientKey_ScopedLegacyMarkDedupesAcrossTheUpgrade(t *testing.T) {
	t.Parallel()
	store := NewMemoryStore()
	var calls atomic.Int32
	h := HTTPMiddleware(store, time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))

	seedCompleted(t, store, "alice\x00k-pre-upgrade", nil)
	if rec := doIdemAs(h, "alice", http.MethodPost, "/orders", "k-pre-upgrade"); rec.Code != http.StatusConflict || calls.Load() != 0 {
		t.Fatalf("retry over a pre-upgrade mark: status %d, handler calls %d; want 409 and 0 (the request ran twice across the upgrade)", rec.Code, calls.Load())
		return
	}
	if _, err := store.Begin(context.Background(), "alice\x00k-in-flight", time.Minute); err != nil {
		t.Fatal(err)
		return
	}
	if rec := doIdemAs(h, "alice", http.MethodPost, "/orders", "k-in-flight"); rec.Code != http.StatusConflict || calls.Load() != 0 {
		t.Fatalf("retry over a pre-upgrade in-flight key: status %d, handler calls %d; want 409 and 0", rec.Code, calls.Load())
		return
	}
	// The old record is left as it was: the probe neither completed nor
	// released it.
	if res, err := store.Begin(context.Background(), "alice\x00k-pre-upgrade", time.Minute); err != nil || res.State != StateCompleted {
		t.Errorf("legacy mark after the retry = %+v, %v; want it still completed", res, err)
	}
}

// TestBeginClientKey_ScopedLegacyMarkDedupesAcrossTheUpgrade_GRPC is the
// caller-scoped twin, unary and stream: AlreadyExists, handler not run.
func TestBeginClientKey_ScopedLegacyMarkDedupesAcrossTheUpgrade_GRPC(t *testing.T) {
	t.Parallel()
	store := NewMemoryStore()
	var calls atomic.Int32
	h := func(context.Context, any) (any, error) { calls.Add(1); return wrapperspb.String("ok"), nil }
	server := UnaryServerInterceptor(store, time.Hour)
	info := &grpc.UnaryServerInfo{FullMethod: protoUpperMethod}

	seedCompleted(t, store, "svc-a\x00k-pre-upgrade", nil)
	if _, err := server(incomingAsCaller("svc-a", GRPCMetadataKey, "k-pre-upgrade"), wrapperspb.String("x"), info, h); status.Code(err) != codes.AlreadyExists || calls.Load() != 0 {
		t.Fatalf("unary retry over a pre-upgrade mark = %v, handler calls %d; want AlreadyExists and 0", err, calls.Load())
		return
	}
	if _, err := store.Begin(context.Background(), "svc-a\x00k-in-flight", time.Minute); err != nil {
		t.Fatal(err)
		return
	}
	if _, err := server(incomingAsCaller("svc-a", GRPCMetadataKey, "k-in-flight"), wrapperspb.String("x"), info, h); status.Code(err) != codes.AlreadyExists || calls.Load() != 0 {
		t.Fatalf("unary retry over a pre-upgrade in-flight key = %v, handler calls %d; want AlreadyExists and 0", err, calls.Load())
		return
	}
	stream := StreamServerInterceptor(store, time.Hour)
	seedCompleted(t, store, "svc-a\x00k-stream", nil)
	err := stream(nil, &fakeServerStream{ctx: incomingAsCaller("svc-a", GRPCMetadataKey, "k-stream")}, streamInfo, func(any, grpc.ServerStream) error { calls.Add(1); return nil })
	if status.Code(err) != codes.AlreadyExists || calls.Load() != 0 {
		t.Fatalf("stream retry over a pre-upgrade mark = %v, handler calls %d; want AlreadyExists and 0", err, calls.Load())
	}
}

// TestBeginClientKey_PrincipalNamedLikeARegisteredConsumerIsNotProbed: an
// HTTP user whose ID equals a ConsumerWrapNamed handler name, sending the
// event's dedup key, spells that consumer's record in the old shape
// (name\x00key). The probe must not run at all for it: no 409 for a
// processed event (an existence oracle), no lease on the consumer's key,
// and the consumer's own dedup holds afterwards. Begin is counted, so the
// test fails if the probe merely happened to find nothing.
func TestBeginClientKey_PrincipalNamedLikeARegisteredConsumerIsNotProbed(t *testing.T) {
	t.Parallel()
	store := &probeSpyStore{MemoryStore: NewMemoryStore()}
	var ran atomic.Int32
	named := ConsumerWrapNamed("h4-welcome", store, userKeyFn(), time.Hour, func(context.Context, eventbus.DomainEvent) error {
		ran.Add(1)
		return nil
	})
	if err := named(context.Background(), fakeEvent{UserID: "u3"}); err != nil || ran.Load() != 1 {
		t.Fatalf("seed named consumer: ran %d err %v", ran.Load(), err)
		return
	}
	var calls atomic.Int32
	h := HTTPMiddleware(store, time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))

	before := store.begun.Load()
	if rec := doIdemAs(h, "h4-welcome", http.MethodPost, "/orders", "user.registered:u3"); rec.Code != http.StatusCreated || calls.Load() != 1 {
		t.Fatalf("user named like a consumer, processed event key: status %d, handler calls %d; want 201 and 1 (a 409 is an event-existence oracle)", rec.Code, calls.Load())
		return
	}
	if got := store.begun.Load() - before; got != 1 {
		t.Errorf("request by a principal named like a registered consumer issued %d Begin calls, want 1 (no legacy probe)", got)
	}
	// A user ID with a NUL after the consumer's name spells the same
	// consumer's keys too (the name is the legacy key's first NUL-separated
	// part); it is not probed either.
	before = store.begun.Load()
	if rec := doIdemAs(h, "h4-welcome\x00x", http.MethodPost, "/orders", "k"); rec.Code != http.StatusCreated || calls.Load() != 2 {
		t.Fatalf("user h4-welcome\\x00x: status %d, handler calls %d; want 201 and 2", rec.Code, calls.Load())
		return
	}
	if got := store.begun.Load() - before; got != 1 {
		t.Errorf("request by user h4-welcome\\x00x issued %d Begin calls, want 1 (no legacy probe)", got)
	}
	if err := named(context.Background(), fakeEvent{UserID: "u3"}); err != nil || ran.Load() != 1 {
		t.Errorf("redelivery after the requests: ran %d err %v; want the consumer's dedup to hold", ran.Load(), err)
	}
}

// TestBeginClientKey_PrincipalNamedLikeARegisteredConsumerIsNotProbed_GRPC
// is the gRPC twin: a calling service named like a registered consumer.
func TestBeginClientKey_PrincipalNamedLikeARegisteredConsumerIsNotProbed_GRPC(t *testing.T) {
	t.Parallel()
	store := &probeSpyStore{MemoryStore: NewMemoryStore()}
	var ran atomic.Int32
	named := ConsumerWrapNamed("h4-billing", store, userKeyFn(), time.Hour, func(context.Context, eventbus.DomainEvent) error {
		ran.Add(1)
		return nil
	})
	if err := named(context.Background(), fakeEvent{UserID: "u9"}); err != nil || ran.Load() != 1 {
		t.Fatalf("seed named consumer: ran %d err %v", ran.Load(), err)
		return
	}
	var calls atomic.Int32
	h := func(context.Context, any) (any, error) { calls.Add(1); return wrapperspb.String("ok"), nil }
	before := store.begun.Load()
	_, err := UnaryServerInterceptor(store, time.Hour)(incomingAsCaller("h4-billing", GRPCMetadataKey, "user.registered:u9"), wrapperspb.String("x"), &grpc.UnaryServerInfo{FullMethod: protoUpperMethod}, h)
	if err != nil || calls.Load() != 1 {
		t.Fatalf("caller named like a consumer, processed event key = %v, handler calls %d; want it to run (AlreadyExists is an oracle)", err, calls.Load())
		return
	}
	if got := store.begun.Load() - before; got != 1 {
		t.Errorf("call by a caller named like a registered consumer issued %d Begin calls, want 1 (no legacy probe)", got)
	}
	if err := named(context.Background(), fakeEvent{UserID: "u9"}); err != nil || ran.Load() != 1 {
		t.Errorf("redelivery after the call: ran %d err %v; want the consumer's dedup to hold", ran.Load(), err)
	}
}

// TestBeginClientKey_RegisteredConsumerInFlightKeyIsNotProbed: a delivery
// in progress holds name\x00eventKey in flight. The name is registered when
// ConsumerWrapNamed builds the handler, before any delivery, so a principal
// named like it is not answered from that lease (no 409) and takes no lease
// on it.
func TestBeginClientKey_RegisteredConsumerInFlightKeyIsNotProbed(t *testing.T) {
	t.Parallel()
	store := &probeSpyStore{MemoryStore: NewMemoryStore()}
	_ = ConsumerWrapNamed("h4-inflight", store, userKeyFn(), time.Hour, func(context.Context, eventbus.DomainEvent) error { return nil })
	lease, err := store.MemoryStore.Begin(context.Background(), "h4-inflight\x00user.registered:u5", time.Minute)
	if err != nil || lease.State != StateAcquired {
		t.Fatalf("seed consumer lease = %+v, %v", lease, err)
		return
	}
	var calls atomic.Int32
	h := HTTPMiddleware(store, time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))
	before := store.begun.Load()
	if rec := doIdemAs(h, "h4-inflight", http.MethodPost, "/orders", "user.registered:u5"); rec.Code != http.StatusCreated || calls.Load() != 1 {
		t.Fatalf("in-flight consumer key answered the request: status %d, calls %d; want 201 and 1", rec.Code, calls.Load())
		return
	}
	if got := store.begun.Load() - before; got != 1 {
		t.Errorf("request issued %d Begin calls, want 1 (no legacy probe)", got)
	}
	if res, err := store.MemoryStore.Begin(context.Background(), "h4-inflight\x00user.registered:u5", time.Minute); err != nil || res.State != StateInFlight {
		t.Errorf("consumer lease after the request = %+v, %v; want it still in flight", res, err)
	}
}

// TestConsumerNameRegistry_ConcurrentRegistrationAndLookup: handlers are
// built (and their names registered) while requests are served; under
// -race the registry must be safe, and once a name's ConsumerWrapNamed has
// returned, a principal with that name is never probed.
func TestConsumerNameRegistry_ConcurrentRegistrationAndLookup(t *testing.T) {
	t.Parallel()
	const n = 32
	store := &probeSpyStore{MemoryStore: NewMemoryStore()}
	var wg sync.WaitGroup
	for i := range n {
		name := fmt.Sprintf("h4-race-%d", i)
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = ConsumerWrapNamed(name, store, userKeyFn(), time.Hour, func(context.Context, eventbus.DomainEvent) error { return nil })
		}()
		go func() {
			defer wg.Done()
			// Racing the registration: either outcome is fine here, only
			// the absence of a data race matters.
			res, err := beginClientKey(context.Background(), store, clientKey{user: name, key: "k-racing"}, time.Hour)
			if err != nil || res.State != StateAcquired {
				t.Errorf("racing begin for %s = %+v, %v", name, res, err)
			}
		}()
	}
	wg.Wait()
	for i := range n {
		name := fmt.Sprintf("h4-race-%d", i)
		before := store.begun.Load()
		res, err := beginClientKey(context.Background(), store, clientKey{user: name, key: "k-after"}, time.Hour)
		if err != nil || res.State != StateAcquired {
			t.Fatalf("begin for %s after registration = %+v, %v", name, res, err)
			return
		}
		if got := store.begun.Load() - before; got != 1 {
			t.Errorf("principal %s probed after its ConsumerWrapNamed returned: %d Begin calls, want 1", name, got)
		}
	}
}
