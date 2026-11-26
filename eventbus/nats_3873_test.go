package eventbus

import (
	"strings"
	"testing"
	"time"
)

// TestNewNATS_WiresAsyncHandlersToLogger guards #3873: NewNATS previously
// built its nats.Option slice with no ErrorHandler/DisconnectErrHandler/
// ReconnectHandler, so connection-level async events fell to nats.go's
// zero-value defaults — Disconnect/Reconnect handlers default to nil (zero
// log output on flapping) and the async-error callback defaults to writing
// straight to os.Stderr, bypassing the slog pipeline entirely. This asserts
// the underlying nats.Conn actually has all three callbacks wired.
func TestNewNATS_WiresAsyncHandlersToLogger(t *testing.T) {
	url, shutdown := startTestNATS(t)
	defer shutdown()

	registry := NewLocalRegistry()
	logger, _ := captureLogger()
	bus, err := NewNATS(logger, NATSConfig{URL: url}, registry)
	if err != nil {
		t.Fatalf("NewNATS: %v", err)
	}
	defer bus.nc.Close()

	opts := bus.nc.Opts
	if opts.AsyncErrorCB == nil {
		t.Error("nats.Conn.Opts.AsyncErrorCB is nil — async errors (e.g. slow-consumer drops) bypass the structured logger")
	}
	if opts.DisconnectedErrCB == nil {
		t.Error("nats.Conn.Opts.DisconnectedErrCB is nil — disconnect events bypass the structured logger")
	}
	if opts.ReconnectedCB == nil {
		t.Error("nats.Conn.Opts.ReconnectedCB is nil — reconnect events bypass the structured logger")
	}
}

// TestNewNATS_DisconnectReachesStructuredLogger guards #3873 end-to-end: a
// real disconnect (the broker going away underneath a live client) must
// produce a structured log line through b.logger — not an unstructured
// os.Stderr write nats.go's default AsyncErrorCB would otherwise produce,
// and not silence (the pre-fix DisconnectedCB default).
func TestNewNATS_DisconnectReachesStructuredLogger(t *testing.T) {
	url, shutdown := startTestNATS(t)

	registry := NewLocalRegistry()
	logger, buf := captureLogger()
	bus, err := NewNATS(logger, NATSConfig{URL: url}, registry)
	if err != nil {
		shutdown()
		t.Fatalf("NewNATS: %v", err)
	}
	defer bus.nc.Close()

	// Kill the broker out from under the live connection — triggers
	// nats.go's DisconnectedErrCB asynchronously.
	shutdown()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(buf.String(), "eventbus: NATS disconnected") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("did not observe a structured disconnect log line within 3s; log = %s", buf.String())
}
