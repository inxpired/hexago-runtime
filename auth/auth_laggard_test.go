package auth

// Package auth genuine coverage ceiling documentation.
//
// The remaining uncovered statements in this package are all crypto no-seam
// paths that cannot be triggered without fault-injection harnesses:
//
//   - HashPassword (auth.go:96): rand.Read error return — crypto/rand.Read
//     on a healthy OS returns a nil error for any buffer size ≤ the block
//     size; the only failure path requires the OS entropy source to be
//     exhausted or unavailable, which is not reproducible in a unit test
//     without mocking crypto/rand at the syscall level.
//
//   - IssueRefreshToken (auth.go:225): same rand.Read constraint.
//
//   - SignToken (auth.go:167): jwt.SignedString error — this line is
//     reached only when the jwt library's internal HMAC computation
//     fails. With a valid []byte secret and HS256, the HMAC key
//     schedule never errors; the only failure path would require the
//     hmac.New or the HMAC writer to panic, which doesn't happen on
//     validated secret material.
//
//   - ParseToken !tok.Valid (auth.go:191-193): jwt v5's Parse sets
//     Valid=false only when an internal validator fires after a
//     successful keyfunc call, while also returning err=nil. In
//     practice every jwt v5 validation failure returns a non-nil err
//     (which the function already handles). Synthesising the Valid=false,
//     err=nil combination without modifying the jwt library internals
//     is not feasible. The existing auth_extra_test.go documents this gap.
//
// These four stmts account for the 7.2% gap (92.8% → genuine ceiling).
// No fault-injection, bloat, or mocking is warranted per project discipline.
