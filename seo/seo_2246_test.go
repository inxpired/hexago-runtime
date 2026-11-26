package seo_test

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/seo"
)

// ─────────────────────── #2246 — OGMeta empty-title guard ────────────────────

// TestOGMeta_EmptyTitleEmitsNoTitleTags is a regression guard for issue #2246:
// OGMeta emitted og:title and twitter:title unconditionally, even when title
// is empty, producing `<meta property="og:title" content="">` which is invalid
// OpenGraph (og:title is required and must be non-empty per the OG spec).
//
// Design property: og:title and twitter:title must NOT be emitted when title
// is the empty string, matching the existing guard on description/image/ogType.
func TestOGMeta_EmptyTitleEmitsNoTitleTags(t *testing.T) {
	nodes := seo.OGMeta("", "", "", "")
	got := renderHead(t, nodes...)
	for _, forbidden := range []string{
		`og:title`,
		`twitter:title`,
	} {
		if strings.Contains(got, forbidden) {
			t.Errorf("#2246: %q emitted when title is empty; got:\n%s", forbidden, got)
		}
	}
}

// TestOGMeta_EmptyTitleWithOtherFields ensures the guard applies only to the
// title axis: other non-empty fields (description, image, ogType) must still
// be emitted when title is empty.
func TestOGMeta_EmptyTitleWithOtherFields(t *testing.T) {
	nodes := seo.OGMeta("", "A description", "https://example.com/img.png", "article")
	got := renderHead(t, nodes...)

	// Title tags must be absent.
	for _, forbidden := range []string{`og:title`, `twitter:title`} {
		if strings.Contains(got, forbidden) {
			t.Errorf("#2246: %q should be absent when title is empty; got:\n%s", forbidden, got)
		}
	}

	// Non-empty description/image/ogType must still appear.
	for _, want := range []string{
		`og:description`,
		`og:image`,
		`og:type`,
		`twitter:description`,
		`twitter:image`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("#2246: %q should still be emitted when title is empty; got:\n%s", want, got)
		}
	}
}

// TestOGMeta_NonEmptyTitleStillEmitted guards against over-suppression:
// a non-empty title must still produce og:title and twitter:title.
func TestOGMeta_NonEmptyTitleStillEmitted(t *testing.T) {
	nodes := seo.OGMeta("My Page", "", "", "")
	got := renderHead(t, nodes...)
	for _, want := range []string{`og:title`, `twitter:title`} {
		if !strings.Contains(got, want) {
			t.Errorf("#2246: %q must be emitted for a non-empty title; got:\n%s", want, got)
		}
	}
}
