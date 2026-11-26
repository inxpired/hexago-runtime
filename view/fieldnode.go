package view

import "strings"

// fieldnode.go — node-shaped field renderers.
//
// Most Hexago field renderers are STRING-shaped: a viewrender
// helper turns a typed value into a display string, which the generated
// view wraps in a [Text] node. Two renderers break that contract because
// their output is not text but structure — a hyperlink or an image:
//
//   - `render: url`   → [FileChip]   emits a [Link] (http(s)) or a
//     non-clickable file chip ([Section]) for any other scheme.
//   - `render: image` → [ImageThumb] emits a lazy-loaded [Image] wrapped
//     in a [Link] to the full image (http(s)), degrading to [FileChip]
//     for any non-web scheme.
//
// They live here (in the IR package) rather than in viewrender
// because viewrender's contract is value→display-STRING ("no HTML is
// constructed inside this package"); a renderer that must emit a
// different IR node than [Text] belongs with the node constructors
// ([LinkOrText] is the sibling precedent). The generated view calls these
// directly (`view.FileChip(it.StorageURI)`) at the cell-build site.
//
// # No dead links, no broken images
//
// A browser cannot fetch a non-web URL (`s3://…`, `gs://…`, a bare object
// key). Both builders therefore emit a clickable [Link] / an [Image]
// ONLY when the value is an `http`/`https` URL; for any other scheme they
// degrade to a NON-clickable chip so the generated UI never renders a
// dead anchor or a broken `<img>`. This is only the render side: serving a
// private object over an auth-gated URL is not implemented here.
//
// # Security
//
// The [Link].Href and [Image].Src emitted here are routed through the
// renderer's protocol allow-list (view/htmltmpl/href_safety.go)
// exactly like any other Link/Image, so an attacker-influenceable stored
// value carrying a `javascript:`/`data:` scheme is neutralised at render
// time — these builders open no new sink. The scheme test below is an
// additional UX guard (no dead links), not the security boundary.

// emDashDisplay is the sentinel emitted for an ABSENT value — mirrors
// viewrender.EmptyDisplay ("—"). Duplicated as a local constant
// rather than imported so the foundational IR package keeps no dependency
// on viewrender (which itself is consumed by view/autotable).
const emDashDisplay = "—"

// FileChip renders a file / storage-URI string value as a compact file
// affordance — the `render: url` field renderer.
//
//   - Empty value → a plain "—" [Text] (the EmptyDisplay contract every
//     renderer shares).
//   - `http`/`https` value → a clickable [Link] that opens the file in a
//     new tab (`target=_blank`, `rel=noopener noreferrer`), labelled with
//     the value's last path segment (the filename) and carrying the full
//     value as a `title` tooltip.
//   - Any other scheme (`s3://`, `gs://`, a bare key) → a NON-clickable
//     [Section] span chip (class `hexago-file-chip`) showing the filename,
//     with the full value in `title`. A browser cannot fetch these, so no
//     anchor is emitted — the raw path becomes a labelled chip instead of
//     a dead link.
func FileChip(value string) Node {
	if value == "" {
		return Text{Value: emDashDisplay}
	}
	label := lastPathSegment(value)
	if isWebURL(value) {
		return Link{
			Href:  value,
			Label: label,
			Class: "hexago-file-link",
			Attrs: map[string]string{
				"target": "_blank",
				"rel":    "noopener noreferrer",
				"title":  value,
			},
		}
	}
	return Section{
		Tag:      SectionSpan,
		Class:    "hexago-file-chip",
		Attrs:    map[string]string{"title": value},
		Children: []Node{Text{Value: label}},
	}
}

// ImageThumb renders an image-URL string value as a lazy-loaded thumbnail
// linking to the full image — the `render: image` field renderer.
//
//   - Empty value → a plain "—" [Text].
//   - `http`/`https` value → a bounded, lazily-loaded [Image]
//     (`loading=lazy`, class `hexago-thumb`, capped via an inline
//     max-width/height style so it is never full-resolution) wrapped in a
//     [Link] to the full-size image (opens in a new tab). The `alt`
//     defaults to the caller-supplied alt (the field label); when empty it
//     falls back to the value's filename — a present `alt` is also the
//     browser's native broken-image fallback text.
//   - Any non-web scheme (`s3://`, a bare key) → degrades to [FileChip]:
//     a browser cannot load these as an `<img>`, so no broken image is
//     emitted; the operator still gets the labelled file chip. This is the
//     honest v1 behaviour for `s3://` values — a real thumbnail needs the
//     deferred v2 auth-gated object-serving campaign.
func ImageThumb(value, alt string) Node {
	if value == "" {
		return Text{Value: emDashDisplay}
	}
	if !isWebURL(value) {
		// Not browser-fetchable as an <img> → degrade to the file chip.
		return FileChip(value)
	}
	if alt == "" {
		alt = lastPathSegment(value)
	}
	return Link{
		Href:  value,
		Class: "hexago-thumb-link",
		Attrs: map[string]string{
			"target": "_blank",
			"rel":    "noopener noreferrer",
			"title":  alt,
		},
		Children: []Node{
			Image{
				Src:     value,
				Alt:     alt,
				Loading: "lazy",
				Class:   "hexago-thumb",
				Attrs: map[string]string{
					// Bound the thumbnail inline so it is capped even in
					// projects whose chrome CSS predates the .hexago-thumb rule
					// (existing-project upgrade path). object-fit keeps aspect.
					"style":    "max-width:160px;max-height:160px;height:auto;width:auto;object-fit:contain",
					"decoding": "async",
				},
			},
		},
	}
}

// isWebURL reports whether s begins with an `http://` or `https://`
// scheme (case-insensitive) — the only schemes a browser can fetch for a
// hyperlink or `<img src>`. A leading space or any other scheme
// (`s3://`, `gs://`, `file://`, a bare object key) returns false, routing
// the value to the non-clickable chip / degraded path.
func isWebURL(s string) bool {
	lower := strings.ToLower(s)
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

// lastPathSegment returns the human-meaningful filename portion of a
// file/storage value — the segment after the final `/`, with any `?query`
// or `#fragment` suffix stripped first. A value with no slash (a bare key
// like `photo.jpg`) is returned unchanged. When the computed segment would
// be empty (e.g. a trailing-slash-only value), the full value is returned
// so the chip is never blank.
func lastPathSegment(s string) string {
	trimmed := s
	if i := strings.IndexAny(trimmed, "?#"); i >= 0 {
		trimmed = trimmed[:i]
	}
	trimmed = strings.TrimRight(trimmed, "/")
	if i := strings.LastIndexByte(trimmed, '/'); i >= 0 {
		trimmed = trimmed[i+1:]
	}
	if trimmed == "" {
		return s
	}
	return trimmed
}
