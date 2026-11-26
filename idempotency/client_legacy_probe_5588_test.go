package idempotency

// client_legacy_probe_5588_test.go — #5588: the pre-#5586 legacy probe in
// beginClientKey must not let an UNAUTHENTICATED client, or a principal
// named like a ConsumerWrapNamed handler, learn that an event was processed
// (the probe found the consumer's completed key and the request got a 409),
// nor take a lease on a consumer key. The scoped probe's dedupe and the
// consumer-name registry are pinned in
// client_legacy_probe_consumer_names_test.go.

import (
	"context"
	"net/http"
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

// TestHTTPMiddleware_AnonymousKeyEqualToProcessedEventIsNotAnOracle: an
// anonymous Idempotency-Key equal to a processed event's dedup key runs
// like any fresh key (no 409), and the consumer's record is untouched.
func TestHTTPMiddleware_AnonymousKeyEqualToProcessedEventIsNotAnOracle(t *testing.T) {
	t.Parallel()
	store := NewMemoryStore()
	if ran, err := consumerRuns(t, store, "u1"); err != nil || ran != 1 {
		t.Fatalf("seed consumer run: ran %d err %v", ran, err)
	}
	var calls atomic.Int32
	h := HTTPMiddleware(store, time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))
	if rec := postWithKey(h, "user.registered:u1"); rec.Code != http.StatusCreated || calls.Load() != 1 {
		t.Fatalf("anonymous key equal to a processed event key: status %d, handler calls %d; want 201 and 1 (a 409 is an event-existence oracle)", rec.Code, calls.Load())
	}
	// The consumer record still dedupes: the request neither completed nor
	// released it.
	if ran, err := consumerRuns(t, store, "u1"); err != nil || ran != 0 {
		t.Errorf("redelivery after the anonymous request: ran %d err %v; want the dedup to hold", ran, err)
	}
}

// TestHTTPMiddleware_AnonymousProbeLeavesUnprocessedConsumerKeyFree: the
// probe must not take a lease on a consumer key that has not been seen yet
// (a delivery in that second would be deferred).
func TestHTTPMiddleware_AnonymousProbeLeavesUnprocessedConsumerKeyFree(t *testing.T) {
	t.Parallel()
	store := &probeSpyStore{MemoryStore: NewMemoryStore()}
	h := HTTPMiddleware(store, time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))
	if rec := postWithKey(h, "user.registered:u2"); rec.Code != http.StatusCreated {
		t.Fatalf("status %d", rec.Code)
	}
	if store.begun.Load() != 1 {
		t.Errorf("anonymous request issued %d Begin calls, want 1 (no legacy probe)", store.begun.Load())
	}
	if ran, err := consumerRuns(t, store, "u2"); err != nil || ran != 1 {
		t.Errorf("first delivery after the anonymous request: ran %d err %v; want it to run", ran, err)
	}
}

// TestHTTPMiddleware_AuthenticatedLegacyProbeStillRuns: the probe is kept
// for principal-scoped keys (TestHTTPMiddleware_LegacyRecordsStillDedupe
// pins what it answers); here, that a user key issues the extra Begin.
func TestHTTPMiddleware_AuthenticatedLegacyProbeStillRuns(t *testing.T) {
	t.Parallel()
	store := &probeSpyStore{MemoryStore: NewMemoryStore()}
	h := HTTPMiddleware(store, time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))
	if rec := doIdemAs(h, "alice", http.MethodPost, "/orders", "k1"); rec.Code != http.StatusCreated {
		t.Fatalf("status %d", rec.Code)
	}
	if store.begun.Load() != 2 {
		t.Errorf("authenticated request issued %d Begin calls, want 2 (key + legacy probe)", store.begun.Load())
	}
}

// TestUnaryServerInterceptor_CallerlessScopeCannotProbeANamedConsumerKey:
// a caller-less call whose key is a handler name and whose scope token is
// the event key spells a ConsumerWrapNamed key in the legacy shape; the
// probe must not answer AlreadyExists for it.
func TestUnaryServerInterceptor_CallerlessScopeCannotProbeANamedConsumerKey(t *testing.T) {
	t.Parallel()
	store := NewMemoryStore()
	var ran atomic.Int32
	named := ConsumerWrapNamed("welcome-email", store, userKeyFn(), time.Hour, func(context.Context, eventbus.DomainEvent) error {
		ran.Add(1)
		return nil
	})
	if err := named(context.Background(), fakeEvent{UserID: "u3"}); err != nil || ran.Load() != 1 {
		t.Fatalf("seed named consumer: ran %d err %v", ran.Load(), err)
	}
	server := UnaryServerInterceptor(store, time.Hour)
	var calls atomic.Int32
	h := func(context.Context, any) (any, error) { calls.Add(1); return wrapperspb.String("ok"), nil }
	err := callerlessUnary(server, h, GRPCMetadataKey, "welcome-email", GRPCUserScopeMetadataKey, "user.registered:u3")
	if status.Code(err) == codes.AlreadyExists || calls.Load() != 1 {
		t.Fatalf("forged named-consumer shape: err %v calls %d; want it to run (AlreadyExists is an oracle)", err, calls.Load())
	}
}

// TestBeginClientKey_ScopedProbeCannotReadNamedConsumerKey: an HTTP user
// whose ID equals a ConsumerWrapNamed handler name, sending the event's
// dedup key, spells that consumer's record in the pre-#5586 legacy shape
// (name\x00key). The probe must not turn the processed event into a 409 (an
// existence oracle on event IDs that never ages out, since consumers keep
// writing that shape), and the consumer's record must still dedupe after.
// The handler is built in this process, so its name is registered and the
// probe is skipped.
func TestBeginClientKey_ScopedProbeCannotReadNamedConsumerKey(t *testing.T) {
	t.Parallel()
	store := NewMemoryStore()
	var ran atomic.Int32
	named := ConsumerWrapNamed("welcome-email", store, userKeyFn(), time.Hour, func(context.Context, eventbus.DomainEvent) error {
		ran.Add(1)
		return nil
	})
	if err := named(context.Background(), fakeEvent{UserID: "u3"}); err != nil || ran.Load() != 1 {
		t.Fatalf("seed named consumer: ran %d err %v", ran.Load(), err)
	}
	var calls atomic.Int32
	h := HTTPMiddleware(store, time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))
	if rec := doIdemAs(h, "welcome-email", http.MethodPost, "/orders", "user.registered:u3"); rec.Code != http.StatusCreated || calls.Load() != 1 {
		t.Fatalf("user named like a consumer learned the event was processed: status %d, handler calls %d; want 201 and 1", rec.Code, calls.Load())
	}
	if err := named(context.Background(), fakeEvent{UserID: "u3"}); err != nil || ran.Load() != 1 {
		t.Errorf("redelivery after the request: ran %d err %v; want the consumer's dedup to hold", ran.Load(), err)
	}
}

// TestBeginClientKey_ScopedProbeCannotReadNamedConsumerKey_GRPC is the gRPC
// twin: a calling service named like a ConsumerWrapNamed handler.
func TestBeginClientKey_ScopedProbeCannotReadNamedConsumerKey_GRPC(t *testing.T) {
	t.Parallel()
	store := NewMemoryStore()
	var ran atomic.Int32
	named := ConsumerWrapNamed("billing", store, userKeyFn(), time.Hour, func(context.Context, eventbus.DomainEvent) error {
		ran.Add(1)
		return nil
	})
	if err := named(context.Background(), fakeEvent{UserID: "u9"}); err != nil || ran.Load() != 1 {
		t.Fatalf("seed named consumer: ran %d err %v", ran.Load(), err)
	}
	var calls atomic.Int32
	h := func(context.Context, any) (any, error) { calls.Add(1); return wrapperspb.String("ok"), nil }
	ctx := metadata.NewIncomingContext(intersvcauth.WithCallerContext(context.Background(), "billing"), metadata.Pairs(GRPCMetadataKey, "user.registered:u9"))
	_, err := UnaryServerInterceptor(store, time.Hour)(ctx, wrapperspb.String("x"), &grpc.UnaryServerInfo{FullMethod: protoUpperMethod}, h)
	if status.Code(err) == codes.AlreadyExists || calls.Load() != 1 {
		t.Fatalf("caller named like a consumer learned the event was processed: err %v calls %d; want it to run", err, calls.Load())
	}
	if err := named(context.Background(), fakeEvent{UserID: "u9"}); err != nil || ran.Load() != 1 {
		t.Errorf("redelivery after the call: ran %d err %v; want the consumer's dedup to hold", ran.Load(), err)
	}
}

// TestBeginClientKey_ScopedProbeIgnoresAnInFlightLegacyKey: a live lease
// under the legacy shape of a principal named like a ConsumerWrapNamed
// handler built in this process is that consumer's delivery in progress,
// so it must not answer the request with a 409 either, and the lease must
// survive. (An in-flight legacy key of any other scoped principal is a
// pre-upgrade replica's request and does answer 409:
// TestHTTPMiddleware_LegacyRecordsStillDedupe.)
func TestBeginClientKey_ScopedProbeIgnoresAnInFlightLegacyKey(t *testing.T) {
	t.Parallel()
	store := NewMemoryStore()
	_ = ConsumerWrapNamed("welcome-email", store, userKeyFn(), time.Hour, func(context.Context, eventbus.DomainEvent) error { return nil })
	lease, err := store.Begin(context.Background(), "welcome-email\x00user.registered:u5", time.Minute)
	if err != nil || lease.State != StateAcquired {
		t.Fatalf("seed consumer lease = %+v, %v", lease, err)
	}
	var calls atomic.Int32
	h := HTTPMiddleware(store, time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))
	if rec := doIdemAs(h, "welcome-email", http.MethodPost, "/orders", "user.registered:u5"); rec.Code != http.StatusCreated || calls.Load() != 1 {
		t.Fatalf("in-flight consumer key answered the request: status %d, calls %d; want 201 and 1", rec.Code, calls.Load())
	}
	if res, err := store.Begin(context.Background(), "welcome-email\x00user.registered:u5", time.Minute); err != nil || res.State != StateInFlight {
		t.Errorf("consumer lease after the request = %+v, %v; want it still in flight", res, err)
	}
}

// probeSpyStore counts Begin calls.
type probeSpyStore struct {
	*MemoryStore
	begun atomic.Int32
}

func (s *probeSpyStore) Begin(ctx context.Context, key string, ttl time.Duration) (BeginResult, error) {
	s.begun.Add(1)
	return s.MemoryStore.Begin(ctx, key, ttl)
}
