package i18n

// nilsafe_test.go — the degenerate-input contract of the i18n context helpers.
//
// This package sits on the hot path of every rendered view, reached from
// handler code, from template helpers, and from generated ClassB files that a
// user may have edited. That means it is called with inputs the happy path
// never produces: a nil context (a hand-written helper that forgot to thread
// one), an empty locale (an unwired project), a nil translator (the process
// default before Install runs). None of those may panic, and each has a defined
// answer — that is the whole reason the guard clauses exist.

import (
	"context"
	"testing"
)

// TestTagWithBase_EmptyTagYieldsNoCandidates pins the lookup-candidate
// derivation's degenerate case. An empty locale must produce ZERO candidates,
// not one empty candidate — an empty candidate would match a catalog entry
// keyed by "" and silently resolve every key through it.
func TestTagWithBase_EmptyTagYieldsNoCandidates(t *testing.T) {
	if got := tagWithBase(""); got != nil {
		t.Errorf("tagWithBase(\"\") = %v, want nil", got)
	}
	if got := tagWithBase("id"); len(got) != 1 || got[0] != "id" {
		t.Errorf("tagWithBase(\"id\") = %v, want [id]", got)
	}
	got := tagWithBase("pt-br")
	if len(got) != 2 || got[0] != "pt-br" || got[1] != "pt" {
		t.Errorf("tagWithBase(\"pt-br\") = %v, want [pt-br pt] (region tag then language-only base)", got)
	}
	// A leading hyphen has no language part before it, so there is no base to
	// fall back to — one candidate, not an empty second one.
	if got := tagWithBase("-br"); len(got) != 1 || got[0] != "-br" {
		t.Errorf("tagWithBase(\"-br\") = %v, want the tag alone", got)
	}
}

// TestTC_FallsBackToTheIdentityTranslator pins the pre-Install answer: with no
// translator registered, TC returns the key itself rather than panicking or
// returning "". Generated views call TC through the tc() guard, whose fallback
// logic keys off exactly this ("the translator left it unresolved").
func TestTC_FallsBackToTheIdentityTranslator(t *testing.T) {
	prev, _ := translator.Load().(Translator)
	translator.Store(Translator(nil))
	t.Cleanup(func() {
		if prev != nil {
			SetTranslator(prev)
		} else {
			translator.Store(Translator(nil))
		}
	})

	if got := TC(context.Background(), "project.list.search"); got != "project.list.search" {
		t.Errorf("TC with no translator = %q, want the key (identity fallback)", got)
	}
	//nolint:staticcheck // SA1012: passing a nil ctx is exactly the contract under test.
	if got := TC(nil, "project.list.search"); got != "project.list.search" {
		t.Errorf("TC with a nil context = %q, want the key", got)
	}
}

// TestWithSwitchHrefs_NilContextAndEmptyMapAreDefined pins the two degenerate
// inputs the middleware's own callers can produce: a nil parent (a hand-written
// helper) and an empty href map (a project declaring fewer than two locales —
// the self-suppression case the whole toggle design rests on).
func TestWithSwitchHrefs_NilContextAndEmptyMapAreDefined(t *testing.T) {
	t.Run("nil parent is treated as Background", func(t *testing.T) {
		//nolint:staticcheck // SA1012: a nil parent is the documented input here.
		ctx := WithSwitchHrefs(nil, map[Locale]string{"id": "/x?setlang=id"})
		if ctx == nil {
			t.Fatal("WithSwitchHrefs returned a nil context")
			return
		}
		href, ok := SwitchHref(ctx, "id")
		if !ok || href != "/x?setlang=id" {
			t.Errorf("SwitchHref = (%q, %v), want the stored href", href, ok)
		}
	})

	t.Run("empty map is a no-op", func(t *testing.T) {
		base := context.Background()
		if got := WithSwitchHrefs(base, nil); got != base {
			t.Error("a nil href map derived a new context — self-suppression must not allocate")
		}
		if got := WithSwitchHrefs(base, map[Locale]string{}); got != base {
			t.Error("an empty href map derived a new context")
		}
	})

	t.Run("nil parent with an empty map still yields a usable context", func(t *testing.T) {
		//nolint:staticcheck // SA1012: a nil parent is the documented input here.
		ctx := WithSwitchHrefs(nil, nil)
		if ctx == nil {
			t.Fatal("WithSwitchHrefs(nil, nil) returned a nil context")
			return
		}
		if href, ok := SwitchHref(ctx, "id"); ok || href != "" {
			t.Errorf("SwitchHref = (%q, %v), want the not-present answer", href, ok)
		}
	})
}
