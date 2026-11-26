package tracing

import (
	"context"
	"testing"
	"time"
)

// TestNewProvider_ExporterOTLP pins the OTLP construction branch:
// NewProvider builds a real isolated provider (otlptracehttp connects
// lazily, so construction succeeds with no collector running). Shutdown
// is driven with a short deadline so the test stays fast/deterministic
// even though no collector is reachable.
func TestNewProvider_ExporterOTLP(t *testing.T) {
	tr, shutdown, err := NewProvider(t.Context(), Config{
		ServiceName: "svc-otlp", Exporter: ExporterOTLP,
	})
	if err != nil {
		t.Fatalf("NewProvider(OTLP): %v", err)
	}
	if tr == nil || shutdown == nil {
		t.Fatalf("OTLP provider must return non-nil tracer + shutdown")
	}
	_, span := tr.Start(t.Context(), "s")
	span.End()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_ = shutdown(ctx) // no collector → may deadline; the branch is what's pinned
}
