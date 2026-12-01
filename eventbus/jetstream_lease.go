package eventbus

// jetstream_lease.go — a short lease in a JetStream key-value bucket, so
// that only one instance at a time performs a read-then-write the broker
// cannot make atomic itself: merging subjects into an existing stream
// (#5929) and labelling an existing durable consumer with its owner
// (#5928).

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	// jsLeaseBucket is the key-value bucket that holds the leases (the
	// broker stores it as the stream KV_hexago_provision).
	jsLeaseBucket = "hexago_provision"
	// jsLeaseTTL is the bucket's entry lifetime: the longest a lease left
	// behind by a crashed instance blocks the others. It stays below
	// jsProvisionTimeout, so a boot that meets such a lease can wait it
	// out, and above jsLeaseWorkTimeout, so a live holder gives up before
	// its lease lapses. It is a bucket-wide TTL: a per-key TTL needs
	// nats-server 2.11.
	jsLeaseTTL = 4 * time.Second
	// jsLeaseWorkTimeout bounds the reads and writes made under a lease.
	jsLeaseWorkTimeout = 2500 * time.Millisecond
	// jsLeaseCallTimeout bounds one bucket lookup/create, and one attempt
	// to take a lease. A permission the account lacks shows as a request
	// that never answers, so these calls must not spend the whole
	// provisioning budget.
	jsLeaseCallTimeout = 1500 * time.Millisecond
	// jsLeaseReleaseTimeout bounds the release. A release that fails is
	// harmless: the entry expires after jsLeaseTTL.
	jsLeaseReleaseTimeout = time.Second
	// jsLeaseRetryDelay is the pause before another attempt at a held lease.
	jsLeaseRetryDelay = 100 * time.Millisecond
	// jsLeaseBucketMaxBytes caps the bucket: it holds a few tiny,
	// short-lived entries, and some accounts require a limit on every
	// stream.
	jsLeaseBucketMaxBytes = 1 << 20
)

// errJSProvisionDeferred reports that a provisioning step did not finish in
// its budget because another instance held the lease, because the work done
// under the lease ran out of time, or because the work done without an
// unusable lease bucket did. The next attempt retries, so [NewNATS] does not
// fail the boot on it.
var errJSProvisionDeferred = errors.New("eventbus: JetStream provisioning deferred")

// errJSLeaseBusy reports a lease another instance holds.
var errJSLeaseBusy = errors.New("eventbus: JetStream lease held by another instance")

// errJSLeaseUnavailable reports that the lease bucket cannot be opened,
// created or written.
var errJSLeaseUnavailable = errors.New("eventbus: JetStream lease bucket unavailable")

// withJSLease runs work while this bus holds the lease on key. It waits for
// a held lease until ctx ends and then returns [errJSProvisionDeferred]; it
// returns the same, wrapping work's error, when work runs out of
// jsLeaseWorkTimeout.
//
// When the bucket cannot be used at all (the account lacks the permissions,
// has no room for another stream, or the bucket's server is unreachable),
// work runs WITHOUT the lease, under ctx, and the bus warns once: failing
// instead would break a deployment that provisioned fine before the lease
// existed. A lease call that only ran out of time is tried a second time
// first, unless the server refused the account the bucket: a slow broker is
// not a missing permission. Work that then runs out of ctx without the lease
// is deferred too, since the lease calls spent part of its budget.
func (b *NATSBus) withJSLease(ctx context.Context, key string, work func(context.Context) error) error {
	contended, retried := false, false
	for {
		release, err := b.acquireJSLease(ctx, key)
		switch {
		case err == nil:
			defer release()
			wctx, cancel := context.WithTimeout(ctx, jsLeaseWorkTimeout)
			defer cancel()
			err := work(wctx)
			if err != nil && wctx.Err() != nil {
				return fmt.Errorf("%w: ran out of time holding the lease: %w", errJSProvisionDeferred, err)
			}
			return err
		case errors.Is(err, errJSLeaseBusy), contended:
			// Once another instance has been seen holding the lease, the
			// bucket works: a later failure to use it is no reason to
			// write alongside that holder.
			contended = true
			select {
			case <-ctx.Done():
				return fmt.Errorf("%w: another instance holds the lease: %w", errJSProvisionDeferred, ctx.Err())
			case <-time.After(jsLeaseRetryDelay):
			}
		case errors.Is(err, errJSLeaseUnavailable) && !retried &&
			errors.Is(err, context.DeadlineExceeded) && !b.jsLeaseDenied():
			retried = true
		case errors.Is(err, errJSLeaseUnavailable):
			b.jsLeaseWarnOnce.Do(func() {
				b.logger.Warn("eventbus: JetStream lease bucket unavailable — provisioning without it, so instances provisioning at the same time can overwrite each other's change; grant the account access to the key-value bucket (logged once per bus)",
					"bucket", jsLeaseBucket,
					"stream", b.jsCfg.Stream,
					"err", err,
				)
			})
			err := work(ctx)
			if err != nil && ctx.Err() != nil {
				return fmt.Errorf("%w: ran out of time without the lease: %w", errJSProvisionDeferred, err)
			}
			return err
		default:
			return err
		}
	}
}

// jsLeaseDenied reports whether the server has refused this connection a
// request on the lease bucket; like [NATSBus.jsLookupDenied], the refusal
// arrives as the connection's permissions violation.
func (b *NATSBus) jsLeaseDenied() bool {
	err := b.nc.LastError()
	return errors.Is(err, nats.ErrPermissionViolation) &&
		(strings.Contains(err.Error(), "KV_"+jsLeaseBucket) || strings.Contains(err.Error(), "$KV."+jsLeaseBucket+"."))
}

// acquireJSLease makes one attempt at the lease on key and returns its
// release. It returns errJSLeaseBusy when the lease is held,
// errJSLeaseUnavailable when the bucket cannot be used, and ctx's error
// when ctx ended.
func (b *NATSBus) acquireJSLease(ctx context.Context, key string) (release func(), err error) {
	unavailable := func(cause error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return fmt.Errorf("%w: %w", errJSLeaseUnavailable, cause)
	}
	kv, err := b.jsLeaseKV(ctx)
	if err != nil {
		return nil, unavailable(err)
	}
	cctx, cancel := context.WithTimeout(ctx, jsLeaseCallTimeout)
	defer cancel()
	// The value only identifies the holder to someone inspecting the
	// bucket; ownership is the revision Create returns.
	rev, err := kv.Create(cctx, key, []byte(rand.Text()))
	switch {
	case isJSWrongLastSequence(err):
		return nil, errJSLeaseBusy
	case err != nil:
		return nil, unavailable(err)
	}
	return func() {
		// Detached: the lease must be released although ctx may be done.
		rctx, cancel := context.WithTimeout(context.Background(), jsLeaseReleaseTimeout)
		defer cancel()
		// LastRevision: never delete a lease another instance took after
		// this one expired.
		if err := kv.Delete(rctx, key, jetstream.LastRevision(rev)); err != nil {
			b.logger.Debug("eventbus: JetStream lease release failed — it expires on its own",
				"key", key,
				"ttl", jsLeaseTTL,
				"err", err,
			)
		}
	}, nil
}

// jsLeaseKV opens the lease bucket, creating it only when it does not
// exist. A bucket another instance (or another runtime version, with other
// settings) created first is used as it is.
func (b *NATSBus) jsLeaseKV(ctx context.Context) (jetstream.KeyValue, error) {
	ctx, cancel := context.WithTimeout(ctx, jsLeaseCallTimeout)
	defer cancel()
	kv, err := b.js.KeyValue(ctx, jsLeaseBucket)
	if !errors.Is(err, jetstream.ErrBucketNotFound) {
		return kv, err
	}
	kv, err = b.js.CreateKeyValue(ctx, jetstream.KeyValueConfig{
		Bucket:      jsLeaseBucket,
		Description: "hexago eventbus provisioning leases",
		TTL:         jsLeaseTTL,
		MaxBytes:    jsLeaseBucketMaxBytes,
	})
	if errors.Is(err, jetstream.ErrBucketExists) {
		return b.js.KeyValue(ctx, jsLeaseBucket)
	}
	return kv, err
}

// isJSWrongLastSequence reports whether err is the broker's refusal of a
// key-value create because the key exists. A replicated bucket answers with
// a second code, and a create over an expired or deleted key can return the
// raw refusal.
func isJSWrongLastSequence(err error) bool {
	if errors.Is(err, jetstream.ErrKeyExists) {
		return true
	}
	var apiErr *jetstream.APIError
	return errors.As(err, &apiErr) && apiErr.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant
}

// jsStreamLeaseKey is the lease key for one stream's provisioning. Hex keeps
// any stream name a valid key.
func jsStreamLeaseKey(stream string) string {
	return "stream." + hex.EncodeToString([]byte(stream))
}

// jsConsumerLeaseKey is the lease key for claiming one durable consumer.
func jsConsumerLeaseKey(stream, durable string) string {
	return "consumer." + hex.EncodeToString([]byte(stream)) + "." + hex.EncodeToString([]byte(durable))
}
