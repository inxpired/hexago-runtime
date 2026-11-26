package i18n

import (
	"context"
	"testing"
)

// TestCurrentDefault pins both branches of currentDefault via the
// public accessor: the unset path returns DefaultLocale, and an
// explicit SetDefaultLocale is reflected.
func TestCurrentDefault(t *testing.T) {
	t.Cleanup(func() { SetDefaultLocale(DefaultLocale) })

	if got := CurrentDefault(); got != DefaultLocale {
		t.Errorf("CurrentDefault default = %q; want %q", got, DefaultLocale)
	}
	SetDefaultLocale("fr")
	if got := CurrentDefault(); got != "fr" {
		t.Errorf("CurrentDefault after SetDefaultLocale(fr) = %q; want fr", got)
	}
}

// TestTC_IdentityPassthrough pins the context-carrying translator
// accessor: with the default (identity) translator wired, TC returns
// the key verbatim regardless of the context's locale.
func TestTC_IdentityPassthrough(t *testing.T) {
	t.Cleanup(func() { SetTranslator(nil) }) // restores identity

	if got := TC(context.Background(), "project.list.search"); got != "project.list.search" {
		t.Errorf("TC identity passthrough = %q; want the key verbatim", got)
	}
	ctx := WithLocale(context.Background(), "fr")
	if got := TC(ctx, "x.y"); got != "x.y" {
		t.Errorf("TC with locale ctx (identity) = %q; want x.y", got)
	}
}
