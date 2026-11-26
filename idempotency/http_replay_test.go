package idempotency

// http_replay_test.go — HTTPMiddleware over a TwoPhaseStore replays the
// recorded response of a COMPLETED request to a same-key retry (#5430),
// instead of answering 409. The 409 stays for an in-flight duplicate, a
// key reused for a different request, a non-replayable response and a
// store without the two-phase contract.

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/authn"
)

// lenStore is a Store whose entry count a test can read.
type lenStore interface {
	Store
	Len() int
}

// legacyMarkStore is a custom Store that predates TwoPhaseStore: it
// implements Mark, Releaser and Fencer only, so the middleware takes the
// mark-before-run path.
type legacyMarkStore struct{ inner *MemoryStore }

func newLegacyMarkStore() legacyMarkStore { return legacyMarkStore{inner: NewMemoryStore()} }

func (l legacyMarkStore) Mark(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	return l.inner.Mark(ctx, key, ttl)
}

func (l legacyMarkStore) Unmark(ctx context.Context, key string) error {
	return l.inner.Unmark(ctx, key)
}

func (l legacyMarkStore) MarkFenced(ctx context.Context, key string, ttl time.Duration) (bool, string, error) {
	return l.inner.MarkFenced(ctx, key, ttl)
}

func (l legacyMarkStore) UnmarkFenced(ctx context.Context, key, token string) error {
	return l.inner.UnmarkFenced(ctx, key, token)
}

func (l legacyMarkStore) Len() int { return l.inner.Len() }

// doIdem sends one request with the given method, target and
// Idempotency-Key through h and returns the recorded response.
func doIdem(h http.Handler, method, target, key string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	req.Header.Set(HTTPHeader, key)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// assertReplayed fails unless rec is a replay with the given status and
// body.
func assertReplayed(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int, wantBody string) {
	t.Helper()
	if rec.Code != wantStatus {
		t.Errorf("replay status = %d, want %d (body %q)", rec.Code, wantStatus, rec.Body.String())
	}
	if got := rec.Body.String(); got != wantBody {
		t.Errorf("replay body = %q, want %q", got, wantBody)
	}
	if got := rec.Header().Get(HTTPReplayedHeader); got != "true" {
		t.Errorf("%s = %q, want \"true\" on a replay", HTTPReplayedHeader, got)
	}
}

// assertConflict fails unless rec is the 409 with the given message and
// is NOT marked as a replay.
func assertConflict(t *testing.T, rec *httptest.ResponseRecorder, wantMsg string) {
	t.Helper()
	if rec.Code != http.StatusConflict {
		t.Errorf("status = %d, want 409 (body %q)", rec.Code, rec.Body.String())
	}
	if want := `{"error":"` + wantMsg + `"}`; rec.Body.String() != want {
		t.Errorf("body = %q, want %q", rec.Body.String(), want)
	}
	if got := rec.Header().Get(HTTPReplayedHeader); got != "" {
		t.Errorf("%s = %q on a 409; want it absent", HTTPReplayedHeader, got)
	}
}

// TestHTTPMiddleware_2xxCompletedDuplicateReplaysResponse is the #5430
// regression: a same-key retry of a completed 201 gets the original
// status, allow-listed headers and body back, marked as a replay, and the
// handler is not invoked again. Before the fix it got 409.
func TestHTTPMiddleware_2xxCompletedDuplicateReplaysResponse(t *testing.T) {
	var calls atomic.Int32
	h := HTTPMiddleware(NewMemoryStore(), time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Location", "/orders/x")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"x"}`))
	}))

	first := doBound(h, http.MethodPost, "/orders", "k-201")
	if first.Code != http.StatusCreated || first.Header().Get(HTTPReplayedHeader) != "" {
		t.Fatalf("first call = %d replayed=%q; want a fresh 201", first.Code, first.Header().Get(HTTPReplayedHeader))
	}
	for range 2 {
		dup := doBound(h, http.MethodPost, "/orders", "k-201")
		assertReplayed(t, dup, http.StatusCreated, `{"id":"x"}`)
		if got := dup.Header().Get("Content-Type"); got != "application/json" {
			t.Errorf("replayed Content-Type = %q, want application/json", got)
		}
		if got := dup.Header().Get("Location"); got != "/orders/x" {
			t.Errorf("replayed Location = %q, want /orders/x", got)
		}
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("handler calls = %d, want 1", n)
	}
}

// TestHTTPMiddleware_4xxCompletedDuplicateReplaysResponse: a completed
// non-transient 4xx (the client's own bad input) is replayed too.
func TestHTTPMiddleware_4xxCompletedDuplicateReplaysResponse(t *testing.T) {
	calls := 0
	h := HTTPMiddleware(NewMemoryStore(), time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"error":"name is required"}`))
	}))
	_ = doBound(h, http.MethodPost, "/orders", "k-422")
	assertReplayed(t, doBound(h, http.MethodPost, "/orders", "k-422"), http.StatusUnprocessableEntity, `{"error":"name is required"}`)
	if calls != 1 {
		t.Errorf("handler calls = %d, want 1", calls)
	}
}

// TestHTTPMiddleware_InFlightDuplicateStill409: while the first request
// is still running, a duplicate gets the 409 (nothing to replay yet);
// once it completes, the next duplicate gets the replay.
func TestHTTPMiddleware_InFlightDuplicateStill409(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	h := HTTPMiddleware(NewMemoryStore(), time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			close(started)
			<-release
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("made"))
	}))
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- doBound(h, http.MethodPost, "/orders", "k-flight") }()
	<-started
	assertConflict(t, doBound(h, http.MethodPost, "/orders", "k-flight"), "duplicate idempotency key")
	close(release)
	if first := <-done; first.Code != http.StatusCreated {
		t.Fatalf("first call = %d, want 201", first.Code)
	}
	assertReplayed(t, doBound(h, http.MethodPost, "/orders", "k-flight"), http.StatusCreated, "made")
	if n := calls.Load(); n != 1 {
		t.Errorf("handler calls = %d, want 1", n)
	}
}

// TestHTTPMiddleware_KeyReusedOnOtherPath409: one store serves every
// route, so a completed key presented to another path, method or query
// must never be answered with the first endpoint's response.
func TestHTTPMiddleware_KeyReusedOnOtherPath409(t *testing.T) {
	calls := 0
	h := HTTPMiddleware(NewMemoryStore(), time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("secret-order"))
	}))
	_ = doBound(h, http.MethodPost, "/orders?team=a", "k-reuse")
	for _, other := range []struct{ method, target string }{
		{http.MethodPost, "/payments?team=a"},
		{http.MethodPut, "/orders?team=a"},
		{http.MethodPost, "/orders?team=b"},
		{http.MethodPost, "/orders"},
	} {
		rec := doBound(h, other.method, other.target, "k-reuse")
		assertConflict(t, rec, "idempotency key already used for a different request")
		if strings.Contains(rec.Body.String(), "secret-order") {
			t.Errorf("%s %s leaked the first request's body", other.method, other.target)
		}
	}
	// The original request itself still replays.
	assertReplayed(t, doBound(h, http.MethodPost, "/orders?team=a", "k-reuse"), http.StatusCreated, "secret-order")
	if calls != 1 {
		t.Errorf("handler calls = %d, want 1", calls)
	}
}

// TestHTTPMiddleware_SetCookieNotReplayed: only allow-listed headers are
// replayed. Set-Cookie (session fixation), framing and arbitrary headers
// are dropped; the htmx HX-* headers and the security header survive.
func TestHTTPMiddleware_SetCookieNotReplayed(t *testing.T) {
	h := HTTPMiddleware(NewMemoryStore(), time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Set-Cookie", "session=abc")
		w.Header().Set("X-Internal-Trace", "t-1")
		w.Header().Set("HX-Trigger", "order-created")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<p>ok</p>"))
		w.Header().Set("Etag", `"late"`) // after commit: never sent, never recorded
	}))
	_ = doBound(h, http.MethodPost, "/orders", "k-hdr")
	dup := doBound(h, http.MethodPost, "/orders", "k-hdr")
	assertReplayed(t, dup, http.StatusOK, "<p>ok</p>")
	for _, name := range []string{"Set-Cookie", "X-Internal-Trace", "Etag"} {
		if got := dup.Header().Get(name); got != "" {
			t.Errorf("replayed %s = %q; want it dropped", name, got)
		}
	}
	for name, want := range map[string]string{
		"HX-Trigger":             "order-created",
		"X-Content-Type-Options": "nosniff",
		"Content-Type":           "text/html; charset=utf-8",
	} {
		if got := dup.Header().Get(name); got != want {
			t.Errorf("replayed %s = %q, want %q", name, got, want)
		}
	}
}

// TestHTTPMiddleware_OverCapOrFlushedNotReplayed409: a response the
// middleware cannot replay faithfully still completes the key (the
// handler never runs twice) but a duplicate gets the pre-#5430 409.
func TestHTTPMiddleware_OverCapOrFlushedNotReplayed409(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"body over MaxReplayBodyBytes": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			chunk := make([]byte, 64<<10)
			for written := 0; written <= MaxReplayBodyBytes; written += len(chunk) {
				_, _ = w.Write(chunk)
			}
		},
		"flushed response": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("data: 1\n\n"))
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Errorf("flush: %v", err)
			}
		},
	}
	for label, inner := range cases {
		t.Run(label, func(t *testing.T) {
			calls := 0
			h := HTTPMiddleware(NewMemoryStore(), time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				inner(w, r)
			}))
			if first := doBound(h, http.MethodPost, "/stream", "k-nr"); first.Code != http.StatusOK {
				t.Fatalf("first call = %d, want 200", first.Code)
			}
			assertConflict(t, doBound(h, http.MethodPost, "/stream", "k-nr"), "duplicate idempotency key")
			if calls != 1 {
				t.Errorf("handler calls = %d, want 1 (a non-replayable response still completes the key)", calls)
			}
		})
	}
}

// TestHTTPMiddleware_HijackedNotReplayed409: a handler that takes over the
// connection writes nothing through the middleware, so there is nothing
// to replay; the duplicate gets the 409 and the handler runs once.
func TestHTTPMiddleware_HijackedNotReplayed409(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(authOutside(HTTPMiddleware(NewMemoryStore(), time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 6\r\nConnection: close\r\n\r\nraw-ok")
		_ = buf.Flush()
	}))))
	defer srv.Close()
	post := func() (int, string) {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/ws", nil)
		req.Header.Set(HTTPHeader, "k-hijack")
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := post(); code != http.StatusOK || body != "raw-ok" {
		t.Fatalf("first call = %d %q, want the hijacker's raw 200", code, body)
	}
	if code, body := post(); code != http.StatusConflict || !strings.Contains(body, "duplicate idempotency key") {
		t.Fatalf("duplicate of a hijacked request = %d %q, want the 409", code, body)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("handler calls = %d, want 1", n)
	}
}

// TestHTTPMiddleware_ClientCancelAfterWriteStillCompletes: the lost-
// response case itself. The client goes away right after the handler
// wrote its 201; the recording must still land so the retry replays it.
func TestHTTPMiddleware_ClientCancelAfterWriteStillCompletes(t *testing.T) {
	calls := 0
	h := HTTPMiddleware(NewMemoryStore(), time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("charged"))
	}))
	ctx, cancel := context.WithCancel(context.Background())
	req := asTestUser(httptest.NewRequest(http.MethodPost, "/payments", nil).WithContext(ctx))
	req.Header.Set(HTTPHeader, "k-lost")
	cancelling := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(cancelAfterWrite{ResponseWriter: w, cancel: cancel}, r)
	})
	cancelling.ServeHTTP(httptest.NewRecorder(), req)
	if ctx.Err() == nil {
		t.Fatal("the request context was not cancelled by the test harness")
		return
	}
	assertReplayed(t, doBound(h, http.MethodPost, "/payments", "k-lost"), http.StatusCreated, "charged")
	if calls != 1 {
		t.Errorf("handler calls = %d, want 1 (the payment must not run twice)", calls)
	}
}

// cancelAfterWrite cancels the request context as soon as the response
// body is written: a client that hangs up once the bytes left.
type cancelAfterWrite struct {
	http.ResponseWriter
	cancel context.CancelFunc
}

func (c cancelAfterWrite) Write(b []byte) (int, error) {
	n, err := c.ResponseWriter.Write(b)
	c.cancel()
	return n, err
}

// TestHTTPMiddleware_ReplayNeverCrossesPrincipals: the store key is
// scoped by the authenticated user, so user B presenting user A's key
// runs its own request and never receives A's recorded response.
func TestHTTPMiddleware_ReplayNeverCrossesPrincipals(t *testing.T) {
	calls := map[string]int{}
	h := HTTPMiddleware(NewMemoryStore(), time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uid, _ := authn.UserIDFromContext(r.Context())
		calls[uid]++
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("order-of-" + uid))
	}))
	as := func(uid string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/orders", nil)
		req.Header.Set(HTTPHeader, "shared-key")
		req = req.WithContext(authn.WithUserID(req.Context(), uid))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	_ = as("alice")
	bob := as("bob")
	if bob.Code != http.StatusCreated || bob.Body.String() != "order-of-bob" || bob.Header().Get(HTTPReplayedHeader) != "" {
		t.Fatalf("bob with alice's key = %d %q replayed=%q; want bob's own fresh response", bob.Code, bob.Body.String(), bob.Header().Get(HTTPReplayedHeader))
	}
	assertReplayed(t, as("alice"), http.StatusCreated, "order-of-alice")
	assertReplayed(t, as("bob"), http.StatusCreated, "order-of-bob")
	if calls["alice"] != 1 || calls["bob"] != 1 {
		t.Errorf("handler calls = %v, want one per user", calls)
	}
}

// TestHTTPMiddleware_UnreplayableRecordsAnswer409: a completed recording
// this transport did not write as a replayable HTTP record — a legacy
// Mark value, a consumer-wrap completion (nil payload), a gRPC record, a
// garbled payload or another version — gets the pre-#5430 409. Every
// seed sits under the bound test user's key and, where it has one,
// carries that user's binding, so the 409 comes from the record itself
// and not from a missing principal (#5559).
func TestHTTPMiddleware_UnreplayableRecordsAnswer409(t *testing.T) {
	bound := httpPrincipal(testUser)
	fp := httpFingerprint(httptest.NewRequest(http.MethodPost, "/orders", nil))
	grpcRec := replayRecord{V: replayRecordVersion, K: replayKindGRPC, P: bound, FP: fp}.encode()
	futureRec := replayRecord{V: replayRecordVersion + 1, K: replayKindHTTP, P: bound, FP: fp, S: 200}.encode()
	seeds := map[string]func(*MemoryStore){
		"legacy mark": func(s *MemoryStore) { _, _ = s.Mark(context.Background(), seedKey, time.Hour) },
		"nil payload": func(s *MemoryStore) { completeWith(t, s, nil) },
		"gRPC record": func(s *MemoryStore) { completeWith(t, s, grpcRec) },
		"garbled":     func(s *MemoryStore) { completeWith(t, s, []byte("{not json")) },
		"newer version": func(s *MemoryStore) {
			completeWith(t, s, futureRec)
		},
	}
	for label, seed := range seeds {
		t.Run(label, func(t *testing.T) {
			store := NewMemoryStore()
			seed(store)
			calls := 0
			h := HTTPMiddleware(store, time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls++
				w.WriteHeader(http.StatusOK)
			}))
			assertConflict(t, doBound(h, http.MethodPost, "/orders", "k-seed"), "duplicate idempotency key")
			if calls != 0 {
				t.Errorf("handler ran %d times over a completed key; want 0", calls)
			}
		})
	}
	// Positive control: the same seeding with a valid bound record IS
	// replayed, so the 409s above are not an artifact of the seed key.
	t.Run("valid bound record replays", func(t *testing.T) {
		store := NewMemoryStore()
		completeWith(t, store, replayRecord{V: replayRecordVersion, K: replayKindHTTP, P: bound, FP: fp, S: http.StatusCreated, B: []byte("seeded")}.encode())
		h := HTTPMiddleware(store, time.Hour)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			t.Error("handler ran over a completed key")
		}))
		assertReplayed(t, doBound(h, http.MethodPost, "/orders", "k-seed"), http.StatusCreated, "seeded")
	})
}

// seedKey is the store key of Idempotency-Key "k-seed" sent by testUser:
// the partitioned client key (#5586), so the seeds reach the transport
// directly rather than through the legacy probe, which honours only client
// replay records (#5588).
var seedKey = clientKey{user: testUser, key: "k-seed"}.storeKey()

// completeWith records seedKey as completed with payload.
func completeWith(t *testing.T, s *MemoryStore, payload []byte) {
	t.Helper()
	seedCompleted(t, s, seedKey, payload)
}

// TestHTTPMiddleware_TwoPhaseStoreErrorsAre500: a Begin failure answers
// 500 without running the handler, like a Mark failure.
func TestHTTPMiddleware_TwoPhaseStoreErrorsAre500(t *testing.T) {
	calls := 0
	h := HTTPMiddleware(failingBeginStore{MemoryStore: NewMemoryStore()}, time.Hour)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		calls++
	}))
	rec := doBound(h, http.MethodPost, "/orders", "k-err")
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "idempotency store error") || calls != 0 {
		t.Fatalf("Begin error = %d %q calls=%d; want 500 store error and no handler run", rec.Code, rec.Body.String(), calls)
	}
}

// failingBeginStore is a TwoPhaseStore whose Begin always fails.
type failingBeginStore struct{ *MemoryStore }

func (failingBeginStore) Begin(context.Context, string, time.Duration) (BeginResult, error) {
	return BeginResult{}, io.ErrUnexpectedEOF
}

// TestHTTPMiddleware_LegacyStoreDuplicateStill409 pins the pre-#5430
// contract for a custom store without TwoPhaseStore: every duplicate
// within the TTL — after a 2xx or a 4xx — is a 409, never a replay; a
// 5xx, a retry-later 4xx and a panic still release the key.
func TestHTTPMiddleware_LegacyStoreDuplicateStill409(t *testing.T) {
	for _, code := range []int{http.StatusCreated, http.StatusOK, http.StatusBadRequest, http.StatusUnprocessableEntity} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			calls := 0
			h := HTTPMiddleware(newLegacyMarkStore(), time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls++
				w.WriteHeader(code)
				_, _ = w.Write([]byte("body"))
			}))
			_ = doBound(h, http.MethodPost, "/orders", "k-legacy")
			assertConflict(t, doBound(h, http.MethodPost, "/orders", "k-legacy"), "duplicate idempotency key")
			if calls != 1 {
				t.Errorf("handler calls = %d, want 1", calls)
			}
		})
	}
	for _, code := range []int{http.StatusInternalServerError, http.StatusServiceUnavailable, http.StatusRequestTimeout, http.StatusTooEarly, http.StatusTooManyRequests} {
		t.Run("releases "+http.StatusText(code), func(t *testing.T) {
			store := newLegacyMarkStore()
			calls := 0
			h := HTTPMiddleware(store, time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls++
				w.WriteHeader(code)
			}))
			_ = doBound(h, http.MethodPost, "/orders", "k-legacy")
			if store.Len() != 0 {
				t.Errorf("store.Len after %d = %d, want 0 (released)", code, store.Len())
			}
			_ = doBound(h, http.MethodPost, "/orders", "k-legacy")
			if calls != 2 {
				t.Errorf("handler calls = %d, want 2 (released key re-executes)", calls)
			}
		})
	}
	t.Run("releases on panic", func(t *testing.T) {
		store := newLegacyMarkStore()
		h := HTTPMiddleware(store, time.Hour)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }))
		func() {
			defer func() {
				if r := recover(); r != "boom" {
					t.Errorf("recovered %v, want the re-raised \"boom\"", r)
				}
			}()
			_ = doBound(h, http.MethodPost, "/orders", "k-legacy")
		}()
		if store.Len() != 0 {
			t.Errorf("store.Len after panic = %d, want 0 (released)", store.Len())
		}
	})
}

// TestHTTPMiddleware_TwoPhaseTransientAndPanicAbort: on the two-phase
// path a 5xx, a retry-later 4xx and a panic abort the lease, so nothing
// is recorded and the same-key retry runs the handler.
func TestHTTPMiddleware_TwoPhaseTransientAndPanicAbort(t *testing.T) {
	for _, code := range []int{http.StatusInternalServerError, http.StatusBadGateway, http.StatusRequestTimeout, http.StatusTooEarly, http.StatusTooManyRequests} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			store := NewMemoryStore()
			calls := 0
			h := HTTPMiddleware(store, time.Hour)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls++
				w.WriteHeader(code)
			}))
			_ = doBound(h, http.MethodPost, "/orders", "k-abort")
			if store.Len() != 0 {
				t.Errorf("store.Len after %d = %d, want 0 (lease aborted)", code, store.Len())
			}
			if rec := doBound(h, http.MethodPost, "/orders", "k-abort"); rec.Header().Get(HTTPReplayedHeader) != "" {
				t.Errorf("retry after %d was replayed; want a fresh run", code)
			}
			if calls != 2 {
				t.Errorf("handler calls = %d, want 2", calls)
			}
		})
	}
	t.Run("panic", func(t *testing.T) {
		store := NewMemoryStore()
		h := HTTPMiddleware(store, time.Hour)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }))
		func() {
			defer func() {
				if r := recover(); r != "boom" {
					t.Errorf("recovered %v, want the re-raised \"boom\"", r)
				}
			}()
			_ = doBound(h, http.MethodPost, "/orders", "k-abort")
		}()
		if store.Len() != 0 {
			t.Errorf("store.Len after panic = %d, want 0 (lease aborted)", store.Len())
		}
	})
}

// TestReplayableHeader pins the replay header allow-list.
func TestReplayableHeader(t *testing.T) {
	for name, want := range map[string]bool{
		"Content-Type": true, "content-type": true, "Location": true, "ETag": true, "Etag": true,
		"Cache-Control": true, "Vary": true, "Last-Modified": true, "Content-Language": true,
		"Content-Encoding": true, "X-Content-Type-Options": true,
		"HX-Trigger": true, "Hx-Redirect": true, "hx-reswap": true,
		"Set-Cookie": false, "Content-Length": false, "Date": false, "X-Request-Id": false,
		"Hx": false, "HX-": false, "Hxx-Thing": false,
	} {
		if got := replayableHeader(name); got != want {
			t.Errorf("replayableHeader(%q) = %v, want %v", name, got, want)
		}
	}
}
