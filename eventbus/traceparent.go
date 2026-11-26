package eventbus

import (
	"encoding/hex"
	"strings"

	"github.com/nats-io/nats.go"
)

// traceparentHeader is the W3C Trace Context header key carried through
// NATS message headers by the [tracing] package.
const traceparentHeader = "traceparent"

// validTraceparent reports whether s is a syntactically valid W3C
// traceparent header value. It enforces the "00" version, a 32-hex
// trace-id (all-zero rejected), a 16-hex parent-id (all-zero rejected),
// and a 2-hex flags field. Invalid or missing values are silently
// discarded before [tracing.Extract] so a forged or malformed header
// cannot influence the server's span context.
//
// Format (version 00):
//
//	00-<32-hex-traceid>-<16-hex-spanid>-<2-hex-flags>
//
// Reference: https://www.w3.org/TR/trace-context/#traceparent-header
func validTraceparent(s string) bool {
	// Split into exactly 4 dash-separated fields.
	parts := strings.SplitN(s, "-", 5)
	if len(parts) != 4 {
		return false
	}
	version, traceID, spanID, flags := parts[0], parts[1], parts[2], parts[3]

	// Only version "00" is defined; future versions may use different
	// field lengths. Reject everything else to be conservative.
	if version != "00" {
		return false
	}

	// traceID: 32 lowercase hex chars, must not be all-zero.
	if len(traceID) != 32 {
		return false
	}
	if !isLowerHex(traceID) {
		return false
	}
	if isAllZeroHex(traceID) {
		return false
	}

	// spanID (parentid): 16 lowercase hex chars, must not be all-zero.
	if len(spanID) != 16 {
		return false
	}
	if !isLowerHex(spanID) {
		return false
	}
	if isAllZeroHex(spanID) {
		return false
	}

	// flags: exactly 2 lowercase hex chars.
	if len(flags) != 2 {
		return false
	}
	if !isLowerHex(flags) {
		return false
	}

	return true
}

// isLowerHex reports whether s consists entirely of lowercase hex digits
// (0-9, a-f). Returns false for uppercase hex (per W3C spec, traceparent
// values must be lowercase).
func isLowerHex(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// isAllZeroHex reports whether every decoded byte in the hex string s is
// zero. An all-zero trace-id or span-id is invalid per the W3C spec and
// indicates a synthetically forged or zeroed-out header.
func isAllZeroHex(s string) bool {
	b, err := hex.DecodeString(s)
	if err != nil {
		return true // treat decode failure as invalid
	}
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}

// cloneNATSHeader returns a shallow copy of h as a natsHeaderCarrier.
// nats.Header is map[string][]string; we copy each slice so mutations to
// the returned carrier do not affect the original message header.
// (nats.Header has no Clone method unlike net/http's textproto.MIMEHeader.)
func cloneNATSHeader(h nats.Header) natsHeaderCarrier {
	out := make(natsHeaderCarrier, len(h))
	for k, vals := range h {
		copied := make([]string, len(vals))
		copy(copied, vals)
		out[k] = copied
	}
	return out
}
