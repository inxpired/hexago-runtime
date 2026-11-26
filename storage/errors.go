// Package storage provides shared sentinel errors for object-storage
// adapters.
//
// Only sentinels live here: the storage interface and its driver belong to
// the application. An adapter wraps its driver-native errors into these
// values, and the application's own port package may re-export them so
// that callers can `errors.Is(err, <name>port.ErrNotFound)` without
// importing this package. The Hexago generator's `hexago scaffold storage`
// does exactly that: it emits the port interface (Upload / Delete /
// SignedUploadURL) and an S3-compatible driver into the project, under
// internal/core/ports/output/<name>/ and
// internal/adapter/outbound/<name>/s3/.
//
// Keeping this surface small is deliberate: the port's method signatures
// can change with each application, while the sentinels stay type-stable
// so that `errors.Is` keeps working.
package storage

import "errors"

// ErrNotFound is returned by Port implementations when the requested
// object key does not exist in the backend bucket. Adapters wrap their
// driver-native "no such key" condition (for AWS S3 / R2 / MinIO /
// Backblaze B2 / Bunny: `s3.NoSuchKey` or HTTP 404) into this sentinel
// so consumers can match against a single error across backends.
var ErrNotFound = errors.New("storage: object not found")

// ErrInvalidKey is returned when a caller passes an empty key, a key
// that contains illegal characters, or a key whose shape the backend
// would reject (e.g. leading "/", embedded "..", >1024 bytes). The
// adapter validates at the boundary so consumers see a typed error
// instead of a backend-native rejection 30ms later.
var ErrInvalidKey = errors.New("storage: invalid key")

// ErrMissingContentType is returned by SignedUploadURL when the caller
// passes an empty contentType. Requiring a content type is a fail-closed
// POLICY guard: it forces the caller to commit to an allowed MIME type
// (which the caller then sets on the upload PUT so the stored object
// carries the intended type) instead of minting an unconstrained URL by
// omission.
//
// It is NOT a cryptographic constraint. The AWS SDK v2 presigned PUT
// strips Content-Type from a zero-body presign, so the type is never
// bound into the SigV4 signature (X-Amz-SignedHeaders is "host" only) and
// a URL holder can still PUT any MIME (html / js / svg-with-script). Do
// NOT rely on this guard alone to prevent a content-type-confusion /
// stored-XSS upload — enforce the served Content-Type at read time
// (nosniff / CSP / a separate upload origin). See issue #3320.
var ErrMissingContentType = errors.New("storage: content type is required for a signed upload URL")
