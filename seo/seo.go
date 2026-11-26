// Package seo provides SEO + structured-data helpers every Hexago
// public-facing project re-implements: JSON-LD schema constructors
// (Organization, Article, Service, BreadcrumbList) emitted as
// `<script type="application/ld+json">` blocks, OpenGraph / Twitter
// card meta tags, `<link rel="canonical">`, plus stdlib http.Handler
// builders for `/sitemap.xml` and `/robots.txt`.
//
// Design intent. The helpers are pure functions of their inputs — no
// hidden globals, no I/O, no reflection. Site-wide values (canonical
// base URL, organization name) are passed as arguments by the caller's
// composition root, mirroring how `auth` / `encryptor`
// stay free of package-level configuration. The reference impl that
// motivated this package (a reference site) used a package-level
// `SiteConfig`; the runtime form drops it so two services in the same
// process can carry different SEO defaults without stepping on each
// other.
//
// View output. The view-shaped helpers (Organization/Article/Service/
// BreadcrumbList/OGMeta/CanonicalLink) return view.Node values and
// compose into `Page.Head` exactly like any other head node. The
// http-shaped helpers (SitemapHandler, RobotsHandler) return
// http.HandlerFunc values for direct mux wiring.
package seo

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/urlsafe"
)

// ─────────────────────────── JSON-LD schemas ───────────────────────────

// Organization describes the publishing entity for the Organization
// schema.org type. Name and URL are load-bearing — Google Knowledge
// Panel requires both. The remaining fields are optional and emitted
// only when set; an Organization with just Name + URL still produces
// valid schema.org markup.
type Organization struct {
	Name        string
	LegalName   string
	URL         string
	Description string
	Logo        string
	// SameAs is the list of canonical profile URLs for the entity on
	// other platforms (GitHub, LinkedIn, Twitter, etc.). schema.org
	// uses this to disambiguate same-named organizations.
	SameAs []string
}

// OrganizationJSONLD returns the `<script type="application/ld+json">`
// node carrying an Organization schema. Marshal failures emit an
// empty RawHTML node rather than half-baked JSON — a page-level SEO
// hint should never fail a page render.
func OrganizationJSONLD(org Organization) view.Node {
	payload := map[string]any{
		"@context": "https://schema.org",
		"@type":    "Organization",
		"name":     org.Name,
	}
	if org.LegalName != "" {
		payload["legalName"] = org.LegalName
	}
	if org.URL != "" {
		payload["url"] = org.URL
	}
	if org.Description != "" {
		payload["description"] = org.Description
	}
	if org.Logo != "" {
		payload["logo"] = org.Logo
	}
	if len(org.SameAs) > 0 {
		payload["sameAs"] = org.SameAs
	}
	return jsonLDScript(payload)
}

// Article describes one blog-post / news-article schema.org Article.
// Headline + DatePublished are load-bearing — Google News and AMP
// require both. URL, Image, AuthorName, and DateModified are emitted
// only when set.
type Article struct {
	Headline      string
	Description   string
	URL           string
	Image         string
	AuthorName    string
	PublisherName string
	DatePublished time.Time
	DateModified  time.Time
}

// ArticleJSONLD returns the Article-schema script node.
func ArticleJSONLD(article Article) view.Node {
	payload := map[string]any{
		"@context": "https://schema.org",
		"@type":    "Article",
		"headline": article.Headline,
	}
	if article.Description != "" {
		payload["description"] = article.Description
	}
	if !article.DatePublished.IsZero() {
		payload["datePublished"] = article.DatePublished.Format(time.RFC3339)
	}
	if !article.DateModified.IsZero() {
		payload["dateModified"] = article.DateModified.Format(time.RFC3339)
	}
	if article.URL != "" {
		payload["url"] = article.URL
		// mainEntityOfPage signals which URL is the canonical page for
		// this article when the same content is reachable from multiple
		// URLs (RSS feed, syndication, etc.). Mirrors the article URL by
		// default — overridable by callers that need a different value
		// would need to construct the JSON-LD by hand, which is the
		// expected escape hatch for non-default shapes.
		payload["mainEntityOfPage"] = article.URL
	}
	if article.Image != "" {
		payload["image"] = article.Image
	}
	if article.AuthorName != "" {
		payload["author"] = map[string]any{
			"@type": "Person",
			"name":  article.AuthorName,
		}
	}
	if article.PublisherName != "" {
		payload["publisher"] = map[string]any{
			"@type": "Organization",
			"name":  article.PublisherName,
		}
	}
	return jsonLDScript(payload)
}

// Service describes a single Service schema.org entry — typically a
// consultancy offering, a SaaS plan, or a product surface. Name is
// load-bearing; everything else is emitted only when set.
type Service struct {
	Name        string
	Description string
	URL         string
	ProviderOrg string // emitted as nested provider.Organization.name
}

// ServiceJSONLD returns the Service-schema script node.
func ServiceJSONLD(service Service) view.Node {
	payload := map[string]any{
		"@context": "https://schema.org",
		"@type":    "Service",
		"name":     service.Name,
	}
	if service.Description != "" {
		payload["description"] = service.Description
	}
	if service.URL != "" {
		payload["url"] = service.URL
	}
	if service.ProviderOrg != "" {
		payload["provider"] = map[string]any{
			"@type": "Organization",
			"name":  service.ProviderOrg,
		}
	}
	return jsonLDScript(payload)
}

// Crumb is one item in a BreadcrumbList. Name is the human-readable
// label ("Home", "Work", the post title); URL is the absolute or
// site-rooted URL of the item. Pass crumbs in order from root to
// current page.
type Crumb struct {
	Name string
	URL  string
}

// BreadcrumbListJSONLD returns the BreadcrumbList-schema script node.
// Each crumb is wrapped in a ListItem with a 1-based position. Empty
// crumbs produce a valid (but empty) itemListElement; callers that
// want to skip emission entirely should branch on len(crumbs) == 0 at
// the call site.
func BreadcrumbListJSONLD(crumbs []Crumb) view.Node {
	items := make([]map[string]any, 0, len(crumbs))
	for i, c := range crumbs {
		entry := map[string]any{
			"@type":    "ListItem",
			"position": i + 1,
			"name":     c.Name,
		}
		if c.URL != "" {
			entry["item"] = c.URL
		}
		items = append(items, entry)
	}
	return jsonLDScript(map[string]any{
		"@context":        "https://schema.org",
		"@type":           "BreadcrumbList",
		"itemListElement": items,
	})
}

// ─────────────────────────── ItemList ───────────────────────────

// ItemListEntry is one item in an ItemList payload — a name plus the
// canonical URL of the item the index page links to. Description is
// optional and emitted only when non-empty; useful when the index
// rendering surfaces a one-line summary the search result can lift.
type ItemListEntry struct {
	Name        string
	URL         string
	Description string
}

// ItemList is a typed schema.org/ItemList payload — a generic
// "this page enumerates a set of named, URL'd items" wrapper used by
// index pages: services, products, blog posts, work case studies.
//
// Combined with per-detail-page schemas (Article on a blog post,
// Service on a service detail page, etc.) and a BreadcrumbList that
// roots each detail page back through the index, ItemList builds the
// "this page is a list of N things" signal that lets search engines
// emit numbered sitelinks under the index result.
//
// Name is the human-readable list title (e.g. "Services", "Products").
// Description is optional. Items renders to ListItem entries with
// 1-based positions in slice order — order matters in schema.org
// terms.
type ItemList struct {
	Name        string
	Description string
	Items       []ItemListEntry
}

// ItemListJSONLD returns the ItemList-schema script node. An empty
// Items slice returns view.RawHTML{} (no script emitted) so callers
// can wire the helper unconditionally and toggle inclusion by passing
// an empty list — same precedent as SpeculationRulesScript and the
// other JSON-LD helpers' "malformed hint never breaks a page render"
// posture.
//
// URLs are emitted verbatim. The substrate does not absolutify
// site-relative paths — that's a consumer concern (typically a
// per-site CanonicalBase prefix in a thin wrapper around this
// helper, mirroring the ServiceJSONLD canonicalization pattern).
func ItemListJSONLD(list ItemList) view.Node {
	if len(list.Items) == 0 {
		return view.RawHTML{}
	}
	items := make([]map[string]any, 0, len(list.Items))
	for i, e := range list.Items {
		entry := map[string]any{
			"@type":    "ListItem",
			"position": i + 1,
			"name":     e.Name,
		}
		if e.URL != "" {
			entry["url"] = e.URL
		}
		if e.Description != "" {
			entry["description"] = e.Description
		}
		items = append(items, entry)
	}
	payload := map[string]any{
		"@context":        "https://schema.org",
		"@type":           "ItemList",
		"name":            list.Name,
		"numberOfItems":   len(list.Items),
		"itemListElement": items,
	}
	if list.Description != "" {
		payload["description"] = list.Description
	}
	return jsonLDScript(payload)
}

// jsonLDScript marshals payload to a `<script type="application/ld+json">`
// node. Marshal failures (which should be unreachable for the typed
// shapes above, but possible for hand-built map values) emit an empty
// RawHTML node — a malformed SEO hint should never break a page render.
func jsonLDScript(payload any) view.Node {
	b, err := json.Marshal(payload)
	if err != nil {
		return view.RawHTML{}
	}
	return view.Script{Type: "application/ld+json", Body: string(b)}
}

// ─────────────────────────── OpenGraph / Twitter ───────────────────────────

// OGMeta returns the OpenGraph + Twitter Card meta tags every public
// page declares for rich previews on Facebook, LinkedIn, Twitter,
// Slack, Discord, etc. Title is load-bearing; description, image, and
// ogType are emitted only when non-empty.
//
// ogType is the OpenGraph object type — typical values are "website"
// (default landing page), "article" (blog post), "product" (catalog
// entry). When empty, no og:type tag is emitted; consumers usually pass
// "website" for the home/landing pages and "article" for detail pages.
//
// The twitter:card axis defaults to "summary_large_image" when image
// is non-empty and "summary" when it isn't — the two values cover
// every observed use case and match Twitter's documented
// recommendation for image-bearing vs text-only cards.
func OGMeta(title, description, image, ogType string) []view.Node {
	var out []view.Node
	// og:title is required per the OpenGraph spec and must be non-empty.
	// Emitting a content-less og:title / twitter:title tag (content="")
	// produces invalid OG markup; guard on non-empty matching the existing
	// guards for description, image, and ogType (issue #2246).
	if title != "" {
		out = append(out,
			view.Meta{Property: "og:title", Content: title},
			view.Meta{Name: "twitter:title", Content: title},
		)
	}
	if description != "" {
		out = append(out,
			view.Meta{Property: "og:description", Content: description},
			view.Meta{Name: "twitter:description", Content: description},
		)
	}
	if image != "" {
		// Sanitize the image URL so javascript: / data: / vbscript: schemes are
		// replaced with the safe placeholder "#" — the same guard applied by the
		// renderer's safeHref path (issue #2747). HTML-escaping alone does not
		// prevent a browser from following a javascript: URL embedded in a meta
		// Content attribute.
		safeImage := urlsafe.SanitizeURL(image)
		out = append(out,
			view.Meta{Property: "og:image", Content: safeImage},
			view.Meta{Name: "twitter:image", Content: safeImage},
		)
	}
	if ogType != "" {
		out = append(out, view.Meta{Property: "og:type", Content: ogType})
	}
	twitterCard := "summary"
	if image != "" {
		twitterCard = "summary_large_image"
	}
	out = append(out, view.Meta{Name: "twitter:card", Content: twitterCard})
	return out
}

// Absolutize returns url prefixed with canonicalBase when all three
// conditions hold: canonicalBase is non-empty, url is non-empty, and
// url starts with "/". In every other case url is returned verbatim:
//
//   - absolute URLs ("https://…") pass through unchanged so callers
//     that already have a fully-qualified image don't need to branch.
//   - empty url returns "" so callers can use Absolutize unconditionally
//     without emitting a stray base URL for omitted images.
//   - empty canonicalBase returns url unchanged — useful when the
//     production base is not yet set (e.g. local dev or test).
//
// This is the same one-liner used by ArticleJSONLD / ServiceJSONLD /
// BreadcrumbListJSONLD inside a reference site's scaffolded JSON-LD
// builders (issue #1292): `url = canonicalBase + url` when the three
// conditions hold; verbatim otherwise.
//
// Typical usage in a scaffolded head builder:
//
//	seo.OGMetaAbsolute(siteConfig.CanonicalBase, title, description, "/assets/img/og.png", "website")
//
// or stand-alone for other URL fields:
//
//	imageURL := seo.Absolutize(siteConfig.CanonicalBase, relativeOrAbsoluteURL)
func Absolutize(canonicalBase, url string) string {
	// Protocol-relative URLs start with "//" (e.g. "//cdn.example.com/img.png").
	// They are already fully-qualified (the browser inherits the page's scheme),
	// so prepending canonicalBase would produce a broken double-slash URL such as
	// "https://example.com//cdn.example.com/img.png". Detect and pass through.
	if url != "" && canonicalBase != "" && url[0] == '/' && (len(url) < 2 || url[1] != '/') {
		// Trailing slashes on the base are dropped: url starts with exactly
		// one "/", so "https://example.com/" + "/blog" would otherwise
		// yield a non-canonical double slash (issue #5313). This also
		// normalises the base [WithBaseURL] hands to the sitemap handler.
		return strings.TrimRight(canonicalBase, "/") + url
	}
	return url
}

// OGMetaAbsolute is a CanonicalBase-aware variant of OGMeta. It
// absolutizes image against canonicalBase via Absolutize before
// delegating to OGMeta, so site-relative paths like "/assets/img/og.png"
// become "https://example.com/assets/img/og.png" in the emitted
// og:image / twitter:image meta tags — the form social crawlers
// (Facebook, X, LinkedIn, Slack, WhatsApp) require. Absolute image
// URLs pass through unchanged; empty image emits no og:image tag.
//
// canonicalBase is typically read from an environment variable at boot
// (e.g. CANONICAL_BASE_URL) so the same binary serves correct
// og:image for both staging and production origins without a rebuild.
//
// Signature is a strict superset of OGMeta — callers can switch from
// OGMeta to OGMetaAbsolute by prepending canonicalBase without any
// other change to the call site:
//
//	// Before:
//	seo.OGMeta(title, description, image, ogType)
//	// After:
//	seo.OGMetaAbsolute(siteConfig.CanonicalBase, title, description, image, ogType)
//
// Issue: #1292.
func OGMetaAbsolute(canonicalBase, title, description, image, ogType string) []view.Node {
	return OGMeta(title, description, Absolutize(canonicalBase, image), ogType)
}

// OGMetaWithURL is the og:url-bearing variant of OGMetaAbsolute — the
// only OGMeta-family helper that can emit all four properties the
// OpenGraph Protocol (ogp.me) marks as REQUIRED for every page:
// og:title, og:type, og:image, and og:url (issue #3338). OGMeta and
// OGMetaAbsolute predate the og:url requirement being surfaced and
// keep their signatures for compatibility; new call sites that own a
// page URL should prefer OGMetaWithURL.
//
// og:url is the canonical URL of the page the OG object describes.
// Without it, social crawlers (Facebook, LinkedIn, Slack, WhatsApp)
// canonicalize the OG object to whatever URL they fetched — UTM
// variants, query-string pagination, and trailing-slash variants each
// become a separate social entity with separate share counts.
//
// pageURL may be site-relative ("/blog/post") or absolute
// ("https://example.com/blog/post"); it is resolved against
// canonicalBase via Absolutize, same as image. The og:url tag is
// emitted ONLY when the resolved URL is absolute (has both a scheme
// and a host): a relative og:url is invalid OGP markup and reproduces
// the exact fetched-URL ambiguity og:url exists to prevent, so the
// helper emits absolute-or-nothing — the same contract CanonicalLink
// applies to its href (issue #3436). In practice this means a relative
// pageURL with an empty canonicalBase (local dev, tests) silently
// skips og:url rather than shipping invalid markup to crawlers.
//
// The resolved URL is routed through [urlsafe.SanitizeURL] — the same
// chokepoint policy as og:image here and PageMeta.OGURL in the
// renderer (issue #2289); a dangerous scheme suppresses the tag
// entirely rather than emitting the "#" placeholder, because a "#"
// og:url would mislead crawlers more than no og:url at all.
//
// Signature is a strict superset of OGMetaAbsolute — callers switch by
// inserting pageURL after canonicalBase, and an empty pageURL produces
// byte-identical output to OGMetaAbsolute:
//
//	// Before:
//	seo.OGMetaAbsolute(siteConfig.CanonicalBase, title, description, image, ogType)
//	// After:
//	seo.OGMetaWithURL(siteConfig.CanonicalBase, "/blog/"+slug, title, description, image, ogType)
func OGMetaWithURL(canonicalBase, pageURL, title, description, image, ogType string) []view.Node {
	out := OGMeta(title, description, Absolutize(canonicalBase, image), ogType)
	resolved := Absolutize(canonicalBase, pageURL)
	if resolved == "" || !isAbsoluteURL(resolved) {
		return out
	}
	safe := urlsafe.SanitizeURL(resolved)
	if safe == urlsafe.Placeholder {
		return out
	}
	return append(out, view.Meta{Property: "og:url", Content: safe})
}

// isAbsoluteURL reports whether raw parses as an absolute URL carrying
// both a scheme and a host — the shape Google's canonical-URL guidance
// and the OpenGraph og:url property require. Opaque URIs (mailto:,
// javascript:, data:), site-relative paths ("/blog/post"), and
// protocol-relative URLs ("//example.com/x", no scheme) all report
// false, as does anything net/url cannot parse (embedded spaces,
// control characters).
func isAbsoluteURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme != "" && u.Host != ""
}

// ─────────────────────────── Canonical link ───────────────────────────

// CanonicalLink returns a `<link rel="canonical" href="...">` node for
// the given absolute URL. Empty absoluteURL emits an empty RawHTML node
// (no canonical link, no extra whitespace) so callers can wire the
// helper unconditionally in head templates without a per-page branch.
//
// absoluteURL MUST be absolute (carry both a scheme and a host):
// Google's canonical-URL specification requires absolute canonicals,
// and a relative canonical is resolved by each crawler against
// whatever URL it happened to fetch — the ambiguity a canonical exists
// to remove. The contract is enforced, not just documented (issue
// #3436): a non-absolute input — a site-relative path ("/blog/post"),
// a protocol-relative URL ("//example.com/x"), or an opaque URI with
// no host — emits an empty RawHTML node, matching the package posture
// that a malformed SEO hint suppresses itself rather than shipping
// invalid markup or failing a page render. Callers holding a relative
// path should resolve it first via [Absolutize].
//
// The view IR doesn't have a typed `<link rel="canonical">` primitive
// (Stylesheet emits `<link rel="stylesheet">`, with different escaping
// expectations), so this helper drops to RawHTML. The href is run
// through [urlsafe.SanitizeHref] (scheme-blocking) followed by
// escapeAttr (HTML attribute context) so dangerous schemes such as
// javascript: / data: / vbscript: are replaced with "#" and query
// strings with `&` survive the round-trip (issue #2747).
//
// When the URL is determined to be dangerous, the canonical link is
// omitted entirely (empty RawHTML) rather than emitting a "#" canonical
// — a "#" canonical would mislead crawlers more than no canonical at all.
func CanonicalLink(absoluteURL string) view.Node {
	if absoluteURL == "" {
		return view.RawHTML{}
	}
	// Enforce the documented absolute-URL contract (#3436): a relative
	// canonical is technically invalid per Google's canonical spec and is
	// re-anchored by each crawler to the URL it fetched — worse than no
	// canonical. Emit absolute-or-nothing, same as OGMetaWithURL's og:url.
	if !isAbsoluteURL(absoluteURL) {
		return view.RawHTML{}
	}
	// Sanitize the scheme: javascript:, data:, vbscript: (and their control-char
	// bypass variants) are replaced by "#". A canonical link to "#" is not useful
	// and would mislead crawlers, so we suppress the entire tag in that case.
	safe := urlsafe.SanitizeHref(absoluteURL)
	if safe == urlsafe.Placeholder {
		return view.RawHTML{}
	}
	return view.RawHTML{HTML: `<link rel="canonical" href="` + escapeAttr(safe) + `">`}
}

// escapeAttr is a minimal HTML attribute-context escaper for the small
// canonical-link surface. The IR-shaped nodes use the renderer's full
// escaper; RawHTML bypasses it, so we apply the four characters that
// matter for double-quoted attributes ourselves: & " < >. The single
// quote isn't relevant in double-quoted contexts but is escaped
// defensively for consistency with renderer-side behavior.
func escapeAttr(s string) string {
	r := strings.NewReplacer(
		"&", "&amp;",
		`"`, "&#34;",
		"'", "&#39;",
		"<", "&lt;",
		">", "&gt;",
	)
	return r.Replace(s)
}

// ─────────────────────────── FOUC mitigation ───────────────────────────

// ThemeInitScript returns a synchronous inline `<script>` that reads the
// user's stored theme preference from localStorage and applies it to the
// root `<html>` element via a `data-theme` attribute before the first CSS
// paint. Executing synchronously (not deferred, not async) ensures the
// correct background colour is set in the same frame as the browser's
// initial render — eliminating the white-to-dark (or dark-to-light) flash
// that occurs when theme tokens are applied after first paint.
//
// # Pairing with CriticalCSS
//
// ThemeInitScript must be placed BEFORE CriticalCSS in the head so the
// `data-theme` attribute is present when the browser evaluates the
// `html[data-theme="dark"]` rule in the inline <style>:
//
//	head := []view.Node{
//	    seo.ThemeInitScript(),
//	    seo.CriticalCSS(),
//	    seo.InitialLoaderHTML(brandName),
//	    serveassets.AsyncStylesheet("/assets/css/tokens.css"),
//	    seo.FontReadyScript("Inter Variable"),
//	}
//
// # Storage key
//
// The localStorage key is `"theme"`. Stored values the script recognises:
//
//   - `"dark"` → sets `data-theme="dark"` unconditionally.
//   - `"light"` → sets `data-theme="light"` unconditionally.
//   - Absent or any other value → falls back to the OS preference via
//     `window.matchMedia("(prefers-color-scheme: dark)")`.
//
// CriticalCSS emits matching CSS selectors for both explicit and
// media-query-derived dark mode — the two helpers are designed as a pair.
//
// # Blocked storage
//
// The localStorage read is wrapped in try/catch (issue #4965). Private
// browsing modes, sandboxed frames and browsers with site data blocked throw
// a SecurityError on the first touch of `localStorage`; unguarded, that
// would abort the script before any theme is applied. A failed read is
// treated as "no stored value", so the OS preference applies exactly as for
// a first-time visitor.
//
// # Security
//
// The localStorage read is never interpolated into the script body at
// server-render time; the entire script body is a static constant written
// verbatim into the page. There is no XSS surface: the script only writes
// to `document.documentElement.dataset.theme`, which is a bounded HTML
// attribute context, not innerHTML.
//
// # Browser support
//
// localStorage + matchMedia are baseline-universal (IE11+). The script
// has no external dependencies and no async operations — it is safe to
// use as the first head node in every Hexago HTML project.
//
// See: issue #644.
func ThemeInitScript() view.Node {
	return view.Script{Body: themeInitScript}
}

// themeInitScript is the pre-computed theme-init body. Static constant so
// TestThemeInitScript_GuardsBlockedStorage can assert byte-exact output and
// any accidental mutation is caught immediately.
//
// Script semantics:
//  1. Read localStorage['theme'] inside try/catch; a throwing read (blocked
//     storage, issue #4965) leaves t null.
//  2. If "dark" or "light", set html.dataset.theme directly.
//  3. Otherwise: if OS prefers dark, set html.dataset.theme = "dark";
//     leave the attribute absent for light-OS (CriticalCSS defaults to
//     the light palette, so no attribute is required for the light case).
const themeInitScript = `` +
	`(function(){` +
	`var t=null;try{t=localStorage.getItem('theme');}catch(_){}` +
	`if(t==='dark'||t==='light'){document.documentElement.dataset.theme=t;return;}` +
	`if(window.matchMedia&&window.matchMedia('(prefers-color-scheme:dark)').matches){` +
	`document.documentElement.dataset.theme='dark';}` +
	`})()`

// styleCloseTagRE rejects ANY case-insensitive "</style" occurrence in CSS
// destined for an inline <style> block. This is deliberately broad: per the
// HTML5 RAWTEXT end-tag-name state (§12.2.5.8), after the tag name "style" the
// parser closes the element on a "/" (self-closing) OR any whitespace (which
// transitions to "before attribute name state" and still emits a valid end
// tag) — not only on an immediate ">". So "</style >", "</style foo>" and
// "</style/foo>" all break out of the style block just like "</style>". A
// whitespace-or-">"-only guard (the previous `</style\s*>` form) missed the
// space-then-attribute and "/" variants — a script-injection vector.
//
// No legitimate CSS ever contains the 7-character sequence "</style", so
// rejecting the bare prefix (regardless of what follows) is safe and closes
// every breakout variant at once.
var styleCloseTagRE = regexp.MustCompile(`(?i)</style`)

// CriticalCSS returns the inline <style> block that paints the canvas in
// the correct theme colour before the async main stylesheet arrives, and
// provides the splash-screen rules that pair with InitialLoaderHTML.
//
// The emitted rules cover three concerns:
//
//  1. Canvas colour — paints html{background} from the Hexago default
//     palette before tokens.css lands, eliminating the white-flash on
//     first paint even for dark-mode users whose AsyncStylesheet'd tokens
//     haven't arrived yet.
//
//  2. Content hide — sets .brand-root{visibility:hidden} so the
//     partially-styled page body never appears during the FOUC window.
//     The matching reveal rule (.brand-root{visibility:visible}) lives in
//     the scaffolded public.css so content becomes visible the instant
//     that stylesheet applies — same render frame, no JS required.
//
//  3. Loader styles — positions the .initial-loader overlay and animates
//     the pulse dot; pairs with the HTML emitted by InitialLoaderHTML.
//
// Compose CriticalCSS after ThemeInitScript in the page head so
// the `data-theme` attribute is set before the browser evaluates the
// `html[data-theme="dark"]` rule:
//
//	head := []view.Node{seo.ThemeInitScript(), seo.CriticalCSS()}
//
// See ThemeInitScript for the canonical head-composition order.
//
// The inline block is ~300 bytes and has zero effect on TTFB or FCP.
//
// # Operator-curated CSS
//
// Projects with a non-default palette can append their own above-the-fold
// rules without copying or replacing the defaults by passing one or more
// extra CSS strings:
//
//	myCanvas := `html{background:#1a1a2e}html[data-theme="dark"]{background:#0d0d1a}`
//	head := []view.Node{
//	    seo.ThemeInitScript(),
//	    seo.CriticalCSS(myCanvas),
//	    seo.InitialLoaderHTML("MySaaS"),
//	}
//
// Each extra string is appended inside the same inline `<style>` tag, in
// the order supplied, separated by newlines. Calling with no args preserves
// the existing behaviour (scaffold defaults only).
//
// The extra CSS guard rejects any string containing a </style> close tag
// (including variants like "</style >") to prevent style-block breakout.
//
// See: issues #624, #626, #632, #644, #651.
func CriticalCSS(extraCSS ...string) view.Node {
	body := criticalCSS
	if len(extraCSS) > 0 {
		var safe []string
		for _, css := range extraCSS {
			// Reject any extra CSS string containing a </style> close tag
			// (case-insensitive, with optional whitespace before ">") to
			// prevent breakout from the style block. The previous guard used
			// Contains(ToLower, "</style>") which missed "</style >" and
			// "</style\t>". styleCloseTagRE covers all HTML-spec whitespace
			// variants. This mirrors the guard view.Script.Body applies for
			// </script>.
			if styleCloseTagRE.MatchString(css) {
				continue
			}
			safe = append(safe, css)
		}
		if len(safe) > 0 {
			body += "\n" + strings.Join(safe, "\n")
		}
	}
	return view.RawHTML{HTML: "<style>" + body + "</style>"}
}

// criticalCSS is the pre-computed critical-path style block.
// Kept as a named constant so TestCriticalCSS_EmitsInlineStyle can
// assert byte-exact output without hardcoding the implementation twice.
const criticalCSS = `` +
	// 1. Canvas colour — Hexago scaffold default palette.
	`html{background:#f8fafc}` +
	`html[data-theme="dark"]{background:#0b1220}` +
	`@media (prefers-color-scheme:dark){html:not([data-theme="light"]){background:#0b1220}}` +
	// 2. Hide the content root until public.css reveals it.
	`.brand-root{visibility:hidden}` +
	// 3. Initial-loader overlay.
	`.initial-loader{position:fixed;inset:0;display:flex;align-items:center;justify-content:center;z-index:9999;pointer-events:none}` +
	`.initial-loader-mark{display:flex;align-items:center;gap:10px;font-size:1.25rem;font-weight:700;letter-spacing:-.01em}` +
	`.initial-loader-dot{width:10px;height:10px;border-radius:999px;background:#6366f1;animation:initial-loader-pulse 1.2s ease-in-out infinite}` +
	`@keyframes initial-loader-pulse{0%,100%{opacity:.35;transform:scale(.8)}50%{opacity:1;transform:scale(1)}}`

// InitialLoaderHTML returns the branded splash overlay that is visible
// from first paint until the async public.css loads and hides it.
//
// # Placement — Page.Body, NOT Page.Head
//
// InitialLoaderHTML emits a block-level <div> element. Block-level
// elements are invalid inside <head> under HTML5; browsers auto-recover
// by implicitly opening <body>, which produces malformed DOM and
// unreliable rendering. Always compose this node as the FIRST child of
// Page.Body:
//
//	page := view.Page{
//	    Head: []view.Node{
//	        seo.ThemeInitScript(),
//	        seo.CriticalCSS(),
//	        serveassets.AsyncStylesheet("/css/tokens.css"),
//	        seo.FontReadyScript("Inter Variable"),
//	    },
//	    Body: []view.Node{
//	        seo.InitialLoaderHTML("MySaaS"), // FIRST body child
//	        // ... rest of page content
//	    },
//	}
//
// Placing it first in Body ensures it is rendered before any content
// node, so the branded splash is visible during the FOUC window from
// first paint.
//
// # Overlay structure
//
// The overlay consists of:
//
//   - A full-screen .initial-loader container (styled by CriticalCSS).
//   - A .initial-loader-mark inner row with the animated .initial-loader-dot
//     pulse followed by the given brandName.
//
// The overlay disappears automatically when public.css applies — no JS
// needed. public.css must include:
//
//	.initial-loader { display: none; }
//	.brand-root     { visibility: visible; }
//
// (The scaffolded public.css emits these two lines at the top.) If
// public.css fails to load entirely, the loader persists — which is the
// correct fallback (the site is broken anyway).
//
// brandName is the human-readable product name displayed next to the
// pulse dot ("Acme", "MySaaS", etc.). Pass an empty string to
// show only the animated dot without a text label.
//
// The aria-hidden="true" attribute excludes the overlay from
// accessibility trees — it is decorative and adds no information for
// screen-reader users; the actual page content is what matters.
//
// See: issues #626, #632, #650.
func InitialLoaderHTML(brandName string) view.Node {
	inner := `<div class="initial-loader-dot"></div>` + htmlEscape(brandName)
	return view.RawHTML{HTML: `` +
		`<div class="initial-loader" aria-hidden="true">` +
		`<div class="initial-loader-mark">` +
		inner +
		`</div>` +
		`</div>`}
}

// htmlEscape escapes the five HTML-special characters in text content.
// InitialLoaderHTML renders brandName into a text context that is not
// inside a quoted attribute, so we must escape <, >, &, " and ' to
// prevent XSS if a dynamic brand name is passed.
func htmlEscape(s string) string {
	r := strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		`"`, "&#34;",
		"'", "&#39;",
	)
	return r.Replace(s)
}

// ─────────────────────────── FOUT mitigation ───────────────────────────

// FontReadyScript returns an inline `<script>` block that waits for the
// named web-font families to resolve via `document.fonts.load()`, then
// adds the `fonts-loaded` class to `document.body`. Loader CSS and reveal
// transitions gate on `body.fonts-loaded` so content is only shown once
// Inter Variable (or whichever font the project uses) has fully swapped
// in — eliminating the FOUT (Flash Of Unstyled Text) that occurs when
// Inter Variable swaps over Inter Fallback after the async @font-face
// resolves.
//
// # Usage
//
//	seo.FontReadyScript("Inter Variable")
//	seo.FontReadyScript("Inter Variable", "Fira Code")  // multi-font
//
// Each family name is passed as the font-name portion of a CSS font
// shorthand to `document.fonts.load`: `"1em Inter Variable"`. Multiple
// families are fanned out to `Promise.all` so the class is added only
// when every named font is ready.
//
// Empty call (no families, or all-blank families) returns an empty
// view.RawHTML node — the caller can wire FontReadyScript unconditionally
// without a branch for "no custom fonts on this page".
//
// # Robustness (head placement + font 404s)
//
// The script is safe to place in <head>, before <body> has parsed, and safe
// when the font file 404s. Two guards make this hold:
//
//   - document.body null-guard: when the load promise settles before the body
//     element exists, the class is added on DOMContentLoaded instead of
//     dereferencing a null document.body (which threw
//     "Cannot read properties of null (reading 'classList')" on every page).
//   - rejection handler: document.fonts.load rejects when the woff2 fails to
//     load (a missing self-hosted font file). The reject branch STILL adds
//     fonts-loaded, so a page whose animations are gated on
//     `body.fonts-loaded .animated-on-load { opacity: 0 }` can never be left
//     permanently invisible by a font that never arrives.
//
// A missing document.fonts (very old browsers) also falls through to adding
// the class immediately, so the reveal never depends on the CSS Font Loading
// API being present.
//
// # CSS pairing
//
// The loader CSS (from CriticalCSS or your project CSS) should include:
//
//	.brand-root { visibility: hidden; }
//	body.fonts-loaded .brand-root { visibility: visible; }
//
// Combined with `.brand-root{visibility:hidden}` from CriticalCSS, the
// content is hidden until BOTH public.css has loaded (which sets
// `.brand-root{visibility:visible}` directly) AND the fonts are ready
// (which adds `body.fonts-loaded` first). If you want the reveal to wait
// for both the CSS and the font, gate the reveal rule on `body.fonts-loaded`
// in your public.css instead.
//
// # Mandatory: font-display: swap
//
// FontReadyScript detects the moment a font is available in the browser's
// font cache, but it cannot eliminate FOIT (Flash Of Invisible Text) on its
// own. The @font-face rule for every custom web font MUST include
// `font-display: swap` so the browser renders with the fallback font
// immediately rather than blocking text paint while the custom font is
// downloading:
//
//	@font-face {
//	    font-family: "Inter Variable";
//	    src: url("/assets/fonts/InterVariable.woff2") format("woff2");
//	    font-display: swap;  /* required: render with fallback, then swap */
//	}
//
// Without `font-display: swap` the browser may use `font-display: block`
// (the default) which hides all text for up to 3 seconds while the font
// downloads — invisible text is a worse user experience than a brief FOUT.
//
// # Companion: serveassets.FontPreload
//
// To reduce the font-swap gap (the window between first paint and when the
// custom font arrives), add a `<link rel="preload">` for each font file so
// the browser fetches it early, in parallel with CSS:
//
//	head = append(head, serveassets.FontPreload("/assets/fonts/InterVariable.woff2", "font/woff2"))
//
// `serveassets.FontPreload` lives in the `serveassets` package (not
// `seo`). The combination of `font-display: swap` + FontPreload +
// FontReadyScript gives the lowest-FOUT result: text is always visible
// (swap), the font arrives earlier (preload), and the reveal transition waits
// for the correct font metrics (FontReadyScript). See [serveassets.FontPreload]
// for the full signature and crossorigin attribute details.
//
// # Browser support
//
// `document.fonts.load()` (CSS Font Loading API) is baseline-modern
// (Chrome 35+, Firefox 41+, Safari 10+). No IE11 or legacy-Edge
// fallback is provided; projects requiring wider compatibility should
// add a feature-detect or polyfill at the project level.
//
// # Security
//
// Family names are escaped for JavaScript single-quoted string context
// (backslash + single-quote + HTML-special characters) so a dynamic
// family name cannot inject script. Pass only values you control; in
// practice font family names come from source code, not user input.
//
// See: issue #633.
func FontReadyScript(families ...string) view.Node {
	var active []string
	for _, f := range families {
		if strings.TrimSpace(f) != "" {
			active = append(active, f)
		}
	}
	if len(active) == 0 {
		return view.RawHTML{}
	}

	// Build: document.fonts.load("1em <family>") for each family, then add the
	// fonts-loaded class through a shared m() callback that:
	//   - null-guards document.body (the script may run in <head> before <body>
	//     parses; deferring to DOMContentLoaded avoids the null-classList throw);
	//   - is passed as BOTH the fulfil and reject handler (.then(m, m)) so a font
	//     that 404s still adds the class rather than leaving `.animated-on-load`
	//     elements stuck at opacity:0 forever.
	// A missing document.fonts (legacy browsers) falls through to m() directly.
	// The m() body keeps the literal `document.body.classList.add('fonts-loaded')`
	// so downstream callers/tests can grep for the exact reveal call.
	var loadExpr string
	if len(active) == 1 {
		loadExpr = `document.fonts.load('1em ` + jsEscapeString(active[0]) + `')`
	} else {
		var loads []string
		for _, f := range active {
			loads = append(loads, `document.fonts.load('1em `+jsEscapeString(f)+`')`)
		}
		loadExpr = `Promise.all([` + strings.Join(loads, ",") + `])`
	}
	body := `(function(){function m(){if(document.body){document.body.classList.add('fonts-loaded');}else{document.addEventListener('DOMContentLoaded',m);}}if(document.fonts&&document.fonts.load){` +
		loadExpr + `.then(m,m);}else{m();}})()`
	return view.Script{Body: body}
}

// jsEscapeString escapes a string for embedding in a JavaScript
// single-quoted string literal context. Only the characters that would
// break out of a single-quoted JS string (backslash and single-quote)
// need escaping in practice. HTML-special characters (<, >, &, ") are
// also escaped so the script element doesn't need CDATA wrapping when
// rendered into an HTML document — the renderer enforces that Body must
// not contain "</script>", and this escaping ensures that invariant is
// preserved regardless of the family name value.
//
// Additionally, the following line-terminator characters are escaped
// because they terminate a JS string literal (producing a SyntaxError
// or, worse, allow partial injection) when left raw:
//
//   - \n  (U+000A LINE FEED)
//   - \r  (U+000D CARRIAGE RETURN)
//   - \u2028 (U+2028 LINE SEPARATOR) — treated as a line terminator in
//     pre-ES2019 parsers and by many tools that emit HTML
//   - \u2029 (U+2029 PARAGRAPH SEPARATOR) — same
//
// The three-digit \xNN form is used for \n and \r to keep the escapes
// ASCII-safe; \uNNNN is used for U+2028 and U+2029 to be readable.
func jsEscapeString(s string) string {
	r := strings.NewReplacer(
		`\`, `\\`,
		`'`, `\'`,
		"\n", `\n`,
		"\r", `\r`,
		"\u2028", `\u2028`,
		"\u2029", `\u2029`,
		"<", `\x3c`,
		">", `\x3e`,
		"&", `\x26`,
		`"`, `\x22`,
	)
	return r.Replace(s)
}

// ─────────────────────────── Sitemap / robots ───────────────────────────

// Route is one entry in a sitemap. Loc is the absolute URL or
// site-rooted path; the SitemapHandler joins it to the request-derived
// base URL when the path is relative. LastMod is emitted as the
// `<lastmod>` element only when non-zero; Priority is emitted as
// `<priority>` only when non-empty (sitemap.org allows the field to be
// absent and crawlers treat missing priority as 0.5).
type Route struct {
	Loc      string
	LastMod  time.Time
	Priority string
}

// SitemapOption configures [SitemapHandler] via its variadic option list.
// The zero-option call preserves SitemapHandler's original, pre-existing
// behavior exactly (issue #2690's request-derived-base contract) —
// SitemapOption is purely additive.
type SitemapOption func(*sitemapConfig)

type sitemapConfig struct {
	baseURL string
}

// WithBaseURL pins SitemapHandler's base URL for absolutizing
// site-relative [Route.Loc] values to a fixed, operator-configured
// value (e.g. `"https://example.com"`, typically read from the same
// CANONICAL_BASE_URL-style config a project already computes for its
// canonical links / og:url tags — see [Absolutize], [OGMetaWithURL]).
//
// When set, the incoming request's Host header is NEVER consulted:
// every request gets the same fixed base regardless of what Host (or
// X-Forwarded-* headers) the client sends. This closes the
// host-header-injection gap where a spoofed Host reflects verbatim into
// every absolute `<loc>` the sitemap emits, poisoning the URLs crawlers
// see for the site (issue #3996) — the same class of defect
// [CanonicalLink] (#3436) and og:url (#3338) were hardened against.
//
// Without WithBaseURL, SitemapHandler falls back to its original,
// pre-existing request-derived-base behavior (deriving scheme+host from
// r.TLS / X-Forwarded-Proto / r.Host, per issue #2690) — set this option
// in production; the fallback exists only for backward compatibility
// with callers that haven't adopted it (dev/test convenience — trusts
// r.Host unconditionally, exactly as before this fix).
func WithBaseURL(base string) SitemapOption {
	return func(c *sitemapConfig) {
		c.baseURL = base
	}
}

// SitemapHandler returns an http.HandlerFunc that emits an XML sitemap
// listing every route. The returned handler:
//
//   - emits `Content-Type: application/xml; charset=utf-8`
//   - emits `Cache-Control: public, max-age=3600` (1 hour — crawlers
//     poll sitemaps less frequently than pages; this avoids byte-stable
//     re-generation on every Googlebot hit but still propagates new
//     content within an hour)
//   - emits `X-Content-Type-Options: nosniff` (consistent with sibling
//     handlers; prevents a proxy or CDN that mis-types the response from
//     allowing a browser to sniff it as HTML or script — issue #2447)
//   - joins site-relative Loc values (starting with "/") to a base URL
//     so the emitted `<loc>` is always absolute as required by
//     sitemaps.org §2.1 (issue #2690). The base is [WithBaseURL]'s fixed
//     value when supplied (recommended for production — see
//     [WithBaseURL]'s docs for why r.Host must not be trusted, issue
//     #3996); otherwise it falls back to the request-derived base
//     (r.Host and r.TLS / X-Forwarded-Proto header — when r.Host is
//     empty, e.g. tests using path-only URLs, Loc is emitted verbatim)
//   - escapes Loc through escapeAttr (handles `& < >` in slugs)
//   - formats LastMod as YYYY-MM-DD in UTC (sitemap.org accepts both
//     ISO 8601 datetime and date-only; date-only is the minimal form
//     and what every observed Hexago consumer emits)
//
// Routes is captured by reference at construction time — callers that
// need dynamic routes (e.g., sitemap entries derived from a database)
// should rebuild the handler per request or pass a slice that's
// updated atomically. The simple slice-capture is the right shape for
// the static-route case (fewer than 50 routes, with the slice rebuilt
// at boot).
func SitemapHandler(routes []Route, opts ...SitemapOption) http.HandlerFunc {
	var cfg sitemapConfig
	for _, opt := range opts {
		opt(&cfg)
	}
	return func(w http.ResponseWriter, r *http.Request) {
		base := cfg.baseURL
		if base == "" {
			base = sitemapRequestBase(r)
		}
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		var b strings.Builder
		b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
		b.WriteString(`<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">` + "\n")
		for _, rt := range routes {
			b.WriteString("  <url>\n")
			b.WriteString("    <loc>")
			b.WriteString(escapeAttr(Absolutize(base, rt.Loc)))
			b.WriteString("</loc>\n")
			if !rt.LastMod.IsZero() {
				fmt.Fprintf(&b, "    <lastmod>%s</lastmod>\n", rt.LastMod.UTC().Format("2006-01-02"))
			}
			if rt.Priority != "" {
				fmt.Fprintf(&b, "    <priority>%s</priority>\n", escapeAttr(rt.Priority))
			}
			b.WriteString("  </url>\n")
		}
		b.WriteString("</urlset>\n")
		_, _ = w.Write([]byte(b.String()))
	}
}

// sitemapRequestBase derives a base URL string ("scheme://host") from the
// incoming request for use as the canonicalBase argument to Absolutize.
// This is SitemapHandler's FALLBACK path, used only when the handler was
// NOT configured with [WithBaseURL] — production deployments should set
// WithBaseURL (see its docs, issue #3996) rather than rely on this
// request-derived fallback, which trusts r.Host unconditionally (see
// Security note below). Scheme detection order:
//  1. r.TLS non-nil → "https"
//  2. X-Forwarded-Proto header, restricted to "http" or "https" (any other
//     value is silently ignored and falls through to the "http" default)
//  3. fallback "http"
//
// Returns "" when r.Host is empty so Absolutize leaves relative paths
// verbatim rather than producing a malformed "://path" URL.
//
// Security: the X-Forwarded-Proto header is not trusted unconditionally —
// only "http" and "https" (case-insensitive) are accepted; any other value
// (e.g. "javascript") is discarded. This prevents a spoofed header from
// injecting an arbitrary scheme into the absolute <loc> URLs emitted by
// SitemapHandler (issue #2877). r.Host itself, however, IS trusted
// verbatim by this fallback path — that is the documented, pre-existing
// behavior pinned by issue #2690's regression test and is why
// [WithBaseURL] exists: a caller that cannot guarantee a trusted Host
// header (i.e. every internet-facing deployment) must configure
// WithBaseURL to avoid host-header injection (issue #3996).
func sitemapRequestBase(r *http.Request) string {
	host := r.Host
	if host == "" {
		return ""
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	} else if proto := r.Header.Get("X-Forwarded-Proto"); proto != "" {
		// Accept only the two legal HTTP schemes; discard anything else.
		switch strings.ToLower(proto) {
		case "https":
			scheme = "https"
		case "http":
			scheme = "http"
			// Any other value (e.g. "javascript", "data", attacker-controlled) falls
			// through to the "http" default — don't trust it.
		}
	}
	return scheme + "://" + host
}

// robotsStripNewlines removes CR and LF characters from s to prevent
// directive injection into the text/plain robots.txt body. A disallow
// path or sitemap URL containing a newline would let a caller inject
// arbitrary extra robots directives (e.g. "Allow: /" or a second
// User-agent block) into the output.
func robotsStripNewlines(s string) string {
	return strings.NewReplacer("\r", "", "\n", "").Replace(s)
}

// RobotsHandler returns an http.HandlerFunc that emits `/robots.txt`
// allowing every user-agent everywhere except the given disallow paths.
// The returned handler:
//
//   - emits `Content-Type: text/plain; charset=utf-8`
//   - emits `Cache-Control: public, max-age=86400` (24 hours — robots
//     directives change rarely; daily refresh is the conventional
//     cadence used by every observed Hexago consumer)
//   - emits `X-Content-Type-Options: nosniff` (consistent with sibling
//     handlers; prevents a proxy or CDN that mis-types the response from
//     allowing a browser to sniff it as HTML or script — issue #2447)
//   - emits one `Disallow: <path>` line per entry in disallow
//   - when sitemapURL is non-empty, emits a trailing
//     `Sitemap: <url>` line — most crawlers honor this hint to find
//     the sitemap without hard-coding `/sitemap.xml`
//
// Empty disallow with empty sitemapURL emits a permissive
// `User-agent: *\n` body — useful for projects that want robots.txt
// to advertise "everything is crawlable" rather than 404'ing requests
// to the path.
//
// Disallow paths and sitemapURL are sanitized: CR and LF characters are
// stripped to prevent newline injection of extra robots directives.
func RobotsHandler(disallow []string, sitemapURL string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		var b strings.Builder
		b.WriteString("User-agent: *\n")
		for _, d := range disallow {
			fmt.Fprintf(&b, "Disallow: %s\n", robotsStripNewlines(d))
		}
		if sitemapURL != "" {
			fmt.Fprintf(&b, "\nSitemap: %s\n", robotsStripNewlines(sitemapURL))
		}
		_, _ = w.Write([]byte(b.String()))
	}
}
