package tracing

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel/trace"
)

// TestAssertSameSpan_UnderAlwaysOffSampler runs the attach assertion on a span
// the sampler dropped (#5925). NewProvider sets no sampler of its own, so the
// SDK applies OTEL_TRACES_SAMPLER, as it does for the providers Init builds.
func TestAssertSameSpan_UnderAlwaysOffSampler(t *testing.T) {
	t.Setenv("OTEL_TRACES_SAMPLER", "always_off")

	tracer, shutdown, err := NewProvider(t.Context(), Config{ServiceName: "unsampled", Exporter: ExporterStdout})
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	defer func() { _ = shutdown(context.Background()) }()

	ctx, span := tracer.Start(context.Background(), "unsampled")
	defer span.End()
	if span.IsRecording() {
		t.Fatal("OTEL_TRACES_SAMPLER=always_off did not take effect: the span is recording")
	}

	assertSameSpan(t, trace.SpanFromContext(ctx), span)
}
