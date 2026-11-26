package view

// MobileCollapseMaxWidth is the canonical CSS max-width breakpoint (with
// unit) at which every substrate view primitive collapses from its
// multi-column desktop layout to a single-column mobile stack.
//
// The value — "767.98px" — matches the Bootstrap 4+ sm breakpoint
// convention and avoids the 1-device-pixel gap that occurs at exactly
// 768px on some browsers: a device that reports 768px would not satisfy
// `max-width: 768px`, but does satisfy `max-width: 767.98px`.
//
// Usage in CSS media queries:
//
//	"@media (max-width: " + view.MobileCollapseMaxWidth + ") { ... }"
//
// Usage in compact media queries (no spaces, as emitted by iconcard and
// ctastrip):
//
//	"@media(max-width:" + view.MobileCollapseMaxWidth + "){...}"
//
// All view sub-packages that emit a mobile-collapse media query
// MUST reference this constant rather than hand-typing the literal string
// so a single future change propagates everywhere.
//
// The corresponding float64 value (767.98) is deliberately NOT exported as
// a numeric constant; the authoritative form is the CSS string with unit.
// Packages that previously exported a numeric MobileCollapseMaxWidth
// (e.g. magazinesplitrow) converge onto this string constant so the value
// lives in exactly one place.
const MobileCollapseMaxWidth = "767.98px"
