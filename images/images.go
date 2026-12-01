// Package images implements a content-negotiated image pipeline for
// hexago sites: source images on disk are transformed on first
// request to a configured set of widths × formats, the transformed
// bytes are cached for the next request, and the consumer's HTML
// gets a `<picture>` with full srcset coverage and a fallback `<img>`.
//
// Pure-Go core. The substrate ships JPEG output out of the box using
// the stdlib's image/jpeg encoder + golang.org/x/image/draw for
// high-quality resampling. Extra formats (WebP, AVIF) are added by
// consumers via the Format interface — a one-method adapter around
// any encoder library. Splitting it this way keeps hexago's
// dependency footprint at one new module (golang.org/x/image)
// regardless of which formats the consumer enables.
//
// Supported source formats. The pipeline can decode source images in
// the formats registered with Go's image package at the time the
// program starts. Out of the box (with no extra blank imports), only
// PNG, JPEG, and GIF are registered. BMP, TIFF, WebP, AVIF, and
// other formats are NOT registered by default — a source image in one
// of those formats will cause Handler to return HTTP 415 (Unsupported
// Media Type). To extend the supported set, add blank imports in the
// consumer's main package, for example:
//
//	import _ "golang.org/x/image/bmp"
//	import _ "golang.org/x/image/tiff"
//	import _ "golang.org/x/image/webp"  // decode-only; no AVIF without a C library
//
// Transparency. JPEG output has no alpha channel, so the built-in JPEG
// Format flattens transparent PNG/GIF sources onto an opaque white
// background before encoding (issue #5435). Custom Formats receive the
// resized image with its alpha intact.
//
// The Format interface controls output encoding, not input decoding —
// JPEG(quality) is the only built-in output format. The set of
// decodable source formats is determined entirely by which decoders
// are registered (blank-imported) in the binary.
//
// EXIF orientation. Phones and cameras store pixels in sensor order and
// record a JPEG EXIF orientation tag instructing the viewer to rotate or
// mirror on display; Go's image/jpeg decoder does not apply this tag. The
// pipeline reads the tag itself and reorients the decoded pixels to their
// natural top-left display order BEFORE resizing, so portrait photos are
// resized and cached upright rather than sideways. Sources with no EXIF
// block, an unreadable tag, or the identity orientation are resized
// exactly as decoded. The reorientation is applied to the pixels, so the
// cached output carries no EXIF and needs none.
//
// Cache-on-first-request. The first hit for a given (source, width,
// format) decodes + resizes + encodes and writes the result under
// CacheDir as `<sha-of-source>-<width>.<format>`, or, for a Format that
// implements [CacheKeyer] (the built-in JPEG does),
// `<sha-of-source>-<settings-tag>-<width>.<format>`, so pipelines that
// share a CacheDir with different encoder settings do not serve each
// other's files. Subsequent hits serve the cached file. The cache
// survives process restarts; bumping the source mtime invalidates it
// (the sha is computed over source-bytes, so edits-in-place change the
// key).
//
// HTTP caching. A variant URL names the source, a width and a format, so
// it stays the same when the bytes behind it change (a source edit, new
// encoder settings). Every variant is therefore served with
// `Cache-Control: public, max-age=0, must-revalidate` and a strong ETag
// computed from the bytes served: a browser or CDN keeps the copy but asks
// before using it again, and gets 304 with no body while the bytes are
// unchanged (issue #5920). HEAD and Range requests are answered too
// (net/http.ServeContent).
//
// Set CacheDir. A 304 saves the transfer, not the work: the handler needs
// the variant's bytes to compute the ETag. With CacheDir empty, or while a
// cache write keeps failing, every conditional request runs the whole
// decode, resize and encode again. A custom Loader is also read again, to
// recompute the source key, on the first request after that key's 30 s memo
// has expired.
//
// Eviction of orphaned variants. When an in-place source edit is
// detected (the default filesystem loader's key memo sees a new
// modtime and recomputes a different content-hash key), Handler
// best-effort removes the OLD key's variant file for every entry of
// the Pipeline's full Widths × Formats set, under the current encoder
// settings, before serving the new content — so CacheDir does not grow
// unbounded across repeated in-place re-uploads (issue #4389). Files
// written under earlier encoder settings stay on disk. Removal errors
// are logged and otherwise ignored; eviction is a disk-reclamation
// nicety, never a request-path failure. Eviction only applies to the
// default filesystem loader (custom Loaders don't expose a
// stat-based modtime signal to detect the edit).
//
// Why on-demand and not pre-warm at boot. Pre-warming a 1M-image
// catalog at boot would push RTO past any sane bound. On-demand
// transform amortizes the cost across actual user requests; an
// edge-CDN in front (Cloudflare, Fastly) can keep the cached bytes and,
// following the headers above, revalidates them with this handler, which
// then answers 304 without sending the body again. For
// a small portfolio site, manually pre-warming the 5–20 images that
// ever render is always an option (call Handler against each variant
// at deploy time).
//
// What this is NOT. Not an image manager — there is no upload API,
// no S3-backed source store, no user-controlled crop/rotate. Source
// images are static assets the developer commits to the repo or
// provides via a pre-existing storage adapter. This package is the
// transform + serve layer only.
package images

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"image"
	_ "image/gif" // decode-only registration
	"image/jpeg"
	_ "image/png" // decode-only registration
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/image/draw"

	"github.com/inxpired/hexago-runtime/view"
)

// Format is an encoder for one output image format. Consumers with a
// custom format (WebP via gen2brain/webp, AVIF via gen2brain/avif,
// JXL, …) implement this interface and pass the value into Pipeline.
//
// Name is the URL-suffix and srcset extension (e.g. "jpeg", "webp",
// "avif"). MIMEType is the HTTP Content-Type. Encode writes the
// final-format bytes for img to w.
//
// Built-in: JPEG. Other formats are intentionally consumer-supplied
// so the substrate stays free of optional deps — a hexago consumer
// who only needs JPEG output never pulls a WebP encoder.
//
// A Format whose output depends on settings (quality, speed, lossless)
// should also implement [CacheKeyer].
type Format interface {
	Name() string
	MIMEType() string
	Encode(w io.Writer, img image.Image) error
}

// CacheKeyer is an optional interface of a [Format]. A Format that
// implements it keeps the disk-cached variants of different settings apart
// (issue #5921). Without it the cache file name depends only on the source
// bytes, the width and the Format name, so pipelines that share a CacheDir
// serve each other's files whatever their settings are.
//
// CacheKey returns a string describing every setting that changes the
// encoded bytes, for example "q75-lossless". Any characters are allowed:
// the file name carries a short hash of it. An empty string means "no
// settings". A struct that wraps a value by embedding the Format interface
// does not promote that value's CacheKey; declare it on the wrapper.
type CacheKeyer interface {
	CacheKey() string
}

// JPEG returns the built-in JPEG Format with the given quality (1–100).
// Quality 80 is the standard web default — good enough for photos at
// most viewing sizes and ~30% smaller than quality 95.
func JPEG(quality int) Format {
	if quality < 1 {
		quality = 1
	} else if quality > 100 {
		quality = 100
	}
	return jpegFormat{quality: quality}
}

type jpegFormat struct{ quality int }

// Name returns the format identifier "jpeg" for this format.
func (jpegFormat) Name() string { return "jpeg" }

// MIMEType returns the MIME content type "image/jpeg" for this format.
func (jpegFormat) MIMEType() string { return "image/jpeg" }

// Encode writes img to w as a JPEG at the quality level configured when the format was created.
func (j jpegFormat) Encode(w io.Writer, img image.Image) error {
	return jpeg.Encode(w, img, &jpeg.Options{Quality: j.quality})
}

// CacheKey implements [CacheKeyer]: JPEG variants encoded at different
// qualities are cached in different files.
func (j jpegFormat) CacheKey() string { return "q" + strconv.Itoa(j.quality) }

// Pipeline configures one image-transform pipeline. Source is the
// path to the source image on disk (or a key the consumer's
// loader resolves to a Reader — see Loader for that path). Widths
// is the set of target widths in CSS pixels; the substrate emits a
// srcset entry per width × format combination. Formats lists the
// formats to emit; the first Format that the requesting browser
// accepts wins. CacheDir is where transformed bytes persist.
//
// URLPrefix is the path the Handler mounts under (e.g. "/images/").
// Picture uses URLPrefix to build srcset hrefs.
type Pipeline struct {
	Source    string
	Widths    []int
	Formats   []Format
	CacheDir  string
	URLPrefix string
	// Loader is an optional source-bytes reader. When nil, Source is
	// read from the local filesystem with os.Open. Consumers with
	// images in S3 / Vercel Blob / a database supply a custom loader
	// that takes the Source string and returns the bytes.
	Loader func(source string) (io.ReadCloser, error)

	// SourceWidth and SourceHeight are the pixel dimensions of the original
	// source image. When both are set (> 0), Picture emits a height= attribute
	// on the fallback <img> in addition to width=, allowing the browser to
	// derive the intrinsic aspect ratio and reserve the correct vertical space
	// before the image loads — completing the Cumulative Layout Shift (CLS)
	// prevention that width= alone cannot achieve (issue #2706). The height is
	// computed proportionally: height = ceil(targetWidth × SourceHeight / SourceWidth).
	//
	// When either field is zero (the default), only width= is emitted on the
	// fallback <img> (backward-compatible behaviour; issue #2250).
	//
	// These fields control the HTML hint only — the transform pipeline uses the
	// actual decoded image dimensions and is unaffected by these values.
	//
	// EXIF orientation caveat (issue #3926). transform reorients pixels per
	// the source's EXIF orientation tag (see the package doc's "EXIF
	// orientation" section) AFTER computing raw dimensions but BEFORE
	// resizing, so for orientation values 5–8 (a 90° turn — the common
	// portrait-phone case) the bytes it actually serves carry the SWAPPED,
	// post-orientation aspect ratio. SourceWidth/SourceHeight must be
	// populated with that same post-orientation pair, or the height= hint
	// computed above disagrees with the served aspect ratio and
	// reintroduces the CLS defect these fields exist to prevent. A raw
	// image.DecodeConfig call reports the PRE-orientation pair — do not
	// pass its Width/Height straight through; call [SourceDimensions] on
	// the same raw source bytes first to get the pair already swapped for
	// orientation 5–8 (a no-op for orientations 1–4 and for non-JPEG /
	// EXIF-less sources).
	SourceWidth  int
	SourceHeight int

	// Loading controls the loading= attribute on the fallback <img>.
	// Valid values are "lazy" (the default when empty) and "eager".
	// Set to "eager" for above-the-fold LCP images (hero/product) so the
	// browser fetches them immediately instead of deferring until after
	// layout — lazy-loading an LCP image inflates Largest Contentful Paint
	// and hurts Core Web Vitals (issue #2840).
	//
	// Example: Loading: "eager"  // hero image above the fold
	Loading string

	// FetchPriority controls the fetchpriority= attribute on the fallback
	// <img>. Valid values are "high", "low", and "auto" (the browser default
	// when the attribute is omitted, which is what happens when this field is
	// empty). Set to "high" together with Loading: "eager" on the page's LCP
	// image to signal to the browser that this fetch should start immediately
	// and with elevated priority (issue #2840).
	//
	// Example: FetchPriority: "high"  // LCP image
	FetchPriority string
}

// keyMemo is the in-process memoization entry for a resolved cacheKey.
// It pairs the source-file modtime at which the key was computed with
// the key string itself. If the file is modified (modtime changes), the
// entry is stale and cacheKey is re-invoked to recompute.
//
// For the default filesystem loader the entry is validated against the
// source modtime. Custom loaders do not expose a stat-like API, so their
// entries carry an expiry instead (customKeyTTL): within the TTL the
// memoised key is reused without re-reading and re-hashing the source
// (issue #5432); after it the source is re-read and the key recomputed.
type keyMemo struct {
	modtime string    // formatted as time.Time.String() for map-key stability; default loader only
	key     string    //
	expires time.Time // custom loader only; zero for the default loader
}

// customKeyTTL bounds how long a custom Loader's content-hash key is
// memoised in-process. Custom loaders (S3, a database, ...) cannot be
// cheaply stat'ed, so without a memo every request, cache hit or not,
// would fetch and SHA-256 the whole source (up to 32 MiB). The TTL is the
// upper bound on how long an in-place source edit stays invisible.
const customKeyTTL = 30 * time.Second

// Handler returns an http.Handler that serves transformed image
// variants. Request paths must look like
// `<URLPrefix><base>.<width>.<format>`. The handler:
//  1. Validates width ∈ Pipeline.Widths and format ∈ Pipeline.Formats.
//  2. For the default filesystem loader: if the in-process key memo has
//     an entry for the source, attempts the on-disk cache with the memo'd
//     key first — no source read is required on a warm hit. On a miss (or
//     no memo), falls back to the full stat + hash path and updates the
//     memo. Custom loaders memoise the key for a short TTL (30 s) instead
//     of a modtime check, so a warm hit does not re-fetch and re-hash the
//     source on every request; an in-place source edit is picked up once
//     the TTL lapses (issue #5432).
//  3. On cache hit, serves the cached bytes with the right MIME, a
//     strong ETag over those bytes and `Cache-Control: public, max-age=0,
//     must-revalidate`; a request whose If-None-Match names that ETag gets
//     304 (issue #5920). A miss is served with the same headers.
//  4. On cache miss, decodes the source, resizes to width preserving
//     aspect ratio (height computed from source aspect), encodes via
//     the requested Format, writes both to the cache and the response.
//     The cache write is atomic (temp file + rename in CacheDir) and an
//     empty cache file counts as a miss, so a full disk or a killed process
//     cannot leave a truncated variant served as a hit (issue #5434).
//
// Concurrent cache-miss stampede: multiple concurrent uncached requests
// for the same (source, width, format) will each run transform() in
// parallel. This is a deliberate tradeoff — the #2012 redesign moved
// transform outside the lock to prevent slow or large-source transforms
// from serializing unrelated requests. A singleflight-style per-key
// dedup would eliminate the redundant work, but would reintroduce
// head-of-line blocking between concurrent identical-key requests and
// adds meaningful complexity for a low-frequency cold-start scenario
// (subsequent requests always hit the on-disk cache). The accepted
// worst case is N transform() calls for N concurrent first-hit requests;
// all but one write is an idempotent overwrite of the same bytes under
// the existing write-lock. No new go.mod dependency is required.
//
// Returns 404 for unknown widths or formats and for a source that does not
// exist (an error satisfying errors.Is(err, fs.ErrNotExist), issue #5433).
// Returns 415 when the source image format is not registered (see
// package-level doc for supported formats). Returns 500 for other source
// or cache I/O errors.
func Handler(p Pipeline) http.Handler {
	return newHandler(p, time.Now)
}

// newHandler is Handler with an injectable clock for the custom-loader key
// memo TTL.
func newHandler(p Pipeline, now func() time.Time) http.Handler {
	// mu protects the on-disk cache path: concurrent reads acquire RLock
	// so cache-hit requests do not serialize on disk I/O; only writes
	// (MkdirAll + WriteFile) take the exclusive write lock. This resolves
	// the issue #2590 hot-path serialization where a global Mutex was held
	// across os.ReadFile, causing all image requests to serialize on disk
	// I/O even on cache hits.
	mu := &sync.RWMutex{}
	var keyCache sync.Map // map[string]keyMemo — in-process key memoization
	isDefaultLoader := p.Loader == nil
	if p.Loader == nil {
		p.Loader = func(s string) (io.ReadCloser, error) { return os.Open(s) }
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, p.URLPrefix)
		// Expect "<base>.<width>.<format>"
		dot1 := strings.LastIndexByte(path, '.')
		if dot1 < 0 {
			http.NotFound(w, r)
			return
		}
		formatName := path[dot1+1:]
		rest := path[:dot1]
		dot2 := strings.LastIndexByte(rest, '.')
		if dot2 < 0 {
			http.NotFound(w, r)
			return
		}
		widthStr := rest[dot2+1:]
		base := rest[:dot2] // unused for now — Source is fixed per Pipeline

		width, err := strconv.Atoi(widthStr)
		if err != nil || !widthAllowed(width, p.Widths) {
			http.NotFound(w, r)
			return
		}
		format, ok := pickFormat(formatName, p.Formats)
		if !ok {
			http.NotFound(w, r)
			return
		}
		_ = base // base is informational; Source is the canonical path

		// Fast path for the default filesystem loader: if the in-process key
		// memo has an entry, attempt the on-disk cache immediately. A modtime
		// check guards against in-place source edits (#2229): when the source
		// file exists and its modtime differs from the memo, the memo is stale
		// and we must not serve the old cached bytes. When the stat fails
		// (source removed or renamed after the initial request), we still serve
		// the on-disk cache — the source absence is only observable on a cache
		// miss, and a removed source should not retroactively invalidate an
		// already-computed and cached transform (see TestHandler_WarmCacheHitNoSourceReread).
		//
		// Decision table for fast-path:
		//   stat OK, modtime matches memo  → fast-path OK (no in-place edit)
		//   stat OK, modtime differs       → fall through (source was edited in-place)
		//   stat fails (source gone/moved) → fast-path OK (removal != stale content)
		// staleKey, when non-empty, is the PREVIOUS content-hash key for
		// p.Source — set below when an in-place source edit is detected via
		// a modtime mismatch against the in-process memo. It is used after
		// the new key is resolved to evict staleKey's now-orphaned cache
		// files (issue #4389).
		var staleKey string
		if isDefaultLoader && p.CacheDir != "" {
			if v, ok := keyCache.Load(p.Source); ok {
				memo := v.(keyMemo)
				// Re-stat to detect in-place edits. Only skip the fast path
				// when the source EXISTS and has a DIFFERENT modtime — that's
				// the edit-in-place case the godoc guarantees will invalidate.
				useCache := true
				if info, statErr := os.Stat(p.Source); statErr == nil {
					// Source is present — check modtime for in-place edits.
					if info.ModTime().String() != memo.modtime {
						useCache = false // source was edited; stale memo
						staleKey = memo.key
					}
				}
				// stat error (file gone): useCache stays true — serve cache.
				if useCache {
					cp := filepath.Join(p.CacheDir, variantFile(memo.key, width, format))
					mu.RLock()
					fastCached, _ := os.ReadFile(cp)
					mu.RUnlock()
					if len(fastCached) > 0 {
						writeImage(w, r, format.MIMEType(), fastCached)
						return
					}
				}
			}
		}

		// Resolve the source cache key.  For the default filesystem loader,
		// stat the source file — if its modtime matches the memo, reuse the
		// cached key without reading the full source bytes.  For custom loaders
		// reuse a key memoised within customKeyTTL, else compute and memoise it.
		var key string
		if isDefaultLoader {
			key, err = cachedCacheKey(p.Source, p.Loader, &keyCache)
		} else {
			key, err = loaderCacheKey(p.Source, p.Loader, &keyCache, now)
		}
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				http.NotFound(w, r)
				return
			}
			http.Error(w, "source unreadable", http.StatusInternalServerError)
			return
		}
		if staleKey != "" && staleKey != key {
			// In-place edit confirmed by a genuinely new content-hash key —
			// reclaim the previous key's now-unreachable variant files.
			evictStaleVariants(p.CacheDir, staleKey, p.Widths, p.Formats, mu)
		}
		cachePath := filepath.Join(p.CacheDir, variantFile(key, width, format))

		// Try the cache under a read lock — concurrent cache-hit reads do
		// not block each other; only cache writes require the exclusive lock.
		// writeImage and transform are NOT under the lock so that slow clients
		// and long transforms do not serialize unrelated requests.
		var cached []byte
		if p.CacheDir != "" {
			mu.RLock()
			cached, _ = os.ReadFile(cachePath)
			mu.RUnlock()
		}
		if len(cached) > 0 {
			writeImage(w, r, format.MIMEType(), cached)
			return
		}
		data, err := transform(p.Source, p.Loader, width, format)
		if err != nil {
			if errors.Is(err, errUnsupportedFormat) {
				http.Error(w, "unsupported source image format", http.StatusUnsupportedMediaType)
				return
			}
			if errors.Is(err, fs.ErrNotExist) {
				http.NotFound(w, r)
				return
			}
			http.Error(w, "transform failed", http.StatusInternalServerError)
			return
		}
		if p.CacheDir != "" {
			mu.Lock()
			if err := os.MkdirAll(p.CacheDir, 0o750); err != nil {
				log.Printf("images: cache MkdirAll %s: %v", p.CacheDir, err)
			} else if err := writeFileAtomic(cachePath, data); err != nil {
				log.Printf("images: cache write %s: %v", cachePath, err)
			}
			mu.Unlock()
		}
		writeImage(w, r, format.MIMEType(), data)
	})
}

// loaderCacheKey returns the content-hash key for a custom Loader's source,
// reusing a memoised key until its customKeyTTL expiry. Errors are never
// memoised.
func loaderCacheKey(source string, loader func(string) (io.ReadCloser, error), keyCache *sync.Map, now func() time.Time) (string, error) {
	if v, ok := keyCache.Load(source); ok {
		if memo, ok := v.(keyMemo); ok && now().Before(memo.expires) {
			return memo.key, nil
		}
	}
	key, err := cacheKey(source, loader)
	if err != nil {
		return "", err
	}
	keyCache.Store(source, keyMemo{key: key, expires: now().Add(customKeyTTL)})
	return key, nil
}

// writeFileAtomic writes data to path via a temp file in the same directory
// followed by a rename, so a concurrent or later reader sees either no file
// or the complete file, never a truncated one. The temp file is removed on
// any failure (issue #5434).
func writeFileAtomic(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// cachedCacheKey returns the source's content-hash key, reusing the
// in-process memo when the source file's modtime is unchanged.
//
// It stats the file first (cheap syscall); if the modtime matches the
// stored entry in keyCache, the stored key is returned immediately
// without reading the source bytes. On a modtime mismatch — or when no
// entry exists yet — it falls through to cacheKey (full read + hash)
// and updates the memo.
//
// Only called for the default filesystem loader. keyCache is a
// *sync.Map owned by the enclosing Handler closure.
func cachedCacheKey(source string, loader func(string) (io.ReadCloser, error), keyCache *sync.Map) (string, error) {
	info, err := os.Stat(source)
	if err != nil {
		return "", err
	}
	modtime := info.ModTime().String()
	if v, ok := keyCache.Load(source); ok {
		if memo, ok := v.(keyMemo); ok && memo.modtime == modtime {
			return memo.key, nil
		}
	}
	key, err := cacheKey(source, loader)
	if err != nil {
		return "", err
	}
	keyCache.Store(source, keyMemo{modtime: modtime, key: key})
	return key, nil
}

// evictStaleVariants best-effort removes the cached variant files of a
// previous content-hash key once Handler has confirmed a NEW key for the
// same source (an in-place edit). Cached files are named by variantFile;
// widths × formats is the complete set of variants this Pipeline can write
// for a given key, so removing that full cross product for oldKey reclaims
// them regardless of which specific width/format combinations were actually
// requested before the edit (issue #4389). Files written under other
// encoder settings (an earlier quality) are not addressed and stay on disk.
//
// Removal errors (already absent, permission issue, etc.) are logged and
// otherwise ignored — eviction is a disk-reclamation nicety, never a
// request-path failure. mu is the same lock Handler's cache-write path
// uses, acquired here for symmetry with the write path.
func evictStaleVariants(cacheDir, oldKey string, widths []int, formats []Format, mu *sync.RWMutex) {
	if cacheDir == "" || oldKey == "" {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	for _, width := range widths {
		for _, format := range formats {
			stale := filepath.Join(cacheDir, variantFile(oldKey, width, format))
			if err := os.Remove(stale); err != nil && !os.IsNotExist(err) {
				log.Printf("images: cache evict %s: %v", stale, err)
			}
		}
	}
}

// Picture returns a `<picture>` view.Node with one `<source srcset>`
// per format and a final fallback `<img>`. Sizes is the value for
// the `sizes` attribute on each `<source>` — typically
// "(max-width: 600px) 100vw, 50vw" or similar; consult MDN's
// responsive-images guide. When Sizes is empty the attribute is
// omitted (the browser default of 100vw applies), which avoids emitting
// a spurious sizes="" attribute that could mislead some tools (issue #2700).
//
// Format ordering matters: the browser picks the first <source> it
// can decode. Put modern formats first (AVIF, WebP, JPEG) so capable
// browsers pick the smallest. The fallback <img> uses the LAST format
// in the slice (typically JPEG) so non-srcset-aware browsers still
// render something.
//
// The fallback <img> always carries width= (the largest configured width)
// for layout-size hinting. When Pipeline.SourceWidth and Pipeline.SourceHeight
// are both set, height= is also emitted, allowing the browser to derive the
// intrinsic aspect ratio and reserve the correct vertical space before load —
// fully preventing Cumulative Layout Shift (CLS). Without height=, width=
// alone is insufficient: the browser cannot compute the aspect ratio, so
// vertical space is not reserved and layout still shifts on image load
// (issue #2706). Set both Pipeline.SourceWidth and Pipeline.SourceHeight to
// enable complete CLS prevention.
//
// Loading controls the loading= attribute. The default (empty string) emits
// loading="lazy". Set Pipeline.Loading to "eager" for above-the-fold LCP
// images — lazy-loading the LCP image defers its fetch until after layout and
// inflates Largest Contentful Paint. Pair with Pipeline.FetchPriority: "high"
// for the best possible LCP score (issue #2840).
//
// alt is required for accessibility. Empty alt is allowed only for
// purely decorative images (alt="" tells screen readers to skip).
func Picture(p Pipeline, alt, sizes string) view.Node {
	if p.Source == "" || len(p.Widths) == 0 || len(p.Formats) == 0 {
		return view.RawHTML{}
	}
	// HTML-escape URLPrefix and the source basename so that a developer
	// misconfiguration (e.g. URLPrefix containing a quote or angle bracket)
	// cannot inject additional attributes or break the attribute context.
	// URLPrefix is developer-supplied config, not a runtime user input, but
	// defence-in-depth is cheap here and guards against misconfigured values.
	escapedPrefix := htmlAttrEscape(p.URLPrefix)
	escapedBase := htmlAttrEscape(filepath.Base(p.Source))

	var b strings.Builder
	b.WriteString(`<picture>`)
	for _, f := range p.Formats {
		// Escape Format.MIMEType() and Format.Name() for the same reason
		// URLPrefix and Source are escaped: they are developer-supplied, but
		// a custom Format whose MIMEType/Name contains quotes or angle brackets
		// would break attribute context. Defence-in-depth is cheap here.
		escapedMIME := htmlAttrEscape(f.MIMEType())
		escapedName := htmlAttrEscape(f.Name())
		b.WriteString(`<source type="`)
		b.WriteString(escapedMIME)
		b.WriteString(`" srcset="`)
		for i, w := range p.Widths {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(escapedPrefix)
			b.WriteString(escapedBase)
			b.WriteByte('.')
			b.WriteString(strconv.Itoa(w))
			b.WriteByte('.')
			b.WriteString(escapedName)
			b.WriteString(" ")
			b.WriteString(strconv.Itoa(w))
			b.WriteString("w")
		}
		b.WriteString(`"`)
		// Emit sizes= only when the caller provided a non-empty value.
		// An empty sizes= attribute defaults to 100vw unconditionally — always
		// loading the largest srcset variant on narrow viewports (issue #2700).
		// Omitting sizes= achieves the same 100vw default without the spurious
		// empty attribute.
		if sizes != "" {
			b.WriteString(` sizes="`)
			b.WriteString(htmlAttrEscape(sizes))
			b.WriteString(`"`)
		}
		b.WriteString(`>`)
	}
	// Fallback img — uses the LAST format (typically JPEG) at the
	// numerically largest configured width. slices.Max guarantees this
	// regardless of the order Widths are listed in the Pipeline.
	//
	// width= is emitted so the browser can hint at the image's layout size.
	// When Pipeline.SourceWidth and Pipeline.SourceHeight are both set,
	// height= is also emitted so the browser can derive the intrinsic aspect
	// ratio and reserve the correct vertical space before the image loads,
	// fully preventing Cumulative Layout Shift (CLS) (issues #2250, #2706).
	// With width= alone and no height=, the browser cannot compute the aspect
	// ratio — vertical space is not reserved and layout still shifts on load.
	fallback := p.Formats[len(p.Formats)-1]
	largest := slices.Max(p.Widths)
	b.WriteString(`<img src="`)
	b.WriteString(escapedPrefix)
	b.WriteString(escapedBase)
	b.WriteByte('.')
	b.WriteString(strconv.Itoa(largest))
	b.WriteByte('.')
	b.WriteString(htmlAttrEscape(fallback.Name()))
	b.WriteString(`" alt="`)
	b.WriteString(htmlAttrEscape(alt))
	b.WriteString(`" width="`)
	b.WriteString(strconv.Itoa(largest))
	b.WriteString(`"`)
	// Emit height= when the caller supplied source dimensions. The height
	// for the largest (fallback) width is computed using ceiling division —
	// the same formula transform() uses — to prevent degenerate zero-height
	// values for extreme aspect ratios (issue #2706).
	if p.SourceWidth > 0 && p.SourceHeight > 0 {
		fallbackHeight := max((largest*p.SourceHeight+p.SourceWidth-1)/p.SourceWidth, 1)
		b.WriteString(` height="`)
		b.WriteString(strconv.Itoa(fallbackHeight))
		b.WriteString(`"`)
	}
	// Emit loading= attribute. Default is "lazy" (below-the-fold images).
	// Callers with above-the-fold LCP images must set Pipeline.Loading to
	// "eager" to avoid deferring the critical fetch (issue #2840).
	loadingVal := p.Loading
	if loadingVal == "" {
		loadingVal = "lazy"
	}
	b.WriteString(` loading="`)
	b.WriteString(htmlAttrEscape(loadingVal))
	b.WriteString(`"`)
	// Emit fetchpriority= only when the caller set a non-empty value.
	// The browser default (auto) is correct for most images; omitting the
	// attribute avoids adding a hint the browser may not need.
	if p.FetchPriority != "" {
		b.WriteString(` fetchpriority="`)
		b.WriteString(htmlAttrEscape(p.FetchPriority))
		b.WriteString(`"`)
	}
	b.WriteString(` decoding="async">`)
	b.WriteString(`</picture>`)
	return view.RawHTML{HTML: b.String()}
}

// errUnsupportedFormat is returned by transform when the source image's
// format is not registered with Go's image package. The caller (Handler)
// maps this to HTTP 415.
var errUnsupportedFormat = errors.New("source image format is not supported; register a decoder with a blank import (e.g. _ \"golang.org/x/image/webp\")")

// sanitizeFormatName strips directory separators from a Format.Name() return
// value before it is embedded in a filesystem path. A custom Format whose
// Name() returns a value containing path separators (e.g. "x/../../etc/passwd")
// could otherwise escape CacheDir via filepath.Join. Only the final path
// component is used; any directory prefix is discarded.
//
// The built-in JPEG format returns "jpeg" — no separator, so sanitization is a
// no-op. This function is defence-in-depth for custom Format implementations.
func sanitizeFormatName(name string) string {
	// Convert forward-slashes (URL-style) to the OS separator before calling
	// filepath.Base, so that "x/../../etc/passwd" is correctly cleaned on all
	// platforms, not just Unix.
	return filepath.Base(filepath.FromSlash(name))
}

// variantFile is the cache file name of one variant:
// "<key>-<width>.<format>", or "<key>-<tag>-<width>.<format>" for a Format
// with a non-empty [CacheKeyer.CacheKey]. The tag is a hex hash prefix of
// that string, so it is always safe in a file name (issue #5921).
func variantFile(key string, width int, f Format) string {
	if k, ok := f.(CacheKeyer); ok {
		if settings := k.CacheKey(); settings != "" {
			sum := sha256.Sum256([]byte(settings))
			key += "-" + hex.EncodeToString(sum[:4])
		}
	}
	return key + "-" + strconv.Itoa(width) + "." + sanitizeFormatName(f.Name())
}

// Decompression-bomb defenses for transform: a source image is decoded
// into memory, so a tiny file that declares enormous dimensions would
// otherwise force a multi-gigabyte allocation during image.Decode. These
// bounds matter when a consumer wires a custom Loader over
// attacker-influenced bytes (e.g. user uploads); the default filesystem
// Loader serves developer-committed assets well under them.
const (
	// maxImageBytes caps the source bytes read before decoding.
	maxImageBytes = 32 << 20 // 32 MiB
	// maxImageDimension caps each side, which also keeps width*height from
	// overflowing int before the pixel-count check.
	maxImageDimension = 20000
	// maxImagePixels caps the total decoded pixel count (~50 MP — a generous
	// ceiling for any real web image; bounds the RGBA allocation) AND, applied
	// a second time against width*height of the resized OUTPUT, caps the
	// resize-time allocation too — a source can pass the decode-time check
	// (e.g. a 1×20000 extreme-aspect-ratio banner) yet still expand past this
	// bound once scaled to a normal target width (issue #4203).
	maxImagePixels = 50 * 1000 * 1000
)

// transform decodes Source via Loader, resizes to width (preserving
// aspect ratio), and encodes via format. Returns the encoded bytes.
func transform(source string, loader func(string) (io.ReadCloser, error), width int, format Format) ([]byte, error) {
	rc, err := loader(source)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	// Buffer a bounded amount so the header dimensions can be checked
	// before committing to a full decode (decompression-bomb defense).
	raw, err := io.ReadAll(io.LimitReader(rc, maxImageBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxImageBytes {
		return nil, errors.New("source image exceeds the maximum byte size")
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		if errors.Is(err, image.ErrFormat) {
			// The source image format is not registered. Only formats whose
			// decoders are blank-imported into the binary are supported (PNG,
			// JPEG, GIF by default). Return a clear unsupported-format error
			// so the caller can distinguish this from an I/O failure.
			return nil, errUnsupportedFormat
		}
		return nil, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 ||
		cfg.Width > maxImageDimension || cfg.Height > maxImageDimension ||
		cfg.Width*cfg.Height > maxImagePixels {
		return nil, errors.New("source image exceeds the maximum dimensions")
	}
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	// Reorient sensor-order pixels to natural display order using the JPEG
	// EXIF orientation tag, which image/jpeg does not apply itself. A
	// portrait phone photo stored as landscape+orientation=6 would otherwise
	// be resized and cached sideways (issue #3327). Non-JPEG sources, sources
	// with no EXIF block, and the identity orientation leave src untouched.
	// This runs after the decompression-bomb guard above: reorientation only
	// permutes pixels, so it cannot increase the pixel count or max dimension.
	src = applyOrientation(src, exifOrientation(raw))
	bounds := src.Bounds()
	if bounds.Dx() == 0 || bounds.Dy() == 0 {
		return nil, errors.New("source has zero dimensions")
	}
	// Ceiling division: (width*srcH + srcW - 1) / srcW. This ensures that a
	// high-aspect-ratio source (e.g. a 1000×1 banner resized to width=400)
	// produces height >= 1 instead of truncating to 0, which would otherwise
	// create a degenerate 0-height image that gets permanently cached and
	// served. Floor division (width*srcH/srcW) is the bug: 400*1/1000 = 0.
	// max(..., 1) is a defensive clamp; the ceiling division already guarantees
	// >= 1 for valid inputs (Dx/Dy > 0, enforced by the guard above).
	height := max((width*bounds.Dy()+bounds.Dx()-1)/bounds.Dx(), 1)
	// The guard above bounds the DECODED source's pixel count, but the
	// OUTPUT raster's height is derived from the requested width scaled by
	// the source's aspect ratio and is not covered by that check: an
	// extreme-aspect-ratio source (e.g. 1×20000, comfortably under every
	// source-side cap) can still force an arbitrarily large image.NewRGBA
	// allocation once scaled to an ordinary target width (issue #4203).
	// Bound the OUTPUT pixel count the same way the source is bounded,
	// using int64 to avoid overflowing int before the comparison.
	if int64(width)*int64(height) > maxImagePixels {
		return nil, errors.New("requested width would produce an output image exceeding the maximum dimensions")
	}
	dst := image.NewRGBA(image.Rect(0, 0, width, height))
	// JPEG has no alpha channel: jpeg.Encode drops it, which would turn the
	// transparent pixels of a PNG/GIF source (a logo, a cut-out) black. Flatten
	// onto an opaque white background first (issue #5435). Other Formats keep
	// the zero-initialised transparent canvas so an alpha-capable encoder
	// (WebP, AVIF) preserves transparency; a custom alpha-less Format should
	// flatten in its own Encode.
	if _, ok := format.(jpegFormat); ok {
		draw.Draw(dst, dst.Bounds(), image.White, image.Point{}, draw.Src)
	}
	// CatmullRom is a high-quality bicubic — slower than ApproxBiLinear,
	// noticeably sharper for downscales of photos.
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, bounds, draw.Over, nil)
	var buf strings.Builder
	if err := format.Encode(stringWriter{&buf}, dst); err != nil {
		return nil, err
	}
	return []byte(buf.String()), nil
}

// applyOrientation returns src reoriented so its pixels are in natural
// top-left display order for the given EXIF orientation value (1–8), per
// the EXIF spec's row-0/col-0 semantics. Orientation 1 (or any value
// outside 2–8) returns src unchanged. Values 5–8 involve a 90° turn and
// therefore swap the width and height of the returned image, which is what
// makes a landscape-stored portrait photo come out portrait. The result is
// an *image.RGBA; pixel values are copied through color conversion so the
// function works for any source image type.
func applyOrientation(src image.Image, orientation int) image.Image {
	if orientation < 2 || orientation > 8 {
		return src
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	var dst *image.RGBA
	if orientation >= 5 {
		// 90° turn: output axes swap.
		dst = image.NewRGBA(image.Rect(0, 0, h, w))
	} else {
		dst = image.NewRGBA(image.Rect(0, 0, w, h))
	}
	for j := range h {
		for i := range w {
			c := src.At(b.Min.X+i, b.Min.Y+j)
			var dx, dy int
			switch orientation {
			case 2: // mirror horizontal
				dx, dy = w-1-i, j
			case 3: // rotate 180°
				dx, dy = w-1-i, h-1-j
			case 4: // mirror vertical
				dx, dy = i, h-1-j
			case 5: // transpose (reflect over main diagonal)
				dx, dy = j, i
			case 6: // rotate 90° clockwise
				dx, dy = h-1-j, i
			case 7: // transverse (reflect over anti-diagonal)
				dx, dy = h-1-j, w-1-i
			case 8: // rotate 90° counter-clockwise
				dx, dy = j, w-1-i
			}
			dst.Set(dx, dy, c)
		}
	}
	return dst
}

// SourceDimensions returns the pixel dimensions a caller should populate
// into [Pipeline.SourceWidth] / [Pipeline.SourceHeight], given the RAW
// (pre-orientation) width/height reported by a plain image.DecodeConfig
// call and the same raw source bytes that were decoded.
//
// transform applies the source's EXIF orientation tag AFTER computing raw
// dimensions but BEFORE resizing (see the package doc's "EXIF
// orientation" section), so the bytes it actually serves carry the
// POST-orientation aspect ratio for orientation values 5–8 (a 90° turn —
// the common portrait-phone case), which swaps width and height. Passing
// a raw image.DecodeConfig result straight into SourceWidth/SourceHeight
// disagrees with the served aspect ratio for those orientations and
// reintroduces the Cumulative Layout Shift (CLS) defect those fields
// exist to prevent (issue #3926) — SourceDimensions applies the identical
// swap so the two agree.
//
// raw must be the same source bytes transform will decode (or at least a
// prefix long enough to carry the JPEG APP1/EXIF segment — the same
// requirement [exifOrientation] has). rawWidth/rawHeight are the
// pre-orientation dimensions as image.DecodeConfig reports them. For
// non-JPEG sources, sources with no EXIF block, an unreadable tag, and
// orientation values 1–4 (mirror/rotate-180, no axis swap), this is a
// no-op: it returns (rawWidth, rawHeight) unchanged.
func SourceDimensions(raw []byte, rawWidth, rawHeight int) (width, height int) {
	o := exifOrientation(raw)
	if o >= 5 && o <= 8 {
		return rawHeight, rawWidth
	}
	return rawWidth, rawHeight
}

// exifOrientation extracts the EXIF orientation tag (1–8) from a JPEG's
// APP1 segment. It returns 1 — the "no transform" orientation — when raw is
// not a JPEG, carries no EXIF block, or cannot be parsed, so a source
// without a readable tag is resized exactly as decoded (the behaviour
// before orientation handling existed). It never errors: an unreadable
// orientation is treated as upright.
func exifOrientation(raw []byte) int {
	const upright = 1
	// JPEG start-of-image marker.
	if len(raw) < 2 || raw[0] != 0xFF || raw[1] != 0xD8 {
		return upright
	}
	// Walk the JPEG marker segments looking for APP1 (0xFFE1); EXIF, if
	// present, precedes the start-of-scan (0xFFDA) entropy data.
	for i := 2; i+2 <= len(raw); {
		if raw[i] != 0xFF {
			return upright // not at a marker boundary — give up
		}
		marker := raw[i+1]
		switch {
		case marker == 0xD9 || marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7):
			// Standalone markers (EOI, TEM, RSTn) carry no length payload.
			i += 2
			continue
		case marker == 0xDA:
			// Start of scan: no EXIF beyond this point.
			return upright
		}
		if i+4 > len(raw) {
			return upright
		}
		segLen := int(raw[i+2])<<8 | int(raw[i+3]) // includes the 2 length bytes
		if segLen < 2 || i+2+segLen > len(raw) {
			return upright
		}
		if marker == 0xE1 { // APP1
			if o, ok := exifOrientationFromAPP1(raw[i+4 : i+2+segLen]); ok {
				return o
			}
		}
		i += 2 + segLen
	}
	return upright
}

// exifOrientationFromAPP1 parses the orientation tag out of an APP1 segment
// body (the bytes after the 2-byte length). It reads only IFD0 of the TIFF
// block, where the Orientation tag (0x0112) lives. It returns (value, true)
// for a well-formed orientation in 1–8, and (0, false) otherwise so the
// caller falls back to upright.
func exifOrientationFromAPP1(seg []byte) (int, bool) {
	// EXIF identifier "Exif\0\0".
	if len(seg) < 6 || string(seg[0:4]) != "Exif" || seg[4] != 0 || seg[5] != 0 {
		return 0, false
	}
	tiff := seg[6:]
	if len(tiff) < 8 {
		return 0, false
	}
	var bo binary.ByteOrder
	switch {
	case tiff[0] == 'I' && tiff[1] == 'I':
		bo = binary.LittleEndian
	case tiff[0] == 'M' && tiff[1] == 'M':
		bo = binary.BigEndian
	default:
		return 0, false
	}
	if bo.Uint16(tiff[2:4]) != 0x002A {
		return 0, false
	}
	ifdOff := int(bo.Uint32(tiff[4:8]))
	if ifdOff < 8 || ifdOff+2 > len(tiff) {
		return 0, false
	}
	count := int(bo.Uint16(tiff[ifdOff : ifdOff+2]))
	for k, entry := 0, ifdOff+2; k < count; k, entry = k+1, entry+12 {
		if entry+12 > len(tiff) {
			return 0, false
		}
		if bo.Uint16(tiff[entry:entry+2]) != 0x0112 { // Orientation tag
			continue
		}
		// Type SHORT (3), count 1: the value sits in the first 2 bytes of the
		// 4-byte value field, interpreted in the file's byte order.
		val := int(bo.Uint16(tiff[entry+8 : entry+10]))
		if val >= 1 && val <= 8 {
			return val, true
		}
		return 0, false
	}
	return 0, false
}

// stringWriter adapts strings.Builder to io.Writer (Builder already
// implements io.Writer via Write([]byte), but typing it explicitly
// here makes the call site clearer).
type stringWriter struct{ b *strings.Builder }

// Write appends p to the underlying strings.Builder and returns the number of bytes written.
func (s stringWriter) Write(p []byte) (int, error) { return s.b.Write(p) }

// cacheKey returns a stable hex-encoded prefix of the SHA-256 of the
// source bytes — short enough for a filename, long enough to avoid
// collisions across the typical site's image set.
func cacheKey(source string, loader func(string) (io.ReadCloser, error)) (string, error) {
	rc, err := loader(source)
	if err != nil {
		return "", err
	}
	defer rc.Close()
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(rc, maxImageBytes+1)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil))[:16], nil
}

func widthAllowed(w int, widths []int) bool {
	return slices.Contains(widths, w)
}

func pickFormat(name string, formats []Format) (Format, bool) {
	for _, f := range formats {
		if f.Name() == name {
			return f, true
		}
	}
	return nil, false
}

// writeImage serves one variant. The URL does not change with the bytes, so
// the response must be revalidated before reuse; the ETag is a hash of the
// bytes served, and http.ServeContent answers a matching If-None-Match with
// 304 and sets Content-Length (issue #5920).
func writeImage(w http.ResponseWriter, r *http.Request, mime string, data []byte) {
	sum := sha256.Sum256(data)
	w.Header().Set("Content-Type", mime)
	// Defence-in-depth: stop a browser MIME-sniffing the body into a
	// different type. Consistent with serveassets.
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "public, max-age=0, must-revalidate")
	w.Header().Set("ETag", `"`+hex.EncodeToString(sum[:16])+`"`)
	// A zero modtime sends no Last-Modified: the ETag is the only validator.
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
}

// htmlAttrEscape minimally escapes characters dangerous in a
// double-quoted HTML attribute context. Smaller than html.EscapeString
// (which over-escapes for attribute context) and inlined here so the
// package has no html dependency cycle.
func htmlAttrEscape(s string) string {
	if !strings.ContainsAny(s, `"&<>`) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString("&quot;")
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
