package idempotency

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/inxpired/hexago-runtime/authn"
)

// HTTPHeader is the request header [HTTPMiddleware] reads the
// idempotency key from. Matches the de facto industry convention
// (Stripe, GitHub, OpenAPI Initiative draft) so client SDKs that
// already implement Idempotency-Key plumbing work out of the box.
const HTTPHeader = "Idempotency-Key"

// maxKeyLen is the maximum allowed byte length of an Idempotency-Key
// header value. 255 matches Stripe's documented limit and is
// sufficient for UUID v4 (36 chars), ULID (26 chars), and most
// real-world idempotency key schemes. Longer keys are rejected with
// 400 Bad Request to prevent store-fill DoS by authenticated callers
// who could otherwise send keys up to net/http's 1 MB header cap
// (issue #2753).
const maxKeyLen = 255

// HTTPMiddleware returns a stdlib HTTP middleware that dedupes
// requests by [HTTPHeader] using Stripe-style idempotency semantics.
//
// # Two-phase stores: completed requests replay (#5430)
//
// When store implements [TwoPhaseStore] (the built-in [MemoryStore] and
// `idempotency/redisstore.Store` both do), the first request
// takes an in-flight lease (lasting ttl) on the key and the response it
// produces decides what a same-key retry gets. Replay is bound to the
// requesting principal (#5559, see Security below): only a request
// carrying an authenticated user has its response recorded, and only
// that same user's retry is answered with it.
//
//   - Header absent → pass-through to handler (opt-in per request)
//   - Invalid key (too long, control or invisible format characters) →
//     400 `{"error":"invalid idempotency key"}`; the store is not touched
//   - 2xx, 3xx or 4xx response (other than 408, 425 and 429) to an
//     AUTHENTICATED request → the response is RECORDED for the TTL
//     window, bound to that user: its status, the allow-listed headers
//     (Content-Type, Content-Language, Content-Encoding, Location, ETag,
//     Last-Modified, Cache-Control, Vary, X-Content-Type-Options and every
//     HX-* header) and a body of at most [MaxReplayBodyBytes]. The same
//     user's same-key retry with the same method, path and query gets
//     that response REPLAYED — same status, headers and body, plus
//     `Idempotent-Replayed: true` ([HTTPReplayedHeader]) — and the
//     handler is NOT invoked. This is what makes a retry after a LOST
//     response safe: a client (or a resilience.HTTPTransport retry, which
//     retries a POST only when it carries this header) whose first
//     attempt committed but never got its response receives the real
//     result instead of a 409.
//   - The same response to an UNAUTHENTICATED request (no user on the
//     context when HTTPMiddleware runs) → the key is completed but no
//     response is recorded; every same-key duplicate within the TTL gets
//     409 Conflict `{"error":"duplicate idempotency key"}`, the pre-#5430
//     answer, and the handler is NOT invoked — unless the route opted in
//     with [WithReplayPrincipal] and its extractor names a principal for
//     the request, which then records and replays like a user (#5562).
//   - 5xx, 408 Request Timeout, 425 Too Early or 429 Too Many Requests
//     (transient by definition, #5431), or a handler PANIC → the lease
//     is ABORTED so a same-key retry re-executes the handler; a panic is
//     re-raised for the outer recovery middleware (#1672).
//   - In-flight duplicate (the first request is still running) → 409
//     Conflict `{"error":"duplicate idempotency key"}`; handler NOT
//     invoked.
//   - Key reused by the same user for a DIFFERENT request (another
//     method, path or query) → 409 Conflict `{"error":"idempotency key
//     already used for a different request"}`; handler NOT invoked. One
//     store serves every route, so this guard is what stops one
//     endpoint's response being replayed for another. The request BODY
//     is not compared: a same-endpoint retry with a different body is
//     answered with the first request's response, never executed.
//   - Completed but NOT replayable → 409 Conflict `{"error":"duplicate
//     idempotency key"}`, the pre-#5430 answer: an unauthenticated
//     request (above), a record not bound to the requesting user (one
//     written before #5559 included), a body over MaxReplayBodyBytes, a
//     response recorded while the replay budget was used up (by default
//     the process keeps at most 64 MiB of live replay records, 4 MiB per
//     user, tunable with [WithReplayBudget]; the key is still completed),
//     a
//     flushed (streamed) or hijacked response, or a recording this
//     transport cannot replay (a legacy Mark value, a consumer-wrap or
//     gRPC completion, an undecodable payload).
//   - Store error → 500 `{"error":"idempotency store error"}`; handler
//     NOT invoked.
//   - After TTL expiry → treated as a fresh first call.
//
// The recording is written on a detached context (the [TwoPhaseStore]
// contract), so a client that disconnects right after the handler wrote
// its response — the lost-response case itself — still leaves a
// replayable record behind. Set-Cookie, Content-Length and Date are
// never replayed, and neither is any other header outside the
// allow-list (custom X-* headers, trailers).
//
// Security — a replay never crosses principals (#5559). When the request
// carries an authenticated user ([authn.UserIDFromContext]), the store
// key is scoped to that user AND the recorded response is bound to them;
// it is replayed only to a request authenticated as the same user. A
// request HTTPMiddleware cannot attribute to a user — an unauthenticated
// route, or an auth check wired INSIDE the wrapped handler, so the user
// is stamped only after this middleware ran — has a key shared by every
// caller presenting it, so its response is never recorded and a
// completed duplicate gets the 409, never another caller's response.
// Replay therefore needs the auth middleware that stamps the user to run
// OUTSIDE (before) HTTPMiddleware. That middleware is the application's own
// (this module ships none): it verifies the caller and stamps the id with
// [authn.WithUserID].
//
//	// requireUser verifies the bearer token with auth.ParseToken and
//	// calls next with authn.WithUserID(r.Context(), userID).
//	handler := requireUser(secret, idempotency.HTTPMiddleware(store, ttl)(mux))
//
// A record written before #5559 carries no binding and is never replayed.
//
// Opt-in replay without a user (#5562). A route whose callers are not end
// users — an internal route a service calls on its own behalf — can be
// declared single-principal with [WithReplayPrincipal]: its extractor
// names the principal of each request that has no user (for example the
// verified intersvcauth caller), and that request's response is recorded
// bound to it and replayed only to a retry the extractor names the same
// principal for. The store key stays the raw one, so a second principal
// presenting the same key gets the 409, never the first one's response.
// An extractor that returns "" or an error leaves the request unbound
// (served, not recorded, its duplicates answered 409); one that panics
// propagates before the store is touched. The option asserts the route
// has one principal per extractor value: never name a caller that
// forwards end users' requests. See WithReplayPrincipal. Default off.
//
// Security — a client key never reaches an event consumer's key (#5586).
// The key is stored in the client namespace, apart from the keys
// [ConsumerWrap] dedupes events by, so a request — even an
// unauthenticated one answered 401 — cannot complete a consumer's key or
// hold it in flight. On a [TwoPhaseStore], a fresh user-scoped key also
// checks its pre-#5586 shape once, so a request recorded before the
// upgrade still answers its retries (409, or its replay to the same user).
// Two kinds of key skip that check (#5588) and run again if retried within
// one TTL of the upgrade: an anonymous key, whose old shape is the raw
// client string an event dedup key looks like, and a key of a user named
// like a [ConsumerWrapNamed] handler built in this process, whose old
// shape is that handler's record (name\x00eventKey); answering from either
// would tell the client that an event was processed. A named handler that
// runs only in another process sharing the store is not known here, so a
// user who can choose an ID equal to its name can still learn that from a
// 409. A store without TwoPhaseStore has no such check: every retry of a
// request recorded before the upgrade runs again within one TTL.
//
// Security — no two client keys share an entry (#5561). Inside the
// client namespace the user ID, the gRPC caller and scope token, and the
// raw key are tagged and length-framed, so a user ID that spells a gRPC
// caller (or carries a NUL) cannot occupy another principal's key and
// stop its handler from running.
//
// # Legacy stores (mark-before-run)
//
// A store that does not implement TwoPhaseStore keeps the pre-#5430
// contract byte-for-byte:
//
//   - In-flight or completed duplicate within TTL → 409 Conflict with
//     `{"error":"duplicate idempotency key"}`; handler NOT invoked. No
//     response is replayed.
//   - 2xx / non-transient 4xx response → key stays recorded for the TTL.
//   - 5xx, 408, 425, 429 or a handler PANIC → key is RELEASED (un-marked)
//     so the client can retry the same key within the TTL and the
//     handler re-executes (#975). Release requires the store to
//     implement [Releaser]; stores that don't are silently skipped
//     (burn-on-error retained). When the store also implements [Fencer],
//     the release uses the fencing-token compare-and-delete instead of
//     the plain Releaser blind delete (issue #3989). A panic unwinds
//     before any WriteHeader, so the status check alone would miss it;
//     the release runs in a defer that fires on panic too and re-raises
//     it (issue #1672).
//   - Store error → 500 `{"error":"idempotency store error"}`.
//
// # Flush commits the status (#5931)
//
// A successful flush before any final status sends net/http's implicit
// 200, so the middleware records 200: a 503 the handler writes afterwards
// never reaches the client and does not release the key. The flushed
// response completes the key and, being streamed, is not replayed (a
// duplicate gets the 409 on a [TwoPhaseStore]; a legacy store answers 409
// as always). A flush that fails records nothing. A panic still releases
// the key, flushed or not. Success is what [http.ResponseController]
// reports for the writer underneath: an outer wrapper of your own whose
// Flush does nothing over a writer that cannot flush must also implement
// FlushError (as the writers of this module's middleware and httperr
// packages do), or the key is kept for a response that was never flushed.
//
// The behavior matrix matches the package-level documentation.
//
// Issue #350. Transient-failure fix: #975.
// Panic-release + streaming-passthrough hardening: #1672. Response
// replay: #5430; bound to the requesting principal: #5559.
func HTTPMiddleware(store Store, ttl time.Duration, opts ...ServerOption) func(http.Handler) http.Handler {
	if store == nil {
		panic("idempotency.HTTPMiddleware: store must not be nil")
	}
	cfg := newServerConfig(opts)
	budget := cfg.replayBudget()
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			key := r.Header.Get(HTTPHeader)
			if key == "" {
				// No key — opt-out per request. Pass through.
				next.ServeHTTP(w, r)
				return
			}
			// Sec #2753: reject keys that are too long or contain control
			// characters. Without this guard, authenticated callers can send
			// keys up to net/http's ~1 MB header cap and fill the backing
			// store (DoS). Control/null bytes stored verbatim also confuse
			// Redis and DB backends (binary-key footgun). Reject early with
			// 400 so the store never sees the malformed key.
			if !isValidKey(key) {
				writeJSONError(w, http.StatusBadRequest, "invalid idempotency key")
				return
			}
			// Scope idempotency keys per authenticated principal
			// to prevent cross-user replay (user B squatting user A's key).
			// When an authenticated user ID is present in ctx (stamped by
			// the application's auth middleware via authn.WithUserID), prefix the
			// STORAGE key with the user ID so that the same Idempotency-Key
			// header value maps to different store entries per principal.
			// Unauthenticated requests (no user ID in ctx) keep the raw key
			// for storage — same behavior as before this fix, no behavioral
			// regression.
			//
			// The raw client key (key, unchanged) is what gets stamped into
			// context. Downstream propagators (e.g. GRPCUnaryClientInterceptor)
			// must forward the raw key so the receiving service can scope it
			// independently using its own principal — forwarding the scoped
			// (user, rawKey) store key would leak the user-ID in plaintext
			// gRPC metadata and cause double-prefixing on the far side (the
			// receiving server would re-prefix an already-prefixed value,
			// so dedup never lands on the intended client key).
			rawKey := key
			ck := clientKey{key: key}
			// principal is the replay binding (#5559): non-empty only when
			// the store key is scoped to an authenticated user, or (below)
			// when an opt-in extractor declares the request's principal.
			// Otherwise the unscoped key is shared by every caller
			// presenting it, so a completed duplicate there is never
			// answered with the recorded response.
			principal := ""
			if uid, ok := authn.UserIDFromContext(r.Context()); ok {
				ck.user = uid
				principal = httpPrincipal(uid)
			}
			// #5430: a TwoPhaseStore records the completed response and
			// replays it to a same-key retry by the same principal. Stores
			// without the contract fall through to the mark-before-run path
			// below.
			//
			// #5586: the key a client chose lives in the client namespace,
			// apart from event-consumer keys, so no request can complete
			// or hold a consumer's dedup key. The TwoPhaseStore path still
			// honours a record written under a scoped pre-#5586 key (see
			// beginClientKey, #5588).
			if tp, ok := store.(TwoPhaseStore); ok {
				// #5562: a request with no user may still be bound to the
				// principal an explicit WithReplayPrincipal extractor names
				// for it. The store key stays the raw one.
				if principal == "" {
					if p := cfg.declaredPrincipal(r.Context()); p != "" {
						principal = httpDeclaredPrincipal(p)
					}
				}
				serveTwoPhaseHTTP(w, r, next, tp, ck, rawKey, principal, ttl, budget)
				return
			}
			storeKey := ck.storeKey()
			// markKey prefers the fenced Mark/Unmark contract (issue #3989)
			// when the configured store implements it: the token returned
			// here is presented back to releaseKey below so a stale/late
			// release can never clobber a different holder's active mark.
			// Stores that only implement the plain Releaser contract fall
			// back to the unfenced Mark/Unmark pair -- no regression.
			first, token, err := markKey(r.Context(), store, storeKey, ttl)
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, "idempotency store error")
				return
			}
			if !first {
				// Duplicate within TTL — short-circuit with 409.
				writeJSONError(w, http.StatusConflict, "duplicate idempotency key")
				return
			}

			// First call: stamp the RAW client key (not the scoped storage
			// key) onto the request context so downstream code (outbound gRPC
			// interceptors, service logic, etc.) can propagate it across
			// transport boundaries via [IdempotencyKeyFromContext] /
			// [GRPCUnaryClientInterceptor]. The receiver scopes independently.
			r = r.WithContext(ContextWithIdempotencyKey(r.Context(), rawKey))

			// Let the handler run, capturing its status code so we can
			// decide whether to release the key on 5xx.
			crw := &capturingResponseWriter{ResponseWriter: w}

			// The release decision runs in a defer so it fires on a
			// handler PANIC too, not just a clean 5xx return. A panic
			// unwinds out of next.ServeHTTP before any WriteHeader is
			// reached, so crw.status stays 0 and the outer Recover
			// middleware writes 500 to the ORIGINAL w (which crw never
			// observes). Treat a panic as a transient server failure
			// equivalent to a 5xx: release the key so the client's
			// same-key retry re-executes the handler. The defer MUST be
			// registered BEFORE next.ServeHTTP so it is in scope when the
			// handler panics.
			defer func() {
				rec := recover()
				// Stripe-style release: a 5xx return — or a panic
				// (status never written) — means a transient server
				// failure. Un-mark so a same-key retry within the TTL
				// re-executes the handler. 2xx and 4xx both leave the
				// key marked (success cached; a bad client request is
				// not worth retrying with the same input). A clean
				// return with no write is the documented implicit-200
				// (net/http writes 200 to the client) → cached, NOT
				// released — that is why status==0 alone does NOT
				// release; only a panic does.
				if rec != nil || releasesKey(crw.status) {
					// releaseKey uses the fenced compare-and-delete when the
					// store supports it (token was returned by the markKey
					// call above -- only a release that still presents the
					// current holder's token succeeds, issue #3989), falling
					// back to the plain Releaser blind delete otherwise.
					// storeKey is the principal-scoped composite used for
					// Mark; the release must use the same key so it targets
					// the correct Redis/memory entry.
					releaseKey(r.Context(), store, storeKey, token)
				}
				if rec != nil {
					// Re-panic so the outer Recover middleware still
					// converts the panic into a 500 for the client. This
					// layer only intercepts the panic to release the key;
					// it does not absorb it.
					panic(rec)
				}
			}()

			next.ServeHTTP(crw, r)
		})
	}
}

// serveTwoPhaseHTTP is the [TwoPhaseStore] path of [HTTPMiddleware]
// (#5430): Begin a lease on ck's client-namespace key (its pre-#5586
// shape is also checked for a record written before the partition; see
// [beginClientKey]), run the handler on an acquired lease
// and complete it (or Abort on a transient status or a panic); answer an
// in-flight duplicate with 409 and a completed one with its replayed
// response when the record is bound to principal, else 409.
//
// principal is the request's [principalBinding] ("" when the key is not
// scoped to a user, #5559). An unbound request's response is neither
// captured nor stored: the key completes with no payload, so a completed
// duplicate can only ever get the 409. A bound response is charged to
// budget; one that does not fit completes the key without it.
func serveTwoPhaseHTTP(w http.ResponseWriter, r *http.Request, next http.Handler, tp TwoPhaseStore, ck clientKey, rawKey, principal string, ttl time.Duration, budget *replayBudget) {
	fp := httpFingerprint(r)
	storeKey := ck.storeKey()
	res, err := beginClientKey(r.Context(), tp, ck, ttl)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "idempotency store error")
		return
	}
	switch res.State {
	case StateAcquired:
	case StateInFlight:
		writeJSONError(w, http.StatusConflict, "duplicate idempotency key")
		return
	case StateCompleted:
		writeHTTPDuplicate(w, res.Result, fp, principal)
		return
	default:
		writeJSONError(w, http.StatusInternalServerError, "idempotency store error")
		return
	}

	// Stamp the RAW client key for downstream propagation, exactly as the
	// mark-before-run path does (see HTTPMiddleware).
	r = r.WithContext(ContextWithIdempotencyKey(r.Context(), rawKey))
	crw := &capturingResponseWriter{ResponseWriter: w, capture: principal != ""}

	// The outcome runs in a defer so a handler PANIC aborts the lease too
	// (#1672): a panic unwinds before any WriteHeader, and the outer
	// Recover middleware writes its 500 to the ORIGINAL w, which crw never
	// observes. A transient status (5xx, 408, 425, 429 — releasesKey)
	// aborts as well, so a same-key retry re-executes. Everything else,
	// including a clean return with no write (net/http's implicit 200),
	// completes the key — recorded for replay when the request is
	// principal-bound. Complete and Abort ignore r's cancellation
	// (TwoPhaseStore contract), so a client that hung up after the
	// response was written still leaves the record behind.
	defer func() {
		rec := recover()
		if rec != nil || releasesKey(crw.status) {
			_ = tp.Abort(r.Context(), storeKey, res.Token)
		} else {
			// An unbound request completes with no payload (#5559); a
			// bound one records its response within the replay budget.
			var (
				payload []byte
				charge  *replayCharge
			)
			if principal != "" {
				payload, charge = budgetedPayload(budget, principal, crw.replayRecord(fp, principal), ttl)
			}
			// A Complete failure (a store error, or ErrLeaseLost after a
			// run that outlived the ttl lease) leaves the lease to
			// expire; nothing else can be done once the response is out.
			// No record holds the payload, so its replay charge goes
			// back. A store error after the write landed leaves that one
			// record uncharged: the budget under-counts rather than
			// holding a charge per failed Complete for the whole ttl.
			if err := tp.Complete(r.Context(), storeKey, res.Token, payload, ttl); err != nil {
				budget.refund(charge)
			}
		}
		if rec != nil {
			panic(rec) // re-raise for the outer Recover middleware
		}
	}()

	next.ServeHTTP(crw, r)
}

// writeHTTPDuplicate answers a same-key request whose key is already
// completed: the recorded response when the record is a replayable HTTP
// record bound to the requesting principal and written for the same
// request, else a 409.
//
// The principal check comes first (#5559): a request the record is not
// bound to — an unbound request, or any request meeting an unbound record
// — gets the plain duplicate 409 and learns nothing about the record, not
// even whether it was written for another endpoint.
func writeHTTPDuplicate(w http.ResponseWriter, result []byte, fp, principal string) {
	rec, ok := decodeReplayRecord(result)
	if !ok || rec.K != replayKindHTTP || !rec.boundTo(principal) {
		writeJSONError(w, http.StatusConflict, "duplicate idempotency key")
		return
	}
	if rec.FP != fp {
		writeJSONError(w, http.StatusConflict, "idempotency key already used for a different request")
		return
	}
	if rec.NR || rec.S < http.StatusOK || rec.S > 599 {
		writeJSONError(w, http.StatusConflict, "duplicate idempotency key")
		return
	}
	h := w.Header()
	for name, values := range rec.H {
		if replayableHeader(name) {
			h[name] = append([]string(nil), values...)
		}
	}
	h.Set(HTTPReplayedHeader, "true")
	w.WriteHeader(rec.S)
	if len(rec.B) > 0 {
		_, _ = w.Write(rec.B)
	}
}

// releasesKey reports whether a handler's final status is a transient
// failure that must un-mark the idempotency key so a same-key retry
// re-executes: every 5xx plus the retry-later 4xxs 408, 425 and 429
// (issue #5431). Other 4xx and all 2xx stay permanently recorded.
func releasesKey(status int) bool {
	switch status {
	case http.StatusRequestTimeout, http.StatusTooEarly, http.StatusTooManyRequests:
		return true
	}
	return status >= http.StatusInternalServerError
}

// capturingResponseWriter wraps http.ResponseWriter to capture the
// HTTP status code written by the wrapped handler. The status is used
// by HTTPMiddleware to decide whether to release the idempotency key
// after a transient server-side failure.
//
// If the handler never calls WriteHeader, status defaults to 200 (the
// same default http.ResponseWriter uses when Write, or a successful
// Flush, comes without an explicit header).
//
// On the [TwoPhaseStore] path (capture=true, #5430) it also records what
// a replay needs: the allow-listed headers as they stood when the status
// was committed, and the body up to [MaxReplayBodyBytes]. A larger body,
// a Flush or a Hijack marks the response not replayable.
type capturingResponseWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool

	capture  bool                // record the response for replay
	header   map[string][]string // allow-listed headers at commit time
	buf      bytes.Buffer        // body, up to MaxReplayBodyBytes
	overflow bool                // body exceeded MaxReplayBodyBytes
	streamed bool                // Flush or Hijack was called
}

// commit latches the final status and, when capturing, snapshots the
// allow-listed headers: net/http sends the header map as it stands at
// this moment, so later mutations never reach the client.
func (c *capturingResponseWriter) commit(code int) {
	c.status = code
	c.wroteHeader = true
	if c.capture {
		c.header = replayableHeaderSnapshot(c.Header())
	}
}

// replayRecord builds the HTTP replay record for the captured response,
// bound to principal. A handler that returned without writing is
// net/http's implicit 200 with whatever headers it set.
func (c *capturingResponseWriter) replayRecord(fp, principal string) replayRecord {
	if !c.wroteHeader {
		c.commit(http.StatusOK)
	}
	rec := replayRecord{V: replayRecordVersion, K: replayKindHTTP, P: principal, FP: fp, S: c.status}
	if c.overflow || c.streamed {
		rec.NR = true
		return rec
	}
	rec.H = c.header
	if c.buf.Len() > 0 {
		rec.B = c.buf.Bytes()
	}
	return rec
}

// WriteHeader captures the HTTP status code and delegates to the
// underlying ResponseWriter. Only the first final (≥200) WriteHeader
// call is captured; 1xx informational codes are forwarded but do not
// latch wroteHeader so that a subsequent 5xx still releases the
// idempotency key (issue #2589). Subsequent ≥200 calls are passed
// through without updating the captured status, matching net/http's
// documented behavior of ignoring multiple WriteHeader calls past the
// first final one.
func (c *capturingResponseWriter) WriteHeader(code int) {
	if code >= 100 && code < 200 {
		// Informational 1xx: forward to the underlying writer but do
		// not latch — the final status hasn't been decided yet.
		c.ResponseWriter.WriteHeader(code)
		return
	}
	if !c.wroteHeader {
		c.commit(code)
	}
	c.ResponseWriter.WriteHeader(code)
}

// Write delegates to the underlying ResponseWriter, recording an
// implicit 200 status when WriteHeader has not been called yet
// (matches net/http's implicit-200 behavior). When capturing, the bytes
// are also buffered for replay until the body exceeds
// [MaxReplayBodyBytes]; past that the buffer is dropped and the
// response is marked not replayable.
func (c *capturingResponseWriter) Write(b []byte) (int, error) {
	if !c.wroteHeader {
		c.commit(http.StatusOK)
	}
	if c.capture && !c.overflow {
		if c.buf.Len()+len(b) > MaxReplayBodyBytes {
			c.overflow = true
			c.buf = bytes.Buffer{}
		} else {
			c.buf.Write(b)
		}
	}
	return c.ResponseWriter.Write(b)
}

// Unwrap returns the wrapped ResponseWriter so [http.ResponseController]
// (Go 1.20+) can traverse this wrapper to reach optional interfaces
// (Flusher, Hijacker, ReaderFrom, deadline setters) implemented by the
// underlying writer. Without Unwrap, an SSE/WebSocket handler behind
// [HTTPMiddleware] loses streaming/hijacking because Go does not
// auto-promote methods declared on a concrete type behind an embedded
// interface — only the embedded interface's own methods are promoted.
func (c *capturingResponseWriter) Unwrap() http.ResponseWriter {
	return c.ResponseWriter
}

// Flush implements [http.Flusher] for direct call-sites that type-assert
// it. It is [capturingResponseWriter.FlushError] with the error dropped,
// so a no-op when no writer underneath can flush.
func (c *capturingResponseWriter) Flush() {
	_ = c.FlushError()
}

// FlushError flushes the underlying writer through
// [http.ResponseController], which also reaches a writer that only
// implements FlushError or only exposes Unwrap. It is the method
// http.ResponseController calls on this wrapper, and it returns the
// underlying error ([http.ErrNotSupported] when nothing can flush).
//
// A successful flush commits the response: when no final status was
// written yet, net/http sends 200 at that moment, so 200 is latched here
// too. A later WriteHeader(503) never reaches the client and must not
// release the idempotency key. A failed flush latches nothing.
func (c *capturingResponseWriter) FlushError() error {
	// A flushed response is streamed: a replay could not reproduce its
	// timing (SSE and friends), so it is recorded as not replayable.
	c.streamed = true
	err := http.NewResponseController(c.ResponseWriter).Flush()
	if err == nil && !c.wroteHeader {
		c.commit(http.StatusOK)
	}
	return err
}

// Hijack forwards to the embedded ResponseWriter when it implements
// [http.Hijacker], enabling WebSocket upgrades and other connection
// take-overs from handlers behind [HTTPMiddleware]. Returns
// [http.ErrNotSupported] when the underlying writer is not a Hijacker.
func (c *capturingResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if hj, ok := c.ResponseWriter.(http.Hijacker); ok {
		conn, rw, err := hj.Hijack()
		if err == nil {
			// After a hijack the handler owns the connection: nothing it
			// sends passes through this writer, so there is nothing to
			// replay.
			c.streamed = true
		}
		return conn, rw, err
	}
	return nil, nil, http.ErrNotSupported
}

// isValidKey reports whether key is acceptable as an idempotency key.
// Two conditions must hold:
//
//  1. Length (in bytes) must not exceed [maxKeyLen]. Without this cap an
//     authenticated caller can send a key up to net/http's ~1 MB header
//     limit, filling the backing store one key at a time (DoS).
//
//  2. Every rune must be a printable, non-control, non-format character
//     (no NUL, LF, CR, TAB, DEL, any other C0/C1 control, or any Unicode
//     Cf-category format character such as U+FEFF BOM / U+200B zero-width
//     space). Control bytes stored verbatim confuse Redis key semantics
//     and some SQL backends, and the null-byte separator used in the
//     principal-scoped store key (uid+"\x00"+key) can be weaponised to
//     craft collisions if the client key itself contains "\x00". Invisible
//     format characters are rejected so that two nominally-identical keys
//     differing only by an unseen BOM / zero-width rune cannot map to
//     distinct store entries and silently defeat dedup (issue #3303).
//
// The check is O(len(key)) but runs only when the header is present,
// which is rare relative to normal pass-through traffic.
func isValidKey(key string) bool {
	if len(key) > maxKeyLen {
		return false
	}
	// Fast-path: reject any byte that looks like a control character
	// without a full rune decode. This catches the common ASCII attack
	// bytes (NUL, LF, CR, TAB) cheaply.
	if strings.ContainsAny(key, "\x00\r\n\t") {
		return false
	}
	// Full Unicode pass: reject control characters and invalid UTF-8.
	for i := 0; i < len(key); {
		r, size := utf8.DecodeRuneInString(key[i:])
		if r == utf8.RuneError && size == 1 {
			// Invalid UTF-8 byte sequence.
			return false
		}
		if !utf8.ValidRune(r) || isDisallowedRune(r) {
			return false
		}
		i += size
	}
	return true
}

// isDisallowedRune reports whether r is a rune that must not appear in an
// idempotency key. Two Unicode categories are rejected:
//
//   - Control characters (Unicode Cc, via [unicode.IsControl]): C0
//     controls (U+0000–U+001F) NUL/BEL/BS/TAB/LF/VT/FF/CR/etc., DEL
//     (U+007F), and C1 controls (U+0080–U+009F). Stored verbatim these
//     confuse Redis key semantics and some SQL backends, and NUL can
//     collide with the "\x00" principal-scope separator.
//   - Format characters (Unicode Cf, via [unicode.Is]): the invisible
//     runes such as U+FEFF (BOM), U+200B (zero-width space), U+00AD (soft
//     hyphen), U+200D (zero-width joiner), and the bidi/directional marks.
//     These pass [utf8.ValidRune] yet are unseen: a client that
//     accidentally prepends a BOM to "order-123" produces a byte-distinct
//     key that maps to a SEPARATE store entry, silently defeating dedup
//     (issue #3303). No well-behaved client embeds an invisible format
//     character in an idempotency key, so rejecting the whole Cf category
//     has zero false-positive risk.
func isDisallowedRune(r rune) bool {
	return unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
}

// writeJSONError writes a small JSON response with the documented
// shape `{"error":"<msg>"}`. Inlined here (rather than calling out
// to httperr) to keep the idempotency package free of the
// dependency — idempotency is a leaf package and importing
// httperr would tangle the import graph.
//
// The message is encoded with [json.Marshal] rather than raw string
// concatenation so that any future caller passing an error-derived message
// that contains double-quotes or backslashes produces valid, injection-safe
// JSON (issue #2441, idem-http-02). All current callers pass hardcoded literals
// but the function signature accepts any string, so the safe path is correct
// by construction.
func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	// json.Marshal on a plain string is allocation-cheap and always succeeds
	// for valid UTF-8 (which all our callers produce); the error branch is
	// unreachable in practice but falls back to a minimal safe literal.
	enc, err := json.Marshal(msg)
	if err != nil {
		_, _ = w.Write([]byte(`{"error":"internal error"}`))
		return
	}
	_, _ = w.Write([]byte(`{"error":` + string(enc) + `}`))
}
