package redisstore_test

// Package redisstore genuine coverage ceiling documentation.
//
// The remaining uncovered statement is the `errors.Is(err, redis.Nil)` guard
// in Mark (redisstore.go:114-116):
//
//	if errors.Is(err, redis.Nil) {
//	    return false, nil
//	}
//
// This guard defends against a hypothetical future go-redis version that
// changes SetNX's error semantics to surface redis.Nil (the canonical
// "key not found" sentinel) when the NX condition fails, instead of the
// current behavior of returning (ok=false, err=nil). As the code comment
// notes: "redis.Nil shouldn't surface from SetNX (the bool covers the
// not-set case), but guard defensively in case of future client semantics."
//
// To reach this branch, go-redis SetNX would have to return (false, redis.Nil)
// for a "key already exists" response. With current go-redis v9 / miniredis
// this never happens — miniredis.SetNX always returns (ok, nil) or (ok, err).
// Injecting a redis.Nil error from SetNX is not possible without a custom
// redis.UniversalClient stub that deliberately misbehaves in a way that
// contradicts the redis protocol.
//
// This 1 stmt (5.3% gap, 94.7% → genuine ceiling) is the documented sentinel
// the code itself describes as "shouldn't surface". No fault-injection is
// warranted per project discipline.
