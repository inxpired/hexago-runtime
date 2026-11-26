// Package healthz provides a dependency-aware readiness primitive: a
// [Registry] that aggregates per-dependency health [Check]s and exposes
// them via an HTTP handler suitable for a `/readyz` endpoint.
//
// # Why a Registry
//
// The pre-#364 generated `/readyz` handler returned 200 as soon as the
// process bound its listener — useful as a "did the binary start?"
// signal but blind to whether the process can actually serve work.
// In production, a service that can't reach its database / NATS /
// upstream API should fail readiness so the orchestrator (k8s, ECS,
// nomad, etc.) routes traffic away until the dep recovers.
//
// This package models that with a [Registry] of [Check]s. Each Check
// names a dependency and exposes a [Check.Probe] method; the Registry's
// [Registry.Handler] iterates them on every request and aggregates the
// results into a JSON readiness response.
//
// # Design choices
//
//   - **Sequential probing (v1).** The Handler probes Checks one at a
//     time, not concurrently. Keeps the implementation small and the
//     timeout budget bounded. With N typical-of-Hexago-projects (1-3
//     deps: a database + maybe NATS + maybe an upstream), sequential is
//     within budget. Operators with many checks can move to concurrent
//     in a future revision.
//   - **Per-check timeout.** Each Probe receives a context with a
//     deadline of `now + ProbeTimeout` so a slow dep (e.g. a database
//     in failover) doesn't pin the readyz handler. The default is 5s;
//     override via [WithProbeTimeout].
//     A Probe that ignores its ctx is abandoned at the deadline and
//     reported failed; it cannot hang the handler.
//   - **Zero registered → 200.** A Registry with no Checks returns 200
//     OK. This preserves backwards-compat with the pre-#364 trivial
//     handler: operators who haven't wired any deps still get
//     "process is up" semantics, opt-in to dep-aware readiness by
//     calling [Registry.Register].
//   - **Concurrent-safe Register.** Operators sometimes register late
//     (e.g. after a connection-pool init that depends on env config).
//     The handler iterates a snapshot, so Register is safe to call
//     after the handler is wired into a mux.
//   - **Duplicate names allowed.** Operators may register the same
//     backend under different labels — e.g. `primary-db` +
//     `replica-db`. The aggregation lists each by its registered name;
//     the JSON `failed` array carries one entry per failing Check.
//
// # JSON shape
//
// Healthy (200):
//
//	{"status":"ready"}
//
// Unhealthy (503):
//
//	{"status":"not_ready","failed":[{"name":"db","error":"unavailable"}]}
//
// Content-Type is `application/json` on both paths.
//
// # Probe-error redaction (security)
//
// The `/readyz` endpoint is deliberately auth-exempt so orchestrators can
// reach it without a token — which means an unauthenticated caller sees the
// 503 body during a dependency outage. Raw driver errors embed internal
// topology: a pgx / mongo Ping to an unreachable host renders as e.g.
// `failed to connect to 'host=prod-db.internal user=appuser database=myapp':
// dial tcp 10.0.1.5:5432: connect: connection refused`. To keep that from
// leaking to unauthenticated callers, the [Registry.Handler] withholds each
// probe's raw error by default: the failing Check's NAME is always listed
// (operators still learn WHICH dependency is down) but the `error` field
// renders the fixed placeholder `"unavailable"`. Opt in to the full error
// with [WithProbeErrorDetail] when `/readyz` is served on a trusted-only
// surface (a separate internal management port, a mesh-gated route, etc.).
package healthz

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"
)

// DefaultProbeTimeout is the default per-Check timeout applied by
// [Registry.Handler]. 5 seconds covers the realistic baseline for a
// network-attached dep (Postgres / Mongo / NATS) on a healthy
// deployment; values much longer than this risk blocking the readyz
// handler past orchestrator probe budgets (k8s default
// `timeoutSeconds: 1`, often raised to 5-10).
const DefaultProbeTimeout = 5 * time.Second

// errProbeTimeout is the cancellation cause of the per-check context
// probeOne builds: the check ran out its probe timeout, as opposed to the
// readiness request (the parent) being cancelled.
var errProbeTimeout = errors.New("healthz: probe timeout exceeded")

// redactedProbeError is the placeholder written into the public `/readyz`
// JSON body in place of a failing probe's raw error string. The endpoint is
// deliberately auth-exempt (orchestrators reach it tokenless), and raw driver
// errors — e.g. a pgx / mongo Ping to an unreachable host — embed DSN
// components (host, user, database, IP, port). Withholding the raw error by
// default keeps that internal topology from leaking to unauthenticated
// callers; the failing Check's NAME is still listed so operators learn WHICH
// dependency is down. Opt in to the full error with [WithProbeErrorDetail].
const redactedProbeError = "unavailable"

// Check is the per-dependency probe contract. Probe is called per
// /readyz request; return nil for healthy, an error otherwise.
//
// Probe MUST honor ctx — the [Registry] passes a per-call timeout
// context so a slow dep doesn't pin the readyz handler. A Probe that
// blocks past the deadline still surfaces in the response: /readyz stops
// waiting at the deadline and reports the Check as failed with the
// context's error, while the Probe's goroutine is abandoned (it is not
// killed, and each such request leaks one goroutine until the Probe
// returns), so well-behaved Probes return ctx.Err() promptly.
type Check interface {
	// Name returns the identifier for this Check used in the JSON
	// response's `failed` array. Operators MAY register multiple
	// Checks with the same name (e.g. primary + replica DB labelled
	// distinctly) but a single name should be stable across requests
	// for a given Check instance — orchestrators and dashboards key
	// on it.
	Name() string

	// Probe returns nil when the dependency is healthy, an error
	// otherwise. Probe is called per /readyz request; Probe
	// implementations should be cheap (a single network roundtrip
	// is the typical shape — `db.PingContext`, `nc.Status`, etc.).
	Probe(ctx context.Context) error
}

// CheckFunc is a func adapter for [Check]. Useful for ad-hoc Checks
// that don't warrant their own type. The name is captured at adapter
// construction; the Probe func runs each request.
//
//	r.Register(healthz.CheckFunc("disk-space", func(ctx context.Context) error {
//	    return diskUsageBelow(ctx, 90)
//	}))
type checkFunc struct {
	name string
	fn   func(context.Context) error
}

// Name returns the label assigned when this checkFunc was created via CheckFunc.
func (c checkFunc) Name() string { return c.name }

// Probe calls the underlying probe function with the given context.
func (c checkFunc) Probe(ctx context.Context) error { return c.fn(ctx) }

// CheckFunc adapts a name + probe func into a [Check]. Use when a
// dedicated type is overkill for a one-line probe (e.g. an in-process
// state check or a scaffold-stamping helper).
func CheckFunc(name string, fn func(context.Context) error) Check {
	return checkFunc{name: name, fn: fn}
}

// Registry holds [Check] instances and serves them via the
// [Registry.Handler] HTTP handler. Concurrent-safe: [Registry.Register]
// is safe to call after Handler has been wired (operators sometimes
// register late, e.g. post-connection-pool-init).
//
// The zero value is not usable — call [NewRegistry].
type Registry struct {
	mu           sync.RWMutex
	checks       []Check
	probeTimeout time.Duration
	exposeErrors bool
}

// Option configures optional knobs on a [Registry]. Apply via
// [NewRegistry].
type Option func(*Registry)

// WithProbeTimeout sets the per-Check probe timeout. Applied uniformly
// across all registered Checks; per-Check override is a follow-up if
// usage shows a need for it. Non-positive values fall back to
// [DefaultProbeTimeout].
func WithProbeTimeout(d time.Duration) Option {
	return func(r *Registry) {
		if d > 0 {
			r.probeTimeout = d
		}
	}
}

// WithProbeErrorDetail makes [Registry.Handler] include each failing Check's
// full error string in the 503 JSON `failed` array. It is OFF by default.
//
// The `/readyz` handler is deliberately auth-exempt — orchestrators reach it
// without a token — so its 503 body is visible to unauthenticated callers
// during a dependency outage. Raw driver errors (e.g. a pgx / mongo Ping to
// an unreachable host) embed DSN components: host, user, database, IP, port.
// By default the handler withholds the raw error and renders the fixed
// placeholder `"unavailable"` instead, so internal topology never leaks to
// untrusted callers; the failing Check's NAME is always listed regardless, so
// operators still learn WHICH dependency is down.
//
// Enable this ONLY when `/readyz` is served on a trusted-only surface — a
// separate internal management port, a service-mesh-gated route, etc. — where
// the full error detail cannot reach untrusted callers.
func WithProbeErrorDetail() Option {
	return func(r *Registry) {
		r.exposeErrors = true
	}
}

// NewRegistry constructs an empty [Registry]. Default per-check probe
// timeout is [DefaultProbeTimeout]; override via [WithProbeTimeout].
func NewRegistry(opts ...Option) *Registry {
	r := &Registry{
		probeTimeout: DefaultProbeTimeout,
	}
	for _, opt := range opts {
		opt(r)
	}
	return r
}

// Register adds a Check to the registry. Subsequent /readyz requests
// include this Check's probe in the aggregation. Duplicate names are
// allowed (operators may register the same backend under different
// labels — e.g. `primary-db` + `replica-db`).
//
// Safe to call concurrently with in-flight Handler requests; the
// handler reads a snapshot under the read lock.
func (r *Registry) Register(c Check) {
	if c == nil {
		return
	}
	r.mu.Lock()
	r.checks = append(r.checks, c)
	r.mu.Unlock()
}

// Len reports the current number of registered Checks. Useful for
// tests and operator introspection.
func (r *Registry) Len() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.checks)
}

// failedCheck is the per-failure shape rendered into the JSON
// response. Exposed as an exported field set so test assertions can
// json.Unmarshal into the same shape without duplicating the schema.
type failedCheck struct {
	Name  string `json:"name"`
	Error string `json:"error"`
}

// readyzResponse is the JSON envelope. `Failed` is omitted when empty
// so the healthy path renders `{"status":"ready"}` exactly.
type readyzResponse struct {
	Status string        `json:"status"`
	Failed []failedCheck `json:"failed,omitempty"`
}

// Handler returns an http.HandlerFunc serving /readyz. On request:
//
//   - Iterate a snapshot of registered Checks
//   - Call each Check.Probe with a per-check timeout context
//     (parent: r.Context(); deadline: now + probeTimeout)
//   - On ALL pass: 200 OK + `{"status":"ready"}` JSON
//   - On ANY fail: 503 + JSON listing failed checks by name:
//     `{"status":"not_ready","failed":[{"name":"db","error":"unavailable"}]}`
//   - Zero registered checks: 200 OK (operator hasn't wired any deps;
//     trivial-pass preserves backwards-compat with pre-#364 behavior)
//
// The `error` field is REDACTED by default (rendered as the fixed
// placeholder `"unavailable"`): the endpoint is auth-exempt, and raw driver
// errors embed DSN host/user/db details that must not leak to unauthenticated
// callers. The failing Check's NAME is always included. Opt in to the full
// error string with [WithProbeErrorDetail] when `/readyz` is served on a
// trusted-only surface.
//
// Per-Check probes run sequentially (not concurrently) for v1 — keeps
// the implementation simple and bounded. Operators with N >> 5 checks
// can move to concurrent in a future revision.
//
// The handler is safe for concurrent invocation (operators do not need
// to serialize requests) and tolerant of [Registry.Register] calls
// arriving mid-flight; each request reads its own snapshot of the
// registered Checks.
func (r *Registry) Handler() http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		// Snapshot under the read lock so a concurrent Register
		// doesn't perturb our iteration. Slice header copy is
		// O(1). Safety: Register only ever appends, writing at
		// index >= snapshot len, while the handler iterates
		// [0:snapshotLen) — disjoint index ranges → race-free.
		// A future Register change that mutates below snapshotLen
		// (sort, dedup, replace-by-name) would break this and
		// require a deep-copy or a full write lock here.
		r.mu.RLock()
		snapshot := r.checks
		timeout := r.probeTimeout
		exposeErrors := r.exposeErrors
		r.mu.RUnlock()

		var failed []failedCheck
		for _, c := range snapshot {
			if err := probeOne(req.Context(), c, timeout); err != nil {
				// Redact the raw probe error by default: this body is
				// served on the auth-exempt /readyz endpoint, and driver
				// errors (pgx / mongo Ping) embed DSN host/user/db. The
				// Check NAME is always safe (an operator-chosen label).
				// WithProbeErrorDetail restores the full error for a
				// trusted-only readyz surface.
				errText := redactedProbeError
				if exposeErrors {
					errText = err.Error()
				}
				failed = append(failed, failedCheck{
					Name:  c.Name(),
					Error: errText,
				})
			}
		}

		w.Header().Set("Content-Type", "application/json")
		if len(failed) == 0 {
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(readyzResponse{Status: "ready"})
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(readyzResponse{
			Status: "not_ready",
			Failed: failed,
		})
	}
}

// probeOne runs c.Probe with a per-check timeout context and returns its
// error. The Probe runs in its own goroutine and probeOne selects on the
// context, so a Probe that ignores ctx and blocks cannot hold /readyz past the
// deadline: probeOne returns ctx.Err() (context.DeadlineExceeded, or Canceled
// when the request went away) and the stuck goroutine is abandoned, as the
// [Check] godoc documents (#5423). The result channel is buffered so the
// abandoned goroutine can finish later without blocking forever. A Probe panic
// is captured in the goroutine (an unrecovered panic there would kill the
// process) and re-raised in the caller's goroutine, where net/http recovers it
// exactly as it did when Probe ran inline. cancel() is deferred so it always
// runs, preventing a context timer leak.
//
// The per-check timeout carries the cause [errProbeTimeout], so a check can
// tell its own deadline (the dependency did not answer in time — a verdict)
// from a cancelled parent (the /readyz client went away — no verdict);
// [BreakerCheckWithPeerProbe] relies on it. ctx.Err() is unchanged:
// context.DeadlineExceeded either way.
func probeOne(parent context.Context, c Check, timeout time.Duration) (err error) {
	ctx, cancel := context.WithTimeoutCause(parent, timeout, errProbeTimeout)
	defer cancel()

	type result struct {
		err      error
		panicked bool
		panicVal any
	}
	done := make(chan result, 1)
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				done <- result{panicked: true, panicVal: rec}
			}
		}()
		done <- result{err: c.Probe(ctx)}
	}()

	select {
	case res := <-done:
		if res.panicked {
			panic(res.panicVal)
		}
		return res.err
	case <-ctx.Done():
		// Prefer a result that raced in with the deadline.
		select {
		case res := <-done:
			if res.panicked {
				panic(res.panicVal)
			}
			return res.err
		default:
		}
		return ctx.Err()
	}
}
