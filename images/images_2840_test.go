package images_test

// Tests for issue #2840: Picture hardcodes loading="lazy" with no override.
// LCP hero images above the fold must be able to opt out of lazy-loading to
// avoid inflating Largest Contentful Paint (Core Web Vitals).

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/images"
)

// TestPicture_DefaultLoadingIsLazy guards that the zero-value Pipeline still
// emits loading="lazy" — existing below-the-fold usage is unchanged.
func TestPicture_DefaultLoadingIsLazy(t *testing.T) {
	p := images.Pipeline{
		Source:    "/img/card.png",
		Widths:    []int{400, 800},
		Formats:   []images.Format{images.JPEG(80)},
		URLPrefix: "/images/",
		// Loading: ""  — zero value, must default to lazy
	}
	got := renderFragment(t, images.Picture(p, "card image", ""))
	if !strings.Contains(got, `loading="lazy"`) {
		t.Errorf("#2840: default (empty Loading) must emit loading=\"lazy\"; got:\n%s", got)
	}
}

// TestPicture_EagerLoadingOverride is the primary regression guard for issue
// #2840. The design property: when Pipeline.Loading is set to "eager", the
// fallback <img> must carry loading="eager" instead of loading="lazy", giving
// developers an escape hatch for above-the-fold LCP images.
func TestPicture_EagerLoadingOverride(t *testing.T) {
	p := images.Pipeline{
		Source:    "/img/hero.png",
		Widths:    []int{800, 1200},
		Formats:   []images.Format{images.JPEG(80)},
		URLPrefix: "/images/",
		Loading:   "eager",
	}
	got := renderFragment(t, images.Picture(p, "hero image", ""))

	// Must carry loading="eager", not loading="lazy".
	if !strings.Contains(got, `loading="eager"`) {
		t.Errorf("#2840: Loading=eager must emit loading=\"eager\"; got:\n%s", got)
	}
	if strings.Contains(got, `loading="lazy"`) {
		t.Errorf("#2840: Loading=eager must NOT emit loading=\"lazy\"; got:\n%s", got)
	}
}

// TestPicture_FetchPriorityOmittedByDefault guards that fetchpriority= is not
// emitted when Pipeline.FetchPriority is empty — the browser default (auto) is
// correct for most images and the attribute should not appear spuriously.
func TestPicture_FetchPriorityOmittedByDefault(t *testing.T) {
	p := images.Pipeline{
		Source:    "/img/card.png",
		Widths:    []int{400},
		Formats:   []images.Format{images.JPEG(80)},
		URLPrefix: "/images/",
		// FetchPriority: ""  — zero value, attribute must be omitted
	}
	got := renderFragment(t, images.Picture(p, "card", ""))
	if strings.Contains(got, `fetchpriority=`) {
		t.Errorf("#2840: empty FetchPriority must not emit fetchpriority= attribute; got:\n%s", got)
	}
}

// TestPicture_FetchPriorityHighEmitted is the companion regression guard: when
// Pipeline.FetchPriority is "high", the fallback <img> must carry
// fetchpriority="high". This is the recommended pairing for LCP images:
//
//	Loading: "eager", FetchPriority: "high"
func TestPicture_FetchPriorityHighEmitted(t *testing.T) {
	p := images.Pipeline{
		Source:        "/img/hero.png",
		Widths:        []int{800, 1200},
		Formats:       []images.Format{images.JPEG(80)},
		URLPrefix:     "/images/",
		Loading:       "eager",
		FetchPriority: "high",
	}
	got := renderFragment(t, images.Picture(p, "hero", ""))

	if !strings.Contains(got, `fetchpriority="high"`) {
		t.Errorf("#2840: FetchPriority=high must emit fetchpriority=\"high\"; got:\n%s", got)
	}
	if !strings.Contains(got, `loading="eager"`) {
		t.Errorf("#2840: Loading=eager must emit loading=\"eager\"; got:\n%s", got)
	}
}

// TestPicture_LoadingLazyExplicit confirms that explicitly setting Loading to
// "lazy" produces the same result as the default (zero value).
func TestPicture_LoadingLazyExplicit(t *testing.T) {
	p := images.Pipeline{
		Source:    "/img/below-fold.png",
		Widths:    []int{400},
		Formats:   []images.Format{images.JPEG(80)},
		URLPrefix: "/images/",
		Loading:   "lazy",
	}
	got := renderFragment(t, images.Picture(p, "below-fold image", ""))
	if !strings.Contains(got, `loading="lazy"`) {
		t.Errorf("#2840: explicit Loading=lazy must emit loading=\"lazy\"; got:\n%s", got)
	}
}

// TestPicture_LoadingValueEscaped guards that the Loading field is HTML-escaped
// before it is embedded in the loading= attribute — defence-in-depth for any
// consumer that constructs a Pipeline from user-controlled data.
func TestPicture_LoadingValueEscaped(t *testing.T) {
	p := images.Pipeline{
		Source:    "/img/photo.png",
		Widths:    []int{400},
		Formats:   []images.Format{images.JPEG(80)},
		URLPrefix: "/images/",
		Loading:   `lazy" onload="evil()`,
	}
	got := renderFragment(t, images.Picture(p, "photo", ""))
	if strings.Contains(got, `onload="evil()"`) {
		t.Errorf("#2840: Loading value with injection chars must be HTML-escaped; got:\n%s", got)
	}
}

// TestPicture_FetchPriorityValueEscaped guards that the FetchPriority field is
// HTML-escaped before embedding in the fetchpriority= attribute.
func TestPicture_FetchPriorityValueEscaped(t *testing.T) {
	p := images.Pipeline{
		Source:        "/img/photo.png",
		Widths:        []int{400},
		Formats:       []images.Format{images.JPEG(80)},
		URLPrefix:     "/images/",
		FetchPriority: `high" onload="evil()`,
	}
	got := renderFragment(t, images.Picture(p, "photo", ""))
	if strings.Contains(got, `onload="evil()"`) {
		t.Errorf("#2840: FetchPriority value with injection chars must be HTML-escaped; got:\n%s", got)
	}
}
