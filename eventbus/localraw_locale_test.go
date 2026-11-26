package eventbus

import (
	"context"
	"testing"

	"github.com/inxpired/hexago-runtime/i18n"
)

// TestLocalRawBus_PublishRaw_RestoresLocale: the in-process raw path
// restores the enqueue-time locale exactly as a NATS consumer does
// (#5438) — and, like extractLocale, ignores a value that is not a
// BCP-47 tag rather than handing it to i18n.WithLocale.
func TestLocalRawBus_PublishRaw_RestoresLocale(t *testing.T) {
	for _, tc := range []struct {
		name   string
		header string
		want   i18n.Locale
		wantOK bool
	}{
		{"valid tag", "id-ID", "id-ID", true},
		{"malformed tag ignored", "en_US.UTF-8", "", false},
		{"absent", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local := New(newSilentLogger())
			reg := NewLocalRegistry()
			reg.Register("user.registered", func() DomainEvent { return natsRoundTripEvent{} })
			var got i18n.Locale
			var ok bool
			local.Subscribe("user.registered", func(ctx context.Context, _ DomainEvent) error {
				got, ok = i18n.FromContextOK(ctx)
				return nil
			})
			headers := map[string]string{}
			if tc.header != "" {
				headers[LocaleHeader] = tc.header
			}
			if err := NewLocalRaw(local, reg).PublishRaw(context.Background(), "user.registered", []byte(`{"user_id":"u1"}`), headers); err != nil {
				t.Fatalf("PublishRaw: %v", err)
			}
			if ok != tc.wantOK || (tc.wantOK && got != tc.want) {
				t.Fatalf("handler locale = (%q, %v); want (%q, %v)", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}
