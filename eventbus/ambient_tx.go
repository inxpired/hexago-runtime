package eventbus

import (
	"context"
	"fmt"

	"github.com/inxpired/hexago-runtime/txmanager"
)

// inAmbientTx reports whether ctx carries a transaction scoped by one of
// the txmanager managers (SQL, pgx or Mongo) — i.e. whether a
// Publish call is part of a unit of work that will commit or roll back
// after it returns.
func inAmbientTx(ctx context.Context) bool {
	if _, ok := txmanager.SQLTx(ctx); ok {
		return true
	}
	if _, ok := txmanager.PgxTxFromContext(ctx); ok {
		return true
	}
	return txmanager.MongoSessionActive(ctx)
}

// skippedPublishError is what Publish returns when it skipped dispatch
// because ctx was already done (#3889, #4258, #5416). Outside a
// transaction it is nil: request-scoped code gets "silently skipped, the
// request is gone anyway", the same on every Bus. Inside an ambient
// transaction it is ctxErr, wrapped: the txmanager managers commit on a
// detached context (#2568), so a nil here would let the enclosing
// transaction commit its write WITHOUT the event — an awaits row flipped
// to pending with no request ever published. Returning the error rolls
// the whole unit of work back instead.
func skippedPublishError(ctx context.Context, event string, ctxErr error) error {
	if !inAmbientTx(ctx) {
		return nil
	}
	return fmt.Errorf("eventbus: publish %q skipped inside a transaction — context already done: %w", event, ctxErr)
}
