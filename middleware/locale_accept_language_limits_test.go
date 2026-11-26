package middleware

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/i18n"
)

// Accept-Language arrives unauthenticated, so the parser's work is bounded by
// a byte cap and an entry cap. These tests assert what is read, not how long
// it takes.

// ascendingQHeader is n distinct tags with strictly ascending q-values, the
// worst order for a naive sort. Each tag is "xNNNNN".
func ascendingQHeader(n int) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = "x" + strconv.Itoa(10000+i) + ";q=0." + strconv.Itoa(100000+i)
	}
	return strings.Join(parts, ",")
}

func TestParseAcceptLanguage_HugeHeaderIsCapped(t *testing.T) {
	got := parseAcceptLanguage(ascendingQHeader(60000))
	if len(got) != maxAcceptLanguageTags {
		t.Fatalf("got %d tags, want the cap %d", len(got), maxAcceptLanguageTags)
	}
	// Only the first entries are examined, then ordered by q.
	if first, last := got[0], got[len(got)-1]; first != i18n.Locale("x"+strconv.Itoa(10000+maxAcceptLanguageTags-1)) || last != "x10000" {
		t.Errorf("got first %q, last %q: want the first %d entries in descending q", first, last, maxAcceptLanguageTags)
	}
}

func TestParseAcceptLanguage_EmptyAndWildcardEntriesCountTowardCap(t *testing.T) {
	for _, filler := range []string{"", "*"} {
		inside := strings.Repeat(filler+",", maxAcceptLanguageTags-1) + "id"
		if got := parseAcceptLanguage(inside); !slices.Equal(got, []i18n.Locale{"id"}) {
			t.Errorf("filler %q: entry number %d must be read; got %v", filler, maxAcceptLanguageTags, got)
		}
		outside := strings.Repeat(filler+",", maxAcceptLanguageTags) + "id"
		if got := parseAcceptLanguage(outside); len(got) != 0 {
			t.Errorf("filler %q: entry number %d must be ignored; got %v", filler, maxAcceptLanguageTags+1, got)
		}
	}
}

func TestParseAcceptLanguage_ByteCapNeverReturnsTruncatedTag(t *testing.T) {
	if got := parseAcceptLanguage(strings.Repeat("a", 100000)); len(got) != 0 {
		t.Errorf("one oversized entry: got %d tags (first %d bytes), want none", len(got), len(got[0]))
	}
	// The second entry straddles the limit: dropped whole.
	straddle := "id," + strings.Repeat("a", maxAcceptLanguageBytes)
	if got := parseAcceptLanguage(straddle); !slices.Equal(got, []i18n.Locale{"id"}) {
		t.Errorf("straddling entry: got %d tags, want only id", len(got))
	}
	// An entry that ends exactly at the limit is complete and kept.
	exact := strings.Repeat("a", maxAcceptLanguageBytes-len(",id")) + ",id"
	got := parseAcceptLanguage(exact + ",fr")
	if len(got) != 2 || got[1] != "id" {
		t.Errorf("entry ending at the limit: got %d tags, want 2 ending in id", len(got))
	}
}

func TestParseAcceptLanguage_EqualQKeepsHeaderOrder(t *testing.T) {
	got := parseAcceptLanguage("de;q=0.5,fr,en;q=0.5,id,nl;q=0.5,ja")
	want := []i18n.Locale{"fr", "id", "ja", "de", "en", "nl"}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestLocaleResolver_BrowserHeaderAndOversizedHeader(t *testing.T) {
	resolve := func(header string, supported []i18n.Locale) i18n.Locale {
		h, got := captureHandler()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Accept-Language", header)
		LocaleResolver(LocaleResolverOpts{Supported: supported, Fallback: "en"})(h).ServeHTTP(httptest.NewRecorder(), req)
		return *got
	}
	if got := resolve("id-ID,id;q=0.9,en-US;q=0.8,en;q=0.7", []i18n.Locale{"en", "id"}); got != "id" {
		t.Errorf("browser header: got %q, want id", got)
	}
	// A single entry past the byte cap yields nothing, even in open mode.
	if got := resolve(strings.Repeat("a", 100000), nil); got != "en" {
		t.Errorf("oversized header in open mode: got a %d-byte locale, want the fallback", len(got))
	}
}

// Open mode propagates a client tag to the context and, on the switch path,
// into a cookie, so every source is held to maxLocaleTagBytes.
func TestLocaleResolver_TagLengthCapAppliesToEverySource(t *testing.T) {
	atCap := strings.Repeat("a", maxLocaleTagBytes)
	overCap := atCap + "a"
	sources := []struct {
		name  string
		apply func(r *http.Request, opts *LocaleResolverOpts, tag string)
	}{
		{"header", func(r *http.Request, _ *LocaleResolverOpts, tag string) {
			r.Header.Set("Accept-Language", tag+",x")
		}},
		{"query", func(r *http.Request, _ *LocaleResolverOpts, tag string) {
			r.URL.RawQuery = "setlang=" + tag
		}},
		{"cookie", func(r *http.Request, _ *LocaleResolverOpts, tag string) {
			r.AddCookie(&http.Cookie{Name: "lang", Value: tag, HttpOnly: true, Secure: true})
		}},
		{"claim", func(_ *http.Request, opts *LocaleResolverOpts, tag string) {
			opts.ClaimResolver = func(*http.Request) i18n.Locale { return i18n.Locale(tag) }
		}},
		{"fallback", func(_ *http.Request, opts *LocaleResolverOpts, tag string) {
			opts.Fallback = i18n.Locale(tag)
		}},
	}
	for _, src := range sources {
		for _, tag := range []string{atCap, overCap} {
			t.Run(src.name+"/"+strconv.Itoa(len(tag)), func(t *testing.T) {
				opts := LocaleResolverOpts{QueryParam: "setlang", SetCookie: true, CookieName: "lang"}
				req := httptest.NewRequest(http.MethodPost, "/", nil)
				src.apply(req, &opts, tag)
				h, got := captureHandler()
				rec := httptest.NewRecorder()
				LocaleResolver(opts)(h).ServeHTTP(rec, req)

				if tag == atCap {
					if string(*got) != atCap {
						t.Fatalf("tag at the cap: got %q, want it accepted", *got)
					}
				} else if len(*got) > maxLocaleTagBytes || string(*got) == overCap {
					t.Fatalf("tag over the cap reached the context: %d bytes", len(*got))
				}
				cookies := rec.Result().Cookies()
				wantCookie := src.name == "query" && tag == atCap
				if (len(cookies) == 1) != wantCookie {
					t.Fatalf("got %d cookies, want a cookie only for an accepted query switch", len(cookies))
				}
			})
		}
	}
}
