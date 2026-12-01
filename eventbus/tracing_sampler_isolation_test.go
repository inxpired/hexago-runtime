package eventbus

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// TestInMemoryTracing_IgnoresEnvSampler pins that both recording helpers give
// recording spans whatever OTEL_TRACES_SAMPLER the environment holds (#5925).
func TestInMemoryTracing_IgnoresEnvSampler(t *testing.T) {
	for name, install := range map[string]func(*testing.T) *tracetest.SpanRecorder{
		"local bus": withInMemoryTracing,
		"NATS":      withNATSInMemoryTracing,
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("OTEL_TRACES_SAMPLER", "always_off")
			install(t)

			_, span := otel.Tracer("test").Start(context.Background(), "sampled")
			defer span.End()
			if !span.IsRecording() {
				t.Error("span is not recording: the helper took the sampler from the environment")
			}
		})
	}
}
