package eventbus

import (
	"context"

	"github.com/nats-io/nats.go"

	"github.com/inxpired/hexago-runtime/i18n"
)

// LocaleHeader is the NATS message header carrying the publisher's
// request-scoped i18n locale (a BCP-47 tag such as "en", "id-ID").
//
// When [NATSBus.Publish] is called with a context that has a locale
// explicitly stamped by [i18n.WithLocale] (typically by the
// LocaleResolver HTTP middleware on the inbound request path), the
// publisher writes this header. The subscriber-side message handler
// reads it and stamps the locale back into the consumer context via
// [i18n.WithLocale] before dispatching to subscribed handlers, so a
// handler calling [i18n.TC] on the NATS path resolves the SAME locale
// it would on the in-process [LocalBus] path.
//
// This closes the sibling-transport gap that made locale resolution
// backend-dependent: the tenant ID and the deadline already survive
// the NATS hop ([TenantIDHeader] / [DeadlineHeader]); before this
// header the locale did NOT, so switching the bus backend Local→NATS
// silently changed which locale [i18n.TC] resolved (issue #3407).
//
// Wire format: the raw locale string. Absent header = no locale was
// explicitly attached to the publisher's ctx. The process default is
// deliberately NOT written — only an explicitly-resolved request
// locale crosses the hop, so a consumer whose [i18n.SetDefaultLocale]
// differs from the publisher's is not silently overridden by the
// publisher's default (it falls back to its own default via
// [i18n.FromContext], matching [LocalBus]).
const LocaleHeader = "X-Hexago-Locale"

// injectLocale writes [LocaleHeader] into headers when ctx carries a
// locale explicitly attached via [i18n.WithLocale]. No-op when ctx has
// no explicit locale (the canonical case for publishes that never
// resolved a request locale) — the process default is intentionally
// not propagated so the consumer's own default governs, matching
// [LocalBus].
func injectLocale(ctx context.Context, headers nats.Header) {
	if loc, ok := i18n.FromContextOK(ctx); ok && loc != "" {
		headers.Set(LocaleHeader, string(loc))
	}
}

// extractLocale returns a context derived from parent that carries the
// locale from [LocaleHeader], mirroring [injectLocale] on the publish
// side. No-op (returns parent unchanged) when the header is absent,
// empty, or not a syntactically valid BCP-47 tag ([isBCP47Tag]) — so a
// consumer with no propagated (or malformed) locale resolves its own
// process default via [i18n.FromContext], matching the in-process
// [LocalBus] path.
//
// Validation matters here specifically because, unlike
// [github.com/inxpired/hexago-runtime/middleware.LocaleResolver] (which validates every strategy —
// cookie, Accept-Language, claim, terminal fallback — through the same
// grammar check before calling [i18n.WithLocale]), extractLocale is a
// SECOND, independent context-locale producer that crosses a service
// boundary: the header traveled over the wire from a NATS message, so it
// may have been written by a non-Hexago producer, a compromised
// publisher, or an operator manually replaying a message with an
// arbitrary header value — none of which went through LocaleResolver's
// validation. Without this check, an unvalidated string reaches
// [i18n.WithLocale] and from there the consumer's rendering pipeline and
// `<html lang>` (#4018).
func extractLocale(parent context.Context, headers nats.Header) context.Context {
	return localeFromRaw(parent, headers.Get(LocaleHeader))
}

// WithLocaleHeader returns ctx carrying the request locale a stored message
// recorded under [LocaleHeader] in headers — the map form the outbox keeps
// (outbox.EnqueueBus captures the publisher's locale there, #5438) — when it
// is a syntactically valid BCP-47 tag, and ctx unchanged otherwise. It
// applies the same check as the NATS consumer and [LocalRawBus.PublishRaw].
//
// Use it in a relay publisher that decodes a stored record and publishes
// it through a transport with no raw-publish path, as the generated
// outboxRelayPublisher's interim branch does (#5566), so consumers render
// in the locale of the request that enqueued the event.
func WithLocaleHeader(ctx context.Context, headers map[string]string) context.Context {
	return localeFromRaw(ctx, headers[LocaleHeader])
}

// localeFromRaw stamps raw (a [LocaleHeader] value) onto parent via
// [i18n.WithLocale] when it is a syntactically valid BCP-47 tag, and
// returns parent unchanged otherwise. Shared by the NATS consumer
// ([extractLocale]) and the in-process raw path ([LocalRawBus.PublishRaw],
// #5438), so both validate identically.
func localeFromRaw(parent context.Context, raw string) context.Context {
	if raw == "" || !isBCP47Tag(raw) {
		return parent
	}
	return i18n.WithLocale(parent, i18n.Locale(raw))
}

// maxLocaleTagBytes caps one language tag, as the HTTP locale resolver does.
const maxLocaleTagBytes = 64

// isBCP47Tag reports whether s looks like a syntactically valid BCP-47
// language tag: RFC 5646 permits only ASCII letters, digits, and
// hyphens, with hyphen-separated subtags. POSIX locales ("en_US.UTF-8")
// use underscores and dots that are NOT part of BCP-47 grammar and must
// be rejected, as is a tag longer than maxLocaleTagBytes.
//
// Deliberately duplicated from (rather than importing)
// [github.com/inxpired/hexago-runtime/middleware]'s unexported helper of the same name and
// contract — eventbus keeps zero dependency on middleware
// so a project can wire NATS without pulling in the HTTP-locale package,
// mirroring the same "stay a leaf package" rationale intersvcauth
// already documents for inlining writeJSONError instead of importing
// httperr.
func isBCP47Tag(s string) bool {
	if s == "" || len(s) > maxLocaleTagBytes {
		return false
	}
	for _, ch := range s {
		ok := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-'
		if !ok {
			return false
		}
	}
	return true
}
