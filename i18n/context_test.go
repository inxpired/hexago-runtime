package i18n

import (
	"context"
	"sync"
	"testing"
)

// resetGlobals restores package state at the end of a test. Tests that
// flip [SetDefaultLocale] or [SetTranslator] must defer this so they
// don't leak state into other tests in the same package run.
func resetGlobals(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		SetDefaultLocale(DefaultLocale)
		SetTranslator(nil)
	})
}

func TestFromContext_NilCtxReturnsDefault(t *testing.T) {
	resetGlobals(t)
	//nolint:staticcheck // SA1012: nil-safety is a documented contract; the test verifies it.
	if got := FromContext(nil); got != DefaultLocale {
		t.Errorf("FromContext(nil) = %q, want %q", got, DefaultLocale)
	}
}

func TestFromContext_MissingReturnsDefault(t *testing.T) {
	resetGlobals(t)
	if got := FromContext(context.Background()); got != DefaultLocale {
		t.Errorf("FromContext(bg) = %q, want %q", got, DefaultLocale)
	}
}

// TestFromContextOK_DistinguishesExplicitFromDefault asserts the core
// contract that motivates FromContextOK: it reports ok==true ONLY when
// a locale was explicitly attached via WithLocale, and ok==false (with
// loc == the process default) when the context carries none. This is
// what lets the NATS event bus propagate only request-resolved locales
// and never the process default (issue #3407).
func TestFromContextOK_DistinguishesExplicitFromDefault(t *testing.T) {
	resetGlobals(t)

	// No locale attached → ok==false, loc == default.
	if loc, ok := FromContextOK(context.Background()); ok || loc != DefaultLocale {
		t.Errorf("FromContextOK(bg) = (%q, %v), want (%q, false)", loc, ok, DefaultLocale)
	}

	// Explicit locale attached → ok==true, loc == attached.
	ctx := WithLocale(context.Background(), "id-ID")
	if loc, ok := FromContextOK(ctx); !ok || loc != "id-ID" {
		t.Errorf("FromContextOK(with id-ID) = (%q, %v), want (id-ID, true)", loc, ok)
	}
}

// TestFromContextOK_NilCtx asserts nil-safety mirrors FromContext:
// a nil ctx returns (default, false).
func TestFromContextOK_NilCtx(t *testing.T) {
	resetGlobals(t)
	//nolint:staticcheck // SA1012: nil-safety is a documented contract; the test verifies it.
	if loc, ok := FromContextOK(nil); ok || loc != DefaultLocale {
		t.Errorf("FromContextOK(nil) = (%q, %v), want (%q, false)", loc, ok, DefaultLocale)
	}
}

// TestFromContextOK_DefaultOverrideStillReportsNotOK asserts that a
// SetDefaultLocale override changes the returned loc on the miss path
// but NOT the ok flag — ok stays false because no locale was explicitly
// attached, so the bus still declines to propagate the (overridden)
// default.
func TestFromContextOK_DefaultOverrideStillReportsNotOK(t *testing.T) {
	resetGlobals(t)
	SetDefaultLocale("fr-CA")
	if loc, ok := FromContextOK(context.Background()); ok || loc != "fr-CA" {
		t.Errorf("FromContextOK(bg) after override = (%q, %v), want (fr-CA, false)", loc, ok)
	}
}

func TestWithLocale_RoundTrip(t *testing.T) {
	resetGlobals(t)
	ctx := WithLocale(context.Background(), "id-ID")
	if got := FromContext(ctx); got != "id-ID" {
		t.Errorf("FromContext = %q, want id-ID", got)
	}
}

func TestWithLocale_NilParentTreatedAsBackground(t *testing.T) {
	resetGlobals(t)
	//nolint:staticcheck // SA1012: nil-safety is a documented contract; the test verifies it.
	ctx := WithLocale(nil, "fr")
	if ctx == nil {
		t.Fatal("WithLocale(nil, ...) returned nil context")
		return
	}
	if got := FromContext(ctx); got != "fr" {
		t.Errorf("FromContext = %q, want fr", got)
	}
}

func TestWithLocale_OverridesParent(t *testing.T) {
	resetGlobals(t)
	parent := WithLocale(context.Background(), "en")
	child := WithLocale(parent, "id-ID")
	if got := FromContext(parent); got != "en" {
		t.Errorf("parent FromContext = %q, want en", got)
	}
	if got := FromContext(child); got != "id-ID" {
		t.Errorf("child FromContext = %q, want id-ID", got)
	}
}

func TestSetDefaultLocale_AffectsMissCases(t *testing.T) {
	resetGlobals(t)
	SetDefaultLocale("id-ID")
	if got := FromContext(context.Background()); got != "id-ID" {
		t.Errorf("FromContext after SetDefault = %q, want id-ID", got)
	}
	//nolint:staticcheck // SA1012: nil-safety is a documented contract.
	if got := FromContext(nil); got != "id-ID" {
		t.Errorf("FromContext(nil) after SetDefault = %q, want id-ID", got)
	}
}

func TestSetDefaultLocale_EmptyFallsBackToConst(t *testing.T) {
	resetGlobals(t)
	SetDefaultLocale("")
	if got := FromContext(context.Background()); got != DefaultLocale {
		t.Errorf("empty default did not fall back to %q, got %q", DefaultLocale, got)
	}
}

func TestTC_UsesIdentityByDefault(t *testing.T) {
	resetGlobals(t)
	got := TC(context.Background(), "project.list.search")
	if got != "project.list.search" {
		t.Errorf("TC default = %q, want identity", got)
	}
}

func TestTC_UsesInstalledTranslator(t *testing.T) {
	resetGlobals(t)
	SetTranslator(func(loc Locale, key string) string {
		return string(loc) + ":" + key
	})
	ctx := WithLocale(context.Background(), "id-ID")
	got := TC(ctx, "common.search")
	if got != "id-ID:common.search" {
		t.Errorf("TC = %q, want id-ID:common.search", got)
	}
}

func TestTC_NilCtxFlowsToTranslatorWithDefault(t *testing.T) {
	resetGlobals(t)
	SetTranslator(func(loc Locale, key string) string {
		return string(loc) + "|" + key
	})
	//nolint:staticcheck // SA1012: nil-safety is a documented contract; the test verifies it.
	got := TC(nil, "x")
	want := string(DefaultLocale) + "|x"
	if got != want {
		t.Errorf("TC(nil) = %q, want %q", got, want)
	}
}

func TestSetTranslator_NilResetsToIdentity(t *testing.T) {
	resetGlobals(t)
	SetTranslator(func(_ Locale, key string) string { return "X:" + key })
	if got := TC(context.Background(), "k"); got != "X:k" {
		t.Fatalf("translator not installed; got %q", got)
	}
	SetTranslator(nil)
	if got := TC(context.Background(), "k"); got != "k" {
		t.Errorf("after SetTranslator(nil), TC = %q, want identity (k)", got)
	}
}

// TestWithLocale_EmptyLocaleDoesNotStore is the regression test for
// issue #2008: WithLocale(ctx, "") previously stored an empty Locale that
// caused FromContext's type-assertion (ok=true, v="") to return "" instead
// of falling through to currentDefault(). The fix is a guard in WithLocale
// that skips the context.WithValue call when loc is empty, so FromContext
// sees no stored key and returns the default.
func TestWithLocale_EmptyLocaleDoesNotStore(t *testing.T) {
	resetGlobals(t)
	ctx := WithLocale(context.Background(), "")
	got := FromContext(ctx)
	if got != DefaultLocale {
		t.Errorf("FromContext(WithLocale(bg, \"\")) = %q, want default %q", got, DefaultLocale)
	}
}

// TestWithLocale_EmptyLocaleChain asserts that storing an empty locale
// deeper in a context chain does not shadow a real locale already stored
// in a parent context, and never returns an empty string from FromContext.
func TestWithLocale_EmptyLocaleChain(t *testing.T) {
	resetGlobals(t)
	parent := WithLocale(context.Background(), "id-ID")
	child := WithLocale(parent, "")
	// The empty WithLocale is a no-op, so child still carries "id-ID".
	got := FromContext(child)
	if got == "" {
		t.Errorf("FromContext after WithLocale(ctx, \"\") returned empty string")
	}
}

// TestConcurrent_SetAndRead exercises the atomic.Value swap path —
// SetTranslator + SetDefaultLocale + TC + FromContext running
// concurrently must not race (under -race) or panic. The readers run
// a fixed iteration count; the writer loops until they finish.
func TestConcurrent_SetAndRead(t *testing.T) {
	resetGlobals(t)

	var readers sync.WaitGroup
	stop := make(chan struct{})

	// Writer: loops until readers complete + stop is closed.
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		i := 0
		for {
			select {
			case <-stop:
				return
			default:
				i++
				SetTranslator(func(_ Locale, key string) string { return key })
				if i%100 == 0 {
					SetTranslator(nil)
					SetDefaultLocale("id-ID")
					SetDefaultLocale(DefaultLocale)
				}
			}
		}
	}()

	for range 4 {
		readers.Go(func() {
			ctx := WithLocale(context.Background(), "en")
			for range 10000 {
				_ = TC(ctx, "k")
				_ = FromContext(ctx)
			}
		})
	}

	readers.Wait()
	close(stop)
	<-writerDone
}
