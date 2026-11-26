// Built-in [Check] implementations for the dependency shapes Hexago
// projects most commonly use: a SQL database (sqlite / postgres /
// mysql via database/sql), a NATS connection, an upstream HTTP
// service, and a per-target circuit breaker.
//
// MongoDB has no builtin Check: this package does not depend on the mongo
// driver, so that consumers who do not use it do not carry it. Wire Mongo
// readiness with [CheckFunc] in the application, where the driver is
// already imported.
//
// S3 / object-store readiness has no builtin either: the storage package
// exposes only error sentinels, not a Port interface with a
// HeadBucket-equivalent. Wire it with [CheckFunc] from the application's
// own adapter package.

package healthz

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync/atomic"

	"github.com/nats-io/nats.go"

	"github.com/inxpired/hexago-runtime/resilience"
)

// httpGetCheckBodyLimit is the maximum number of bytes read from a
// non-2xx response body for inclusion in the error string. Keeps
// error messages operator-readable without unbounded memory use.
const httpGetCheckBodyLimit = 512

// SQLDBCheck wraps a [*sql.DB.PingContext] call. Use for any SQL
// backend bound through database/sql — sqlite (modernc.org/sqlite),
// postgres (jackc/pgx + database/sql adapter), mysql
// (go-sql-driver/mysql).
//
// PingContext is the canonical health probe for database/sql: it
// acquires a connection from the pool and round-trips a no-op against
// the server. A failure surfaces in the JSON `failed` array by the
// Check's NAME; the driver-formatted error (which can embed DSN
// host/user/db details) is withheld from the auth-exempt `/readyz` body
// by default — see [WithProbeErrorDetail] to include it on a
// trusted-only readyz surface.
//
// name is the label rendered in the JSON response — pick something
// operator-recognizable (e.g. `db`, `primary-db`, `orders-db`).
func SQLDBCheck(name string, db *sql.DB) Check {
	return CheckFunc(name, func(ctx context.Context) error {
		if db == nil {
			return errors.New("sql.DB is nil")
		}
		return db.PingContext(ctx)
	})
}

// NATSCheck wraps a [nats.Conn] status check. Returns nil iff the
// connection's [nats.Conn.Status] is [nats.CONNECTED]. Other states
// (RECONNECTING, CLOSED, DISCONNECTED, etc.) surface as an error
// naming the observed status — useful operator signal during
// broker-side incidents.
//
// nats.go reconnects automatically by default, so a transient blip
// during a NATS upgrade may flap RECONNECTING -> CONNECTED within
// seconds; orchestrators with `failureThreshold: 3` ride through
// short windows.
func NATSCheck(name string, nc *nats.Conn) Check {
	return CheckFunc(name, func(ctx context.Context) error {
		if nc == nil {
			return errors.New("nats.Conn is nil")
		}
		// Status() doesn't take a ctx — it's an in-process state
		// read, not a network call. Honor ctx anyway so a cancelled
		// caller observes cancellation rather than a stale status.
		if err := ctx.Err(); err != nil {
			return err
		}
		status := nc.Status()
		if status == nats.CONNECTED {
			return nil
		}
		// nats.Status.String() renders the same vocabulary as nats
		// client logs (DISCONNECTED / RECONNECTING / CLOSED / etc.),
		// so operators reading the readyz response see the same
		// status names they read in broker / client logs.
		return fmt.Errorf("nats not connected: status=%s", status)
	})
}

// BreakerCheck exposes a [resilience.Breaker]'s state as a readiness
// [Check]. Returns nil when the breaker is in the Closed state (normal
// serving); returns a non-nil error when the breaker is Open or HalfOpen
// so operators know a downstream dependency is sick.
//
// Wire alongside the peer's dial block in `cmd/app/main.go`:
//
//	ledgerBreaker, err := resilience.NewBreaker(resilience.BreakerConfig{})
//	if err != nil {
//		fmt.Fprintf(os.Stderr, "resilience breaker (ledger): %v\n", err)
//		os.Exit(1)
//	}
//	readyz.Register(healthz.BreakerCheck("ledger", ledgerBreaker))
//
// This bridges the gap between a tripped breaker (which makes every
// outbound call fail-fast with ErrBreakerOpen) and the /readyz endpoint
// (which orchestrators use to decide whether to route traffic to this
// replica). Without the bridge, /readyz returns 200 even when every
// call to the peer is blocked by an open breaker — a misleading
// "healthy" signal.
//
// Note: BreakerCheck surfaces the breaker's state at probe time. The
// state is determined by [resilience.Breaker.State], which does NOT
// drive the time-based Cooldown transition — only an admission
// ([resilience.Breaker.AllowToken]) does. A readyz probe hitting an open breaker does NOT advance it to
// HalfOpen; the transition happens on the next real outbound call.
//
// breaker may be nil — BreakerCheck returns an error in that case
// rather than panicking, consistent with the nil-guard pattern in
// [SQLDBCheck] and [NATSCheck].
func BreakerCheck(name string, breaker *resilience.Breaker) Check {
	return CheckFunc(name, func(ctx context.Context) error {
		if breaker == nil {
			return errors.New("breaker is nil")
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		state := breaker.State()
		if state == resilience.StateClosed {
			return nil
		}
		return fmt.Errorf("circuit breaker %s: state=%s", name, state)
	})
}

// BreakerCheckWithProbe is like [BreakerCheck] but also advances a
// HalfOpen breaker by calling [resilience.Breaker.AllowToken] (and
// [resilience.Breaker.RecordToken]) during the readiness probe. This
// prevents the orchestrator-deadlock described in issue #1037:
//
// # The orchestrator-deadlock problem
//
// [BreakerCheck] surfaces a HalfOpen state as 503. If an orchestrator
// routes ALL traffic away when it sees 503, no outbound application
// calls reach the peer, [resilience.Breaker.AllowToken] is never called,
// the cooldown cannot materialize, and the breaker is permanently
// trapped Open — even after the downstream peer has recovered.
//
// BreakerCheckWithProbe breaks the deadlock: the /readyz probe itself
// calls AllowToken() on a HalfOpen breaker to obtain the probe slot, then
// immediately records a success with that token. This counts as the single probe
// required by the HalfOpen → Closed transition, closing the breaker
// without waiting for a real application call.
//
// # When to use BreakerCheckWithProbe instead of BreakerCheck
//
// Use BreakerCheckWithProbe when the orchestrator's readinessProbe
// failure threshold (e.g. Kubernetes `readinessProbe.failureThreshold`)
// is low enough that a tripped breaker causes the replica to lose ALL
// traffic before the cooldown elapses. The probe advance ensures that
// at least one admit/record cycle runs per /readyz call, giving the
// breaker a path back to Closed even when all external traffic is
// drained.
//
// Use [BreakerCheck] when you want purely passive state observation —
// e.g. a monitoring-only check where advancing the breaker state from
// readyz side effects would be surprising.
//
// # Kubernetes failureThreshold guidance
//
// When using BreakerCheck (passive), set
// `readinessProbe.failureThreshold` high enough that the replica keeps
// receiving some traffic during the breaker's Cooldown period (default
// 30s). With Kubernetes' default `periodSeconds: 10` and
// `failureThreshold: 3`, the replica is marked unready after 30s of
// 503 responses — right at the Cooldown boundary, which means the race
// between "last outbound call trips the breaker" and "orchestrator
// drains traffic" is tight. Either raise failureThreshold (e.g. to 6
// for a 60s window), shorten BreakerConfig.Cooldown, or switch to
// [BreakerCheckWithPeerProbe] (the real-probe successor of this check, #5421).
//
// breaker may be nil — BreakerCheckWithProbe returns an error in that
// case rather than panicking, consistent with [BreakerCheck].
//
// Deprecated: the "probe" records a SYNTHETIC success with no outbound
// call, so the breaker of a peer that is still down closes every cooldown
// and /readyz turns green for a dead dependency (#5421). Use
// [BreakerCheckWithPeerProbe], which runs a real probe against the peer and
// records its outcome.
func BreakerCheckWithProbe(name string, breaker *resilience.Breaker) Check {
	return CheckFunc(name, func(ctx context.Context) error {
		if breaker == nil {
			return errors.New("breaker is nil")
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		// AllowToken both drives the time-based Open → HalfOpen transition
		// AND reports, on the returned token, whether this admission holds
		// the HalfOpen probe slot — decided under the same lock acquisition
		// (#5446; formerly AllowWithStateBefore, which closed the #2126
		// TOCTOU window the old separate State() + Allow() calls had).
		//
		//   - Closed: a non-probe token, err=nil → healthy; record nothing
		//     (a success would reset the failure accumulator).
		//   - Open, cooldown NOT elapsed: err=ErrBreakerOpen → not-ready.
		//   - Open, cooldown elapsed: transitions to HalfOpen and grants
		//     the probe slot (tok.Probe()). RecordToken(tok, true) →
		//     HalfOpen→Closed. The /readyz probe acts as the single
		//     outbound probe required by HalfOpen (breaks the
		//     orchestrator-deadlock, issue #1037).
		//   - HalfOpen, probe slot available: tok.Probe() → Closed.
		//   - HalfOpen, probe slot already taken: err=ErrBreakerOpen →
		//     not-ready. The application caller drives the transition on
		//     its own RecordToken.
		tok, allowErr := breaker.AllowToken()
		if allowErr != nil {
			// Open (cooldown not elapsed) or HalfOpen probe-in-flight.
			// Translate to a human-readable readiness error; don't use
			// the raw ErrBreakerOpen so the /readyz JSON names the peer.
			return fmt.Errorf("circuit breaker %s: %w", name, allowErr)
		}
		// Only record when this admission holds the probe slot: the
		// synthetic success drives HalfOpen→Closed. A Closed admission
		// is dropped unrecorded so failures accumulating below the
		// threshold survive.
		if tok.Probe() {
			breaker.RecordToken(tok, true)
		}
		return nil
	})
}

// ErrNoProbeTarget reports that a probe produced NO verdict about its peer
// because it has no target yet: [HTTPGetCheck] built with an empty URL and
// no peer-URL file configured, or a peer-URL file that does not exist (or
// is empty) yet (#5421). Errors from those paths satisfy
// errors.Is(err, ErrNoProbeTarget); their Error() text is unchanged ("url is
// empty", "peer url file … not readable yet: …"). A peer-URL file that
// exists but cannot be read (permissions, a directory) is NOT "no target":
// it is a failed probe (#5574).
//
// [BreakerCheckWithPeerProbe] treats such a probe as "nothing to probe" and
// keeps the synthetic-success posture of [BreakerCheckWithProbe] for it.
var ErrNoProbeTarget = errors.New("healthz: probe has no target configured")

// noTargetError is an error that reads exactly like the message it was
// built with but also matches [ErrNoProbeTarget] under errors.Is.
type noTargetError struct {
	msg   string
	cause error
}

// Error returns the original, unchanged message.
func (e *noTargetError) Error() string { return e.msg }

// Is reports a match against [ErrNoProbeTarget].
func (e *noTargetError) Is(target error) bool { return target == ErrNoProbeTarget }

// Unwrap keeps the underlying cause (e.g. the *fs.PathError of an unreadable
// peer-URL file) reachable through errors.Is / errors.As.
func (e *noTargetError) Unwrap() error { return e.cause }

// peerProbeLogger overrides the logger [BreakerCheckWithPeerProbe] warns on.
// nil (the default) means [slog.Default]. Tests swap it; production code
// never sets it.
var peerProbeLogger atomic.Pointer[slog.Logger]

// peerProbeLog returns the logger [BreakerCheckWithPeerProbe] warns on.
func peerProbeLog() *slog.Logger {
	if l := peerProbeLogger.Load(); l != nil {
		return l
	}
	return slog.Default()
}

// BreakerCheckWithPeerProbe is the real-probe successor of
// [BreakerCheckWithProbe] (#5421). Like it, the check reports the breaker on
// /readyz AND breaks the orchestrator-deadlock of issue #1037 by driving a
// HalfOpen breaker from the readiness probe itself; unlike it, the HalfOpen
// verdict comes from an actual call to the peer — probe — instead of a
// synthetic success, so a peer that is still down keeps its breaker Open
// (and /readyz 503) instead of closing it every cooldown.
//
// Per /readyz request:
//
//   - Closed: healthy. The check is passive — probe is NOT called and
//     nothing is recorded, so failures accumulating below the threshold
//     survive.
//   - Open before the cooldown, or HalfOpen with the probe slot already
//     taken by an application call: not ready (`circuit breaker <name>: …`).
//   - The admission grants the HalfOpen probe slot ([resilience.Token.Probe]):
//     probe(ctx) runs and its outcome is recorded with
//     [resilience.Breaker.RecordToken] — nil closes the breaker (healthy);
//     an error re-opens it for another cooldown and the check reports
//     `circuit breaker <name>: half-open probe failed: <err>`.
//   - probe reports [ErrNoProbeTarget] (no peer URL configured yet): there is
//     nothing to probe, so the check keeps the pre-#5421 behaviour — a
//     synthetic success that closes the breaker, preserving the #1037
//     deadlock break — and logs a WARN naming the breaker. The WARN fires
//     only when the probe slot was granted, i.e. at most once per cooldown
//     per breaker.
//   - The readiness request's own ctx is cancelled (the client went away)
//     or its own deadline passes while the probe runs (#5573): no verdict.
//     The slot is handed back with [resilience.Breaker.ReleaseToken] — the
//     breaker stays HalfOpen and the next /readyz probes again — and the
//     check returns the ctx error.
//   - The [Registry]'s per-check timeout ([DefaultProbeTimeout], applied by
//     the /readyz handler) expires while the probe runs: a peer failure,
//     recorded like any other probe error. The generated probe uses
//     [http.DefaultClient], so this timeout is its only deadline; reading
//     it as "no verdict" kept a black-holing peer's breaker HalfOpen and
//     made every /readyz wait out the timeout against it. A probe error
//     while ctx is still live (a client timeout of its own included) is a
//     peer failure too.
//   - A panicking probe records a failure (the slot is never leaked) and
//     the panic propagates.
//
// The generator wires probe as the Probe method of the peer's own
// `<stem>-liveness` [HTTPGetCheck], so the real probe hits the same
// /healthz URL (or HEXAGO_PEER_URL_FILE_<STEM> file, #4870) the sibling
// liveness check does:
//
//	readyz.Register(healthz.BreakerCheckWithPeerProbe("ledger", ledgerBreaker,
//		healthz.HTTPGetCheck("ledger-liveness", nil, cfg.LedgerHealthzURL).Probe))
//
// breaker and probe must be non-nil; either nil makes every probe return an
// error rather than panic, consistent with [BreakerCheck].
//
// Cooldown vs probe timeout (#5601): configure the breaker with
// [resilience.BreakerConfig].Cooldown >= [DefaultProbeTimeout] (or the
// [Registry]'s [WithProbeTimeout] if raised). The breaker re-grants a
// HalfOpen probe slot whose holder has not reported within one cooldown
// (the stale-probe re-grant, #5445); with a shorter cooldown the slot goes
// to a new generation before this check's timeout verdict lands, the
// breaker discards that verdict as stale, and a black-holing peer keeps
// the breaker HalfOpen with one probe per cooldown instead of re-opening
// it. The generated wiring uses the 30s default cooldown, so it is not
// affected. Nothing here clamps a shorter cooldown: the breaker is built
// by the caller, and a floor in [resilience.NewBreaker] would also change
// breakers that have no readiness probe.
func BreakerCheckWithPeerProbe(name string, breaker *resilience.Breaker, probe func(context.Context) error) Check {
	return CheckFunc(name, func(ctx context.Context) error {
		if breaker == nil {
			return errors.New("breaker is nil")
		}
		if probe == nil {
			return errors.New("peer probe is nil")
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		tok, allowErr := breaker.AllowToken()
		if allowErr != nil {
			return fmt.Errorf("circuit breaker %s: %w", name, allowErr)
		}
		if !tok.Probe() {
			// Closed: passive. Drop the non-probe token unrecorded.
			return nil
		}
		// This request holds the HalfOpen probe slot and MUST hand it back.
		// recorded guards the panic path: a panicking probe records a
		// failure (re-opening for a cooldown) before the panic propagates.
		recorded := false
		defer func() {
			if !recorded {
				breaker.RecordToken(tok, false)
			}
		}()
		probeErr := probe(ctx)
		recorded = true
		switch {
		case probeErr == nil:
			breaker.RecordToken(tok, true)
			return nil
		case errors.Is(probeErr, ErrNoProbeTarget):
			// Nothing to probe yet. Keep today's synthetic success so an
			// unset peer URL cannot pin the breaker (and /readyz) shut — the
			// #1037 deadlock — and say so.
			breaker.RecordToken(tok, true)
			peerProbeLog().WarnContext(ctx,
				"healthz: half-open breaker closed without a real probe: the peer probe has no target configured",
				"breaker", name, "err", probeErr.Error())
			return nil
		case ctx.Err() != nil && !errors.Is(context.Cause(ctx), errProbeTimeout):
			// The readiness request itself was cancelled (or its own
			// deadline passed) while the probe was in flight (#5573): the
			// probe's error says nothing about the peer. Give the probe
			// slot back without a verdict, as the transports do for a dead
			// caller ctx (#4205). The registry's per-check timeout
			// (errProbeTimeout, set by probeOne) is NOT this case: the
			// peer did not answer within the probe budget, which is a
			// failure (default below) — otherwise a black-holing peer
			// never re-opens the breaker and every /readyz waits out the
			// full timeout against it.
			breaker.ReleaseToken(tok)
			return ctx.Err()
		default:
			breaker.RecordToken(tok, false)
			return fmt.Errorf("circuit breaker %s: half-open probe failed: %w", name, probeErr)
		}
	})
}

// HTTPGetCheck performs a GET against url and returns nil iff the
// response status is 2xx. Use for upstream HTTP-API readiness
// (a payment processor's healthcheck endpoint, a search service, etc.).
//
// client may be nil — in that case [http.DefaultClient] is used. Pass
// a custom client to set a per-check transport timeout, custom auth,
// or proxy config; the registry's per-Check timeout is layered on top
// via the request context.
//
// On a non-2xx response the error includes the HTTP status code and
// up to [httpGetCheckBodyLimit] bytes of the response body. When the
// upstream is a Hexago service whose /readyz endpoint returns a JSON
// failure envelope (e.g.
// `{"status":"not_ready","failed":[{"name":"db","error":"unavailable"}]}`),
// including the body lets operators trace cascade failures without
// having to query each service in the chain separately. Note this
// captured body is placed into THIS Check's error string, which the
// Registry redacts from the public /readyz body by default — so the
// downstream detail is only re-exposed when this service is constructed
// with [WithProbeErrorDetail] (and the downstream envelope itself only
// carries raw error text when that peer opted in too).
//
// The response body is always drained-and-closed (success or failure)
// so this Check doesn't leak connections under keep-alive.
//
// # Cascade timeout warning
//
// When HTTPGetCheck is wired against a downstream service's /readyz
// and that service also uses HTTPGetCheck for its own downstream,
// each hop in the chain consumes its own [Registry] probe timeout
// (default [DefaultProbeTimeout] = 5s). A 3-service cascade
// (A → B → C) has a worst-case wall-clock of 3 × ProbeTimeout = 15s
// for A's /readyz. Use [WithProbeTimeout] with a shorter value
// (e.g. 1-2s) for cross-service checks, and set the Kubernetes
// readinessProbe.timeoutSeconds to at least N × per_hop_timeout.
//
// # Peer URL by file
//
// With an EMPTY url the check resolves its target lazily from the file
// named by HEXAGO_PEER_URL_FILE_<NAME> (see [peerURLFilePrefix]), at probe
// time rather than at construction (and re-read on every probe, so a peer
// restarted on a new port is followed without restarting this service
// (#5422)) — the port-file handshake inverted, for
// the two-services-that-name-each-other boot that no start order can
// otherwise satisfy (#4870). With no such variable the check keeps failing
// with "url is empty", as before.
func HTTPGetCheck(name string, client *http.Client, url string) Check {
	// fileMode: the check was built with an EMPTY url, so its target comes from
	// HEXAGO_PEER_URL_FILE_<NAME>. The file is re-read on EVERY probe (#5422):
	// a peer restarted on a new :0 port rewrites the file, and a URL memoised
	// at first resolution would leave /readyz 503 until this service restarted.
	// The read is one small os.ReadFile per probe period.
	fileMode := url == ""
	return CheckFunc(name, func(ctx context.Context) error {
		url := url
		if fileMode {
			var err error
			if url, err = peerURLFromFile(name); err != nil {
				// A peer not announced yet is a *noTargetError (no verdict,
				// #5421); any other read failure is a misconfiguration and
				// fails the probe (#5574).
				return err
			}
		}
		if url == "" {
			return &noTargetError{msg: "url is empty"}
		}
		c := client
		if c == nil {
			c = http.DefaultClient
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return fmt.Errorf("build request: %w", err)
		}
		resp, err := c.Do(req)
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			// Read up to httpGetCheckBodyLimit bytes of the error
			// body so cascade failures carry the downstream's
			// failure details (e.g. a Hexago /readyz JSON envelope).
			body, _ := io.ReadAll(io.LimitReader(resp.Body, httpGetCheckBodyLimit))
			if len(body) > 0 {
				return fmt.Errorf("http %d: %s", resp.StatusCode, body)
			}
			return fmt.Errorf("http %d", resp.StatusCode)
		}
		// Drain the success body so a body that fits within the cap
		// reaches EOF, letting http.Transport return the connection to
		// the idle pool for reuse on the next probe.
		//
		// The drain is capped at httpGetCheckBodyLimit bytes so a large
		// 200 body (e.g. a mis-wired /readyz that returns full HTML)
		// cannot stall the sequential probe loop for the whole
		// probeTimeout. This cap is a deliberate stall-prevention
		// tradeoff (issue #2002), NOT a reuse guarantee for large
		// bodies: a body larger than the cap is left partially read, so
		// the deferred Close hits http.Transport's early-close path and
		// that single connection is dropped rather than pooled. Reuse is
		// thus preserved for well-behaved small-body /readyz endpoints
		// and intentionally sacrificed for oversized ones — a fresh TCP
		// connection per probe is the accepted price for never hanging
		// the probe loop. The non-2xx path is capped the same way.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, httpGetCheckBodyLimit))
		return nil
	})
}

// peerURLFilePrefix is the environment prefix of the peer-URL-by-file
// handshake: HEXAGO_PEER_URL_FILE_<NAME> names a file whose contents are the
// URL an [HTTPGetCheck] constructed with an EMPTY url should probe. NAME is
// the check's name upper-cased with `-` → `_` and a trailing `-liveness` (or
// the legacy `-readyz`) removed, so the `orders-liveness` check the generator
// registers reads HEXAGO_PEER_URL_FILE_ORDERS. As with
// HEXAGO_PORT_FILE_<LABEL>, the as-given casing is consulted after the
// upper-cased form.
//
// It is the port-file handshake inverted (#4870): the port travels app → test
// by file; the peer's URL travels test → app by file. The file is read
// LAZILY — at every probe, never memoised (#5422) — and never at process start, so two services that
// each name the other can both bind :0 first; the test then collects both
// ports and writes both files, and the first /readyz after that resolves.
// Until the file exists the check fails with an error naming the path, so
// /readyz stays 503 exactly as it does for an empty URL.
const peerURLFilePrefix = "HEXAGO_PEER_URL_FILE_"

// peerURLEnvName derives the NAME suffix of peerURLFilePrefix from a check
// name: "orders-liveness" → "ORDERS", "payments-api" → "PAYMENTS_API".
func peerURLEnvName(checkName string) string {
	n := strings.TrimSuffix(strings.TrimSuffix(checkName, "-liveness"), "-readyz")
	return strings.ToUpper(strings.ReplaceAll(n, "-", "_"))
}

// peerURLFromFile returns the URL named by the check's peer-URL file, "" when
// no such env var is set (the caller then reports "url is empty" as before),
// and an error when the env var is set but no URL can be read.
//
// Only "the peer has not been announced yet" — the file does not exist, or
// is empty — matches [ErrNoProbeTarget] ("peer url file … not readable yet:
// …" / "… is empty"). Any other read failure (permission denied, the path is
// a directory, an I/O error) is a misconfiguration that no announcement will
// fix, so it is a plain error and the probe fails (#5574): mapping it to "no
// target" let [BreakerCheckWithPeerProbe] close the breaker with a synthetic
// success every cooldown while the peer was never probed.
func peerURLFromFile(checkName string) (string, error) {
	suffix := peerURLEnvName(checkName)
	path := os.Getenv(peerURLFilePrefix + suffix)
	if path == "" {
		path = os.Getenv(peerURLFilePrefix + checkName)
	}
	if path == "" {
		return "", nil
	}
	b, err := os.ReadFile(path) // #nosec G304 G703 -- path comes from the trusted operator/test env, the same trust scope as HEXAGO_PORT_FILE_<LABEL> in runtime/server/portfile.go
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", &noTargetError{msg: fmt.Sprintf("peer url file %s not readable yet: %v", path, err), cause: err}
	case err != nil:
		return "", fmt.Errorf("peer url file %s cannot be read: %w", path, err)
	}
	u := strings.TrimSpace(string(b))
	if u == "" {
		return "", &noTargetError{msg: fmt.Sprintf("peer url file %s is empty", path)}
	}
	return u, nil
}
