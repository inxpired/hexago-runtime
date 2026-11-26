package healthz

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	natstest "github.com/nats-io/nats-server/v2/test"
	"github.com/nats-io/nats.go"

	"github.com/inxpired/hexago-runtime/resilience"
)

// TestSQLDBCheck_NilDB asserts the defensive nil-check: SQLDBCheck
// against a nil *sql.DB returns a non-panic error.
func TestSQLDBCheck_NilDB(t *testing.T) {
	c := SQLDBCheck("db", nil)
	if c.Name() != "db" {
		t.Errorf("Name: got %q, want %q", c.Name(), "db")
	}
	err := c.Probe(context.Background())
	if err == nil {
		t.Fatal("Probe with nil *sql.DB: got nil err, want non-nil")
	}
	if !strings.Contains(err.Error(), "nil") {
		t.Errorf("err: got %q, want containing 'nil'", err.Error())
	}
}

// TestSQLDBCheck_BadDSN asserts that a *sql.DB opened against an
// unreachable backend surfaces the driver error in Probe. We use a
// stub fake-driver registered via [registerFakeDriver] in TestMain
// so the test doesn't depend on a real database engine — the contract
// we're pinning is "PingContext error propagates", and a fake driver
// that returns a known error from Ping is sufficient.
func TestSQLDBCheck_PingError(t *testing.T) {
	db := sql.OpenDB(failingConnector{})
	defer db.Close()

	c := SQLDBCheck("db", db)
	err := c.Probe(context.Background())
	if err == nil {
		t.Fatal("Probe against failing connector: got nil err, want non-nil")
	}
	if !strings.Contains(err.Error(), "fake-driver-fail") {
		t.Errorf("err: got %q, want containing 'fake-driver-fail'", err.Error())
	}
}

// TestSQLDBCheck_PingSucceeds asserts the happy path — a *sql.DB whose
// Ping returns nil makes the Check return nil.
func TestSQLDBCheck_PingSucceeds(t *testing.T) {
	db := sql.OpenDB(succeedingConnector{})
	defer db.Close()

	c := SQLDBCheck("db", db)
	if err := c.Probe(context.Background()); err != nil {
		t.Errorf("Probe: got err=%v, want nil", err)
	}
}

// TestNATSCheck_NilConn asserts the defensive nil-check on nats.Conn.
func TestNATSCheck_NilConn(t *testing.T) {
	c := NATSCheck("nats", nil)
	if c.Name() != "nats" {
		t.Errorf("Name: got %q, want %q", c.Name(), "nats")
	}
	err := c.Probe(context.Background())
	if err == nil {
		t.Fatal("Probe with nil nats.Conn: got nil err, want non-nil")
	}
}

// TestNATSCheck_Connected smokes against the in-process NATS test
// server (same shape used by eventbus tests). A connected
// client returns nil from Probe.
func TestNATSCheck_Connected(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatalf("nats.Connect: %v", err)
	}
	defer nc.Close()

	c := NATSCheck("nats", nc)
	if err := c.Probe(context.Background()); err != nil {
		t.Errorf("Probe on connected NATS: got err=%v, want nil", err)
	}
}

// TestNATSCheck_ClosedConn asserts a closed nats.Conn surfaces as a
// non-nil error from Probe with the closed-status name in the error.
func TestNATSCheck_ClosedConn(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatalf("nats.Connect: %v", err)
	}
	nc.Close()

	c := NATSCheck("nats", nc)
	probeErr := c.Probe(context.Background())
	if probeErr == nil {
		t.Fatal("Probe on closed NATS: got nil err, want non-nil")
		return
	}
	if !strings.Contains(probeErr.Error(), "CLOSED") {
		t.Errorf("err: got %q, want containing 'CLOSED'", probeErr.Error())
	}
}

// TestNATSCheck_CtxCancelled asserts ctx cancellation is honored before
// the status read — a cancelled ctx returns ctx.Err() rather than a
// stale status read.
func TestNATSCheck_CtxCancelled(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatalf("nats.Connect: %v", err)
	}
	defer nc.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	c := NATSCheck("nats", nc)
	err = c.Probe(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Probe with cancelled ctx: got err=%v, want context.Canceled", err)
	}
}

// TestHTTPGetCheck_2xx asserts the happy path: an upstream returning
// 2xx makes the Check return nil.
func TestHTTPGetCheck_2xx(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := HTTPGetCheck("upstream", srv.Client(), srv.URL)
	if err := c.Probe(context.Background()); err != nil {
		t.Errorf("Probe against 200 server: got err=%v, want nil", err)
	}
}

// TestHTTPGetCheck_204 asserts that 2xx-but-not-200 (here: 204) also
// passes — operators sometimes return 204 No Content from healthchecks.
func TestHTTPGetCheck_204(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	c := HTTPGetCheck("upstream", srv.Client(), srv.URL)
	if err := c.Probe(context.Background()); err != nil {
		t.Errorf("Probe against 204 server: got err=%v, want nil", err)
	}
}

// TestHTTPGetCheck_503 asserts an upstream returning a 5xx surfaces
// as a non-nil error containing the status code.
func TestHTTPGetCheck_503(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	c := HTTPGetCheck("upstream", srv.Client(), srv.URL)
	err := c.Probe(context.Background())
	if err == nil {
		t.Fatal("Probe against 503 server: got nil err, want non-nil")
	}
	if !strings.Contains(err.Error(), "503") {
		t.Errorf("err: got %q, want containing '503'", err.Error())
	}
}

// TestHTTPGetCheck_NilClientUsesDefault asserts the documented contract:
// a nil *http.Client falls back to http.DefaultClient.
func TestHTTPGetCheck_NilClientUsesDefault(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := HTTPGetCheck("upstream", nil, srv.URL)
	if err := c.Probe(context.Background()); err != nil {
		t.Errorf("Probe with nil client: got err=%v, want nil", err)
	}
}

// TestHTTPGetCheck_EmptyURL asserts the defensive empty-URL check.
func TestHTTPGetCheck_EmptyURL(t *testing.T) {
	c := HTTPGetCheck("upstream", nil, "")
	err := c.Probe(context.Background())
	if err == nil {
		t.Fatal("Probe with empty URL: got nil err, want non-nil")
	}
}

// TestHTTPGetCheck_CtxCancelled asserts ctx cancellation is honored at
// the request level — a cancelled ctx aborts the GET.
func TestHTTPGetCheck_CtxCancelled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Block briefly so the request is in-flight when ctx
		// cancels. We don't actually need it to complete.
		time.Sleep(500 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()

	c := HTTPGetCheck("upstream", srv.Client(), srv.URL)
	err := c.Probe(ctx)
	if err == nil {
		t.Fatal("Probe with short-deadline ctx: got nil err, want non-nil")
	}
}

// TestHTTPGetCheck_NonOKBodyIncludedInError asserts the cascade-visibility
// property: when the upstream returns a non-2xx response with a body
// (e.g. a Hexago /readyz failure envelope), the error string includes
// the body so operators reading the caller's /readyz can trace the
// root cause without querying the downstream service directly.
//
// This property is load-bearing for multi-service cascade debugging —
// see issue #577.
func TestHTTPGetCheck_NonOKBodyIncludedInError(t *testing.T) {
	const downstreamBody = `{"status":"not_ready","failed":[{"name":"charlie-db","error":"connection refused"}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(downstreamBody))
	}))
	defer srv.Close()

	c := HTTPGetCheck("bravo", srv.Client(), srv.URL)
	err := c.Probe(context.Background())
	if err == nil {
		t.Fatal("Probe against 503+body server: got nil err, want non-nil")
	}
	if !strings.Contains(err.Error(), "503") {
		t.Errorf("err missing status code; got %q", err.Error())
	}
	if !strings.Contains(err.Error(), "charlie-db") {
		t.Errorf("err missing downstream failure detail; got %q", err.Error())
	}
}

// TestHTTPGetCheck_B16CascadeReadyz_TwoHop is an end-to-end regression
// for the B16 multi-service-readyz-cascade scenario. It wires:
//
//   - charlie-mock: a Registry with a controllable failing Check.
//   - bravo-mock: a Registry with an HTTPGetCheck pointing at charlie-mock.
//
// Asserts: when charlie-mock is unhealthy, bravo-mock's /readyz also
// returns 503, and bravo-mock's error message includes charlie-mock's
// failure details (cascade visibility).
//
// Both registries are constructed WithProbeErrorDetail so the cascade
// DETAIL propagates end-to-end — under the redact-by-default security model
// (issue #3343) the raw error is withheld from the public body at each hop,
// so detail-level cascade visibility is a trusted-only-surface opt-in. The
// STATUS cascade (503 → 503) still holds by default; that half is asserted
// by TestHTTPGetCheck_B16CascadeReadyz_TwoHop_RedactsByDefault below.
func TestHTTPGetCheck_B16CascadeReadyz_TwoHop(t *testing.T) {
	// Charlie registry — one controllable check.
	charlieRegistry := NewRegistry(WithProbeTimeout(200*time.Millisecond), WithProbeErrorDetail())
	charlieHealthy := true
	charlieRegistry.Register(CheckFunc("charlie-db", func(ctx context.Context) error {
		if !charlieHealthy {
			return errors.New("charlie db connection refused")
		}
		return nil
	}))
	charlieSrv := httptest.NewServer(charlieRegistry.Handler())
	defer charlieSrv.Close()

	// Bravo registry — HTTPGetCheck targeting charlie's /readyz.
	bravoRegistry := NewRegistry(WithProbeTimeout(500*time.Millisecond), WithProbeErrorDetail())
	bravoRegistry.Register(HTTPGetCheck("charlie", charlieSrv.Client(), charlieSrv.URL+"/readyz"))

	// Step 1: charlie healthy → bravo healthy.
	charlieHealthy = true
	bravoRR := httptest.NewRecorder()
	bravoReq := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	bravoRegistry.Handler()(bravoRR, bravoReq)
	if bravoRR.Code != http.StatusOK {
		t.Errorf("step1 bravo status: got %d, want 200 (charlie healthy)", bravoRR.Code)
	}

	// Step 2: charlie unhealthy → bravo should cascade 503.
	charlieHealthy = false
	bravoRR = httptest.NewRecorder()
	bravoReq = httptest.NewRequest(http.MethodGet, "/readyz", nil)
	bravoRegistry.Handler()(bravoRR, bravoReq)
	if bravoRR.Code != http.StatusServiceUnavailable {
		t.Errorf("step2 bravo status: got %d, want 503 (charlie unhealthy)", bravoRR.Code)
	}
	// Bravo's error string must carry charlie's failure details.
	bravoBody := bravoRR.Body.String()
	if !strings.Contains(bravoBody, "charlie") {
		t.Errorf("step2 bravo body missing 'charlie'; got: %s", bravoBody)
	}
	if !strings.Contains(bravoBody, "charlie db connection refused") {
		t.Errorf("step2 bravo body missing charlie failure detail; got: %s", bravoBody)
	}

	// Step 3: charlie recovers → bravo recovers.
	charlieHealthy = true
	bravoRR = httptest.NewRecorder()
	bravoReq = httptest.NewRequest(http.MethodGet, "/readyz", nil)
	bravoRegistry.Handler()(bravoRR, bravoReq)
	if bravoRR.Code != http.StatusOK {
		t.Errorf("step3 bravo status: got %d, want 200 (charlie recovered)", bravoRR.Code)
	}
}

// TestHTTPGetCheck_B16CascadeReadyz_TwoHop_RedactsByDefault pins the
// redact-by-default half of the #3343 contract in a two-hop cascade: with
// NO WithProbeErrorDetail on either registry, the STATUS cascade still
// works (charlie 503 → bravo 503) so orchestrators route traffic away, but
// charlie's raw failure DETAIL never reaches bravo's public body — the
// only cross-hop signal is charlie's Check NAME, not the driver error text.
func TestHTTPGetCheck_B16CascadeReadyz_TwoHop_RedactsByDefault(t *testing.T) {
	charlieRegistry := NewRegistry(WithProbeTimeout(200 * time.Millisecond))
	charlieRegistry.Register(CheckFunc("charlie-db", func(ctx context.Context) error {
		return errors.New("charlie db connection refused host=charlie.internal")
	}))
	charlieSrv := httptest.NewServer(charlieRegistry.Handler())
	defer charlieSrv.Close()

	bravoRegistry := NewRegistry(WithProbeTimeout(500 * time.Millisecond))
	bravoRegistry.Register(HTTPGetCheck("charlie", charlieSrv.Client(), charlieSrv.URL+"/readyz"))

	bravoRR := httptest.NewRecorder()
	bravoReq := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	bravoRegistry.Handler()(bravoRR, bravoReq)

	// Status cascade still fires by default.
	if bravoRR.Code != http.StatusServiceUnavailable {
		t.Errorf("bravo status: got %d, want 503 (status cascade must hold by default)", bravoRR.Code)
	}
	bravoBody := bravoRR.Body.String()
	// Detail must NOT leak: neither charlie's raw error text nor its internal host.
	for _, leak := range []string{"connection refused", "charlie.internal", "charlie db"} {
		if strings.Contains(bravoBody, leak) {
			t.Errorf("charlie failure detail %q leaked into bravo's public body: %s", leak, bravoBody)
		}
	}
}

// TestHTTPGetCheck_BodyLimitRespected asserts that a very large non-2xx
// body is truncated at httpGetCheckBodyLimit bytes, preventing the error
// string from growing without bound.
func TestHTTPGetCheck_BodyLimitRespected(t *testing.T) {
	// A body larger than httpGetCheckBodyLimit (512 bytes).
	largeBody := make([]byte, httpGetCheckBodyLimit*4)
	for i := range largeBody {
		largeBody[i] = 'x'
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write(largeBody)
	}))
	defer srv.Close()

	c := HTTPGetCheck("big-upstream", srv.Client(), srv.URL)
	err := c.Probe(context.Background())
	if err == nil {
		t.Fatal("Probe against 500 server: got nil err, want non-nil")
	}
	// Error must include status code.
	if !strings.Contains(err.Error(), "500") {
		t.Errorf("err missing status code; got %q", err.Error())
	}
	// Error body portion must be at most httpGetCheckBodyLimit bytes.
	// The full error is "http 500: <body>" — body portion starts after ": ".
	const prefix = "http 500: "
	if idx := strings.Index(err.Error(), prefix); idx >= 0 {
		bodyPart := err.Error()[idx+len(prefix):]
		if len(bodyPart) > httpGetCheckBodyLimit {
			t.Errorf("body in error exceeds limit %d: got %d bytes", httpGetCheckBodyLimit, len(bodyPart))
		}
	}
}

// --- helpers ---

// startTestNATS spins up an in-process NATS server bound to a random
// loopback port. Mirrors the helper in eventbus/nats_test.go;
// kept package-local so the healthz test suite is self-contained.
func startTestNATS(t *testing.T) (url string, shutdown func()) {
	t.Helper()
	srv := natstest.RunRandClientPortServer()
	if !srv.ReadyForConnections(2 * time.Second) {
		srv.Shutdown()
		t.Fatal("NATS test server not ready in 2s")
	}
	return srv.ClientURL(), func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	}
}

// TestBreakerCheck_NilBreaker asserts the defensive nil-check: BreakerCheck
// against a nil *resilience.Breaker returns a non-panic error.
func TestBreakerCheck_NilBreaker(t *testing.T) {
	c := BreakerCheck("peer", nil)
	if c.Name() != "peer" {
		t.Errorf("Name: got %q, want %q", c.Name(), "peer")
	}
	err := c.Probe(context.Background())
	if err == nil {
		t.Fatal("Probe with nil breaker: got nil err, want non-nil")
	}
	if !strings.Contains(err.Error(), "nil") {
		t.Errorf("err: got %q, want containing 'nil'", err.Error())
	}
}

// TestBreakerCheck_ClosedReturnNil asserts that a breaker in Closed state
// (the normal serving state) reports the dependency as healthy.
func TestBreakerCheck_ClosedReturnsNil(t *testing.T) {
	b, err := resilience.NewBreaker(resilience.BreakerConfig{})
	if err != nil {
		t.Fatalf("NewBreaker: %v", err)
	}
	// Freshly constructed breaker is Closed.
	if b.State() != resilience.StateClosed {
		t.Fatalf("expected Closed state, got %s", b.State())
	}

	c := BreakerCheck("peer", b)
	if err := c.Probe(context.Background()); err != nil {
		t.Errorf("Probe for Closed breaker: got err=%v, want nil", err)
	}
}

// TestBreakerCheck_OpenReturnsError asserts that a tripped (Open) breaker
// surfaces as a readiness failure. This is the load-bearing property:
// an Open breaker means the downstream is sick; /readyz should reflect that.
func TestBreakerCheck_OpenReturnsError(t *testing.T) {
	// Use a single-failure threshold so we can trip easily.
	b, err := resilience.NewBreaker(resilience.BreakerConfig{
		FailureThreshold: 1,
		RollingWindow:    5 * time.Second,
		Cooldown:         30 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewBreaker: %v", err)
	}
	// Trip the breaker: Allow + Record(false) → Open after 1 failure.
	recordOutcome(t, b, false)
	if b.State() != resilience.StateOpen {
		t.Fatalf("expected Open state after failure, got %s", b.State())
	}

	c := BreakerCheck("ledger", b)
	probeErr := c.Probe(context.Background())
	if probeErr == nil {
		t.Fatal("Probe for Open breaker: got nil err, want non-nil")
		return
	}
	// Error should name both the peer and the state so operators can
	// diagnose from the /readyz JSON without looking at logs.
	if !strings.Contains(probeErr.Error(), "ledger") {
		t.Errorf("err should name the peer; got %q", probeErr.Error())
	}
	if !strings.Contains(probeErr.Error(), "open") {
		t.Errorf("err should name the state; got %q", probeErr.Error())
	}
}

// TestBreakerCheck_CtxCancelledReturnsError asserts that a cancelled context
// is honoured even when the breaker is Closed — the check should propagate
// ctx.Err(), not return nil for a "healthy" breaker on a dead context.
func TestBreakerCheck_CtxCancelledReturnsError(t *testing.T) {
	b, err := resilience.NewBreaker(resilience.BreakerConfig{})
	if err != nil {
		t.Fatalf("NewBreaker: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel immediately

	c := BreakerCheck("peer", b)
	if probeErr := c.Probe(ctx); probeErr == nil {
		t.Fatal("Probe with cancelled ctx: got nil err, want ctx.Err()")
	} else if !errors.Is(probeErr, context.Canceled) {
		t.Errorf("Probe with cancelled ctx: got %v, want context.Canceled", probeErr)
	}
}

// ===== BreakerCheckWithProbe tests =====

// TestBreakerCheckWithProbe_NilBreaker mirrors the nil-guard test for
// BreakerCheck: BreakerCheckWithProbe against a nil breaker must
// return a non-panic error (not panic).
func TestBreakerCheckWithProbe_NilBreaker(t *testing.T) {
	c := BreakerCheckWithProbe("peer", nil)
	if c.Name() != "peer" {
		t.Errorf("Name: got %q, want %q", c.Name(), "peer")
	}
	if err := c.Probe(context.Background()); err == nil {
		t.Fatal("Probe with nil breaker: got nil err, want non-nil")
	}
}

// TestHTTPGetCheck_LargeSuccessBodyBounded is the regression test for
// issue #2002: the 2xx body drain path used io.Copy(io.Discard, resp.Body)
// without a size limit, while the non-2xx path was already capped at
// httpGetCheckBodyLimit bytes via io.LimitReader. A large 200 body could
// block the sequential probe loop for the entire probeTimeout while
// draining. The fix applies io.LimitReader to the 2xx drain path as well.
//
// This test asserts that the Probe completes (doesn't hang) against a
// server returning a 200 with a body much larger than the limit, and that
// the check still reports success (2xx is healthy regardless of body size).
func TestHTTPGetCheck_LargeSuccessBodyBounded(t *testing.T) {
	// Body larger than httpGetCheckBodyLimit by a factor of 100.
	const bodySize = httpGetCheckBodyLimit * 100
	large := make([]byte, bodySize)
	for i := range large {
		large[i] = 'a'
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(large)
	}))
	defer srv.Close()

	// Use a short deadline to catch any unbounded-drain hang quickly.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c := HTTPGetCheck("big-ok", srv.Client(), srv.URL)
	err := c.Probe(ctx)
	if err != nil {
		t.Errorf("Probe against large-body 200 server: got err %v, want nil", err)
	}
}

// TestBreakerCheckWithProbe_ClosedReturnsNil asserts that a Closed
// breaker is still reported as healthy (no behavioral change from
// BreakerCheck on the common/happy path).
func TestBreakerCheckWithProbe_ClosedReturnsNil(t *testing.T) {
	b, err := resilience.NewBreaker(resilience.BreakerConfig{})
	if err != nil {
		t.Fatalf("NewBreaker: %v", err)
	}
	c := BreakerCheckWithProbe("peer", b)
	if err := c.Probe(context.Background()); err != nil {
		t.Errorf("Probe for Closed breaker: got err=%v, want nil", err)
	}
	// State must still be Closed (no side-effect on Closed path).
	if b.State() != resilience.StateClosed {
		t.Errorf("breaker state after Closed probe: got %s, want Closed", b.State())
	}
}

// TestBreakerCheckWithProbe_OpenReturnsError asserts that an Open
// breaker is still reported as not-ready (same behaviour as
// BreakerCheck on the fully-open path).
func TestBreakerCheckWithProbe_OpenReturnsError(t *testing.T) {
	b, err := resilience.NewBreaker(resilience.BreakerConfig{
		FailureThreshold: 1,
		RollingWindow:    5 * time.Second,
		Cooldown:         30 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewBreaker: %v", err)
	}
	// Trip the breaker.
	recordOutcome(t, b, false)
	if b.State() != resilience.StateOpen {
		t.Fatalf("expected Open after failure, got %s", b.State())
	}

	c := BreakerCheckWithProbe("ledger", b)
	probeErr := c.Probe(context.Background())
	if probeErr == nil {
		t.Fatal("Probe for Open breaker: got nil err, want non-nil")
		return
	}
	if !strings.Contains(probeErr.Error(), "open") {
		t.Errorf("err should name the Open state; got %q", probeErr.Error())
	}
}

// TestBreakerCheckWithProbe_HalfOpen_AdvancesToClosed is the
// load-bearing test for issue #1037. When the breaker is in HalfOpen,
// a call to BreakerCheckWithProbe.Probe must:
//   - call Allow() to take the probe slot
//   - call Record(true) to advance HalfOpen → Closed
//   - return nil (the /readyz endpoint returns 200 after the advance)
//
// This is the mitigation for the orchestrator-deadlock: if the
// orchestrator routes all traffic away on 503, no application call
// ever fires Allow(), so the breaker is permanently trapped Open.
// The readyz probe itself acts as the single probe required by the
// HalfOpen state.
//
// BreakerConfig.now is an unexported field so this test cannot inject
// a fake clock from outside the resilience package. Instead we use a
// very short Cooldown (20ms) and real time.Sleep to cross the
// Open → HalfOpen boundary deterministically.
func TestBreakerCheckWithProbe_HalfOpen_AdvancesToClosed(t *testing.T) {
	shortCooldown := resilience.BreakerConfig{
		FailureThreshold: 1,
		RollingWindow:    5 * time.Second,
		Cooldown:         20 * time.Millisecond, // short so the test is fast
	}
	b, err := resilience.NewBreaker(shortCooldown)
	if err != nil {
		t.Fatalf("NewBreaker: %v", err)
	}

	// Trip to Open.
	recordOutcome(t, b, false)
	if b.State() != resilience.StateOpen {
		t.Fatalf("expected Open, got %s", b.State())
	}

	// Wait for the Cooldown to elapse so the next Allow() materializes
	// the HalfOpen transition.
	time.Sleep(30 * time.Millisecond)

	// At this point Allow() would transition to HalfOpen.
	// BreakerCheckWithProbe should: Allow() → get nil (HalfOpen probe
	// slot), then Record(true) → Closed, then return nil.
	c := BreakerCheckWithProbe("peer", b)
	if probeErr := c.Probe(context.Background()); probeErr != nil {
		t.Errorf("Probe on HalfOpen breaker: got err=%v, want nil (probe advances to Closed)", probeErr)
	}

	// The breaker must now be Closed — the probe acted as the HalfOpen
	// single-probe, closing the circuit.
	if b.State() != resilience.StateClosed {
		t.Errorf("breaker state after HalfOpen probe: got %s, want Closed", b.State())
	}
}

// TestBreakerCheckWithProbe_CtxCancelledReturnsError ensures that a
// cancelled context is honoured even when the breaker is Closed.
func TestBreakerCheckWithProbe_CtxCancelledReturnsError(t *testing.T) {
	b, err := resilience.NewBreaker(resilience.BreakerConfig{})
	if err != nil {
		t.Fatalf("NewBreaker: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	c := BreakerCheckWithProbe("peer", b)
	if probeErr := c.Probe(ctx); probeErr == nil {
		t.Fatal("Probe with cancelled ctx: got nil err, want ctx.Err()")
	} else if !errors.Is(probeErr, context.Canceled) {
		t.Errorf("Probe with cancelled ctx: got %v, want context.Canceled", probeErr)
	}
}

// TestBreakerCheckWithProbe_ClosedDoesNotResetFailureAccumulator is
// the regression for issue #1983.
//
// BreakerCheckWithProbe.Probe MUST NOT reset the breaker's failure
// accumulator when the breaker is in the Closed state.  Before the
// fix, the probe called Allow() (which returns nil for a Closed
// breaker) then unconditionally called Record(true).  Record(true)
// in Closed state resets the failures slice, so accumulating failures
// below the threshold were silently erased on every readyz probe —
// the breaker could never trip while /readyz was being polled.
//
// The property asserted: after N Allow()+Record(false) calls that
// build up the failure accumulator (but have not yet hit the
// threshold), running M readyz probes does NOT reset that count; the
// N+1th failure still trips the breaker as expected.
func TestBreakerCheckWithProbe_ClosedDoesNotResetFailureAccumulator(t *testing.T) {
	const failureThreshold = 3
	b, err := resilience.NewBreaker(resilience.BreakerConfig{
		FailureThreshold: failureThreshold,
		RollingWindow:    5 * time.Second,
		Cooldown:         30 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewBreaker: %v", err)
	}

	// Accumulate threshold-1 failures so the breaker is Closed but
	// primed — one more failure should trip it.
	for range failureThreshold - 1 {
		recordOutcome(t, b, false)
	}
	if b.State() != resilience.StateClosed {
		t.Fatalf("expected Closed after %d failures, got %s", failureThreshold-1, b.State())
	}

	// Run several readyz probes — these must NOT reset the failure counter.
	c := BreakerCheckWithProbe("peer", b)
	for i := range 5 {
		if probeErr := c.Probe(context.Background()); probeErr != nil {
			t.Errorf("probe %d: got unexpected err=%v (breaker should be Closed)", i, probeErr)
		}
		if b.State() != resilience.StateClosed {
			t.Fatalf("probe %d: breaker transitioned out of Closed unexpectedly: %s", i, b.State())
		}
	}

	// Now fire the threshold-th failure — it must trip the breaker.
	// If the probes above reset the counter, this will NOT trip (the
	// counter would have been reset to 0 each time), and the test fails.
	recordOutcome(t, b, false)

	if b.State() != resilience.StateOpen {
		t.Errorf("breaker should be Open after %d total failures + %d probes, got %s (probes reset the accumulator)",
			failureThreshold, 5, b.State())
	}
}

// TestBreakerCheckWithProbe_UsesAtomicAllowWithStateBefore is the
// regression test for issue #2126 (TOCTOU / zombie-HalfOpen).
//
// Before the fix, BreakerCheckWithProbe called State() + Allow() as two
// separate lock acquisitions. A racing goroutine could win the probe slot
// between those two calls and call Record(true), closing the breaker back
// to StateClosed. BreakerCheckWithProbe's Allow() would then see a Closed
// breaker (nil), but stateBefore would still be StateOpen from the prior
// State() call — causing it to call Record(true) on a Closed breaker and
// reset the failure accumulator.
//
// The fix: decide "does this admission hold the probe slot" atomically
// with the admission itself under one lock — AllowWithStateBefore, and now
// AllowToken's Token.Probe (#5446). This test drives the exact
// race scenario deterministically (no goroutines needed — the race is
// replayed sequentially by constructing the post-race state directly) and
// asserts the accumulator is NOT reset.
func TestBreakerCheckWithProbe_UsesAtomicAllowWithStateBefore(t *testing.T) {
	const failureThreshold = 3

	b, err := resilience.NewBreaker(resilience.BreakerConfig{
		FailureThreshold: failureThreshold,
		RollingWindow:    5 * time.Second,
		Cooldown:         20 * time.Millisecond, // short for determinism
	})
	if err != nil {
		t.Fatalf("NewBreaker: %v", err)
	}

	// Trip to Open.
	for range failureThreshold {
		recordOutcome(t, b, false)
	}
	if b.State() != resilience.StateOpen {
		t.Fatalf("expected Open; got %s", b.State())
	}

	// Wait for Cooldown so next Allow() transitions to HalfOpen.
	time.Sleep(30 * time.Millisecond)

	// Simulate the racing goroutine winning the probe slot BEFORE the
	// readyz probe runs: its admission transitions Open→HalfOpen and takes
	// the probe slot, then it records success → breaker closes
	// (HalfOpen→Closed).
	recordOutcome(t, b, true)

	if b.State() != resilience.StateClosed {
		t.Fatalf("expected Closed after racing probe; got %s", b.State())
	}

	// Accumulate threshold-1 failures — the breaker is primed but not tripped.
	// These must survive the subsequent readyz probe without being wiped.
	for range failureThreshold - 1 {
		recordOutcome(t, b, false)
	}
	if b.State() != resilience.StateClosed {
		t.Fatalf("expected Closed after %d failures; got %s", failureThreshold-1, b.State())
	}

	// Now the readyz probe runs. With the old two-lock code, the probe would
	// have observed StateOpen from the now-resolved State() call and then
	// Allow() would return nil (Closed breaker). The stale stateBefore=Open
	// would cause Record(true) → accumulator wiped. With the atomic admission
	// the token is a non-probe Closed token, so nothing is recorded.
	c := BreakerCheckWithProbe("peer", b)
	if probeErr := c.Probe(context.Background()); probeErr != nil {
		t.Errorf("Probe on Closed breaker: got err=%v, want nil", probeErr)
	}
	if b.State() != resilience.StateClosed {
		t.Fatalf("breaker must remain Closed after probe; got %s", b.State())
	}

	// Now fire the threshold-th failure. It MUST trip the breaker.
	// If the zombie-HalfOpen bug were present, the probe above would have
	// wiped the accumulator → this failure would be count=1, not count=3,
	// and the breaker would stay Closed.
	recordOutcome(t, b, false)

	if b.State() != resilience.StateOpen {
		t.Errorf("breaker must be Open after %d total failures (TOCTOU fix: accumulator was NOT reset by probe); got %s",
			failureThreshold, b.State())
	}
}

// The peer-URL-by-file handshake (#4870): an HTTPGetCheck built with an
// empty url resolves its target from HEXAGO_PEER_URL_FILE_<NAME> lazily, at
// probe time, so two services that each name the other can both bind :0
// before either URL is known.
func TestHTTPGetCheck_PeerURLFile(t *testing.T) {
	// Serial: t.Setenv.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	// No env, no url: unchanged safe-by-default.
	t.Setenv("HEXAGO_PEER_URL_FILE_ORDERS", "")
	c := HTTPGetCheck("orders-liveness", srv.Client(), "")
	if err := c.Probe(context.Background()); err == nil || err.Error() != "url is empty" {
		t.Fatalf("no env, empty url: want \"url is empty\", got %v", err)
	}

	// Env set, file not written yet: the error names the path and the check
	// keeps failing (readyz stays 503) rather than caching the miss.
	file := filepath.Join(t.TempDir(), "orders.url")
	t.Setenv("HEXAGO_PEER_URL_FILE_ORDERS", file)
	c = HTTPGetCheck("orders-liveness", srv.Client(), "")
	for range 2 {
		err := c.Probe(context.Background())
		if err == nil || !strings.Contains(err.Error(), file) {
			t.Fatalf("file absent: want an error naming %s, got %v", file, err)
		}
	}
	if err := os.WriteFile(file, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.Probe(context.Background()); err == nil || !strings.Contains(err.Error(), "is empty") {
		t.Fatalf("empty file: want an 'is empty' error, got %v", err)
	}

	// The file appears: the next probe resolves it and the check passes.
	if err := os.WriteFile(file, []byte(srv.URL+"/healthz\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.Probe(context.Background()); err != nil {
		t.Fatalf("file present: want nil, got %v", err)
	}
	// Re-read every probe (#5422): a peer restarted on a new port rewrites
	// the file and the check follows it. A rewrite to a dead URL fails the
	// next probe; pointing it back at the live peer recovers.
	if err := os.WriteFile(file, []byte("http://127.0.0.1:1/healthz"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.Probe(context.Background()); err == nil {
		t.Fatal("after the peer URL file moved to a dead port the probe must fail, not use a memoised URL")
	}
	if err := os.WriteFile(file, []byte(srv.URL+"/healthz\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.Probe(context.Background()); err != nil {
		t.Fatalf("after the file points at the live peer again: want nil, got %v", err)
	}

	// A configured url wins; the file is never consulted.
	t.Setenv("HEXAGO_PEER_URL_FILE_ORDERS", filepath.Join(t.TempDir(), "never.url"))
	c = HTTPGetCheck("orders-liveness", srv.Client(), srv.URL+"/healthz")
	if err := c.Probe(context.Background()); err != nil {
		t.Fatalf("configured url with an unreadable file env: want nil, got %v", err)
	}

	// The as-given casing is consulted after the upper-cased form, like
	// HEXAGO_PORT_FILE_<label>.
	t.Setenv("HEXAGO_PEER_URL_FILE_ORDERS", "")
	t.Setenv("HEXAGO_PEER_URL_FILE_orders-liveness", file)
	if err := os.WriteFile(file, []byte(srv.URL+"/healthz"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := HTTPGetCheck("orders-liveness", srv.Client(), "").Probe(context.Background()); err != nil {
		t.Fatalf("as-given env name: want nil, got %v", err)
	}
}

func TestPeerURLEnvName(t *testing.T) {
	for in, want := range map[string]string{
		"orders-liveness": "ORDERS",
		"orders-readyz":   "ORDERS",
		"payments-api":    "PAYMENTS_API",
		"auth":            "AUTH",
	} {
		if got := peerURLEnvName(in); got != want {
			t.Errorf("peerURLEnvName(%q) = %q, want %q", in, got, want)
		}
	}
}

// recordOutcome admits one call through the token API and records its
// outcome — the test-side stand-in for an application call through a
// resilience transport (#5446; the deprecated Allow/Record pair would trip
// staticcheck SA1019 here, a different package from resilience).
func recordOutcome(t *testing.T, b *resilience.Breaker, success bool) {
	t.Helper()
	tok, err := b.AllowToken()
	if err != nil {
		t.Fatalf("AllowToken: %v", err)
	}
	b.RecordToken(tok, success)
}
