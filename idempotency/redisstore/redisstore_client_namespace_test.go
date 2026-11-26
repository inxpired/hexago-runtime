package redisstore_test

// redisstore_client_namespace_test.go — #5586 on the production store: a
// client's Idempotency-Key equal to an event consumer's dedup key must not
// complete that key in the shared Redis, and a record written under the
// pre-#5586 key still dedupes after the upgrade (#5588: unless the request
// is anonymous, or its principal is named like a ConsumerWrapNamed handler
// built in this process).

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/authn"
	"github.com/inxpired/hexago-runtime/eventbus"
	"github.com/inxpired/hexago-runtime/idempotency"
)

type settledEvent struct{ ID string }

func (settledEvent) EventName() string     { return "payment.settled" }
func (settledEvent) OccurredAt() time.Time { return time.Time{} }

func TestStore_ClientKeyCannotCompleteAConsumerKey(t *testing.T) {
	s, mr, _ := newTestStore(t)
	webhook := idempotency.HTTPMiddleware(s, 24*time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	req := httptest.NewRequest(http.MethodPost, "/webhook", nil)
	req.Header.Set(idempotency.HTTPHeader, "payment.settled:p-123")
	webhook.ServeHTTP(httptest.NewRecorder(), req)

	if mr.Exists("idem:payment.settled:p-123") {
		t.Fatal("the client request wrote the consumer's key")
	}
	ran := 0
	keyFn := idempotency.EventNamePlusFn(func(e eventbus.DomainEvent) string { return e.(settledEvent).ID })
	settle := idempotency.ConsumerWrap(s, keyFn, time.Hour, func(context.Context, eventbus.DomainEvent) error {
		ran++
		return nil
	})
	if err := settle(context.Background(), settledEvent{ID: "p-123"}); err != nil || ran != 1 {
		t.Fatalf("settlement ran %d time(s), err %v: a client's key suppressed the event", ran, err)
	}
}

// TestStore_PrePartitionClientRecords_5588: a user-scoped record under the
// pre-#5586 key shape still answers the duplicate: a bound client replay
// record is replayed to its user, and a payload-less completion (what
// every pre-#5430 build recorded a client key as) gets the 409. An
// anonymous key is not probed at all (#5588), so that request runs once.
func TestStore_PrePartitionClientRecords_5588(t *testing.T) {
	s, mr, _ := newTestStore(t)
	calls := 0
	h := idempotency.HTTPMiddleware(s, time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"o-1"}`))
	}))
	send := func(key string, user string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/orders", nil)
		req.Header.Set(idempotency.HTTPHeader, key)
		if user != "" {
			req = req.WithContext(authn.WithUserID(req.Context(), user))
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// A bound client replay record under the old shape: write one through
	// the middleware, then move it from its partitioned key to the legacy
	// key, as a pre-#5586 build would have stored it.
	if rec := send("k-bound", "alice"); rec.Code != http.StatusCreated || calls != 1 {
		t.Fatalf("seed request = %d (calls %d)", rec.Code, calls)
	}
	keys := mr.Keys()
	if len(keys) != 1 {
		t.Fatalf("store holds %q after one request; want exactly its record", keys)
	}
	val, err := mr.Get(keys[0])
	if err != nil {
		t.Fatal(err)
	}
	mr.Del(keys[0])
	if err := mr.Set("idem:alice\x00k-bound", val); err != nil {
		t.Fatal(err)
	}
	if rec := send("k-bound", "alice"); rec.Code != http.StatusCreated || rec.Header().Get(idempotency.HTTPReplayedHeader) != "true" || calls != 1 {
		t.Fatalf("retry of a pre-upgrade bound client record = %d replayed=%q (calls %d); want its replay", rec.Code, rec.Header().Get(idempotency.HTTPReplayedHeader), calls)
	}

	// Payload-less completions under the old shape.
	if err := mr.Set("idem:alice\x00k-before-upgrade", "C:"); err != nil {
		t.Fatal(err)
	}
	if err := mr.Set("idem:k-anon-before-upgrade", "C:"); err != nil {
		t.Fatal(err)
	}
	if rec := send("k-before-upgrade", "alice"); rec.Code != http.StatusConflict || calls != 1 {
		t.Fatalf("retry over a payload-less legacy record = %d (handler ran %d time(s) in all); want the duplicate 409 and no run", rec.Code, calls)
	}
	if rec := send("k-anon-before-upgrade", ""); rec.Code != http.StatusCreated || calls != 2 {
		t.Fatalf("retry of a pre-upgrade anonymous key = %d (handler ran %d time(s)); want it to run once (#5588)", rec.Code, calls)
	}
	if v, err := mr.Get("idem:alice\x00k-before-upgrade"); err != nil || v != "C:" {
		t.Errorf("legacy record after the request = %q, %v; the probe must leave it untouched", v, err)
	}
}

// TestStore_PrincipalNamedLikeAConsumerIsNotProbed_5588: on the production
// store, a user whose ID equals a ConsumerWrapNamed handler name built in
// this process, sending a processed event's dedup key, spells that
// consumer's record in the pre-#5586 shape. The probe is skipped for that
// principal, so the request runs (no 409 oracle) and the consumer's record
// is left exactly as it was.
func TestStore_PrincipalNamedLikeAConsumerIsNotProbed_5588(t *testing.T) {
	s, mr, _ := newTestStore(t)
	ran := 0
	keyFn := idempotency.EventNamePlusFn(func(e eventbus.DomainEvent) string { return e.(settledEvent).ID })
	notify := idempotency.ConsumerWrapNamed("h4-notify", s, keyFn, time.Hour, func(context.Context, eventbus.DomainEvent) error {
		ran++
		return nil
	})
	if err := notify(context.Background(), settledEvent{ID: "p-7"}); err != nil || ran != 1 {
		t.Fatalf("seed named consumer: ran %d err %v", ran, err)
		return
	}
	consumerKey := "idem:h4-notify\x00payment.settled:p-7"
	before, err := mr.Get(consumerKey)
	if err != nil {
		t.Fatalf("consumer record: %v", err)
		return
	}
	calls := 0
	h := idempotency.HTTPMiddleware(s, time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusCreated)
	}))
	req := httptest.NewRequest(http.MethodPost, "/orders", nil)
	req.Header.Set(idempotency.HTTPHeader, "payment.settled:p-7")
	req = req.WithContext(authn.WithUserID(req.Context(), "h4-notify"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated || calls != 1 {
		t.Fatalf("user named like a consumer, processed event key = %d (calls %d); want 201 and a run (a 409 is an event-existence oracle)", rec.Code, calls)
		return
	}
	if after, err := mr.Get(consumerKey); err != nil || after != before {
		t.Errorf("consumer record after the request = %q, %v; want it untouched (%q)", after, err, before)
	}
	if err := notify(context.Background(), settledEvent{ID: "p-7"}); err != nil || ran != 1 {
		t.Errorf("redelivery after the request: ran %d err %v; want the consumer's dedup to hold", ran, err)
	}
}
