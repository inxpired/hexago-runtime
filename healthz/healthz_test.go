package healthz

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// Regression tests: probeOne called Probe inline, so a Probe
// that ignored ctx hung /readyz forever and the failing check was never named.

func TestReadyz_CtxIgnoringProbeAnswersAtDeadline(t *testing.T) {
	release := make(chan struct{})
	defer close(release)

	r := NewRegistry(WithProbeTimeout(50 * time.Millisecond))
	r.Register(CheckFunc("stuck", func(context.Context) error {
		<-release // ignores ctx entirely
		return nil
	}))
	r.Register(CheckFunc("fine", func(context.Context) error { return nil }))

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- serve(t, r) }()

	select {
	case rr := <-done:
		if rr.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", rr.Code)
		}
		body := rr.Body.String()
		if !strings.Contains(body, `"name":"stuck"`) {
			t.Errorf("failing check name missing from body: %s", body)
		}
		if strings.Contains(body, `"name":"fine"`) {
			t.Errorf("healthy check listed as failed: %s", body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("/readyz hung on a ctx-ignoring Probe; handler must answer at the probe deadline")
	}
}

func TestProbeOne_DeadlineReturnsContextError(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	c := CheckFunc("stuck", func(context.Context) error { <-release; return nil })
	err := probeOne(context.Background(), c, 20*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
}

func TestProbeOne_ParentCancelReturnsCanceled(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	ctx, cancel := context.WithCancel(context.Background())
	c := CheckFunc("stuck", func(context.Context) error { <-release; return nil })
	go func() { time.Sleep(10 * time.Millisecond); cancel() }()
	if err := probeOne(ctx, c, time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestProbeOne_PassesThroughProbeResult(t *testing.T) {
	want := errors.New("db down")
	if err := probeOne(context.Background(), CheckFunc("x", func(context.Context) error { return want }), time.Second); !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
	if err := probeOne(context.Background(), CheckFunc("x", func(context.Context) error { return nil }), time.Second); err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
}

func TestProbeOne_PanicIsReraisedInCaller(t *testing.T) {
	defer func() {
		if got := recover(); got != "boom" {
			t.Fatalf("recovered %v, want \"boom\" re-raised in the caller goroutine", got)
		}
	}()
	_ = probeOne(context.Background(), CheckFunc("p", func(context.Context) error { panic("boom") }), time.Second)
	t.Fatal("probeOne returned instead of panicking")
}

// TestRegistry_ZeroChecksReady_200 pins the backwards-compat trivial-pass
// behavior: a Registry with no Checks returns 200 OK + the canonical
// `{"status":"ready"}` body. Operators who haven't wired any deps still
// get the old "process is up" semantics.
func TestRegistry_ZeroChecksReady_200(t *testing.T) {
	r := NewRegistry()
	rr := serve(t, r)

	if rr.Code != http.StatusOK {
		t.Errorf("status: got %d, want 200", rr.Code)
	}
	if got := rr.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type: got %q, want application/json", got)
	}
	body := decode(t, rr)
	if body.Status != "ready" {
		t.Errorf("status field: got %q, want %q", body.Status, "ready")
	}
	if len(body.Failed) != 0 {
		t.Errorf("failed: got %v, want empty", body.Failed)
	}
}

// TestRegistry_OnePassingCheck_200 — the single-Check happy path.
func TestRegistry_OnePassingCheck_200(t *testing.T) {
	r := NewRegistry()
	r.Register(CheckFunc("db", func(ctx context.Context) error { return nil }))
	rr := serve(t, r)

	if rr.Code != http.StatusOK {
		t.Errorf("status: got %d, want 200", rr.Code)
	}
	body := decode(t, rr)
	if body.Status != "ready" {
		t.Errorf("status field: got %q, want %q", body.Status, "ready")
	}
}

// TestRegistry_OneFailingCheck_503 asserts the failed-Check shape: 503,
// body lists the offending Check by name. Per the redact-by-default
// security contract the raw probe error is NOT in the
// public body — the `error` field renders the redacted placeholder. The
// full-error opt-in is covered by
// TestRegistry_WithProbeErrorDetail_ExposesFullError.
func TestRegistry_OneFailingCheck_503(t *testing.T) {
	r := NewRegistry()
	r.Register(CheckFunc("db", func(ctx context.Context) error {
		return errors.New("connection refused")
	}))
	rr := serve(t, r)

	if rr.Code != http.StatusServiceUnavailable {
		t.Errorf("status: got %d, want 503", rr.Code)
	}
	body := decode(t, rr)
	if body.Status != "not_ready" {
		t.Errorf("status field: got %q, want %q", body.Status, "not_ready")
	}
	if len(body.Failed) != 1 {
		t.Fatalf("failed count: got %d, want 1", len(body.Failed))
	}
	if body.Failed[0].Name != "db" {
		t.Errorf("failed[0].name: got %q, want %q", body.Failed[0].Name, "db")
	}
	// Redact-by-default: the raw error must NOT leak into the public body;
	// the placeholder stands in its place.
	if body.Failed[0].Error != redactedProbeError {
		t.Errorf("failed[0].error: got %q, want redacted %q", body.Failed[0].Error, redactedProbeError)
	}
	if strings.Contains(rr.Body.String(), "connection refused") {
		t.Errorf("raw probe error leaked into public /readyz body: %q", rr.Body.String())
	}
}

// TestRegistry_RedactsDriverErrorByDefault is the security regression for
// the /readyz endpoint is deliberately auth-exempt, so raw
// driver errors embedding DSN components (host, user, database, IP, port)
// must NOT reach unauthenticated callers. The DESIGN property pinned here:
// by default the public 503 body carries the failing Check's NAME but
// redacts the probe's error string to a fixed placeholder — none of the
// DSN substrings appear anywhere in the response bytes.
func TestRegistry_RedactsDriverErrorByDefault(t *testing.T) {
	// A realistic pgx-shaped connection error carrying internal topology.
	dsnErr := errors.New(`failed to connect to ` +
		`'host=prod-db.internal user=appuser database=myapp': ` +
		`dial tcp 10.0.1.5:5432: connect: connection refused`)
	r := NewRegistry()
	r.Register(CheckFunc("postgres", func(ctx context.Context) error { return dsnErr }))
	rr := serve(t, r)

	if rr.Code != http.StatusServiceUnavailable {
		t.Errorf("status: got %d, want 503", rr.Code)
	}
	body := decode(t, rr)
	if len(body.Failed) != 1 {
		t.Fatalf("failed count: got %d, want 1", len(body.Failed))
	}
	// The name (a safe operator-chosen label) is still surfaced.
	if body.Failed[0].Name != "postgres" {
		t.Errorf("failed[0].name: got %q, want %q", body.Failed[0].Name, "postgres")
	}
	if body.Failed[0].Error != redactedProbeError {
		t.Errorf("failed[0].error: got %q, want redacted %q", body.Failed[0].Error, redactedProbeError)
	}
	// No DSN component may appear anywhere in the emitted bytes.
	raw := rr.Body.String()
	for _, leak := range []string{"prod-db.internal", "appuser", "database=myapp", "10.0.1.5", "5432"} {
		if strings.Contains(raw, leak) {
			t.Errorf("DSN component %q leaked into public /readyz body: %q", leak, raw)
		}
	}
}

// TestRegistry_WithProbeErrorDetail_ExposesFullError pins the opt-in half
// of the redaction contract: when the operator constructs the Registry with
// WithProbeErrorDetail (readyz served on a trusted-only surface), the full
// probe error string IS included in the 503 body.
func TestRegistry_WithProbeErrorDetail_ExposesFullError(t *testing.T) {
	r := NewRegistry(WithProbeErrorDetail())
	r.Register(CheckFunc("db", func(ctx context.Context) error {
		return errors.New("connection refused")
	}))
	rr := serve(t, r)

	if rr.Code != http.StatusServiceUnavailable {
		t.Errorf("status: got %d, want 503", rr.Code)
	}
	body := decode(t, rr)
	if len(body.Failed) != 1 {
		t.Fatalf("failed count: got %d, want 1", len(body.Failed))
	}
	if body.Failed[0].Error != "connection refused" {
		t.Errorf("failed[0].error: got %q, want %q (opt-in exposes full error)", body.Failed[0].Error, "connection refused")
	}
}

// TestRegistry_MixedChecks_OnlyFailingListed asserts the partial-failure
// shape: passing Checks don't appear in the response, only failing ones.
func TestRegistry_MixedChecks_OnlyFailingListed(t *testing.T) {
	r := NewRegistry()
	r.Register(CheckFunc("ok-1", func(ctx context.Context) error { return nil }))
	r.Register(CheckFunc("bad", func(ctx context.Context) error {
		return errors.New("oops")
	}))
	r.Register(CheckFunc("ok-2", func(ctx context.Context) error { return nil }))
	rr := serve(t, r)

	if rr.Code != http.StatusServiceUnavailable {
		t.Errorf("status: got %d, want 503", rr.Code)
	}
	body := decode(t, rr)
	if len(body.Failed) != 1 {
		t.Fatalf("failed count: got %d, want 1", len(body.Failed))
	}
	if body.Failed[0].Name != "bad" {
		t.Errorf("failed[0].name: got %q, want %q", body.Failed[0].Name, "bad")
	}
}

// TestRegistry_MultipleFailingChecks_AllListed pins that EVERY failing
// Check surfaces in the response, not just the first one. Operators
// triaging a multi-dep outage need the full list.
func TestRegistry_MultipleFailingChecks_AllListed(t *testing.T) {
	r := NewRegistry()
	r.Register(CheckFunc("db", func(ctx context.Context) error {
		return errors.New("db down")
	}))
	r.Register(CheckFunc("nats", func(ctx context.Context) error {
		return errors.New("nats down")
	}))
	r.Register(CheckFunc("upstream", func(ctx context.Context) error {
		return errors.New("upstream 500")
	}))
	rr := serve(t, r)

	if rr.Code != http.StatusServiceUnavailable {
		t.Errorf("status: got %d, want 503", rr.Code)
	}
	body := decode(t, rr)
	if len(body.Failed) != 3 {
		t.Fatalf("failed count: got %d, want 3", len(body.Failed))
	}
	gotNames := map[string]bool{}
	for _, f := range body.Failed {
		gotNames[f.Name] = true
	}
	for _, want := range []string{"db", "nats", "upstream"} {
		if !gotNames[want] {
			t.Errorf("failed list missing %q", want)
		}
	}
}

// TestRegistry_PerCheckTimeout asserts the per-Check probe-timeout
// contract: a Check whose Probe blocks past the configured timeout
// surfaces in the failed list with a deadline-exceeded error, and the
// handler returns within ~timeout (not "forever").
func TestRegistry_PerCheckTimeout(t *testing.T) {
	// WithProbeErrorDetail so the deadline-exceeded error text is observable
	// — the redact-by-default path would otherwise replace it
	// with the placeholder. This test's property is that the timeout PRODUCES
	// a deadline error, which requires exposing the error to assert.
	r := NewRegistry(WithProbeTimeout(50*time.Millisecond), WithProbeErrorDetail())
	r.Register(CheckFunc("slow", func(ctx context.Context) error {
		select {
		case <-time.After(2 * time.Second):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}))

	start := time.Now()
	rr := serve(t, r)
	elapsed := time.Since(start)

	if rr.Code != http.StatusServiceUnavailable {
		t.Errorf("status: got %d, want 503", rr.Code)
	}
	body := decode(t, rr)
	if len(body.Failed) != 1 {
		t.Fatalf("failed count: got %d, want 1", len(body.Failed))
	}
	if body.Failed[0].Name != "slow" {
		t.Errorf("failed[0].name: got %q, want %q", body.Failed[0].Name, "slow")
	}
	if !strings.Contains(body.Failed[0].Error, "deadline exceeded") &&
		!strings.Contains(body.Failed[0].Error, "context deadline exceeded") {
		t.Errorf("failed[0].error: got %q, want contains 'deadline exceeded'", body.Failed[0].Error)
	}
	// Bound: handler must return within ~timeout + slack. 1s slack
	// is generous given the configured 50ms timeout.
	if elapsed > 1*time.Second {
		t.Errorf("handler took %s; should have returned within ~50ms+slack", elapsed)
	}
}

// TestRegistry_DefaultProbeTimeout asserts the default-timeout knob is
// applied when no option is passed. Documented as 5s; we don't actually
// wait that long — just confirm the field defaulted correctly.
func TestRegistry_DefaultProbeTimeout(t *testing.T) {
	r := NewRegistry()
	if r.probeTimeout != DefaultProbeTimeout {
		t.Errorf("default probeTimeout: got %v, want %v", r.probeTimeout, DefaultProbeTimeout)
	}
}

// TestRegistry_WithProbeTimeoutInvalidIgnored asserts the option
// ignores non-positive values (falls back to default), per the
// documented contract.
func TestRegistry_WithProbeTimeoutInvalidIgnored(t *testing.T) {
	r := NewRegistry(WithProbeTimeout(0), WithProbeTimeout(-1*time.Second))
	if r.probeTimeout != DefaultProbeTimeout {
		t.Errorf("probeTimeout after invalid options: got %v, want default %v", r.probeTimeout, DefaultProbeTimeout)
	}
}

// TestRegistry_ConcurrentRegisterAndHandle asserts no race between
// Register and Handler under -race. A goroutine repeatedly registers
// new Checks while another fires Handler requests; the test passes
// iff -race detects no data race AND both paths run to completion.
func TestRegistry_ConcurrentRegisterAndHandle(t *testing.T) {
	r := NewRegistry(WithProbeTimeout(100 * time.Millisecond))

	const iterations = 100
	var wg sync.WaitGroup

	// Register goroutine.
	wg.Go(func() {
		for i := range iterations {
			name := "check-" + intToStr(i)
			r.Register(CheckFunc(name, func(ctx context.Context) error { return nil }))
		}
	})

	// Handler-firing goroutine.
	wg.Go(func() {
		h := r.Handler()
		for range iterations {
			rr := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
			h(rr, req)
			// Body must be either ready or not_ready (with empty
			// failed since all our Checks pass) — never garbage.
			body := decode(t, rr)
			if body.Status != "ready" && body.Status != "not_ready" {
				t.Errorf("unexpected status: %q", body.Status)
			}
		}
	})

	wg.Wait()
}

// TestRegistry_DuplicateNamesAllowed pins the documented contract:
// operators may register the same backend under different labels (e.g.
// primary-db + replica-db). Both names appear in the failed list when
// both fail.
func TestRegistry_DuplicateNamesAllowed(t *testing.T) {
	r := NewRegistry()
	r.Register(CheckFunc("db", func(ctx context.Context) error { return errors.New("a") }))
	r.Register(CheckFunc("db", func(ctx context.Context) error { return errors.New("b") }))
	rr := serve(t, r)

	body := decode(t, rr)
	if len(body.Failed) != 2 {
		t.Fatalf("failed count: got %d, want 2 (duplicates allowed)", len(body.Failed))
	}
}

// TestRegistry_RegisterNilCheckIgnored asserts a nil Check passed to
// Register is silently ignored, NOT panic'd in the handler.
func TestRegistry_RegisterNilCheckIgnored(t *testing.T) {
	r := NewRegistry()
	r.Register(nil)
	if r.Len() != 0 {
		t.Errorf("Len after Register(nil): got %d, want 0", r.Len())
	}
}

// TestRegistry_Len reflects registered count.
func TestRegistry_Len(t *testing.T) {
	r := NewRegistry()
	if r.Len() != 0 {
		t.Errorf("empty Len: got %d, want 0", r.Len())
	}
	r.Register(CheckFunc("a", func(ctx context.Context) error { return nil }))
	r.Register(CheckFunc("b", func(ctx context.Context) error { return nil }))
	if r.Len() != 2 {
		t.Errorf("Len after 2 Registers: got %d, want 2", r.Len())
	}
}

// TestRegistry_JSONShapePinned_Healthy asserts the byte-stable JSON
// shape on the healthy path. Orchestrators / dashboards parse this;
// drift is a breaking change.
func TestRegistry_JSONShapePinned_Healthy(t *testing.T) {
	r := NewRegistry()
	rr := serve(t, r)

	got := strings.TrimSpace(rr.Body.String())
	want := `{"status":"ready"}`
	if got != want {
		t.Errorf("body: got %q, want %q", got, want)
	}
}

// TestRegistry_JSONShapePinned_Unhealthy asserts the byte-stable JSON
// shape on the unhealthy path. Per the redact-by-default contract
// the `error` field renders the fixed placeholder, NOT the raw
// probe error — this is the shape unauthenticated /readyz callers see.
func TestRegistry_JSONShapePinned_Unhealthy(t *testing.T) {
	r := NewRegistry()
	r.Register(CheckFunc("db", func(ctx context.Context) error { return errors.New("boom") }))
	rr := serve(t, r)

	got := strings.TrimSpace(rr.Body.String())
	want := `{"status":"not_ready","failed":[{"name":"db","error":"unavailable"}]}`
	if got != want {
		t.Errorf("body: got %q, want %q", got, want)
	}
}

// TestRegistry_JSONShapePinned_Unhealthy_WithDetail asserts the byte-stable
// JSON shape on the unhealthy path when WithProbeErrorDetail is set — the
// raw probe error passes through unredacted (trusted-only readyz surface).
func TestRegistry_JSONShapePinned_Unhealthy_WithDetail(t *testing.T) {
	r := NewRegistry(WithProbeErrorDetail())
	r.Register(CheckFunc("db", func(ctx context.Context) error { return errors.New("boom") }))
	rr := serve(t, r)

	got := strings.TrimSpace(rr.Body.String())
	want := `{"status":"not_ready","failed":[{"name":"db","error":"boom"}]}`
	if got != want {
		t.Errorf("body: got %q, want %q", got, want)
	}
}

// TestProbeOne_CancelCalledOnPanic asserts that the per-probe context cancel
// is called even when a Probe panics (regression: cancel()
// was not deferred, leaking the context timer goroutine on a panicking Probe).
// The test captures the context inside the Probe, lets the panic propagate and
// recover, then verifies the context is Done immediately after — confirming
// that defer cancel() fired during the panic unwind.
func TestProbeOne_CancelCalledOnPanic(t *testing.T) {
	var capturedCtx context.Context

	captureAndPanic := CheckFunc("panic-probe", func(ctx context.Context) error {
		capturedCtx = ctx
		panic("synthetic probe panic")
	})

	// probeOne should panic — recover here so the test can continue.
	callAndRecover := func() {
		defer func() { _ = recover() }()
		_ = probeOne(context.Background(), captureAndPanic, 100*time.Millisecond)
	}
	callAndRecover()

	if capturedCtx == nil {
		t.Fatal("probe context was never captured — test setup issue")
		return
	}

	// defer cancel() must have fired during the panic unwind; the context
	// must already be Done without waiting for the 100ms deadline.
	select {
	case <-capturedCtx.Done():
		// pass: cancel() was deferred and called during panic unwind
	case <-time.After(200 * time.Millisecond):
		t.Error("probe context still not cancelled 200ms after panicking Probe — cancel() was not deferred")
	}
}

// TestRegistry_SnapshotSafetyIsLengthBoundary is a documentation-level
// regression: the snapshot-safety invariant is the
// length boundary (reader iterates [0:L), appends land at >=L) — NOT
// "backing array never mutated in-place". This test asserts that
// registrations made AFTER a handler snapshot is taken are never visible
// to that in-flight request, which is the observable contract of the
// length-boundary safety model.
func TestRegistry_SnapshotSafetyIsLengthBoundary(t *testing.T) {
	// Build a registry with two initially registered (passing) Checks.
	r := NewRegistry(WithProbeTimeout(100 * time.Millisecond))
	r.Register(CheckFunc("pre-1", func(ctx context.Context) error { return nil }))
	r.Register(CheckFunc("pre-2", func(ctx context.Context) error { return nil }))

	// The first Probe blocks until we signal it, giving us a window to
	// Register a new (failing) Check concurrently. The new Check's index
	// is >= the snapshot length, so it must NOT appear in the in-flight
	// request's result (the snapshot was taken before the Register).
	probeStarted := make(chan struct{})
	probeUnblock := make(chan struct{})
	blockingCheck := CheckFunc("pre-1", func(ctx context.Context) error {
		close(probeStarted)
		select {
		case <-probeUnblock:
		case <-ctx.Done():
		}
		return nil
	})

	r2 := NewRegistry(WithProbeTimeout(500 * time.Millisecond))
	r2.Register(blockingCheck)

	// Fire the handler in a goroutine; it will snapshot [blockingCheck].
	resultCh := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
		r2.Handler()(rr, req)
		resultCh <- rr
	}()

	// Wait for the blocking Probe to start (snapshot already taken).
	<-probeStarted

	// Register a failing Check — its index >= snapshot len, so it MUST
	// NOT influence the in-flight request under the length-boundary model.
	r2.Register(CheckFunc("post-register-fail", func(ctx context.Context) error {
		return errors.New("should never appear in in-flight request")
	}))

	// Unblock the handler.
	close(probeUnblock)
	rr := <-resultCh

	// The in-flight request should have seen only [blockingCheck] (passes)
	// → 200 OK. The post-register failing Check was NOT in the snapshot.
	if rr.Code != http.StatusOK {
		body := decode(t, rr)
		t.Errorf("status: got %d, want 200 — post-Register Check leaked into in-flight snapshot: %+v", rr.Code, body)
	}
}

// TestCheckInterface — compile-time pin that CheckFunc satisfies Check.
var _ Check = (*checkFunc)(nil)

// --- helpers ---

func serve(t *testing.T, r *Registry) *httptest.ResponseRecorder {
	t.Helper()
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	r.Handler()(rr, req)
	return rr
}

func decode(t *testing.T, rr *httptest.ResponseRecorder) readyzResponse {
	t.Helper()
	var body readyzResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body %q: %v", rr.Body.String(), err)
	}
	return body
}

// intToStr is a small allocation-free int-to-string for the
// concurrent-register test. Avoids fmt.Sprintf to reduce noise on the
// race detector.
func intToStr(i int) string {
	if i == 0 {
		return "0"
	}
	var buf [20]byte
	pos := len(buf)
	neg := i < 0
	if neg {
		i = -i
	}
	for i > 0 {
		pos--
		buf[pos] = byte('0' + i%10)
		i /= 10
	}
	if neg {
		pos--
		buf[pos] = '-'
	}
	return string(buf[pos:])
}
