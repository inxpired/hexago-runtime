package grpcserver

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel"
)

// TestInMemoryTracing_IgnoresEnvSampler pins that the recording helper gives
// recording spans whatever OTEL_TRACES_SAMPLER the environment holds (#5925).
func TestInMemoryTracing_IgnoresEnvSampler(t *testing.T) {
	t.Setenv("OTEL_TRACES_SAMPLER", "always_off")
	withInMemoryTracing(t)

	_, span := otel.Tracer("test").Start(context.Background(), "sampled")
	defer span.End()
	if !span.IsRecording() {
		t.Error("span is not recording: the helper took the sampler from the environment")
	}
}
