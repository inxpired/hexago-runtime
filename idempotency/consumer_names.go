package idempotency

import (
	"strings"
	"sync"
)

// consumerNames is the set of handler names [ConsumerWrapNamed] has been
// called with in this process (#5588). [beginClientKey] reads it to skip
// the pre-#5586 legacy probe for a principal named like one of them: a
// ConsumerWrapNamed record is name\x00eventKey, which is exactly the legacy
// shape of that principal's client key, so probing it would answer the
// request from the consumer's record (an existence oracle on event IDs)
// and lease the consumer's key.
//
// A name is added when ConsumerWrapNamed builds the handler, before any
// delivery, and is never removed: a handler lives for the process, and a
// name that outlives its handler only keeps one principal unprobed. The
// set is safe for concurrent use; reads, one per fresh scoped client key,
// take no lock.
var consumerNames sync.Map // name string -> struct{}

// registerConsumerName adds name to [consumerNames].
func registerConsumerName(name string) {
	consumerNames.Store(name, struct{}{})
}

// principalShadowsConsumer reports whether the pre-#5586 legacy shape of a
// client key scoped to principal can be a [ConsumerWrapNamed] record of a
// handler built in this process. The legacy key starts with the principal
// followed by a NUL, and a handler name is non-empty and NUL-free, so a
// name\x00eventKey record can only match when the name is the principal's
// part before its first NUL: the principal itself when it carries no NUL.
func principalShadowsConsumer(principal string) bool {
	name, _, _ := strings.Cut(principal, "\x00")
	_, ok := consumerNames.Load(name)
	return ok
}
