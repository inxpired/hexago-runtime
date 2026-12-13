package idempotency

import (
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

// A principal whose ID begins with NUL makes its legacy probe key spell a
// LIVE partitioned client key; the probe must be skipped so it cannot act as
// an existence oracle (or take a lease) on other principals' keys.
func TestBeginClientKey_NULPrefixedPrincipalCannotProbeTheClientNamespace(t *testing.T) {
	store := &probeSpyStore{MemoryStore: NewMemoryStore()}
	var calls atomic.Int32
	h := HTTPMiddleware(store, time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(201)
	}))
	doIdemAs(h, "alice", http.MethodPost, "/orders", "x")
	postWithKey(h, "z")
	for _, key := range []string{"u5:alicek1:x", "k1:z"} {
		c0, b0 := calls.Load(), store.begun.Load()
		rec := doIdemAs(h, "\x00client", http.MethodPost, "/orders", key)
		if rec.Code != 201 || calls.Load()-c0 != 1 || store.begun.Load()-b0 != 1 || rec.Header().Get(HTTPReplayedHeader) != "" {
			t.Fatalf("key %q: status %d, handler calls %d, Begin calls %d; want 201, 1, 1 (no probe into the live client namespace)",
				key, rec.Code, calls.Load()-c0, store.begun.Load()-b0)
		}
	}
}
