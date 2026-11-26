package eventbus

import (
	"context"

	"github.com/nats-io/nats.go"

	"github.com/inxpired/hexago-runtime/intersvcauth"
)

// TenantAuthHeader is the NATS message header carrying a signed
// inter-service JWT that embeds the tenant_id claim. When an
// [intersvcauth.Signer] is configured on [NATSConfig], the publisher
// attaches this header INSTEAD OF the plaintext [TenantIDHeader] —
// the plaintext header is stripped in signed mode to avoid leaking the
// tenant ID in cleartext on the wire (sec-eventbus-01 / #2451).
// The subscriber-side [NATSBus] verifies the JWT via
// [NATSConfig.IntersvcVerifier] and extracts the tenant from the
// verified claims.
//
// Wire format: a Bearer JWT string. Absent header = no signed tenant
// claim; fall back to [TenantIDHeader] if present (backward-compat mode
// when no verifier is configured).
const TenantAuthHeader = "X-Hexago-Tenant-Auth"

// TenantIDHeader is the NATS message header carrying the publisher's
// request-scoped tenant ID claim.
//
// When [NATSBus.Publish] is called with a context that has a tenant ID
// stamped by [intersvcauth.WithTenantContext] (or any of the transport
// adapters that stamp it), the publisher writes this header. The
// subscriber-side message handler reads it and stamps the tenant ID
// back into the consumer context via [intersvcauth.WithTenantContext]
// before dispatching to subscribed handlers.
//
// This closes the sibling-transport gap: the tenant ID that survives
// every synchronous HTTP/gRPC hop and LocalBus.Publish (which passes
// ctx through) now also survives the asynchronous NATS event hop —
// yielding consistent tenant visibility across all transports.
//
// Wire format: the raw tenant ID string. Absent header = no tenant
// claim in the publisher's ctx (existing behavior preserved —
// callers that don't use tenant-scoped contexts are unaffected).
// Empty tenant ID = header not written (matches the
// [intersvcauth.TenantFromContextOK] invariant: ok==false means
// "no claim was present").
const TenantIDHeader = "X-Hexago-Tenant-ID"

// injectTenantID writes [TenantIDHeader] into headers when ctx carries a
// non-empty tenant ID (stamped by any [intersvcauth] transport adapter
// on the inbound request path, or by a direct
// [intersvcauth.WithTenantContext] call). No-op when ctx has no tenant
// claim (the canonical case for service-to-service calls that don't
// participate in tenant propagation — fully backward-compatible).
func injectTenantID(ctx context.Context, headers nats.Header) {
	if tid := intersvcauth.TenantFromContext(ctx); tid != "" {
		headers.Set(TenantIDHeader, tid)
	}
}
