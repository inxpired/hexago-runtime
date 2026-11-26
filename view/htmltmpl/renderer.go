// Package htmltmpl is the runtime html/template-backed implementation
// of view.Renderer. It walks the IR tree in Go and writes HTML bytes,
// delegating all contextual escaping to html/template's escapers so
// Text and attribute values can never be treated as markup.
//
// There is no per-user setup step: calling New() returns a ready
// Renderer.
package htmltmpl

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"sort"
	"strings"

	"github.com/inxpired/hexago-runtime/i18n"
	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/urlsafe"
	"github.com/inxpired/hexago-runtime/viewhelpers"
)

// headOnlyError reports that a node was used in a body-level position
// but its IR contract restricts it to Page.Head. The wrapping uses
// view.ErrUnsupportedNode so callers can keep classifying with
// errors.Is just like every other validation error.
func headOnlyError(kind string) error {
	return fmt.Errorf("%w: %s is head-only and cannot render in a body position", view.ErrUnsupportedNode, kind)
}

// Renderer implements view.Renderer against html/template's escaping.
// A Renderer built by [New] is stateless and safe to share across
// requests; the per-request context travels on a short-lived COPY the
// entry points make (see [Renderer.RenderPage]), never on the shared
// value.
type Renderer struct {
	// ctx is the request context of the render call currently in flight.
	// It exists so the deep, purely-syntactic write helpers — which take
	// an io.Writer and a view.Field and nothing else — can reach the
	// request locale for the handful of strings the RENDERER itself
	// authors (today: the sr-only " (required)" marker appended to a
	// required control's label; the rest of a page's copy arrives
	// already-translated inside the view IR).
	//
	// Threading a ctx parameter through every render* / write* helper
	// instead would touch ~40 signatures to reach three call sites. This
	// field is scoped to make that trade safe: RenderPage/RenderFragment
	// each render through a FRESH Renderer value carrying that call's
	// ctx, so two concurrent requests never share it and the exported
	// Renderer a project holds stays immutable.
	ctx context.Context
}

// New returns a Renderer ready to use.
func New() *Renderer { return &Renderer{} }

// RenderPage emits a full HTML document. Root must be view.Page.
func (r *Renderer) RenderPage(ctx context.Context, w io.Writer, n view.Node) error {
	p, ok := n.(view.Page)
	if !ok {
		return view.ErrWrongRootKind
	}
	return (&Renderer{ctx: ctx}).renderPage(w, p)
}

// RenderFragment emits bare inner markup. Root may be Fragment,
// Section, or any other non-Page node; Page is refused here so htmx
// partial responses can't accidentally ship a doctype shell.
func (r *Renderer) RenderFragment(ctx context.Context, w io.Writer, n view.Node) error {
	if _, ok := n.(view.Page); ok {
		return view.ErrWrongRootKind
	}
	return (&Renderer{ctx: ctx}).render(w, n)
}

// reqContext returns the in-flight render call's context, or
// context.Background() for a Renderer reached outside RenderPage /
// RenderFragment (an internal test calling a write helper directly).
// A background context carries no locale, so the i18n guards fall back
// to their English literals — the same output the renderer produced
// before it was keyed.
func (r *Renderer) reqContext() context.Context {
	if r == nil || r.ctx == nil {
		return context.Background()
	}
	return r.ctx
}

// requiredMarkerHTML returns the required-field marker appended inside a
// control's label: an aria-hidden red asterisk for sighted users plus a
// visually-hidden text equivalent for assistive technology that does not
// honour aria-required (WCAG 3.3.2 advisory — #2671 / #2742).
//
// The sr-only text is the one string this renderer AUTHORS rather than
// receives, so it is the one string that has to be keyed here; the
// leading space is part of the fallback because the fragment is
// concatenated straight after the label text. `common.field.required` is
// carried in the generated catalog by the generator's substrate-owned key
// seed — its harvest walks the PROJECT's sources and can never see a call
// site that lives in this module.
func requiredMarkerHTML(ctx context.Context) string {
	return `<span aria-hidden="true" class="ml-0.5 text-red-500">*</span><span class="sr-only">` +
		template.HTMLEscapeString(i18n.TCF(ctx, "common.field.required", " (required)")) +
		`</span>`
}

func (r *Renderer) renderPage(w io.Writer, p view.Page) error {
	lang := p.Lang
	if lang == "" {
		lang = "en"
	}
	if _, err := fmt.Fprint(w, `<!doctype html><html lang="`); err != nil {
		return err
	}
	if err := writeAttrValue(w, lang); err != nil {
		return err
	}
	if p.Dir != "" {
		if _, err := fmt.Fprint(w, `" dir="`); err != nil {
			return err
		}
		if err := writeAttrValue(w, p.Dir); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprint(w, `"><head><meta charset="utf-8"><title>`); err != nil {
		return err
	}
	if _, err := io.WriteString(w, template.HTMLEscapeString(p.Title)); err != nil {
		return err
	}
	if _, err := fmt.Fprint(w, `</title>`); err != nil {
		return err
	}
	for _, h := range p.Head {
		if err := r.renderHead(w, h); err != nil {
			return err
		}
	}
	// PageMeta-derived tags emit AFTER user Page.Head nodes so a hand-
	// declared meta in Page.Head wins by appearing first (per HTML
	// spec, the FIRST tag with a given name controls page-level
	// metadata when parsers don't apply the "last wins" rule).
	if p.Meta != nil {
		// headHasViewport: when true, renderPageMeta skips its own viewport
		// emission because Page.Head already contains one. Without this guard,
		// a caller who sets both Meta!=nil and a viewport in Page.Head gets
		// two <meta name="viewport"> tags — invalid HTML (Closes #2743).
		if err := r.renderPageMeta(w, *p.Meta, p.Title, pageHeadHasViewport(p.Head)); err != nil {
			return err
		}
	} else if !pageHeadHasViewport(p.Head) {
		// Fallback viewport: when PageMeta is nil AND the caller has not
		// hand-declared a viewport meta in Page.Head, emit the mobile-first
		// standard value. A page without a viewport tag silently loses
		// mobile layout scaling (browsers zoom out to desktop widths).
		// Generated chrome shells always set PageMeta so they are safe;
		// hand-authored view.Page{} values without Meta are the risk. The
		// head-scan guards against double-emission when the caller already
		// wired a viewport via Page.Head. Closes #2685.
		if _, err := io.WriteString(w, `<meta name="viewport" content="width=device-width, initial-scale=1">`); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprint(w, `</head><body>`); err != nil {
		return err
	}
	for _, b := range p.Body {
		if err := r.render(w, b); err != nil {
			return err
		}
	}
	_, err := fmt.Fprint(w, `</body></html>`)
	return err
}

// pageHeadHasViewport reports whether any entry in Page.Head is a
// view.Meta with Name="viewport". Used to guard the #2685 viewport
// fallback — if the caller already hand-declared a viewport meta we
// must not emit a second one (first-tag-wins semantics in HTML parsers
// means the double-emit would be harmless in practice, but it is still
// surprising output and wastes bytes).
func pageHeadHasViewport(head []view.Node) bool {
	for _, n := range head {
		if m, ok := n.(view.Meta); ok && strings.EqualFold(m.Name, "viewport") {
			return true
		}
	}
	return false
}

// render dispatches a single node in body / fragment context.
// Unknown kinds return ErrUnsupportedNode so drift between IR and
// renderer is caught at runtime by the conformance test rather than
// silently swallowed. Head-only kinds (Stylesheet, Meta) are
// rejected here with a head-only error; Script and RawHTML are
// permitted because both are valid in body context too.
func (r *Renderer) render(w io.Writer, n view.Node) error {
	switch v := n.(type) {
	case view.Fragment:
		return r.renderFragment(w, v)
	case view.Section:
		return r.renderSection(w, v)
	case view.Heading:
		return r.renderHeading(w, v)
	case view.Paragraph:
		return r.renderParagraph(w, v)
	case view.Text:
		_, err := io.WriteString(w, template.HTMLEscapeString(v.Value))
		return err
	case view.Inline:
		return r.renderInline(w, v)
	case view.List:
		return r.renderList(w, v)
	case view.Table:
		return r.renderTable(w, v)
	case view.Form:
		return r.renderForm(w, v)
	case view.Field:
		return r.renderField(w, v)
	case view.Button:
		return r.renderButton(w, v)
	case view.Link:
		return r.renderLink(w, v)
	case view.Alert:
		return r.renderAlert(w, v)
	case view.Script:
		return r.renderScript(w, v)
	case view.RawHTML:
		return r.renderRawHTML(w, v)
	case view.Canvas:
		return r.renderCanvas(w, v)
	case view.SVG:
		return r.renderSVG(w, v)
	case view.Select:
		return r.renderSelect(w, v)
	case view.Modal:
		return r.renderModal(w, v)
	case view.Datalist:
		return r.renderDatalist(w, v)
	case view.Image:
		return r.renderImage(w, v)
	case view.Avatar:
		return r.renderAvatar(w, v)
	case view.Accordion:
		return r.renderAccordion(w, v)
	case view.Icon:
		return r.renderIcon(w, v)
	case view.Stylesheet:
		return headOnlyError("Stylesheet")
	case view.Meta:
		return headOnlyError("Meta")
	case view.Page:
		return view.ErrWrongRootKind
	default:
		return fmt.Errorf("%w: %T", view.ErrUnsupportedNode, n)
	}
}

// renderHead dispatches a single node in Page.Head context. The set
// of valid head children is the union of head-only primitives
// (Stylesheet, Meta), Script (which is also valid in body), and
// RawHTML (which is the universal escape hatch). Other body-shaped
// nodes (Heading, Section, Form, etc.) are rejected here so head
// content stays meaningful — putting a <form> between <head> tags is
// a structural mistake the IR can catch instead of letting the
// browser silently relocate it.
func (r *Renderer) renderHead(w io.Writer, n view.Node) error {
	switch v := n.(type) {
	case view.Stylesheet:
		return r.renderStylesheet(w, v)
	case view.Script:
		return r.renderScript(w, v)
	case view.Meta:
		return r.renderMeta(w, v)
	case view.RawHTML:
		return r.renderRawHTML(w, v)
	case view.Page:
		return view.ErrWrongRootKind
	default:
		return fmt.Errorf("%w: %T not allowed in Page.Head", view.ErrUnsupportedNode, n)
	}
}

func (r *Renderer) renderFragment(w io.Writer, f view.Fragment) error {
	if _, err := io.WriteString(w, "<div"); err != nil {
		return err
	}
	if f.ID != "" {
		if err := writeAttr(w, "id", f.ID); err != nil {
			return err
		}
	}
	// Dedup an id key in Attrs against the typed ID field already emitted
	// above so the wrapper never carries two id attributes (mirrors
	// renderSection's dedup). Attrs is the escape hatch for aria-live on the
	// htmx list-swap target and other IR-unmodeled attributes. Closes #3331.
	fragAttrs := f.Attrs
	if f.ID != "" {
		fragAttrs = attrsWithoutTyped(fragAttrs, "id")
	}
	if err := writeExtraAttrs(w, fragAttrs); err != nil {
		return err
	}
	if _, err := io.WriteString(w, ">"); err != nil {
		return err
	}
	for _, c := range f.Children {
		if err := r.render(w, c); err != nil {
			return err
		}
	}
	_, err := io.WriteString(w, "</div>")
	return err
}

func (r *Renderer) renderSection(w io.Writer, s view.Section) error {
	tag := string(s.Tag)
	if !allowedSectionTag(s.Tag) {
		return fmt.Errorf("%w: section tag %q", view.ErrUnsupportedNode, tag)
	}
	if _, err := fmt.Fprintf(w, "<%s", tag); err != nil {
		return err
	}
	if s.Class != "" {
		if err := writeAttr(w, "class", s.Class); err != nil {
			return err
		}
	}
	if s.ID != "" {
		if err := writeAttr(w, "id", s.ID); err != nil {
			return err
		}
	}
	if s.Role != "" {
		if err := writeAttr(w, "role", string(s.Role)); err != nil {
			return err
		}
	}
	// Dedup Attrs against the typed fields already emitted above to
	// prevent double-emission of id= / role= when the caller sets both
	// the typed field and the same Attrs key. Closes #2963.
	sectionAttrs := s.Attrs
	if s.ID != "" {
		sectionAttrs = attrsWithoutTyped(sectionAttrs, "id")
	}
	if s.Role != "" {
		sectionAttrs = attrsWithoutTyped(sectionAttrs, "role")
	}
	if err := writeExtraAttrs(w, sectionAttrs); err != nil {
		return err
	}
	if _, err := io.WriteString(w, ">"); err != nil {
		return err
	}
	for _, c := range s.Children {
		if err := r.render(w, c); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(w, "</%s>", tag)
	return err
}

func (r *Renderer) renderHeading(w io.Writer, h view.Heading) error {
	if h.Level < 1 || h.Level > 6 {
		return fmt.Errorf("%w: heading level %d", view.ErrUnsupportedNode, h.Level)
	}
	if _, err := fmt.Fprintf(w, "<h%d", h.Level); err != nil {
		return err
	}
	if h.Class != "" {
		if err := writeAttr(w, "class", h.Class); err != nil {
			return err
		}
	}
	if err := writeExtraAttrs(w, h.Attrs); err != nil {
		return err
	}
	if _, err := io.WriteString(w, ">"); err != nil {
		return err
	}
	// Children wins when set; falls back to Text for backward-compat
	// with pre-#427 callers that build plain-text headings.
	if len(h.Children) > 0 {
		for _, c := range h.Children {
			if err := r.render(w, c); err != nil {
				return err
			}
		}
	} else {
		if _, err := io.WriteString(w, template.HTMLEscapeString(h.Text)); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(w, "</h%d>", h.Level)
	return err
}

func (r *Renderer) renderParagraph(w io.Writer, p view.Paragraph) error {
	if _, err := io.WriteString(w, "<p"); err != nil {
		return err
	}
	if p.Class != "" {
		if err := writeAttr(w, "class", p.Class); err != nil {
			return err
		}
	}
	if _, err := io.WriteString(w, ">"); err != nil {
		return err
	}
	for _, c := range p.Children {
		// HTML5 phrasing-content rule: <p> may contain text, bounded
		// inline formatters, and anchors (`<a>` is phrasing). Block-
		// level children (Section / Heading / Form / Table / Card /
		// List / etc.) would force the parser to auto-close the <p>,
		// silently producing markup the IR never described — exactly
		// the drift this whitelist is here to prevent.
		switch c.(type) {
		case view.Text, view.Inline, view.Link:
			if err := r.render(w, c); err != nil {
				return err
			}
		default:
			return fmt.Errorf("%w: paragraph child %T (only Text, Inline, Link are allowed; wrap block content in Section{Tag: SectionDiv} instead)", view.ErrUnsupportedNode, c)
		}
	}
	_, err := io.WriteString(w, "</p>")
	return err
}

func (r *Renderer) renderInline(w io.Writer, i view.Inline) error {
	tag := string(i.Style)
	switch i.Style {
	case view.InlineStrong, view.InlineEm, view.InlineCode:
	default:
		return fmt.Errorf("%w: inline style %q", view.ErrUnsupportedNode, tag)
	}
	_, err := fmt.Fprintf(w, "<%s>%s</%s>", tag, template.HTMLEscapeString(i.Value), tag)
	return err
}

func (r *Renderer) renderList(w io.Writer, l view.List) error {
	tag := "ul"
	if l.Ordered {
		tag = "ol"
	}
	if _, err := fmt.Fprintf(w, "<%s", tag); err != nil {
		return err
	}
	// Co-emit the `entity-list` semantic hook (issue #1478) so the
	// no-build studio scaffold can style generated list markup. The
	// hook leads; the caller's Class follows (List carries no Tier-2
	// Tailwind default of its own — it is a structural <ul>/<ol>).
	if cls := mergeSemantic(semanticClassEntityList, "", l.Class); cls != "" {
		if err := writeAttr(w, "class", cls); err != nil {
			return err
		}
	}
	if _, err := io.WriteString(w, ">"); err != nil {
		return err
	}
	for _, it := range l.Items {
		if _, err := io.WriteString(w, "<li>"); err != nil {
			return err
		}
		if err := r.render(w, it); err != nil {
			return err
		}
		if _, err := io.WriteString(w, "</li>"); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(w, "</%s>", tag)
	return err
}

func (r *Renderer) renderTable(w io.Writer, t view.Table) error {
	// HeaderNodes wins when non-empty — they're the authoritative column
	// count and the per-<th> content. Falls back to Columns (plain-text
	// header labels) so existing call sites stay untouched.
	cols := len(t.Columns)
	if len(t.HeaderNodes) > 0 {
		cols = len(t.HeaderNodes)
	}
	for i, row := range t.Rows {
		if len(row) != cols {
			return fmt.Errorf("%w: table row %d has %d cells, want %d", view.ErrUnsupportedNode, i, len(row), cols)
		}
	}
	if _, err := io.WriteString(w, "<table"); err != nil {
		return err
	}
	cls := mergeSemantic(semanticClassEntityTable, defaultTableClass, t.Class)
	if cls != "" {
		if err := writeAttr(w, "class", cls); err != nil {
			return err
		}
	}
	// AriaLabel gives the <table> an accessible name without a visible
	// caption — WCAG 1.3.1 / 4.1.2. Emitted as an attribute after
	// class so byte order is deterministic.
	if t.AriaLabel != "" {
		if err := writeAttr(w, "aria-label", t.AriaLabel); err != nil {
			return err
		}
	}
	if _, err := io.WriteString(w, ">"); err != nil {
		return err
	}
	// Caption is the visible accessible name; per the HTML spec it
	// MUST be the first child of <table>, before <thead>.
	if t.Caption != "" {
		if _, err := fmt.Fprintf(w, "<caption>%s</caption>", template.HTMLEscapeString(t.Caption)); err != nil {
			return err
		}
	}
	// sortDirAt returns the SortDirection for header column i, or
	// view.SortNone when SortDirs is shorter than the column count
	// (positional, partial slices allowed — see Table.SortDirs godoc).
	sortDirAt := func(i int) view.SortDirection {
		if i < len(t.SortDirs) {
			return t.SortDirs[i]
		}
		return view.SortNone
	}
	// writeTH opens a <th>, adding scope="col" (WCAG 1.3.1 header
	// association) and an optional aria-sort (WCAG 4.1.2). SortNone
	// emits no aria-sort so partially-annotated tables stay terse.
	writeTH := func(i int) error {
		if _, err := io.WriteString(w, "<th"); err != nil {
			return err
		}
		if err := writeAttr(w, "scope", "col"); err != nil {
			return err
		}
		if dir := sortDirAt(i); dir != view.SortNone {
			if err := writeAttr(w, "aria-sort", string(dir)); err != nil {
				return err
			}
		}
		_, err := io.WriteString(w, ">")
		return err
	}
	// Only emit <thead> when there are actual header columns. A zero-column
	// table (degenerate input) must not emit <thead><tr></tr></thead> —
	// an empty <tr> with no <th> cells is invalid per the HTML table model.
	// Closes #2830.
	if cols > 0 {
		if _, err := io.WriteString(w, "<thead><tr>"); err != nil {
			return err
		}
		if len(t.HeaderNodes) > 0 {
			for i, h := range t.HeaderNodes {
				if err := writeTH(i); err != nil {
					return err
				}
				if err := r.render(w, h); err != nil {
					return err
				}
				if _, err := io.WriteString(w, "</th>"); err != nil {
					return err
				}
			}
		} else {
			for i, c := range t.Columns {
				if err := writeTH(i); err != nil {
					return err
				}
				if _, err := fmt.Fprintf(w, "%s</th>", template.HTMLEscapeString(c)); err != nil {
					return err
				}
			}
		}
		if _, err := io.WriteString(w, "</tr></thead>"); err != nil {
			return err
		}
	}
	if _, err := io.WriteString(w, "<tbody>"); err != nil {
		return err
	}
	for _, row := range t.Rows {
		if _, err := io.WriteString(w, "<tr>"); err != nil {
			return err
		}
		for _, cell := range row {
			if _, err := io.WriteString(w, "<td>"); err != nil {
				return err
			}
			if err := r.render(w, cell); err != nil {
				return err
			}
			if _, err := io.WriteString(w, "</td>"); err != nil {
				return err
			}
		}
		if _, err := io.WriteString(w, "</tr>"); err != nil {
			return err
		}
	}
	_, err := io.WriteString(w, "</tbody></table>")
	return err
}

func (r *Renderer) renderForm(w io.Writer, f view.Form) error {
	if _, err := io.WriteString(w, "<form"); err != nil {
		return err
	}
	if f.Method != "" {
		if err := writeAttr(w, "method", f.Method); err != nil {
			return err
		}
	}
	if f.Action != "" {
		// Route through safeHref: a javascript: form action executes
		// when the user submits the form — same XSS vector as href
		// (#824). The allow-list mirrors renderLink / renderImage.
		if err := writeAttr(w, "action", safeHref(f.Action)); err != nil {
			return err
		}
	}
	// Enctype: explicit value wins; otherwise auto-detect
	// "multipart/form-data" when any descendant Field has Type ==
	// FieldFile. Belt + suspenders so a file-upload form can never
	// silently submit empty bodies.
	enctype := f.Enctype
	if enctype == "" && hasFileField(f.Fields) {
		enctype = "multipart/form-data"
	}
	if enctype != "" {
		if err := writeAttr(w, "enctype", enctype); err != nil {
			return err
		}
	}
	// Auto-sync: when enctype is multipart/form-data (FieldFile auto-detect or
	// explicit) AND the behavior is HTMXBehavior without an explicit Encoding,
	// emit hx-encoding so HTMX sends the file part correctly.
	if enctype == "multipart/form-data" {
		if htmxB, ok := f.Behavior.(view.HTMXBehavior); ok && htmxB.Encoding == "" {
			if err := writeAttr(w, "hx-encoding", "multipart/form-data"); err != nil {
				return err
			}
		}
	}
	cls := mergeSemantic(semanticClassForm, defaultFormClass, f.Class)
	if cls != "" {
		if err := writeAttr(w, "class", cls); err != nil {
			return err
		}
	}
	// Accessible name for the form landmark (WCAG 1.3.1 / ARIA APG).
	// AriaLabel wins over AriaLabelledBy when both are set — mirrors
	// the contact.HandoffForm convention.
	if f.AriaLabel != "" {
		if err := writeAttr(w, "aria-label", f.AriaLabel); err != nil {
			return err
		}
	} else if f.AriaLabelledBy != "" {
		if err := writeAttr(w, "aria-labelledby", f.AriaLabelledBy); err != nil {
			return err
		}
	}
	if err := writeBehavior(w, f.Behavior); err != nil {
		return err
	}
	// Dedup Attrs against aria-label / aria-labelledby already emitted
	// above to prevent double-emission when the caller sets both the
	// typed field and the same Attrs key. Closes #2963.
	// Also dedup hx-encoding when it was already emitted — either via
	// the auto-inject path above (enctype=multipart + HTMXBehavior.Encoding=="")
	// or via writeBehavior (HTMXBehavior.Encoding != "", emitted by
	// writeHTMXAttrs). In both cases Attrs["hx-encoding"] must be dropped
	// before writeExtraAttrs to prevent a duplicate attribute. Mirrors the
	// attrsWithoutKey guard on Image.Srcset. Closes #2829.
	formAttrs := f.Attrs
	if f.AriaLabel != "" {
		formAttrs = attrsWithoutTyped(formAttrs, "aria-label", "aria-labelledby")
	} else if f.AriaLabelledBy != "" {
		formAttrs = attrsWithoutTyped(formAttrs, "aria-labelledby", "aria-label")
	}
	if htmxB, ok := f.Behavior.(view.HTMXBehavior); ok {
		// writeBehavior emits hx-encoding when Encoding is non-empty; the
		// auto-inject above emits it when Encoding is empty and enctype is
		// multipart/form-data. Either way, Attrs["hx-encoding"] must not
		// be re-emitted by writeExtraAttrs.
		if htmxB.Encoding != "" || enctype == "multipart/form-data" {
			formAttrs = attrsWithoutKey(formAttrs, "hx-encoding")
		}
	}
	if err := writeExtraAttrs(w, formAttrs); err != nil {
		return err
	}
	if _, err := io.WriteString(w, ">"); err != nil {
		return err
	}
	for _, fld := range f.Fields {
		if err := r.render(w, fld); err != nil {
			return err
		}
	}
	if f.Submit != nil {
		if err := r.renderButton(w, *f.Submit); err != nil {
			return err
		}
	}
	for _, b := range f.Buttons {
		if err := r.render(w, b); err != nil {
			return err
		}
	}
	_, err := io.WriteString(w, "</form>")
	return err
}

// hasFileField reports whether any Field with Type == FieldFile exists
// anywhere in the subtree rooted at fields. Used to drive Form.Enctype
// auto-detection so a FieldFile nested inside a layout Section (a
// common composition pattern) still triggers multipart/form-data.
//
// Recursion descends into Section.Children only — Section is the
// sole container node that can legally wrap Field nodes inside a Form.
// Other container-like nodes (Modal, Accordion, etc.) are not legal
// direct Field hosts inside a form subtree, so they are not descended.
func hasFileField(fields []view.Node) bool {
	for _, n := range fields {
		switch v := n.(type) {
		case view.Field:
			if v.Type == view.FieldFile {
				return true
			}
		case view.Section:
			if hasFileField(v.Children) {
				return true
			}
		}
	}
	return false
}

func (r *Renderer) renderField(w io.Writer, f view.Field) error {
	switch f.Type {
	case view.FieldText, view.FieldEmail, view.FieldTel, view.FieldUrl,
		view.FieldNumber, view.FieldPassword,
		view.FieldCheckbox, view.FieldTextarea,
		view.FieldDate, view.FieldMonth, view.FieldDateTimeLocal, view.FieldFile, view.FieldSelect,
		view.FieldHidden, view.FieldRadio, view.FieldRange, view.FieldSearch:
	default:
		return fmt.Errorf("%w: field type %q", view.ErrUnsupportedNode, f.Type)
	}
	switch f.Type {
	case view.FieldHidden:
		// Hidden inputs are binding payloads, not user-facing controls
		// — skip the <label><span>...</span> wrapper that other Field
		// kinds use. Emit a bare <input type="hidden">.
		if _, err := io.WriteString(w, `<input type="hidden"`); err != nil {
			return err
		}
		if err := writeAttr(w, "name", f.Name); err != nil {
			return err
		}
		if f.Value != "" {
			if err := writeAttr(w, "value", f.Value); err != nil {
				return err
			}
		}
		if err := writeExtraAttrs(w, f.Attrs); err != nil {
			return err
		}
		if _, err := io.WriteString(w, ">"); err != nil {
			return err
		}
		// Errors for FieldHidden render directly after the input (no
		// label wrapper). A hidden field with Errors is a smell — the
		// user can't see them — but the renderer emits them anyway so
		// the caller's intent is preserved. No aria-describedby / name id
		// for hidden inputs — they are never focused by users.
		return writeFieldErrors(w, "", f.Errors)

	case view.FieldCheckbox:
		// FieldCheckbox emits checkbox-specific CSS (inline-block, fixed
		// h-4 w-4 native widget, inline-flex row wrapper, non-block label
		// span) — distinct from the text-input class string carried by the
		// other Field kinds. Before #1485 this arm shared `defaultFieldInputClass`
		// and `defaultFieldWrapperClass` with text inputs, which rendered
		// the checkbox as a full-width bordered box stacked on top of the
		// label.
		if _, err := fmt.Fprintf(w, `<label class=%q><input type="checkbox"`, defaultFieldCheckboxWrapperClass); err != nil {
			return err
		}
		if err := writeAttr(w, "name", f.Name); err != nil {
			return err
		}
		// Emit value="true" so the handler's `r.FormValue(field) == "true"` decode
		// correctly reads a checked checkbox. Without this attribute the browser
		// submits field=on (the HTML default), which the handler reads as false.
		// Closes #1421.
		if _, err := io.WriteString(w, ` value="true"`); err != nil {
			return err
		}
		if isTruthy(f.Value) {
			if _, err := io.WriteString(w, " checked"); err != nil {
				return err
			}
		}
		if f.Required {
			if _, err := io.WriteString(w, " required"); err != nil {
				return err
			}
		}
		if cls := mergeSemantic(semanticClassFieldCheckbox, defaultFieldCheckboxInputClass, f.Class); cls != "" {
			if err := writeAttr(w, "class", cls); err != nil {
				return err
			}
		}
		if err := writeExtraAttrs(w, f.Attrs); err != nil {
			return err
		}
		if err := writeFieldARIAAttrs(w, f); err != nil {
			return err
		}
		if _, err := io.WriteString(w, ">"); err != nil {
			return err
		}
		if err := writeFieldCheckboxLabelSpan(r.reqContext(), w, f); err != nil {
			return err
		}
		if err := writeFieldHelperText(w, f); err != nil {
			return err
		}
		if err := writeFieldErrors(w, f.Name, f.Errors); err != nil {
			return err
		}
		_, err := io.WriteString(w, "</label>")
		return err

	case view.FieldTextarea:
		if _, err := fmt.Fprintf(w, "<label class=%q>", defaultFieldWrapperClass); err != nil {
			return err
		}
		if err := writeFieldLabelSpan(r.reqContext(), w, f); err != nil {
			return err
		}
		if _, err := io.WriteString(w, "<textarea"); err != nil {
			return err
		}
		if err := writeAttr(w, "name", f.Name); err != nil {
			return err
		}
		if f.Placeholder != "" {
			if err := writeAttr(w, "placeholder", f.Placeholder); err != nil {
				return err
			}
		}
		if err := writeFieldTextValidation(w, f); err != nil {
			return err
		}
		if f.Required {
			if _, err := io.WriteString(w, " required"); err != nil {
				return err
			}
		}
		if cls := mergeSemantic(semanticClassFieldTextarea, defaultFieldInputClass, f.Class); cls != "" {
			if err := writeAttr(w, "class", cls); err != nil {
				return err
			}
		}
		if err := writeExtraAttrs(w, f.Attrs); err != nil {
			return err
		}
		if err := writeFieldARIAAttrs(w, f); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, ">%s</textarea>", template.HTMLEscapeString(f.Value)); err != nil {
			return err
		}
		if err := writeFieldHelperText(w, f); err != nil {
			return err
		}
		if err := writeFieldErrors(w, f.Name, f.Errors); err != nil {
			return err
		}
		_, err := io.WriteString(w, "</label>")
		return err

	case view.FieldFile:
		// File inputs do not roundtrip a Value attribute — file paths
		// are sandboxed off the DOM by every modern browser. Emit
		// type="file" with name + required, omit value entirely.
		if _, err := fmt.Fprintf(w, "<label class=%q>", defaultFieldWrapperClass); err != nil {
			return err
		}
		if err := writeFieldLabelSpan(r.reqContext(), w, f); err != nil {
			return err
		}
		if _, err := io.WriteString(w, "<input"); err != nil {
			return err
		}
		if err := writeAttr(w, "type", "file"); err != nil {
			return err
		}
		if err := writeAttr(w, "name", f.Name); err != nil {
			return err
		}
		if f.Multiple {
			if _, err := io.WriteString(w, " multiple"); err != nil {
				return err
			}
		}
		if f.Accept != "" {
			if err := writeAttr(w, "accept", f.Accept); err != nil {
				return err
			}
		}
		if f.Required {
			if _, err := io.WriteString(w, " required"); err != nil {
				return err
			}
		}
		if cls := mergeSemantic(semanticClassFieldInput, defaultFieldInputClass, f.Class); cls != "" {
			if err := writeAttr(w, "class", cls); err != nil {
				return err
			}
		}
		if err := writeExtraAttrs(w, f.Attrs); err != nil {
			return err
		}
		if err := writeFieldARIAAttrs(w, f); err != nil {
			return err
		}
		if _, err := io.WriteString(w, ">"); err != nil {
			return err
		}
		if err := writeFieldHelperText(w, f); err != nil {
			return err
		}
		if err := writeFieldErrors(w, f.Name, f.Errors); err != nil {
			return err
		}
		_, err := io.WriteString(w, "</label>")
		return err

	case view.FieldSelect:
		// Form-context companion to the standalone Select node. Wraps
		// the <select> in the same <label><span>...</span> shell that
		// the other Field kinds use.
		if _, err := fmt.Fprintf(w, "<label class=%q>", defaultFieldWrapperClass); err != nil {
			return err
		}
		if err := writeFieldLabelSpan(r.reqContext(), w, f); err != nil {
			return err
		}
		if _, err := io.WriteString(w, "<select"); err != nil {
			return err
		}
		if err := writeAttr(w, "name", f.Name); err != nil {
			return err
		}
		if f.Multiple {
			if _, err := io.WriteString(w, " multiple"); err != nil {
				return err
			}
		}
		if f.SelectSize > 0 {
			if _, err := fmt.Fprintf(w, ` size="%d"`, f.SelectSize); err != nil {
				return err
			}
		}
		if f.Required {
			if _, err := io.WriteString(w, " required"); err != nil {
				return err
			}
		}
		if cls := mergeSemantic(semanticClassFieldSelect, defaultFieldSelectClass, f.Class); cls != "" {
			if err := writeAttr(w, "class", cls); err != nil {
				return err
			}
		}
		if err := writeExtraAttrs(w, f.Attrs); err != nil {
			return err
		}
		if err := writeFieldARIAAttrs(w, f); err != nil {
			return err
		}
		if _, err := io.WriteString(w, ">"); err != nil {
			return err
		}
		if err := writeSelectOptions(w, f.Options, f.Value, f.Values, f.Multiple); err != nil {
			return err
		}
		if _, err := io.WriteString(w, "</select>"); err != nil {
			return err
		}
		if err := writeFieldHelperText(w, f); err != nil {
			return err
		}
		if err := writeFieldErrors(w, f.Name, f.Errors); err != nil {
			return err
		}
		_, err := io.WriteString(w, "</label>")
		return err

	case view.FieldRange:
		// Slider input. Range carries no placeholder (the thumb position
		// IS the value) but honors Min / Max / Step from the Field struct,
		// and an initial Value. Wrapped in the same <label><span>…</span>
		// shell as the other Field kinds so the label associates with the
		// slider and the form's vertical rhythm is preserved. Uses the
		// shared `field-input` semantic hook — no new closed-vocabulary
		// class is introduced.
		if _, err := fmt.Fprintf(w, "<label class=%q>", defaultFieldWrapperClass); err != nil {
			return err
		}
		if err := writeFieldLabelSpan(r.reqContext(), w, f); err != nil {
			return err
		}
		if _, err := io.WriteString(w, "<input"); err != nil {
			return err
		}
		if err := writeAttr(w, "type", "range"); err != nil {
			return err
		}
		if err := writeAttr(w, "name", f.Name); err != nil {
			return err
		}
		if f.Value != "" {
			if err := writeAttr(w, "value", f.Value); err != nil {
				return err
			}
		}
		if err := writeFieldNumericRange(w, f); err != nil {
			return err
		}
		if f.Required {
			if _, err := io.WriteString(w, " required"); err != nil {
				return err
			}
		}
		if cls := mergeSemantic(semanticClassFieldInput, defaultFieldInputClass, f.Class); cls != "" {
			if err := writeAttr(w, "class", cls); err != nil {
				return err
			}
		}
		if err := writeExtraAttrs(w, f.Attrs); err != nil {
			return err
		}
		if err := writeFieldARIAAttrs(w, f); err != nil {
			return err
		}
		if _, err := io.WriteString(w, ">"); err != nil {
			return err
		}
		if err := writeFieldHelperText(w, f); err != nil {
			return err
		}
		if err := writeFieldErrors(w, f.Name, f.Errors); err != nil {
			return err
		}
		_, err := io.WriteString(w, "</label>")
		return err

	case view.FieldRadio:
		// Radio group: a <fieldset> wraps one <label><input type="radio">
		// {OptionLabel}</label> per Option, all sharing Field.Name so the
		// browser enforces mutual exclusion. The group's Label renders as
		// a <legend> — the WCAG-correct group label for a set of radios
		// (a single <label> can only associate with one control). Each
		// option's visible text labels its own input via the wrapping
		// <label> (implicit association). The option whose Value equals
		// Field.Value is pre-checked.
		if _, err := io.WriteString(w, "<fieldset"); err != nil {
			return err
		}
		if cls := mergeSemantic(semanticClassField, defaultFieldRadioGroupClass, f.Class); cls != "" {
			if err := writeAttr(w, "class", cls); err != nil {
				return err
			}
		}
		if err := writeExtraAttrs(w, f.Attrs); err != nil {
			return err
		}
		// ARIA error linkage: aria-invalid + aria-describedby on the
		// <fieldset> when the field has errors, matching every other
		// field arm. aria-required is intentionally omitted here because
		// the HTML required attribute is already carried on each individual
		// <input type="radio"> below (lines ~972-975), which is where
		// assistive technology expects it for radio groups. Closes #2640.
		if err := writeFieldRadioARIAAttrs(w, f); err != nil {
			return err
		}
		if _, err := io.WriteString(w, ">"); err != nil {
			return err
		}
		if f.Label != "" {
			// requiredSuffix mirrors writeFieldLabelSpan: a red asterisk +
			// sr-only text so sighted users see the required marker on
			// FieldRadio the same way they do on every other field type.
			// WCAG 3.3.2 advisory. Closes #2742.
			requiredSuffix := ""
			if f.Required {
				requiredSuffix = requiredMarkerHTML(r.reqContext())
			}
			if _, err := fmt.Fprintf(w, `<legend class=%q>%s%s</legend>`,
				defaultFieldLabelClass, template.HTMLEscapeString(f.Label), requiredSuffix); err != nil {
				return err
			}
		}
		for _, opt := range f.Options {
			if _, err := fmt.Fprintf(w, "<label class=%q>", defaultFieldRadioItemClass); err != nil {
				return err
			}
			if _, err := io.WriteString(w, `<input type="radio"`); err != nil {
				return err
			}
			if err := writeAttr(w, "name", f.Name); err != nil {
				return err
			}
			if err := writeAttr(w, "value", opt.Value); err != nil {
				return err
			}
			if opt.Value == f.Value {
				if _, err := io.WriteString(w, " checked"); err != nil {
					return err
				}
			}
			if f.Required {
				if _, err := io.WriteString(w, " required"); err != nil {
					return err
				}
			}
			if _, err := fmt.Fprintf(w, ` class=%q>`, defaultFieldRadioInputClass); err != nil {
				return err
			}
			if _, err := fmt.Fprintf(w, `<span class=%q>%s</span>`,
				defaultFieldRadioOptionLabelClass, template.HTMLEscapeString(opt.Label)); err != nil {
				return err
			}
			if _, err := io.WriteString(w, "</label>"); err != nil {
				return err
			}
		}
		if err := writeFieldHelperText(w, f); err != nil {
			return err
		}
		if err := writeFieldErrors(w, f.Name, f.Errors); err != nil {
			return err
		}
		_, err := io.WriteString(w, "</fieldset>")
		return err
	}

	// Default text-shaped path: text / email / number / password / date /
	// month / search. FieldSearch renders <input type="search"> — the
	// browser's native search box (with a clear button); it is otherwise
	// identical to FieldText, so it flows through this shared path with
	// the `field-input` semantic hook and full placeholder / value /
	// validation support.
	if _, err := fmt.Fprintf(w, "<label class=%q>", defaultFieldWrapperClass); err != nil {
		return err
	}
	if err := writeFieldLabelSpan(r.reqContext(), w, f); err != nil {
		return err
	}
	if _, err := io.WriteString(w, "<input"); err != nil {
		return err
	}
	if err := writeAttr(w, "type", string(f.Type)); err != nil {
		return err
	}
	if err := writeAttr(w, "name", f.Name); err != nil {
		return err
	}
	// WCAG SC 1.3.5: emit autocomplete for semantic input types so browsers
	// and assistive technology can pre-fill common contact data. Closes #1869.
	// FieldPassword defaults to "current-password" so password managers can
	// distinguish a login form from a registration form (which should use
	// "new-password"). Callers needing "new-password" can override via
	// f.Attrs["autocomplete"]. Closes #2660.
	switch f.Type {
	case view.FieldEmail:
		// Guard matches FieldPassword: skip the type-derived default when
		// the caller has already supplied an override via Attrs["autocomplete"].
		// Without the guard, writeExtraAttrs (below) emits Attrs["autocomplete"]
		// AFTER this default, producing duplicate attributes; per the HTML5
		// parser the FIRST duplicate wins, so the caller's override is silently
		// dropped. Issue #2899.
		if _, ok := f.Attrs["autocomplete"]; !ok {
			if err := writeAttr(w, "autocomplete", "email"); err != nil {
				return err
			}
		}
	case view.FieldTel:
		// Same guard as FieldEmail — see issue #2899.
		if _, ok := f.Attrs["autocomplete"]; !ok {
			if err := writeAttr(w, "autocomplete", "tel"); err != nil {
				return err
			}
		}
	case view.FieldUrl:
		// Same guard as FieldEmail — see issue #2899.
		if _, ok := f.Attrs["autocomplete"]; !ok {
			if err := writeAttr(w, "autocomplete", "url"); err != nil {
				return err
			}
		}
	case view.FieldPassword:
		// Default to "current-password" (login context). Registration
		// forms that want "new-password" must pass Attrs["autocomplete"]
		// which is emitted by writeExtraAttrs further down, overriding
		// this default. The Attrs override wins because it appears in the
		// HTML after the standard autocomplete attribute and browsers
		// accept the last value; callers may also use FieldText with
		// type="password" for full manual control.
		if _, ok := f.Attrs["autocomplete"]; !ok {
			if err := writeAttr(w, "autocomplete", "current-password"); err != nil {
				return err
			}
		}
	}
	if f.Placeholder != "" {
		if err := writeAttr(w, "placeholder", f.Placeholder); err != nil {
			return err
		}
	}
	if f.Value != "" {
		if err := writeAttr(w, "value", f.Value); err != nil {
			return err
		}
	}
	if err := writeFieldNumericRange(w, f); err != nil {
		return err
	}
	if err := writeFieldTextValidation(w, f); err != nil {
		return err
	}
	if f.ListID != "" {
		if err := writeAttr(w, "list", f.ListID); err != nil {
			return err
		}
	}
	if f.Required {
		if _, err := io.WriteString(w, " required"); err != nil {
			return err
		}
	}
	if cls := mergeSemantic(semanticClassFieldInput, defaultFieldInputClass, f.Class); cls != "" {
		if err := writeAttr(w, "class", cls); err != nil {
			return err
		}
	}
	if err := writeExtraAttrs(w, f.Attrs); err != nil {
		return err
	}
	if err := writeFieldARIAAttrs(w, f); err != nil {
		return err
	}
	if _, err := io.WriteString(w, ">"); err != nil {
		return err
	}
	if err := writeFieldHelperText(w, f); err != nil {
		return err
	}
	if err := writeFieldErrors(w, f.Name, f.Errors); err != nil {
		return err
	}
	_, err := io.WriteString(w, "</label>")
	return err
}

// writeFieldErrors emits the server-side validation feedback list
// under the field input. Empty Errors is a no-op (back-compat with
// pre-#447 callers). Each entry renders as `<li>{message}</li>` with
// the message HTML-escaped; the wrapping `<ul>` carries the Tier-2
// default class (red text + bullet list) plus the legacy
// `field-errors` hook so existing consumer CSS selectors keep
// matching.
//
// When name is non-empty, the <ul> is emitted with id="{name}-errors"
// so that aria-describedby on the input element can reference it.
func writeFieldErrors(w io.Writer, name string, errs []string) error {
	if len(errs) == 0 {
		return nil
	}
	if name != "" {
		if _, err := fmt.Fprintf(w, `<ul id="%s-errors" class="field-errors %s">`, template.HTMLEscapeString(name), defaultFieldErrorListClass); err != nil {
			return err
		}
	} else {
		if _, err := fmt.Fprintf(w, `<ul class="field-errors %s">`, defaultFieldErrorListClass); err != nil {
			return err
		}
	}
	for _, e := range errs {
		if _, err := fmt.Fprintf(w, "<li>%s</li>", template.HTMLEscapeString(e)); err != nil {
			return err
		}
	}
	_, err := io.WriteString(w, "</ul>")
	return err
}

// writeFieldARIAAttrs emits the ARIA accessibility attributes for a
// form input element, called just before the closing ">" of the input
// tag (or for textarea, just before ">content</textarea>"). It handles
// three orthogonal concerns:
//
//   - aria-required="true": emitted when f.Required is true; explicit
//     because some screen reader / browser pairs don't propagate the
//     HTML5 `required` boolean to the ARIA tree.
//   - aria-invalid="true": emitted when f.Errors is non-empty; signals
//     to screen readers that the current field value fails validation.
//   - aria-describedby="{name}-errors": emitted when f.Errors is
//     non-empty; wires the input to its error list (which writeFieldErrors
//     emits with id="{name}-errors"). This is the load-bearing
//     accessibility link — without it, screen readers announce the error
//     list only if the user explicitly navigates to it.
//
// writeFieldRadioARIAAttrs emits the error-state ARIA attributes on the
// FieldRadio <fieldset> element. Only aria-invalid and aria-describedby
// are emitted (error linkage) — aria-required is intentionally omitted
// because the HTML required attribute is already carried on each
// individual <input type="radio"> inside the group, which is where
// assistive technology (and the HTML5 constraint-validation API) expects
// it. Emitting aria-required="true" on the <fieldset> is redundant and
// could confuse AT that would announce "required" twice. Closes #2640.
func writeFieldRadioARIAAttrs(w io.Writer, f view.Field) error {
	if len(f.Errors) > 0 {
		if _, err := io.WriteString(w, ` aria-invalid="true"`); err != nil {
			return err
		}
		if f.Name != "" {
			if err := writeAttr(w, "aria-describedby", f.Name+"-errors"); err != nil {
				return err
			}
		}
	}
	return nil
}

// writeFieldARIAAttrs is NOT called for FieldHidden (no label wrapper,
// hidden inputs are never focused by users). It is called for all other
// Field arms: checkbox, textarea, file, select, and the text-shaped
// inputs (text/email/number/password/date/month).
func writeFieldARIAAttrs(w io.Writer, f view.Field) error {
	if f.Required {
		if _, err := io.WriteString(w, ` aria-required="true"`); err != nil {
			return err
		}
	}
	if len(f.Errors) > 0 {
		if _, err := io.WriteString(w, ` aria-invalid="true"`); err != nil {
			return err
		}
		if f.Name != "" {
			if err := writeAttr(w, "aria-describedby", f.Name+"-errors"); err != nil {
				return err
			}
		}
	}
	return nil
}

// writeFieldLabelSpan emits the <span>{Label}</span> portion of the
// label wrapper, honoring LabelClass (override) / LabelHidden (sr-only)
// precedence:
//
//   - LabelClass != ""  → <span class="{LabelClass}">{Label}</span>
//   - LabelHidden=true  → <span class="sr-only">{Label}</span>
//   - default           → <span class="{Tier-2 label default}">{Label}</span>
//
// The default branch picks up the Tier-2 label class string
// (`block text-sm font-medium text-zinc-700`) so form labels share the
// design language without each caller having to spell the utilities.
// Used by every Field arm that emits a <label> wrapper. Callers must
// emit the surrounding <label> open tag themselves; this writes only
// the span.
func writeFieldLabelSpan(ctx context.Context, w io.Writer, f view.Field) error {
	// requiredMarker is appended inside the label span when f.Required is
	// true. The asterisk is aria-hidden so screen readers don't read it
	// aloud (they already hear "required" via the aria-required attribute
	// on the input). A sr-only sibling announces the semantic meaning
	// in plain text for AT that do not honour aria-required on inputs.
	// WCAG 3.3.2 advisory. Closes #2671. RequiredMarker requests the same
	// visual marker WITHOUT the input carrying the `required` attribute (the
	// marker-only half — see view.Field.RequiredMarker), so a control that is
	// display:none without JS shows the asterisk without a "not focusable"
	// native-submit block.
	requiredSuffix := ""
	if f.Required || f.RequiredMarker {
		requiredSuffix = requiredMarkerHTML(ctx)
	}
	switch {
	case f.LabelClass != "":
		_, err := fmt.Fprintf(w, `<span class="%s">%s%s</span>`,
			template.HTMLEscapeString(f.LabelClass),
			template.HTMLEscapeString(f.Label),
			requiredSuffix,
		)
		return err
	case f.LabelHidden:
		_, err := fmt.Fprintf(w, `<span class="sr-only">%s%s</span>`,
			template.HTMLEscapeString(f.Label),
			requiredSuffix,
		)
		return err
	default:
		_, err := fmt.Fprintf(w, `<span class="%s">%s%s</span>`,
			defaultFieldLabelClass,
			template.HTMLEscapeString(f.Label),
			requiredSuffix,
		)
		return err
	}
}

// writeFieldCheckboxLabelSpan is the FieldCheckbox-specific sibling of
// writeFieldLabelSpan. It uses defaultFieldCheckboxLabelClass (no
// `block`) so the label text reads inline next to the checkbox widget
// instead of stacking under it. Honors LabelClass / LabelHidden the
// same way the generic helper does. Appends the required marker when
// f.Required is true, matching every other field type (WCAG 3.3.2
// advisory). Closes #1485 and #2742.
func writeFieldCheckboxLabelSpan(ctx context.Context, w io.Writer, f view.Field) error {
	// requiredSuffix mirrors writeFieldLabelSpan so that FieldCheckbox
	// emits the same visual required marker as all other field types.
	requiredSuffix := ""
	if f.Required {
		requiredSuffix = requiredMarkerHTML(ctx)
	}
	switch {
	case f.LabelClass != "":
		_, err := fmt.Fprintf(w, `<span class="%s">%s%s</span>`,
			template.HTMLEscapeString(f.LabelClass),
			template.HTMLEscapeString(f.Label),
			requiredSuffix,
		)
		return err
	case f.LabelHidden:
		_, err := fmt.Fprintf(w, `<span class="sr-only">%s%s</span>`,
			template.HTMLEscapeString(f.Label),
			requiredSuffix,
		)
		return err
	default:
		_, err := fmt.Fprintf(w, `<span class="%s">%s%s</span>`,
			defaultFieldCheckboxLabelClass,
			template.HTMLEscapeString(f.Label),
			requiredSuffix,
		)
		return err
	}
}

// writeFieldTextValidation emits HTML5 form-validation attributes
// (pattern / minlength / maxlength) when set. Browsers ignore them
// for input types that don't honor them; the renderer is permissive
// — caller is responsible for picking the right type for the
// validation they want.
func writeFieldTextValidation(w io.Writer, f view.Field) error {
	if f.Pattern != "" {
		if err := writeAttr(w, "pattern", f.Pattern); err != nil {
			return err
		}
	}
	if f.MinLength > 0 {
		if _, err := fmt.Fprintf(w, ` minlength="%d"`, f.MinLength); err != nil {
			return err
		}
	}
	if f.MaxLength > 0 {
		if _, err := fmt.Fprintf(w, ` maxlength="%d"`, f.MaxLength); err != nil {
			return err
		}
	}
	return nil
}

// writeFieldHelperText emits the optional hint paragraph beneath a
// field input. It is called by every Field arm (after the input
// element / closing tag, before writeFieldErrors) so that HelperText
// is a first-class feature for all field types, not just FieldSelect.
//
// The helper text is HTML-escaped and wrapped in a <p> element with
// the Tier-2 default class (muted small text, "mt-1 text-xs
// text-zinc-500"). An empty HelperText is a no-op (back-compat with
// all pre-#2137 callers that don't set it).
func writeFieldHelperText(w io.Writer, f view.Field) error {
	if f.HelperText == "" {
		return nil
	}
	_, err := fmt.Fprintf(w, `<p class="field-helper-text %s">%s</p>`,
		defaultFieldHelperTextClass, template.HTMLEscapeString(f.HelperText))
	return err
}

// writeFieldNumericRange emits min / max / step attributes when set.
// Browsers ignore them for input types that don't honor them; the
// renderer is permissive — caller is responsible for picking the
// right type for the bounds they pass in.
func writeFieldNumericRange(w io.Writer, f view.Field) error {
	if f.Min != "" {
		if err := writeAttr(w, "min", f.Min); err != nil {
			return err
		}
	}
	if f.Max != "" {
		if err := writeAttr(w, "max", f.Max); err != nil {
			return err
		}
	}
	if f.Step != "" {
		if err := writeAttr(w, "step", f.Step); err != nil {
			return err
		}
	}
	return nil
}

func (r *Renderer) renderButton(w io.Writer, b view.Button) error {
	var btype string
	switch b.Kind {
	case view.ButtonSubmit:
		btype = "submit"
	case view.ButtonAction, view.ButtonLink, view.ButtonIcon:
		btype = "button"
	default:
		return fmt.Errorf("%w: button kind %q", view.ErrUnsupportedNode, b.Kind)
	}
	if _, err := io.WriteString(w, "<button"); err != nil {
		return err
	}
	if err := writeAttr(w, "type", btype); err != nil {
		return err
	}
	// Class composition: merge the Tier-2 renderer default for this
	// ButtonKind with the typed Button.Class and any Attrs["class"]
	// escape hatch. `viewhelpers.TailwindMergeClass` resolves Tailwind
	// utility conflicts so consumer overrides cleanly displace the
	// matching default tokens without churning the rest.
	caller := composeClass(b.Class, b.Attrs)
	cls := mergeSemantic(semanticButtonClasses(b.Kind), defaultButtonClass(b.Kind, caller), caller)
	if cls != "" {
		if err := writeAttr(w, "class", cls); err != nil {
			return err
		}
	}
	if err := writeBehavior(w, b.Behavior); err != nil {
		return err
	}
	if b.AriaLabel != "" {
		if err := writeAttr(w, "aria-label", b.AriaLabel); err != nil {
			return err
		}
	}
	if err := writeExtraAttrs(w, attrsWithoutClass(b.Attrs)); err != nil {
		return err
	}
	if _, err := io.WriteString(w, ">"); err != nil {
		return err
	}
	// Children wins when set; falls back to Label for backward-compat
	// with pre-#427 callers that build plain-text buttons. Mirrors
	// Link.Children precedence (#401).
	if len(b.Children) > 0 {
		for _, c := range b.Children {
			if err := r.render(w, c); err != nil {
				return err
			}
		}
	} else {
		if _, err := io.WriteString(w, template.HTMLEscapeString(b.Label)); err != nil {
			return err
		}
	}
	_, err := io.WriteString(w, "</button>")
	return err
}

func (r *Renderer) renderLink(w io.Writer, l view.Link) error {
	if _, err := io.WriteString(w, "<a"); err != nil {
		return err
	}
	if l.Href != "" {
		// Issue #824: sanitise the href through the protocol allow-list before
		// emitting it. safeHref neutralises javascript:/data:/vbscript: schemes
		// to "#"; all other values (https, http, mailto, tel, relative paths,
		// anchors, unknown deep-link schemes) pass through unchanged. writeAttr
		// then HTML-escapes the value for the double-quoted attribute context.
		if err := writeAttr(w, "href", safeHref(l.Href)); err != nil {
			return err
		}
	}
	// Issue #625: no auto-injection of Tier-2 defaults for Link.
	// Callers opt in via view.LinkClass() when they want the canonical
	// inline-anchor styling. Bare <a> renders without a class attribute.
	if l.Class != "" {
		if err := writeAttr(w, "class", l.Class); err != nil {
			return err
		}
	}
	if err := writeBehavior(w, l.Behavior); err != nil {
		return err
	}
	if l.AriaLabel != "" {
		if err := writeAttr(w, "aria-label", l.AriaLabel); err != nil {
			return err
		}
	}
	// Dedup Attrs against aria-label already emitted above. Closes #2963.
	linkAttrs := l.Attrs
	if l.AriaLabel != "" {
		linkAttrs = attrsWithoutTyped(linkAttrs, "aria-label")
	}
	if err := writeExtraAttrs(w, linkAttrs); err != nil {
		return err
	}
	if _, err := io.WriteString(w, ">"); err != nil {
		return err
	}
	// Children wins when set; falls back to Label for backward-compat
	// with pre-#401 callers that build plain-text links.
	if len(l.Children) > 0 {
		for _, c := range l.Children {
			if err := r.render(w, c); err != nil {
				return err
			}
		}
	} else {
		if _, err := io.WriteString(w, template.HTMLEscapeString(l.Label)); err != nil {
			return err
		}
	}
	_, err := io.WriteString(w, "</a>")
	return err
}

func (r *Renderer) renderStylesheet(w io.Writer, s view.Stylesheet) error {
	if _, err := io.WriteString(w, `<link rel="stylesheet"`); err != nil {
		return err
	}
	if s.Href != "" {
		// #1083: route Stylesheet.Href through the same protocol allow-list
		// as Link.Href (#824) / Image.Src (#940). javascript:/data:/vbscript:
		// are neutralised to "#" — defence-in-depth (a data: stylesheet href
		// is not fetched-as-resource by modern browsers, but the chokepoint
		// policy must apply consistently to every URL-bearing attribute).
		if err := writeAttr(w, "href", safeHref(s.Href)); err != nil {
			return err
		}
	}
	if s.Integrity != "" {
		if err := writeAttr(w, "integrity", s.Integrity); err != nil {
			return err
		}
	}
	if s.CrossOrigin != "" {
		if err := writeAttr(w, "crossorigin", s.CrossOrigin); err != nil {
			return err
		}
	}
	_, err := io.WriteString(w, ">")
	return err
}

// scriptEndTagOpen reports whether the pre-lowercased body string contains an
// HTML5 RAWTEXT end-tag-open sequence for the script element. Per the HTML5
// tokeniser spec (§12.2.5.7 — RAWTEXT end tag name state), a </script end tag
// is recognised when the tokeniser sees the literal characters </script
// immediately followed by ANY of:
//
//   - U+003E GREATER-THAN SIGN '>'
//   - U+0009 CHARACTER TABULATION '\t'
//   - U+000A LINE FEED '\n'
//   - U+000C FORM FEED '\f'
//   - U+000D CARRIAGE RETURN '\r'
//   - U+0020 SPACE ' '
//   - U+002F SOLIDUS '/'
//
// A plain strings.Contains(body, "</script>") misses the whitespace and solidus
// forms ("#2744"). The caller must pass a lowercased copy of the body so that
// mixed-case end-tags (</SCRIPT >, </Script\t>, etc.) are also caught.
func scriptEndTagOpen(lowered string) bool {
	const needle = "</script"
	for i := 0; ; {
		idx := strings.Index(lowered[i:], needle)
		if idx < 0 {
			return false
		}
		// Offset of the character immediately after '</script'.
		after := i + idx + len(needle)
		if after >= len(lowered) {
			// '</script' at end of string — no terminator yet; harmless as HTML
			// (incomplete tag), but reject it to be conservative.
			return true
		}
		switch lowered[after] {
		case '>', '\t', '\n', '\f', '\r', ' ', '/':
			return true
		}
		// Not a terminator — keep scanning from just past this occurrence.
		i += idx + 1
	}
}

func (r *Renderer) renderScript(w io.Writer, s view.Script) error {
	if s.Src != "" && s.Body != "" {
		return fmt.Errorf("%w: Script with both Src and Body — pick one", view.ErrUnsupportedNode)
	}
	// #2189 / #2744: the HTML5 RAWTEXT tokenizer closes a <script> element on
	// ANY case variant of the end tag (</SCRIPT>, </Script>, etc.) AND on
	// whitespace-separated forms like </script > or </script\t> — the HTML5
	// end-tag-open rule matches </script followed by any ASCII whitespace, '/',
	// or '>'. The previous guard only checked for the exact '</script>' string,
	// so '</script >' and '</script/>' bypassed the guard.
	//
	// Fix: lower-case the body and call scriptEndTagOpen which implements the
	// full HTML5 RAWTEXT end-tag-open recognition rule.
	if s.Body != "" && scriptEndTagOpen(strings.ToLower(s.Body)) {
		return fmt.Errorf("%w: Script.Body contains </script> terminator", view.ErrUnsupportedNode)
	}
	if _, err := io.WriteString(w, "<script"); err != nil {
		return err
	}
	if s.Src != "" {
		// #1083: route Script.Src through the protocol allow-list. data:
		// script-src *is* executed in some configurations / older engines,
		// so neutralising javascript:/data:/vbscript: here is a genuine
		// defence-in-depth XSS guard, consistent with #824/#940.
		if err := writeAttr(w, "src", safeHref(s.Src)); err != nil {
			return err
		}
	}
	if s.Type != "" {
		if err := writeAttr(w, "type", s.Type); err != nil {
			return err
		}
	}
	if s.Defer {
		if _, err := io.WriteString(w, " defer"); err != nil {
			return err
		}
	}
	if s.Async {
		if _, err := io.WriteString(w, " async"); err != nil {
			return err
		}
	}
	if s.Integrity != "" {
		if err := writeAttr(w, "integrity", s.Integrity); err != nil {
			return err
		}
	}
	if s.CrossOrigin != "" {
		if err := writeAttr(w, "crossorigin", s.CrossOrigin); err != nil {
			return err
		}
	}
	if s.Nonce != "" {
		if err := writeAttr(w, "nonce", s.Nonce); err != nil {
			return err
		}
	}
	if _, err := io.WriteString(w, ">"); err != nil {
		return err
	}
	if s.Body != "" {
		if _, err := io.WriteString(w, s.Body); err != nil {
			return err
		}
	}
	_, err := io.WriteString(w, "</script>")
	return err
}

func (r *Renderer) renderMeta(w io.Writer, m view.Meta) error {
	if _, err := io.WriteString(w, "<meta"); err != nil {
		return err
	}
	if m.Charset != "" {
		if err := writeAttr(w, "charset", m.Charset); err != nil {
			return err
		}
	}
	if m.Name != "" {
		if err := writeAttr(w, "name", m.Name); err != nil {
			return err
		}
	}
	if m.Property != "" {
		if err := writeAttr(w, "property", m.Property); err != nil {
			return err
		}
	}
	if m.HTTPEquiv != "" {
		if err := writeAttr(w, "http-equiv", m.HTTPEquiv); err != nil {
			return err
		}
	}
	if m.Content != "" {
		if err := writeAttr(w, "content", m.Content); err != nil {
			return err
		}
	}
	_, err := io.WriteString(w, ">")
	return err
}

func (r *Renderer) renderRawHTML(w io.Writer, raw view.RawHTML) error {
	_, err := io.WriteString(w, raw.HTML)
	return err
}

func (r *Renderer) renderAlert(w io.Writer, a view.Alert) error {
	switch a.Level {
	case view.AlertInfo, view.AlertSuccess, view.AlertWarn, view.AlertError:
	default:
		return fmt.Errorf("%w: alert level %q", view.ErrUnsupportedNode, a.Level)
	}
	// Class composition: the `alert alert-<level>` semantic hooks lead
	// (issue #1478), followed by the Tier-2 default, which is structure
	// only (radius, border width, padding, text size). The level's colour
	// comes from the UI kit's stylesheet keyed on those hooks — the chrome
	// fence's .alert-<level> rules on the --tone-* tokens, studio's
	// admin.css — because an inline colour utility would beat either one
	// (#4961). `role="alert"` is the load-bearing accessibility signal —
	// surface every level as an alert landmark.
	cls := semanticClassAlert + " alert-" + string(a.Level) + " " + defaultAlertClass(a.Level)
	_, err := fmt.Fprintf(w,
		`<div class="%s" role="alert">%s</div>`,
		cls, template.HTMLEscapeString(a.Message),
	)
	return err
}

func (r *Renderer) renderCanvas(w io.Writer, c view.Canvas) error {
	if _, err := io.WriteString(w, "<canvas"); err != nil {
		return err
	}
	if c.ID != "" {
		if err := writeAttr(w, "id", c.ID); err != nil {
			return err
		}
	}
	if c.Class != "" {
		if err := writeAttr(w, "class", c.Class); err != nil {
			return err
		}
	}
	if c.Width > 0 {
		if _, err := fmt.Fprintf(w, ` width="%d"`, c.Width); err != nil {
			return err
		}
	}
	if c.Height > 0 {
		if _, err := fmt.Fprintf(w, ` height="%d"`, c.Height); err != nil {
			return err
		}
	}
	if err := writeBehavior(w, c.Behavior); err != nil {
		return err
	}
	_, err := io.WriteString(w, "></canvas>")
	return err
}

func (r *Renderer) renderSVG(w io.Writer, s view.SVG) error {
	if _, err := io.WriteString(w, "<svg"); err != nil {
		return err
	}
	if s.Class != "" {
		if err := writeAttr(w, "class", s.Class); err != nil {
			return err
		}
	}
	if err := writeExtraAttrs(w, s.Attrs); err != nil {
		return err
	}
	if _, err := io.WriteString(w, ">"); err != nil {
		return err
	}
	// Markup is intentionally NOT escaped — same security model as
	// RawHTML. The doc on view.SVG warns callers to never feed
	// user-supplied input here.
	if s.Markup != "" {
		if _, err := io.WriteString(w, s.Markup); err != nil {
			return err
		}
	}
	_, err := io.WriteString(w, "</svg>")
	return err
}

func (r *Renderer) renderSelect(w io.Writer, s view.Select) error {
	if _, err := io.WriteString(w, "<select"); err != nil {
		return err
	}
	if s.Name != "" {
		if err := writeAttr(w, "name", s.Name); err != nil {
			return err
		}
	}
	// Multiple must be emitted before class/aria so the attribute order is
	// stable and matches the view.Field FieldSelect path. Without `multiple`
	// the browser enforces single-selection regardless of how many <option>s
	// carry `selected` — SelectedValues is silently inoperative (#2282).
	if s.Multiple {
		if _, err := io.WriteString(w, " multiple"); err != nil {
			return err
		}
	}
	if cls := mergeSemantic(semanticClassFieldSelect, defaultFieldSelectClass, s.Class); cls != "" {
		if err := writeAttr(w, "class", cls); err != nil {
			return err
		}
	}
	// AriaLabel wins over AriaLabelledBy when both are set — mirrors
	// the precedence in Form / FilterBar (WCAG 4.1.2; closes #1166).
	if s.AriaLabel != "" {
		if err := writeAttr(w, "aria-label", s.AriaLabel); err != nil {
			return err
		}
	} else if s.AriaLabelledBy != "" {
		if err := writeAttr(w, "aria-labelledby", s.AriaLabelledBy); err != nil {
			return err
		}
	}
	if err := writeBehavior(w, s.Behavior); err != nil {
		return err
	}
	if _, err := io.WriteString(w, ">"); err != nil {
		return err
	}
	if err := writeSelectOptions(w, s.Options, s.Selected, s.SelectedValues, s.Multiple); err != nil {
		return err
	}
	_, err := io.WriteString(w, "</select>")
	return err
}

func (r *Renderer) renderModal(w io.Writer, m view.Modal) error {
	if _, err := io.WriteString(w, "<dialog"); err != nil {
		return err
	}
	if m.ID != "" {
		if err := writeAttr(w, "id", m.ID); err != nil {
			return err
		}
	}
	if cls := viewhelpers.TailwindMergeClass(defaultModalClass, m.Class); cls != "" {
		if err := writeAttr(w, "class", cls); err != nil {
			return err
		}
	}
	if m.Open {
		// Mark the dialog for showModal() activation.
		// The boolean `open` attribute opens a <dialog> as a NON-modal
		// (no backdrop, no focus trap, no ESC handling) — it is inert for
		// the modal-UX guarantees the IR doc promises. The companion
		// <script> below calls dialog.showModal() so the browser promotes
		// the element to the top layer with native focus-trap, backdrop,
		// and ESC dismiss. The data-open attribute is the selector the
		// script uses; it also serves as a CSS hook. Closes #2664.
		if _, err := io.WriteString(w, ` data-open="true"`); err != nil {
			return err
		}
	}
	// AriaLabel wins over AriaLabelledBy when both are set — mirrors
	// the precedence in Form / Select / FilterBar (WCAG 4.1.2; closes #2669).
	if m.AriaLabel != "" {
		if err := writeAttr(w, "aria-label", m.AriaLabel); err != nil {
			return err
		}
	} else if m.AriaLabelledBy != "" {
		if err := writeAttr(w, "aria-labelledby", m.AriaLabelledBy); err != nil {
			return err
		}
	}
	// aria-modal="true" is belt-and-suspenders for older AT (JAWS 2021- /
	// NVDA 2020-) that predates native <dialog> + showModal() semantics;
	// modern AT relies on the native dialog role, but the attribute costs
	// nothing and prevents background-content bleed on legacy screen
	// readers. Always emitted, not gated on Open, since a closed dialog
	// still carries its ARIA role. Closes #2800.
	if _, err := io.WriteString(w, ` aria-modal="true"`); err != nil {
		return err
	}
	// Attrs escape hatch: Alpine @click.outside, data-controller, etc.
	// Keys collision-checked: aria-label, aria-labelledby, id, and class
	// are already emitted as typed fields above; drop them from Attrs so
	// they don't double-emit. Closes #2745.
	modalAttrs := attrsWithoutKey(attrsWithoutKey(attrsWithoutKey(attrsWithoutKey(
		m.Attrs, "aria-label"), "aria-labelledby"), "id"), "class")
	if err := writeExtraAttrs(w, modalAttrs); err != nil {
		return err
	}
	if _, err := io.WriteString(w, ">"); err != nil {
		return err
	}
	for _, c := range m.Children {
		if err := r.render(w, c); err != nil {
			return err
		}
	}
	if _, err := io.WriteString(w, "</dialog>"); err != nil {
		return err
	}
	if m.Open {
		// Inline script: activate the immediately-preceding <dialog> as a
		// true modal via showModal(). previousElementSibling is the
		// <dialog> we just emitted. defer ensures the DOM is ready when
		// the script runs in a streaming context. The script is inlined
		// (not referenced) so it works without a network round-trip and
		// without an ID on the dialog element.
		if _, err := io.WriteString(w, `<script>document.currentScript.previousElementSibling.showModal()</script>`); err != nil {
			return err
		}
	}
	return nil
}

func (r *Renderer) renderDatalist(w io.Writer, d view.Datalist) error {
	if _, err := io.WriteString(w, "<datalist"); err != nil {
		return err
	}
	if d.ID != "" {
		if err := writeAttr(w, "id", d.ID); err != nil {
			return err
		}
	}
	if _, err := io.WriteString(w, ">"); err != nil {
		return err
	}
	for _, opt := range d.Options {
		if _, err := io.WriteString(w, "<option"); err != nil {
			return err
		}
		if err := writeAttr(w, "value", opt.Value); err != nil {
			return err
		}
		if opt.Label != "" {
			if err := writeAttr(w, "label", opt.Label); err != nil {
				return err
			}
		}
		if _, err := io.WriteString(w, "></option>"); err != nil {
			return err
		}
	}
	_, err := io.WriteString(w, "</datalist>")
	return err
}

func (r *Renderer) renderImage(w io.Writer, img view.Image) error {
	if _, err := io.WriteString(w, "<img"); err != nil {
		return err
	}
	if img.Src != "" {
		// Issue #940: sanitise the src through the same protocol allow-list
		// used for Link.Href (#824). safeHref neutralises javascript:/data:/
		// vbscript: schemes to "#"; all other values (https, http, relative
		// paths, data:image/* are blocked by the shared policy — data: as a
		// whole is blocked to prevent data:text/html or data:text/javascript
		// payloads; the policy mirrors #824's decision for href) pass through
		// unchanged. writeAttr then HTML-escapes the value.
		if err := writeAttr(w, "src", safeHref(img.Src)); err != nil {
			return err
		}
	}
	// Alt is rendered even when empty (caller-explicit empty Alt
	// signals "decorative image"; the IR can't know otherwise so we
	// always emit the attribute for accessibility tooling).
	if err := writeAttr(w, "alt", img.Alt); err != nil {
		return err
	}
	if img.Class != "" {
		if err := writeAttr(w, "class", img.Class); err != nil {
			return err
		}
	}
	if img.Width > 0 {
		if _, err := fmt.Fprintf(w, ` width="%d"`, img.Width); err != nil {
			return err
		}
	}
	if img.Height > 0 {
		if _, err := fmt.Fprintf(w, ` height="%d"`, img.Height); err != nil {
			return err
		}
	}
	if img.Loading != "" {
		if err := writeAttr(w, "loading", img.Loading); err != nil {
			return err
		}
	}
	// Srcset: typed field wins. If Srcset is set, emit `srcset="..."`
	// directly and drop any Attrs["srcset"] entry so the attribute
	// isn't double-emitted. If Srcset is empty, fall through to the
	// Attrs map (back-compat — pre-#451 callers wired srcset via
	// Attrs["srcset"]).
	srcsetAttrs := img.Attrs
	if img.Srcset != "" {
		// safeSrcset sanitises each comma-separated URL candidate through the
		// same safeHref allow-list as Image.Src (#940) so that a
		// javascript:/data:/vbscript: URL injected into any srcset candidate
		// is neutralised to "#" before reaching the browser.
		if err := writeAttr(w, "srcset", safeSrcset(img.Srcset)); err != nil {
			return err
		}
		srcsetAttrs = attrsWithoutKey(img.Attrs, "srcset")
	}
	if err := writeExtraAttrs(w, srcsetAttrs); err != nil {
		return err
	}
	_, err := io.WriteString(w, ">")
	return err
}

func (r *Renderer) renderAvatar(w io.Writer, a view.Avatar) error {
	if a.ImageURL != "" {
		// Image variant: <img class="rounded-full ..." src=... alt=...>
		class := "rounded-full w-10 h-10"
		if a.Class != "" {
			class = class + " " + a.Class
		}
		if _, err := io.WriteString(w, "<img"); err != nil {
			return err
		}
		if err := writeAttr(w, "class", class); err != nil {
			return err
		}
		// #1084: Avatar.ImageURL is a sibling <img src> sink the #940 fix
		// missed. Route it through the same safeHref chokepoint as
		// Image.Src — a user-profile-photo URL is a common stored,
		// attacker-influenceable value.
		if err := writeAttr(w, "src", safeHref(a.ImageURL)); err != nil {
			return err
		}
		if err := writeAttr(w, "alt", a.Initials); err != nil {
			return err
		}
		_, err := io.WriteString(w, ">")
		return err
	}
	// Initials variant: <div role="img" aria-label="..." class="rounded-full ...">{Initials}</div>
	// role="img" + aria-label expose the avatar as a labelled image to
	// AT — without it, screen readers announce the initials as plain
	// text with no semantic context. Closes #1917.
	//
	// Empty-initials guard: Avatar{Initials:"",ImageURL:""} would emit
	// role="img" aria-label="" — an explicitly empty accessible name that
	// WCAG 1.1.1 prohibits on non-decorative role=img elements. When no
	// initials are supplied, use aria-hidden="true" to mark the element
	// as decorative (presentational fallback / anonymous user icon).
	// Closes #2799.
	class := "rounded-full inline-flex items-center justify-center w-10 h-10 bg-gray-300 text-gray-700 font-semibold"
	if a.Class != "" {
		class = class + " " + a.Class
	}
	if _, err := io.WriteString(w, "<div"); err != nil {
		return err
	}
	if err := writeAttr(w, "class", class); err != nil {
		return err
	}
	if a.Initials != "" {
		if _, err := io.WriteString(w, ` role="img"`); err != nil {
			return err
		}
		if err := writeAttr(w, "aria-label", a.Initials); err != nil {
			return err
		}
	} else {
		// No initials — decorative placeholder; hide from AT.
		if _, err := io.WriteString(w, ` aria-hidden="true"`); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(w, ">%s</div>", template.HTMLEscapeString(a.Initials))
	return err
}

// renderAccordion emits a `<div>` wrapper containing one `<details>`
// per item. Each `<details>` carries a `<summary>` with the item's
// Title (HTML-escaped) followed by the item's Body nodes. Items with
// OpenByDefault=true render with the HTML5 `open` attribute so the
// browser shows them expanded at page load.
//
// Accordion.Class lands on the outer `<div>`; Attrs follow in
// alphabetical key order (deterministic byte-stable output).
func (r *Renderer) renderAccordion(w io.Writer, a view.Accordion) error {
	if _, err := io.WriteString(w, "<div"); err != nil {
		return err
	}
	if a.Class != "" {
		if err := writeAttr(w, "class", a.Class); err != nil {
			return err
		}
	}
	if err := writeExtraAttrs(w, a.Attrs); err != nil {
		return err
	}
	if _, err := io.WriteString(w, ">"); err != nil {
		return err
	}
	// groupName is shared across all <details> elements so the browser
	// enforces exclusive-open (only one item open at a time). The
	// HTML5 <details name="..."> exclusive-accordion feature landed in
	// Chrome 120+ / Safari 17.2+ / Firefox 130+. Derive the name from
	// Attrs["id"] when the caller gave the outer <div> an id, otherwise
	// fall back to Attrs["data-group"] (explicit opt-in), otherwise a
	// deterministic per-instance content hash (accordionGroupName).
	// Closes #2702, #5465.
	//
	// #2962: when 2+ items have OpenByDefault=true the shared name= attr
	// causes the browser to close all-but-last at parse time, silently
	// breaking the per-item contract. Suppress name= when the caller has
	// signalled independent multi-open by marking ≥2 items open. In that
	// mode, each <details> is independent (no exclusive-open enforcement),
	// matching the per-item IR doc at ir.go:AccordionItem.OpenByDefault.
	openCount := 0
	for _, item := range a.Items {
		if item.OpenByDefault {
			openCount++
		}
	}
	useExclusive := openCount <= 1
	groupName := accordionGroupName(a)
	for _, item := range a.Items {
		if _, err := io.WriteString(w, "<details"); err != nil {
			return err
		}
		if useExclusive {
			if err := writeAttr(w, "name", groupName); err != nil {
				return err
			}
		}
		if item.OpenByDefault {
			if _, err := io.WriteString(w, " open"); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintf(w, "><summary>%s</summary>", template.HTMLEscapeString(item.Title)); err != nil {
			return err
		}
		for _, c := range item.Body {
			if err := r.render(w, c); err != nil {
				return err
			}
		}
		if _, err := io.WriteString(w, "</details>"); err != nil {
			return err
		}
	}
	_, err := io.WriteString(w, "</div>")
	return err
}

// accordionGroupName derives the shared name= value used on every
// <details> element in an Accordion so the browser treats the group as
// an exclusive-open set (HTML5 named <details> accordion feature,
// Chrome 120+ / Safari 17.2+ / Firefox 130+). The precedence is:
//
//  1. Attrs["id"]         — caller gave the outer wrapper an explicit id.
//  2. Attrs["data-group"] — caller opted in to a custom group name.
//  3. "accordion-<hash>"  — deterministic per-instance name: the first 8 hex
//     digits of sha256(Class, then every item Title, NUL-separated).
//
// The fallback MUST differ between accordions: <details> elements sharing a
// name form ONE exclusive group page-wide, so a constant "accordion" (or a
// shared class token such as "faq") made opening an item in one FAQ close
// the open item in another (#5465). A content hash is byte-stable across
// renders (a counter would not be) and differs for any two accordions whose
// class or item titles differ. Two accordions with identical class AND
// identical titles still collide; give those distinct Attrs["id"] values.
func accordionGroupName(a view.Accordion) string {
	if v := a.Attrs["id"]; v != "" {
		return v
	}
	if v := a.Attrs["data-group"]; v != "" {
		return v
	}
	h := sha256.New()
	h.Write([]byte(a.Class))
	for _, item := range a.Items {
		h.Write([]byte{0})
		h.Write([]byte(item.Title))
	}
	return "accordion-" + hex.EncodeToString(h.Sum(nil)[:4])
}

// writeSelectOptions emits one <option> per entry, marking options as
// selected based on the selectedAll set (when non-empty AND multiple is
// true) or the single selected string (backward compat / single-select).
// Both Value and Label are HTML-escaped for their respective contexts.
// Shared between renderSelect and renderField (FieldSelect arm).
//
// multiple gates the multi-value selectedAll path: when false, even a
// non-empty selectedAll slice is ignored and the single selected string
// is used instead. This mirrors filterbar.writeSelectOptions (L438-447)
// and prevents a non-multiple <select> from emitting multiple <option
// selected> attributes — technically-invalid HTML that browsers resolve
// by keeping only the last selected option. Closes #2883.
func writeSelectOptions(w io.Writer, opts []view.SelectOption, selected string, selectedAll []string, multiple bool) error {
	// Build a lookup set from selectedAll only when the select is
	// configured as multi-select (multiple=true). When multiple=false,
	// fall through to the single-selected string path regardless of
	// selectedAll, matching the filterbar guard (filterbar.go:438-446).
	var multiSet map[string]struct{}
	if multiple && len(selectedAll) > 0 {
		multiSet = make(map[string]struct{}, len(selectedAll))
		for _, v := range selectedAll {
			multiSet[v] = struct{}{}
		}
	}
	for _, o := range opts {
		if _, err := io.WriteString(w, "<option"); err != nil {
			return err
		}
		if err := writeAttr(w, "value", o.Value); err != nil {
			return err
		}
		var isSelected bool
		if multiSet != nil {
			_, isSelected = multiSet[o.Value]
		} else {
			isSelected = o.Value == selected
		}
		if isSelected {
			if _, err := io.WriteString(w, " selected"); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintf(w, ">%s</option>", template.HTMLEscapeString(o.Label)); err != nil {
			return err
		}
	}
	return nil
}

// composeClass merges a typed Class field with any "class" entry in an
// Attrs escape-hatch map. Class wins the leading position; Attrs["class"]
// follows after a single-space separator. Empty inputs short-circuit so
// pre-#449 callers (Class == "" and no Attrs["class"]) get byte-stable
// output (no `class=""`). Used by renderButton to keep the typed field
// composable with the existing escape hatch.
func composeClass(class string, attrs map[string]string) string {
	extra := attrs["class"]
	switch {
	case class == "" && extra == "":
		return ""
	case class == "":
		return extra
	case extra == "":
		return class
	default:
		return class + " " + extra
	}
}

// attrsWithoutClass returns a copy of attrs with the "class" key
// removed, so the writeExtraAttrs pass doesn't double-emit a class
// attribute already absorbed by composeClass. Returns nil for nil /
// empty / class-only maps so writeExtraAttrs's len==0 short-circuit
// keeps emission byte-stable.
func attrsWithoutClass(attrs map[string]string) map[string]string {
	return attrsWithoutKey(attrs, "class")
}

// attrsWithoutKey returns a copy of attrs with the named key removed,
// so the writeExtraAttrs pass doesn't double-emit an attribute already
// absorbed by a typed field (e.g. Image.Srcset absorbing
// Attrs["srcset"]). Returns nil for nil / empty / key-only maps so
// writeExtraAttrs's len==0 short-circuit keeps emission byte-stable.
func attrsWithoutKey(attrs map[string]string, key string) map[string]string {
	if len(attrs) == 0 {
		return nil
	}
	if _, ok := attrs[key]; !ok {
		return attrs
	}
	if len(attrs) == 1 {
		return nil
	}
	out := make(map[string]string, len(attrs)-1)
	for k, v := range attrs {
		if k == key {
			continue
		}
		out[k] = v
	}
	return out
}

// attrsWithoutTyped removes from attrs every key that is already
// emitted as a typed field on the owning node, so that writeExtraAttrs
// never double-emits an attribute. Unlike chaining attrsWithoutKey the
// keys argument only lists keys that are ACTUALLY set on the typed
// node — callers pass only the non-empty typed keys. This prevents
// invalid HTML5 when a caller sets both a typed field (e.g. s.Role)
// and the same Attrs key (e.g. Attrs["role"]). Closes #2963.
func attrsWithoutTyped(attrs map[string]string, keys ...string) map[string]string {
	// Compute the subset of keys that are present in attrs.
	for _, k := range keys {
		attrs = attrsWithoutKey(attrs, k)
	}
	return attrs
}

// writeExtraAttrs emits each map entry as ` key="value"` in
// alphabetical key order. Values are HTML-escaped for the double-quoted
// attribute context. Keys are validated through safeAttrName (issue
// #1082): any key that is not a syntactically valid attribute name —
// e.g. a hostile `onclick="alert(1)" data-x` that would break out of
// name-position into a live event handler — is silently dropped rather
// than emitted. Stable key order keeps fixture output byte-stable across
// runs (Go map iteration is randomized).
//
// Used as the Alpine / data-attribute / aria-attribute escape hatch on
// Button.Attrs, Section.Attrs, FilterBar.Attrs, Link.Attrs, etc. Empty /
// nil map is a no-op.
func writeExtraAttrs(w io.Writer, attrs map[string]string) error {
	if len(attrs) == 0 {
		return nil
	}
	keys := make([]string, 0, len(attrs))
	for k := range attrs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		// #1082: reject attribute-name breakout. writeAttr escapes the
		// value but writes the name verbatim; a key carrying a quote,
		// `=`, or whitespace would inject a live attribute. Drop it.
		if !safeAttrName(k) {
			continue
		}
		// #3095: URL-bearing attribute names (href, src, action) must have
		// their values routed through safeHref to block javascript:/data:/
		// vbscript: scheme injection, consistent with the chokepoint policy
		// applied to Link.Href, Image.Src, Form.Action, Stylesheet.Href, etc.
		//
		// Special case — "srcset": a srcset value is a comma-separated list of
		// image candidate descriptors ("<url> <descriptor>, ..."), NOT a single
		// URL. Routing it through safeHref would either corrupt the descriptor
		// portion or miss the URL-per-candidate structure. The correct sanitiser
		// is safeSrcset, which tokenises the list and runs each candidate's URL
		// through safeHref. This closes the back-compat bypass described in issue
		// #3182: when Image.Srcset is empty the renderer falls through to
		// writeExtraAttrs, leaving Attrs["srcset"] unsanitised; a tab-obfuscated
		// candidate "java\tscript:alert(1) 1x" rendered verbatim.
		val := attrs[k]
		lower := strings.ToLower(k)
		if lower == "srcset" {
			val = safeSrcset(val)
		} else if isURLBearingAttrName(k) {
			val = safeHref(val)
		} else if isHTMXJSValSinkAttrName(k) {
			// #3221: hx-vals / hx-headers with a "js:" prefix are evaluated
			// as JavaScript by htmx — neutralise to a safe empty object.
			val = sanitiseHTMXJSValSinkValue(val)
		} else if isHTMXRequestAttrName(k) {
			// #3226: hx-request with a "js:" prefix is evaluated as JavaScript
			// by htmx (the request-config object). Same "js:" convention as
			// hx-vals — route through the same sanitiser (a plain JSON config
			// value passes through unchanged). hx-vars needs no branch here: it
			// has no safe value and is dropped by safeAttrName (#3226).
			val = sanitiseHTMXJSValSinkValue(val)
		} else if isHTMXTriggerAttrName(k) {
			// #3221: hx-trigger "[jsFilter]" expressions are evaluated as
			// JavaScript by htmx — strip the bracketed filter.
			val = sanitiseHTMXTriggerValue(val)
		}
		if err := writeAttr(w, k, val); err != nil {
			return err
		}
	}
	return nil
}

// writeAttr emits ` name="value"` with value HTML-escaped for
// double-quoted attribute context.
func writeAttr(w io.Writer, name, value string) error {
	if _, err := fmt.Fprintf(w, ` %s="`, name); err != nil {
		return err
	}
	if err := writeAttrValue(w, value); err != nil {
		return err
	}
	_, err := io.WriteString(w, `"`)
	return err
}

func writeAttrValue(w io.Writer, value string) error {
	_, err := io.WriteString(w, template.HTMLEscapeString(value))
	return err
}

// writeBehavior emits transport-attribute markup for the supplied
// Behavior. Nil and PlainHTMLBehavior produce no output; HTMXBehavior
// emits hx-* attributes in a stable order so conformance fixtures
// remain byte-stable across runs. Unknown Behavior implementations
// are a renderer error wrapped in ErrUnsupportedNode (the sealed-
// interface contract makes the default arm unreachable from outside
// the view package, but the safety net guards against in-package
// drift).
func writeBehavior(w io.Writer, b view.Behavior) error {
	switch v := b.(type) {
	case nil:
		return nil
	case view.PlainHTMLBehavior:
		return nil
	case view.HTMXBehavior:
		return writeHTMXAttrs(w, v)
	default:
		return fmt.Errorf("%w: behavior %T", view.ErrUnsupportedNode, v)
	}
}

// writeHTMXAttrs emits hx-* attributes in a stable order so
// conformance fixtures remain byte-stable across runs. The order
// matches HTMXBehavior's struct field order so the mental model is
// "scroll the struct top-to-bottom, that's the emit order".
//
// URL-bearing fields (Get/Post/Put/Delete/PushURL) are routed through
// safeHref, consistent with the chokepoint policy applied to Form.Action,
// Link.Href, Image.Src, etc. (#2836). hx-get/post/put/delete values are
// used as XHR endpoints and hx-push-url feeds history.pushState — neither
// executes javascript: natively, but applying the same allow-list keeps
// the security posture consistent and defends against future browser
// behaviour changes.
func writeHTMXAttrs(w io.Writer, a view.HTMXBehavior) error {
	if a.IsZero() {
		return nil
	}
	// urlField emits an hx-* attribute whose value is a URL; the value
	// is routed through safeHref to neutralise javascript:/data:/vbscript:
	// schemes before HTML-escaping in writeAttr.
	urlField := func(name, value string) error {
		if value == "" {
			return nil
		}
		return writeAttr(w, name, safeHref(value))
	}
	if err := urlField("hx-get", a.Get); err != nil {
		return err
	}
	if err := urlField("hx-post", a.Post); err != nil {
		return err
	}
	if err := urlField("hx-put", a.Put); err != nil {
		return err
	}
	if err := urlField("hx-delete", a.Delete); err != nil {
		return err
	}
	pairs := []struct{ name, value string }{
		{"hx-target", a.Target},
		{"hx-swap", a.Swap},
		// #3251: Trigger is a JS-eval sink on the typed path too — htmx
		// evaluates a "[jsExpr]" bracket filter as JavaScript. The Attrs-map
		// path already strips it (writeExtraAttrs); apply the same sanitiser
		// here so the typed HTMXBehavior.Trigger field cannot bypass it. A
		// plain event spec ("change", "keyup delay:300ms") has no bracket and
		// passes through unchanged, so generated output stays byte-stable.
		{"hx-trigger", sanitiseHTMXTriggerValue(a.Trigger)},
	}
	for _, p := range pairs {
		if p.value == "" {
			continue
		}
		if err := writeAttr(w, p.name, p.value); err != nil {
			return err
		}
	}
	if err := urlField("hx-push-url", a.PushURL); err != nil {
		return err
	}
	pairs2 := []struct{ name, value string }{
		{"hx-confirm", a.Confirm},
		// #3251: Vals is a JS-eval sink on the typed path too — htmx evaluates
		// a "js:" / "javascript:"-prefixed value as JavaScript. The Attrs-map
		// path already neutralises it; apply the same sanitiser here so the
		// typed HTMXBehavior.Vals field cannot bypass it. A plain JSON value
		// passes through unchanged, keeping generated output byte-stable.
		{"hx-vals", sanitiseHTMXJSValSinkValue(a.Vals)},
		{"hx-indicator", a.Indicator},
		{"hx-encoding", a.Encoding},
		{"hx-sync", a.Sync},
		{"hx-disinherit", a.Disinherit},
	}
	for _, p := range pairs2 {
		if p.value == "" {
			continue
		}
		if err := writeAttr(w, p.name, p.value); err != nil {
			return err
		}
	}
	// Boost is a boolean — emit the canonical `hx-boost="true"` when
	// set, omit entirely otherwise.
	if a.Boost {
		if err := writeAttr(w, "hx-boost", "true"); err != nil {
			return err
		}
	}
	// On emits hx-on:<event>="<value>" for each framework-authored event
	// handler (issue #3197). Keys are sorted for byte-stable output.
	// Values are HTML-escaped by writeAttr; the result is still
	// evaluated as JavaScript by htmx so callers must only assign
	// trusted author-controlled strings (see HTMXBehavior.On godoc).
	if len(a.On) > 0 {
		keys := make([]string, 0, len(a.On))
		for k := range a.On {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if err := writeAttr(w, "hx-on:"+k, a.On[k]); err != nil {
				return err
			}
		}
	}
	return nil
}

func allowedSectionTag(t view.SectionTag) bool {
	switch t {
	case view.SectionDiv, view.SectionSection, view.SectionArticle,
		view.SectionAside, view.SectionNav, view.SectionMain,
		view.SectionHeader, view.SectionFooter,
		view.SectionUl, view.SectionOl, view.SectionLi, view.SectionTable,
		view.SectionTr, view.SectionTd, view.SectionTh,
		view.SectionTbody, view.SectionThead, view.SectionTfoot,
		view.SectionSpan, view.SectionButton,
		view.SectionFigure, view.SectionFigcaption,
		view.SectionDl, view.SectionDt, view.SectionDd:
		return true
	}
	return false
}

func isTruthy(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "0", "false", "no", "off":
		return false
	}
	return true
}

func (r *Renderer) renderIcon(w io.Writer, i view.Icon) error {
	size := i.Size
	if size <= 0 {
		size = 20
	}
	class := viewhelpers.TailwindMergeClass(defaultIconClass, i.Class)
	path, known := iconPaths[i.Name]
	if !known {
		slog.Default().Warn("htmltmpl: unknown icon name — rendering empty SVG fallback",
			"name", string(i.Name),
		)
	}
	if _, err := io.WriteString(w, "<svg"); err != nil {
		return err
	}
	if err := writeAttr(w, "class", class); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, ` width="%d" height="%d"`, size, size); err != nil {
		return err
	}
	if _, err := io.WriteString(w, ` viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"`); err != nil {
		return err
	}
	// Icon SVGs are decorative glyphs — the surrounding button/link
	// carries the accessible name. aria-hidden="true" hides the raw
	// SVG markup from screen readers so AT does not announce "svg"
	// or redundant path descriptions. Closes #1916.
	if _, err := io.WriteString(w, ` aria-hidden="true"`); err != nil {
		return err
	}
	if _, err := io.WriteString(w, ">"); err != nil {
		return err
	}
	if known && path != "" {
		if _, err := io.WriteString(w, path); err != nil {
			return err
		}
	}
	_, err := io.WriteString(w, "</svg>")
	return err
}

// renderPageMeta emits the typed metadata block inside <head>. The
// order is fixed (viewport → description → canonical → og:title →
// og:url → og:image → og:type → twitter:card → twitter:title →
// twitter:description → twitter:image → robots → JSON-LD) for
// byte-stable output. Marshal errors on JSONLD are silently skipped —
// the renderer never fails a page render because of a bad ld+json
// shape; the rest of the head still emits.
//
// NoIndex and NoFollow are consolidated into a single robots meta tag:
// both true → "noindex,nofollow"; only NoIndex → "noindex"; only
// NoFollow → "nofollow"; neither → no robots tag emitted.
//
// Canonical and og:url are held to the same absolute-URL-or-suppress
// contract as [github.com/inxpired/hexago-runtime/seo.CanonicalLink]
// and [github.com/inxpired/hexago-runtime/seo.OGMetaWithURL] (#3436,
// #3338): a non-absolute value (relative path, protocol-relative URL, or
// anything a browser would resolve against the fetched page) suppresses
// the tag entirely, and a dangerous scheme (javascript:/data:/vbscript:)
// also suppresses the tag rather than emitting the misleading "#"
// placeholder href/content. This chokepoint previously diverged from
// seo's hardened helpers (issue #3934).
//
// pageTitle is the fallback for og:title when Meta.Title is empty.
//
// skipViewport suppresses the viewport meta when the caller has already
// hand-declared one in Page.Head — without this guard a page with both
// Meta!=nil and a Head viewport would emit two <meta name="viewport">
// (invalid HTML; Closes #2743).
func (r *Renderer) renderPageMeta(w io.Writer, m view.PageMeta, pageTitle string, skipViewport bool) error {
	if !skipViewport {
		// viewport — emitted when PageMeta is set and Page.Head does NOT
		// already contain one; default is the mobile-first standard value;
		// overridable via Viewport field.
		viewport := m.Viewport
		if viewport == "" {
			viewport = "width=device-width, initial-scale=1"
		}
		if _, err := io.WriteString(w, `<meta name="viewport"`); err != nil {
			return err
		}
		if err := writeAttr(w, "content", viewport); err != nil {
			return err
		}
		if _, err := io.WriteString(w, ">"); err != nil {
			return err
		}
	}
	if m.Description != "" {
		if _, err := io.WriteString(w, `<meta name="description"`); err != nil {
			return err
		}
		if err := writeAttr(w, "content", m.Description); err != nil {
			return err
		}
		if _, err := io.WriteString(w, ">"); err != nil {
			return err
		}
		// og:description — Facebook, LinkedIn, Discord and WhatsApp
		// crawlers read property=og:description for social preview text.
		// Emit it alongside name=description so both paths are covered.
		// Mirrors the seo.OGMeta behaviour. Closes #2656.
		if _, err := io.WriteString(w, `<meta property="og:description"`); err != nil {
			return err
		}
		if err := writeAttr(w, "content", m.Description); err != nil {
			return err
		}
		if _, err := io.WriteString(w, ">"); err != nil {
			return err
		}
	}
	// Canonical must be absolute (scheme + host) — mirrors
	// seo.CanonicalLink's enforced contract (#3436): a relative canonical
	// ("/blog/post") is invalid per Google's canonical-URL spec and each
	// crawler re-anchors it to whatever URL it happened to fetch, the
	// exact ambiguity a canonical exists to remove. A non-absolute value
	// suppresses the tag entirely rather than emitting invalid markup
	// (issue #3934).
	if m.Canonical != "" && isAbsoluteURL(m.Canonical) {
		// Route through safeHref: a javascript: canonical href would
		// execute in browsers that follow <link rel="canonical"> as a
		// navigation target. Same allow-list as href (#824) / src (#940).
		// When the scheme is dangerous, safeHref returns the "#"
		// placeholder — suppress the whole tag rather than emit it, same
		// as seo.CanonicalLink: a "#" canonical misleads crawlers more
		// than no canonical at all (#3934).
		if safe := safeHref(m.Canonical); safe != urlsafe.Placeholder {
			if _, err := io.WriteString(w, `<link rel="canonical"`); err != nil {
				return err
			}
			if err := writeAttr(w, "href", safe); err != nil {
				return err
			}
			if _, err := io.WriteString(w, ">"); err != nil {
				return err
			}
		}
	}
	// og:title always emits when Meta != nil so opt-in metadata
	// reliably advertises a title. Meta.Title wins; falls back to
	// Page.Title.
	ogTitle := m.Title
	if ogTitle == "" {
		ogTitle = pageTitle
	}
	if _, err := io.WriteString(w, `<meta property="og:title"`); err != nil {
		return err
	}
	if err := writeAttr(w, "content", ogTitle); err != nil {
		return err
	}
	if _, err := io.WriteString(w, ">"); err != nil {
		return err
	}
	// og:url must be absolute (scheme + host) — mirrors
	// seo.OGMetaWithURL's enforced contract (#3338): a relative og:url is
	// resolved by each social scraper against whatever URL it happened to
	// fetch. A non-absolute value suppresses the tag entirely rather than
	// emitting invalid markup (issue #3934).
	if m.OGURL != "" && isAbsoluteURL(m.OGURL) {
		// Route through safeHref: same allow-list as Canonical (#2289). A
		// javascript:/data: og:url does not execute in browsers today, but
		// scrapers/bots reading og:url as a navigation target are an
		// open-redirect/phishing surface. Consistent with the renderer's
		// stated chokepoint policy (Canonical, Link.Href, Image.Src, etc.).
		// When the scheme is dangerous, safeHref returns the "#"
		// placeholder — suppress the whole tag rather than emit it, same
		// as seo.OGMetaWithURL: a "#" og:url misleads scrapers more than
		// no og:url at all (#3934).
		if safe := safeHref(m.OGURL); safe != urlsafe.Placeholder {
			if _, err := io.WriteString(w, `<meta property="og:url"`); err != nil {
				return err
			}
			if err := writeAttr(w, "content", safe); err != nil {
				return err
			}
			if _, err := io.WriteString(w, ">"); err != nil {
				return err
			}
		}
	}
	if m.OGImage != "" {
		if _, err := io.WriteString(w, `<meta property="og:image"`); err != nil {
			return err
		}
		// Route through safeHref (#2289): same reasoning as OGURL above.
		// javascript:/data: image URLs are inert in browsers but violate
		// the renderer's own sanitization policy and feed phishing for
		// scrapers treating og:image as a fetch/display target.
		if err := writeAttr(w, "content", safeHref(m.OGImage)); err != nil {
			return err
		}
		if _, err := io.WriteString(w, ">"); err != nil {
			return err
		}
	}
	if m.OGType != "" {
		if _, err := io.WriteString(w, `<meta property="og:type"`); err != nil {
			return err
		}
		if err := writeAttr(w, "content", m.OGType); err != nil {
			return err
		}
		if _, err := io.WriteString(w, ">"); err != nil {
			return err
		}
	}
	// twitter:card always emits when Meta != nil; "summary_large_image"
	// when an image is present, "summary" otherwise — mirrors the
	// convention in seo.OGMeta.
	twitterCard := "summary"
	if m.OGImage != "" {
		twitterCard = "summary_large_image"
	}
	if _, err := io.WriteString(w, `<meta name="twitter:card"`); err != nil {
		return err
	}
	if err := writeAttr(w, "content", twitterCard); err != nil {
		return err
	}
	if _, err := io.WriteString(w, ">"); err != nil {
		return err
	}
	// twitter:title always emits, mirroring the resolved og:title value.
	if _, err := io.WriteString(w, `<meta name="twitter:title"`); err != nil {
		return err
	}
	if err := writeAttr(w, "content", ogTitle); err != nil {
		return err
	}
	if _, err := io.WriteString(w, ">"); err != nil {
		return err
	}
	if m.Description != "" {
		if _, err := io.WriteString(w, `<meta name="twitter:description"`); err != nil {
			return err
		}
		if err := writeAttr(w, "content", m.Description); err != nil {
			return err
		}
		if _, err := io.WriteString(w, ">"); err != nil {
			return err
		}
	}
	if m.OGImage != "" {
		if _, err := io.WriteString(w, `<meta name="twitter:image"`); err != nil {
			return err
		}
		// Route through safeHref (#2289): twitter:image mirrors og:image and
		// must receive the same scheme-validation treatment.
		if err := writeAttr(w, "content", safeHref(m.OGImage)); err != nil {
			return err
		}
		if _, err := io.WriteString(w, ">"); err != nil {
			return err
		}
	}
	// Robots meta — consolidate NoIndex and NoFollow into a single tag.
	// When both are false no robots tag is emitted (back-compat).
	if m.NoIndex || m.NoFollow {
		var robotsContent string
		switch {
		case m.NoIndex && m.NoFollow:
			robotsContent = "noindex,nofollow"
		case m.NoIndex:
			robotsContent = "noindex"
		default:
			robotsContent = "nofollow"
		}
		if _, err := fmt.Fprintf(w, `<meta name="robots" content="%s">`, robotsContent); err != nil {
			return err
		}
	}
	if m.JSONLD != nil {
		if data, err := json.Marshal(m.JSONLD); err == nil {
			if _, werr := io.WriteString(w, `<script type="application/ld+json">`); werr != nil {
				return werr
			}
			if _, werr := w.Write(data); werr != nil {
				return werr
			}
			if _, werr := io.WriteString(w, `</script>`); werr != nil {
				return werr
			}
		}
		// Marshal error: silently skip — the rest of the head still emits.
	}
	return nil
}

// iconPaths is the bounded Lucide path-data table. Each entry is the
// inner `<path>` markup for the named icon. Values are copied verbatim
// from https://lucide.dev — keep the path strings unchanged when
// updating so the rendered icon matches the upstream design. The Lucide
// (ISC) and Feather (MIT) notices are in the module's NOTICE file; update
// the Feather-derived list there when adding an icon.
//
// Standard Lucide SVG attributes (viewBox="0 0 24 24" fill="none"
// stroke="currentColor" stroke-width="1.5" stroke-linecap="round"
// stroke-linejoin="round") are emitted by renderIcon — the paths here
// carry only the inner shape.
var iconPaths = map[view.IconName]string{
	view.IconHome:         `<path d="M3 9l9-7 9 7v11a2 2 0 0 1-2 2h-4a2 2 0 0 1-2-2v-5a2 2 0 0 0-2-2h0a2 2 0 0 0-2 2v5a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/>`,
	view.IconUser:         `<path d="M20 21v-2a4 4 0 0 0-4-4H8a4 4 0 0 0-4 4v2"/><circle cx="12" cy="7" r="4"/>`,
	view.IconSettings:     `<path d="M12.22 2h-.44a2 2 0 0 0-2 2v.18a2 2 0 0 1-1 1.73l-.43.25a2 2 0 0 1-2 0l-.15-.08a2 2 0 0 0-2.73.73l-.22.38a2 2 0 0 0 .73 2.73l.15.1a2 2 0 0 1 1 1.72v.51a2 2 0 0 1-1 1.74l-.15.09a2 2 0 0 0-.73 2.73l.22.38a2 2 0 0 0 2.73.73l.15-.08a2 2 0 0 1 2 0l.43.25a2 2 0 0 1 1 1.73V20a2 2 0 0 0 2 2h.44a2 2 0 0 0 2-2v-.18a2 2 0 0 1 1-1.73l.43-.25a2 2 0 0 1 2 0l.15.08a2 2 0 0 0 2.73-.73l.22-.39a2 2 0 0 0-.73-2.73l-.15-.08a2 2 0 0 1-1-1.74v-.5a2 2 0 0 1 1-1.74l.15-.09a2 2 0 0 0 .73-2.73l-.22-.38a2 2 0 0 0-2.73-.73l-.15.08a2 2 0 0 1-2 0l-.43-.25a2 2 0 0 1-1-1.73V4a2 2 0 0 0-2-2z"/><circle cx="12" cy="12" r="3"/>`,
	view.IconSearch:       `<circle cx="11" cy="11" r="8"/><path d="m21 21-4.3-4.3"/>`,
	view.IconPlus:         `<path d="M5 12h14"/><path d="M12 5v14"/>`,
	view.IconEdit:         `<path d="M11 4H4a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h14a2 2 0 0 0 2-2v-7"/><path d="M18.5 2.5a2.121 2.121 0 0 1 3 3L12 15l-4 1 1-4 9.5-9.5z"/>`,
	view.IconTrash:        `<path d="M3 6h18"/><path d="M19 6v14a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2V6"/><path d="M8 6V4a2 2 0 0 1 2-2h4a2 2 0 0 1 2 2v2"/><line x1="10" x2="10" y1="11" y2="17"/><line x1="14" x2="14" y1="11" y2="17"/>`,
	view.IconCheck:        `<path d="M20 6 9 17l-5-5"/>`,
	view.IconX:            `<path d="M18 6 6 18"/><path d="m6 6 12 12"/>`,
	view.IconChevronDown:  `<path d="m6 9 6 6 6-6"/>`,
	view.IconChevronUp:    `<path d="m18 15-6-6-6 6"/>`,
	view.IconChevronLeft:  `<path d="m15 18-6-6 6-6"/>`,
	view.IconChevronRight: `<path d="m9 18 6-6-6-6"/>`,
	view.IconMenu:         `<line x1="4" x2="20" y1="12" y2="12"/><line x1="4" x2="20" y1="6" y2="6"/><line x1="4" x2="20" y1="18" y2="18"/>`,
	view.IconFilter:       `<polygon points="22 3 2 3 10 12.46 10 19 14 21 14 12.46 22 3"/>`,
	view.IconCalendar:     `<rect width="18" height="18" x="3" y="4" rx="2" ry="2"/><line x1="16" x2="16" y1="2" y2="6"/><line x1="8" x2="8" y1="2" y2="6"/><line x1="3" x2="21" y1="10" y2="10"/>`,
	view.IconClock:        `<circle cx="12" cy="12" r="10"/><polyline points="12 6 12 12 16 14"/>`,
	view.IconAlertCircle:  `<circle cx="12" cy="12" r="10"/><line x1="12" x2="12" y1="8" y2="12"/><line x1="12" x2="12.01" y1="16" y2="16"/>`,
	view.IconInfo:         `<circle cx="12" cy="12" r="10"/><path d="M12 16v-4"/><path d="M12 8h.01"/>`,
	view.IconExternalLink: `<path d="M18 13v6a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h6"/><polyline points="15 3 21 3 21 9"/><line x1="10" x2="21" y1="14" y2="3"/>`,
	view.IconArrowUp:      `<path d="m5 12 7-7 7 7"/><path d="M12 19V5"/>`,
	view.IconArrowDown:    `<path d="M12 5v14"/><path d="m19 12-7 7-7-7"/>`,
	view.IconDownload:     `<path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"/><polyline points="7 10 12 15 17 10"/><line x1="12" x2="12" y1="15" y2="3"/>`,
	view.IconUpload:       `<path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"/><polyline points="17 8 12 3 7 8"/><line x1="12" x2="12" y1="3" y2="15"/>`,
	view.IconLogOut:       `<path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4"/><polyline points="16 17 21 12 16 7"/><line x1="21" x2="9" y1="12" y2="12"/>`,
	view.IconBell:         `<path d="M6 8a6 6 0 0 1 12 0c0 7 3 9 3 9H3s3-2 3-9"/><path d="M10.3 21a1.94 1.94 0 0 0 3.4 0"/>`,
}
