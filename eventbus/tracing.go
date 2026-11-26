package eventbus

import (
	"github.com/nats-io/nats.go"
)

// natsHeaderCarrier adapts nats.Header to OpenTelemetry's
// propagation.TextMapCarrier interface so the global propagator
// (installed by [tracing.Init]) can Inject / Extract trace context
// directly through NATS message headers — no intermediate buffer,
// no protobuf, no envelope wrapper.
//
// nats.Header is `type Header map[string][]string` (the same shape
// as net/textproto's MIMEHeader). Get/Set/Add are already methods on
// the type; Keys is the only method we add to satisfy
// [propagation.TextMapCarrier].
//
// Usage stays inside this package (publish + makeMsgHandler are the
// only call sites); kept unexported so the API surface advertises
// the propagation behavior, not the carrier type.
type natsHeaderCarrier nats.Header

// Get returns the first value associated with key from the NATS header map.
func (c natsHeaderCarrier) Get(key string) string {
	return nats.Header(c).Get(key)
}

// Set stores value under key in the NATS header map, replacing any existing value.
func (c natsHeaderCarrier) Set(key, value string) {
	nats.Header(c).Set(key, value)
}

// Keys returns all header names present in the carrier, satisfying propagation.TextMapCarrier.
func (c natsHeaderCarrier) Keys() []string {
	keys := make([]string, 0, len(c))
	for k := range c {
		keys = append(keys, k)
	}
	return keys
}
