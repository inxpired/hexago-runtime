package idempotency

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
)

// HTTPReplayedHeader is the response header [HTTPMiddleware] sets to
// "true" when it answers a same-key retry with the recorded response of
// the completed first request instead of running the handler again
// (#5430). A client can read it to tell a replay from a fresh execution.
const HTTPReplayedHeader = "Idempotent-Replayed"

// GRPCReplayedMetadataKey is the response header metadata key
// [UnaryServerInterceptor] sets to "true" when it answers a same-key
// retry with the recorded outcome (reply or status) of the completed
// first call instead of running the handler again (#5430).
const GRPCReplayedMetadataKey = "idempotent-replayed"

// MaxReplayBodyBytes caps the response the idempotency transports record
// for replay: an HTTP body (or a gRPC reply's encoding) larger than this
// is not recorded, and a same-key retry of that request gets the
// pre-#5430 duplicate answer (409 Conflict / codes.AlreadyExists)
// instead of a replay. It bounds the memory a [MemoryStore] (or the
// Redis space a redisstore.Store) holds per recorded key. What a process
// records in total is bounded separately by the replay budget: by default
// 64 MiB of live records, 4 MiB per principal ([WithReplayBudget] tunes
// it); a response past it completes its key without being recorded, like
// an oversized one.
const MaxReplayBodyBytes = 1 << 20

// replayRecordVersion versions the [replayRecord] encoding. A record
// with any other version is treated as not replayable.
//
// #5559 added the optional principal binding (P) without bumping the
// version: a record written before it decodes with an empty P, which
// reads as unbound and is therefore never replayed.
const replayRecordVersion = 1

// Replay record kinds. A record is only ever replayed by the transport
// that wrote it.
const (
	replayKindHTTP = "http"
	replayKindGRPC = "grpc"
)

// replayRecord is the result payload [HTTPMiddleware] and
// [UnaryServerInterceptor] hand to [TwoPhaseStore.Complete], encoded as
// JSON, for a principal-bound request (#5559). An unbound request
// completes its key with no payload at all, so its response is never
// stored. Field names are kept short because every recorded key carries
// one for its TTL.
type replayRecord struct {
	// V is replayRecordVersion.
	V int `json:"v"`
	// K is the writing transport: replayKindHTTP or replayKindGRPC.
	K string `json:"k"`
	// P binds the record to the principal whose request wrote it (see
	// principalBinding; #5559). The record is replayed only to a request
	// presenting the same non-empty binding. Empty — a record written
	// before #5559 — means unbound: never replayed.
	P string `json:"p,omitempty"`
	// FP fingerprints the request the record answers (see
	// httpFingerprint / grpcFingerprint). A same-key request with a
	// different fingerprint is never answered from this record.
	FP string `json:"fp"`
	// S is the HTTP status.
	S int `json:"s,omitempty"`
	// H holds the allow-listed HTTP response headers (see
	// replayableHeader).
	H map[string][]string `json:"h,omitempty"`
	// B is the HTTP response body.
	B []byte `json:"b,omitempty"`
	// C and M are the gRPC status code and message.
	C uint32 `json:"c,omitempty"`
	M string `json:"m,omitempty"`
	// T and R are the gRPC reply's protobuf full name and wire encoding
	// (codes.OK only).
	T string `json:"t,omitempty"`
	R []byte `json:"r,omitempty"`
	// NR marks a completed request whose response could not be recorded
	// (over MaxReplayBodyBytes, flushed or hijacked, a non-protobuf gRPC
	// reply). A same-key retry gets the duplicate answer, not a replay.
	NR bool `json:"nr,omitempty"`
}

// encode returns the record's JSON encoding, or nil when it cannot be
// encoded (never for the field types used; nil completes the key with
// no payload, which reads back as not replayable).
func (rec replayRecord) encode() []byte {
	b, err := json.Marshal(rec)
	if err != nil {
		return nil
	}
	return b
}

// decodeReplayRecord parses a [TwoPhaseStore] completion payload. It
// reports false for an empty payload (a legacy Mark recording, a
// consumer-wrap or stream completion), a garbled one, or one of another
// version: all of those are "completed, not replayable".
func decodeReplayRecord(b []byte) (replayRecord, bool) {
	if len(b) == 0 {
		return replayRecord{}, false
	}
	var rec replayRecord
	if err := json.Unmarshal(b, &rec); err != nil || rec.V != replayRecordVersion {
		return replayRecord{}, false
	}
	return rec, true
}

// fingerprint hashes a request identity to 32 hex characters (the first
// 16 bytes of its SHA-256).
func fingerprint(identity string) string {
	sum := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(sum[:16])
}

// principalBinding returns the binding a replay record carries for a
// request whose store key is scoped to an end-user principal (#5559): 32
// hex characters of the SHA-256 of the length-framed parts. Each part is
// prefixed with its 8-byte big-endian length, so no two distinct part
// lists hash the same input — unlike the "\x00"-joined store key, whose
// caller and user-ID components are not screened for NUL bytes. The
// transport is always the first part.
//
// HTTP binds the authenticated user ([httpPrincipal]); gRPC binds the
// calling service plus the forwarded end-user scope token
// ([grpcPrincipal]), or, on a server built with
// [WithGRPCUserReplayBinding], plus a server-authenticated end user and
// any scope token ([grpcUserPrincipal], #5563). A request with no end-user
// principal has no binding ("") and is never answered with a replay,
// unless an opt-in [WithReplayPrincipal] extractor declares one
// ([httpDeclaredPrincipal], [grpcDeclaredPrincipal], #5562).
func principalBinding(parts ...string) string {
	h := sha256.New()
	var lp [8]byte
	for _, p := range parts {
		binary.BigEndian.PutUint64(lp[:], uint64(len(p)))
		h.Write(lp[:])
		h.Write([]byte(p))
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// httpPrincipal is the [principalBinding] of an HTTP request
// authenticated as uid.
func httpPrincipal(uid string) string {
	return principalBinding(replayKindHTTP, uid)
}

// grpcPrincipal is the [principalBinding] of a gRPC call from caller (the
// intersvcauth calling service, "" when none) carrying the end-user scope
// token scope.
func grpcPrincipal(caller, scope string) string {
	return principalBinding(replayKindGRPC, caller, scope)
}

// bindGRPCUser is the first part of the binding of a gRPC call whose
// server context carries an authenticated end user, on a server that
// opted in with [WithGRPCUserReplayBinding] (#5563). Every binding
// source has its own first part (the transport kind for the original
// sources), so two sources never produce the same binding, even when
// their other parts are equal: a scope token is client-controlled
// metadata, and one that spells a user ID must not match that user.
const bindGRPCUser = "grpc+user"

// grpcUserPrincipal is the [principalBinding] of a gRPC call from caller
// (the intersvcauth calling service, "" when none) whose server context
// carries the authenticated end user uid ([authn.UserIDFromContext],
// #5563), plus the end-user scope token scope ("" when none): when a call
// carries both, both bind it.
func grpcUserPrincipal(caller, scope, uid string) string {
	return principalBinding(bindGRPCUser, caller, scope, uid)
}

// grpcUserShare is the replay-budget share a [grpcUserPrincipal] record is
// charged to: the calling service and the end user, without the per-key
// scope token, so one user's records cannot use up another's share.
func grpcUserShare(caller, uid string) string {
	return principalBinding(bindGRPCUser, caller, uid)
}

// First parts of the bindings [WithReplayPrincipal] declares (#5562), one
// per transport, apart from every other binding source (see
// bindGRPCUser): a declared principal that spells a user ID or a scope
// token never matches that user's or token's record.
const (
	bindHTTPDeclared = "http+declared"
	bindGRPCDeclared = "grpc+declared"
)

// httpDeclaredPrincipal is the [principalBinding] of an HTTP request with
// no authenticated user for which the WithReplayPrincipal extractor
// returned p.
func httpDeclaredPrincipal(p string) string {
	return principalBinding(bindHTTPDeclared, p)
}

// grpcDeclaredPrincipal is the [principalBinding] of a gRPC call from
// caller (the intersvcauth calling service, "" when none) with no end-user
// principal, for which the WithReplayPrincipal extractor returned p.
func grpcDeclaredPrincipal(caller, p string) string {
	return principalBinding(bindGRPCDeclared, caller, p)
}

// boundTo reports whether rec may be replayed to a request whose
// principal binding is principal: both must be non-empty and equal. An
// unbound request (principal == "") or an unbound record (a record
// written before #5559, or by an unbound request) never matches.
func (rec replayRecord) boundTo(principal string) bool {
	if principal == "" || rec.P == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(rec.P), []byte(principal)) == 1
}

// httpFingerprint identifies an HTTP request by method, path and raw
// query. The body is NOT part of it: a same-key retry to the same
// endpoint with a different body is answered from the first request's
// record, exactly like a byte-identical retry.
func httpFingerprint(r *http.Request) string {
	return fingerprint(r.Method + " " + r.URL.Path + "?" + r.URL.RawQuery)
}

// grpcFingerprint identifies a gRPC call by its full method name.
func grpcFingerprint(fullMethod string) string {
	return fingerprint("grpc " + fullMethod)
}

// replayableHeaders are the response headers (canonical form) a replay
// carries. Everything else — notably Set-Cookie (session fixation),
// Content-Length and Date — is never replayed; net/http recomputes the
// framing headers for the replayed body.
var replayableHeaders = map[string]bool{
	"Cache-Control":          true,
	"Content-Encoding":       true,
	"Content-Language":       true,
	"Content-Type":           true,
	"Etag":                   true,
	"Last-Modified":          true,
	"Location":               true,
	"Vary":                   true,
	"X-Content-Type-Options": true,
}

// replayableHeader reports whether a response header is recorded for
// replay: the fixed allow-list above plus every HX-* header, which an
// htmx client needs to apply the replayed response the same way.
func replayableHeader(name string) bool {
	if replayableHeaders[http.CanonicalHeaderKey(name)] {
		return true
	}
	return len(name) > 3 && strings.EqualFold(name[:3], "hx-")
}

// replayableHeaderSnapshot copies the allow-listed headers out of h.
func replayableHeaderSnapshot(h http.Header) map[string][]string {
	var out map[string][]string
	for name, values := range h {
		if len(values) == 0 || !replayableHeader(name) {
			continue
		}
		if out == nil {
			out = make(map[string][]string)
		}
		out[name] = append([]string(nil), values...)
	}
	return out
}
