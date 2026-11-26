package eventbus

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

// piiSentinel is a marker string that stands in for real PII (an email,
// a token, a customer name) that might end up embedded in a panic value —
// e.g. `panic(fmt.Sprintf("invalid record: %+v", customerRecord))`. The
// tests below assert this sentinel never reaches an error string or a log
// line, only the panic's Go *type*.
const piiSentinel = "user@example.com-super-secret-pii-9f3c1b"

// piiPanicValue is a struct type (not a plain string) so its %T rendering
// ("eventbus.piiPanicValue") is unambiguous and can't accidentally overlap
// with the sentinel text.
type piiPanicValue struct {
	Payload string
}

// TestLocalBus_CallHandler_PanicRecovery_DoesNotLeakRawValue is the
// regression backstop for issue #3853. #1682 hardened the HTTP
// (middleware.Recover) and gRPC (grpcserver.RecoveryInterceptor)
// panic-recovery paths to log only the panic's Go type (`panic_type`,
// via %T), never the raw recovered value (%v) — because a panic payload
// built from request/event data can carry PII. LocalBus.callHandler and
// NATSBus.callNATSHandler reintroduced the raw-value leak. This test pins
// the design property for the in-memory (LocalBus) path: neither the
// returned error nor the log output may contain the sentinel PII string
// carried in the panic value — only its type.
func TestLocalBus_CallHandler_PanicRecovery_DoesNotLeakRawValue(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	b := New(logger)

	b.Subscribe("x", func(context.Context, DomainEvent) error {
		panic(piiPanicValue{Payload: piiSentinel})
	})

	err := b.Publish(context.Background(), testEvent{name: "x", at: time.Now()})
	if err == nil {
		t.Fatal("expected error from panicking handler, got nil")
	}

	if strings.Contains(err.Error(), piiSentinel) {
		t.Errorf("returned error leaks the raw panic payload: %q", err.Error())
	}
	if strings.Contains(logBuf.String(), piiSentinel) {
		t.Errorf("log output leaks the raw panic payload: %s", logBuf.String())
	}

	// The error and the log must still be informative — carrying the
	// panic's type — so operators can triage without the raw value.
	if !strings.Contains(err.Error(), "panicked") {
		t.Errorf("error should mention the panic, got: %q", err.Error())
	}
	if !strings.Contains(err.Error(), "piiPanicValue") {
		t.Errorf("error should mention the panic's type, got: %q", err.Error())
	}
	if !strings.Contains(logBuf.String(), "panic_type") {
		t.Errorf("log output missing panic_type field: %s", logBuf.String())
	}
	if !strings.Contains(logBuf.String(), "piiPanicValue") {
		t.Errorf("log output missing the panic's type name: %s", logBuf.String())
	}
}

// TestNATSBus_CallNATSHandler_PanicRecovery_DoesNotLeakRawValue mirrors
// TestLocalBus_CallHandler_PanicRecovery_DoesNotLeakRawValue for the NATS
// path (issue #3853). It invokes callNATSHandler directly (matching the
// pattern in TestCallNATSHandler_ErrorContextPreservesTraceID) rather than
// standing up a real NATS server — callNATSHandler owns the panic-recovery
// logic under test and doesn't touch b.nc.
func TestNATSBus_CallNATSHandler_PanicRecovery_DoesNotLeakRawValue(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	b := &NATSBus{
		nc:       nil, // nc is not needed for callNATSHandler
		logger:   logger,
		handlers: make(map[string][]Handler),
		subs:     make(map[string]*nats.Subscription),
	}

	panickingHandler := func(context.Context, DomainEvent) error {
		panic(piiPanicValue{Payload: piiSentinel})
	}

	ev := testEvent{name: "obs.pii", at: time.Now()}
	err := b.callNATSHandler(context.Background(), panickingHandler, ev, "obs.pii", 0)
	if err == nil {
		t.Fatal("expected error from panicking handler, got nil")
	}

	if strings.Contains(err.Error(), piiSentinel) {
		t.Errorf("returned error leaks the raw panic payload: %q", err.Error())
	}
	if strings.Contains(logBuf.String(), piiSentinel) {
		t.Errorf("log output leaks the raw panic payload: %s", logBuf.String())
	}

	if !strings.Contains(err.Error(), "panicked") {
		t.Errorf("error should mention the panic, got: %q", err.Error())
	}
	if !strings.Contains(err.Error(), "piiPanicValue") {
		t.Errorf("error should mention the panic's type, got: %q", err.Error())
	}
	if !strings.Contains(logBuf.String(), "panic_type") {
		t.Errorf("log output missing panic_type field: %s", logBuf.String())
	}
	if !strings.Contains(logBuf.String(), "piiPanicValue") {
		t.Errorf("log output missing the panic's type name: %s", logBuf.String())
	}
}
