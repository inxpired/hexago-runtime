// Package autotable provides the Tier-2 builder that renders any slice of
// value-object structs as a report table — reflection-derived columns, without
// the generator needing to know the element shape at codegen time.
//
// # Why it exists
//
// An aggregate report's row payload is a slice of a bare value-object struct
// (e.g. `rows []SalesByRegionRow`) declared in the ClassB, user-owned
// value_objects.go. When the spec declares an `element:` block the generator
// derives an explicit, per-column sub-table (see the #3494 path in
// aggregate/adapter_htmx_views.go.tmpl). When it does NOT, the generator has no
// visibility into the element's fields — so before this package the report view
// discarded the slice with a `_ = resp.Rows` stub and the rows silently
// vanished: a report showed nothing, or only its scalar grand-totals. [Render] closes that gap: the generated report view
// calls it on the slice and it reflects the columns at RUNTIME, so a report
// shows its rows BY DEFAULT with no `element:` block and no hand-editing.
//
// # Usage
//
//	import "github.com/inxpired/hexago-runtime/view/autotable"
//
//	node := autotable.Render(resp.Rows, autotable.Opts{
//	    Class:            "sales-by-region-rows",
//	    EmptyTitle:       "No rows",
//	    EmptyDescription: "This report returned no rows.",
//	})
//
// The returned node is a [view.Section] tree (a `.table-wrapper overflow-x-auto`
// wrapper around a `<table>` with `<thead>`/`<tbody>`) byte-shaped exactly like
// the #3494 element sub-table so both paths carry the same chrome styling. An
// empty or nil slice collapses to an [emptystate.EmptyState] card instead of an
// empty grid.
//
// # Columns
//
// Columns are the exported fields of the slice's element struct, in declaration
// order. A field's header is the humanized form of its `json:"..."` tag name
// (falling back to the humanized Go field name when no json tag is present); a
// field tagged `json:"-"` is skipped. An embedded struct (or pointer to struct)
// without a json name tag is flattened — its exported fields become columns in
// place, as encoding/json promotes them. A non-nil argument that is not a
// slice/array of structs (a []map, []any, []int, a scalar) renders an
// [DefaultUnsupportedTitle] card rather than the "no rows" empty state.
//
// # Cell formatting
//
// By default each cell is rendered through [viewrender.RenderText] — the same
// catch-all that entity list tables fall back to — so strings, integers,
// floats, bools, and time values all format sensibly. A field may opt into a
// typed renderer with a `view:"..."` struct tag on the value object, so a report
// can show money / badges / formatted dates WITHOUT an `element:` block:
//
//	type SummaryRow struct {
//	    Account string    `json:"account"`
//	    Debit   int64     `json:"debit"  view:"money,IDR"`
//	    Credit  int64     `json:"credit" view:"money,IDR"`
//	    Status  string    `json:"status" view:"badge"`
//	    AsOf    time.Time `json:"as_of"  view:"date"`
//	}
//
// Recognised `view:` renderers: `money[,CUR]` (RenderMoney; an invalid/omitted
// currency degrades to a bare integer), `badge` (RenderBadge), `date` /
// `date-long` / `datetime` (the RenderDate* family), and `bool` (RenderBoolYesNo).
// A `date*` tag on a non-time field (e.g. a string date) shows the value as text.
// An untagged bool renders Yes/No (false is a value, not missing data). An
// unrecognised tag falls back to the RenderText default.
package autotable

import (
	"math"
	"reflect"
	"strings"
	"time"
	"unicode"

	"github.com/inxpired/hexago-runtime/money"
	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/emptystate"
	"github.com/inxpired/hexago-runtime/viewrender"
)

// Opts configures the table [Render] builds.
//
// The zero value is valid: it renders an un-classed table and, on an empty
// slice, an [emptystate.EmptyState] with the package-default "No rows" copy.
type Opts struct {
	// Class is the CSS class placed on the <table> element (the wrapping
	// `.table-wrapper overflow-x-auto` div is always present for chrome
	// styling). Empty Class emits no class attribute on the table.
	Class string

	// EmptyTitle is the [emptystate.EmptyState] title used when the slice is
	// nil, empty, or not a renderable slice-of-struct. Empty falls back to
	// [DefaultEmptyTitle].
	EmptyTitle string

	// EmptyDescription is the [emptystate.EmptyState] description used for the
	// empty case. Empty falls back to [DefaultEmptyDescription].
	EmptyDescription string

	// AriaLabel, when non-empty, is emitted as aria-label="…" on the <table>
	// so the data table has an accessible name for assistive technology
	// (WCAG 1.3.1 / 4.1.2) even without a visible caption. Empty emits no
	// attribute.
	AriaLabel string
}

// Default empty-state copy used by [Render] when [Opts.EmptyTitle] /
// [Opts.EmptyDescription] are not set. Exported so tests can pin the contract.
const (
	// DefaultEmptyTitle is the empty-state title rendered when a report's
	// row slice is nil or empty and [Opts.EmptyTitle] is unset.
	DefaultEmptyTitle = "No rows"
	// DefaultEmptyDescription is the empty-state description rendered when a
	// report's row slice is nil or empty and [Opts.EmptyDescription] is unset.
	DefaultEmptyDescription = "This report returned no rows."
	// DefaultUnsupportedTitle is the empty-state title rendered when the
	// argument is non-empty but not a renderable slice/array of structs (a
	// []map, []any, []int, a scalar, or a struct with no exported columns).
	// It is deliberately distinct from [DefaultEmptyTitle] so a populated
	// report is never mislabelled as having returned no rows (#5461).
	DefaultUnsupportedTitle = "Unsupported row type"
	// DefaultUnsupportedDescription is the empty-state description paired
	// with [DefaultUnsupportedTitle].
	DefaultUnsupportedDescription = "This report's rows have a shape the table cannot display; use a slice of structs."
)

// tableWrapperClass matches the #3494 element sub-table wrapper so both the
// explicit-element and reflection-derived report tables carry identical chrome
// styling.
const tableWrapperClass = "table-wrapper overflow-x-auto"

// Render builds a report table [view.Node] from rows — any slice (or pointer
// to a slice) of a struct (or pointer to a struct). Columns are the element
// struct's exported fields; cells are formatted per the package doc's
// json/view tag rules. A nil, empty, non-slice, or non-struct-element argument
// (and an element struct with no renderable exported fields) collapses to an
// [emptystate.EmptyState] card so a report never renders a bare empty grid.
func Render(rows any, opts Opts) view.Node {
	emptyTitle := opts.EmptyTitle
	if emptyTitle == "" {
		emptyTitle = DefaultEmptyTitle
	}
	emptyDesc := opts.EmptyDescription
	if emptyDesc == "" {
		emptyDesc = DefaultEmptyDescription
	}
	cardNode := func(title, desc string) view.Node {
		return emptystate.EmptyState(emptystate.EmptyStateOpts{
			Icon:        view.Icon{Name: view.IconInfo, Size: 32, Class: "text-zinc-400"},
			Title:       title,
			Description: desc,
		})
	}
	emptyNode := func() view.Node { return cardNode(emptyTitle, emptyDesc) }
	unsupportedNode := func() view.Node {
		return cardNode(DefaultUnsupportedTitle, DefaultUnsupportedDescription)
	}

	sv := reflect.ValueOf(rows)
	for sv.Kind() == reflect.Pointer {
		if sv.IsNil() {
			return emptyNode()
		}
		sv = sv.Elem()
	}
	if !sv.IsValid() {
		return emptyNode()
	}
	// A slice or fixed-size array of rows is renderable; anything else that
	// is non-nil is an unsupported shape, NOT an empty report (#5461).
	if sv.Kind() != reflect.Slice && sv.Kind() != reflect.Array {
		return unsupportedNode()
	}
	if sv.Len() == 0 {
		return emptyNode()
	}

	elemType := sv.Type().Elem()
	for elemType.Kind() == reflect.Pointer {
		elemType = elemType.Elem()
	}
	if elemType.Kind() != reflect.Struct {
		return unsupportedNode()
	}
	cols := columnsOf(elemType, nil, 0)
	if len(cols) == 0 {
		return unsupportedNode()
	}

	// <thead><tr><th>…</th></tr></thead>
	headCells := make([]view.Node, 0, len(cols))
	for _, c := range cols {
		headCells = append(headCells, view.Section{
			Tag:      view.SectionTh,
			Children: []view.Node{view.Text{Value: c.header}},
		})
	}
	thead := view.Section{Tag: view.SectionThead, Children: []view.Node{
		view.Section{Tag: view.SectionTr, Children: headCells},
	}}

	// <tbody> one <tr> per row, one <td> per column.
	body := make([]view.Node, 0, sv.Len())
	for i := 0; i < sv.Len(); i++ {
		rv := sv.Index(i)
		for rv.Kind() == reflect.Pointer {
			if rv.IsNil() {
				rv = reflect.Value{}
				break
			}
			rv = rv.Elem()
		}
		cells := make([]view.Node, 0, len(cols))
		for _, c := range cols {
			var text string
			if fv, ok := fieldByPath(rv, c.index); rv.IsValid() && ok {
				text = renderCell(fv, c)
			} else {
				text = viewrender.EmptyDisplay
			}
			cells = append(cells, view.Section{
				Tag:      view.SectionTd,
				Children: []view.Node{view.Text{Value: text}},
			})
		}
		body = append(body, view.Section{Tag: view.SectionTr, Children: cells})
	}

	table := view.Section{
		Tag:      view.SectionTable,
		Class:    opts.Class,
		Children: []view.Node{thead, view.Section{Tag: view.SectionTbody, Children: body}},
	}
	// Give the data table an accessible name (WCAG 1.3.1 / 4.1.2) when the
	// caller supplies one — emitted via the Section arbitrary-attribute escape
	// hatch since a bare <table> Section has no visible caption.
	if opts.AriaLabel != "" {
		table.Attrs = map[string]string{"aria-label": opts.AriaLabel}
	}
	return view.Section{
		Tag:      view.SectionDiv,
		Class:    tableWrapperClass,
		Children: []view.Node{table},
	}
}

// column is one derived report column: its display header, the element
// struct field index it reads, and the resolved renderer selection.
type column struct {
	header   string
	index    []int // field index path; >1 element when promoted from an embedded struct
	renderer string
	currency money.Currency
}

// maxEmbedDepth bounds embedded-struct recursion so a self-referential
// embedded pointer type cannot loop forever.
const maxEmbedDepth = 8

// columnsOf derives the report columns from an element struct type: one column
// per exported field that is not tagged `json:"-"`. An embedded struct (or
// pointer to struct) WITHOUT a json name tag is flattened in declaration order,
// matching encoding/json's promotion (#5461); an embedded non-struct or a
// json-named embedded field is treated like any other field / skipped.
func columnsOf(t reflect.Type, prefix []int, depth int) []column {
	cols := make([]column, 0, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		path := append(append([]int(nil), prefix...), i)
		if f.Anonymous {
			jn, skip := jsonTagName(f)
			et := f.Type
			for et.Kind() == reflect.Pointer {
				et = et.Elem()
			}
			if !skip && jn == "" && et.Kind() == reflect.Struct && depth < maxEmbedDepth {
				cols = append(cols, columnsOf(et, path, depth+1)...)
			}
			continue
		}
		if f.PkgPath != "" { // unexported
			continue
		}
		jsonName, skip := jsonTagName(f)
		if skip {
			continue
		}
		header := jsonName
		if header == "" {
			header = f.Name
		}
		renderer, cur := viewTag(f)
		cols = append(cols, column{
			header:   humanizeHeader(header),
			index:    path,
			renderer: renderer,
			currency: cur,
		})
	}
	return cols
}

// fieldByPath walks an index path from a struct value, dereferencing embedded
// pointers. ok is false when an embedded pointer on the path is nil (the cell
// then shows the empty display).
func fieldByPath(rv reflect.Value, path []int) (reflect.Value, bool) {
	if !rv.IsValid() {
		return reflect.Value{}, false
	}
	for _, i := range path {
		for rv.Kind() == reflect.Pointer {
			if rv.IsNil() {
				return reflect.Value{}, false
			}
			rv = rv.Elem()
		}
		rv = rv.Field(i)
	}
	return rv, true
}

// jsonTagName returns the field's json tag name (the part before any comma)
// and whether the field is explicitly excluded via `json:"-"`.
func jsonTagName(f reflect.StructField) (name string, skip bool) {
	tag := f.Tag.Get("json")
	if tag == "" {
		return "", false
	}
	name, _, _ = strings.Cut(tag, ",")
	if name == "-" {
		return "", true
	}
	return name, false
}

// viewTag parses the optional `view:"renderer[,arg]"` struct tag into a
// renderer name and, for money, a currency. An empty/absent tag yields the
// empty renderer (the RenderText default).
func viewTag(f reflect.StructField) (renderer string, cur money.Currency) {
	tag := strings.TrimSpace(f.Tag.Get("view"))
	if tag == "" {
		return "", ""
	}
	parts := strings.SplitN(tag, ",", 2)
	renderer = strings.TrimSpace(parts[0])
	if renderer == "money" && len(parts) == 2 {
		cur = money.Currency(strings.ToUpper(strings.TrimSpace(parts[1])))
	}
	return renderer, cur
}

// renderCell formats one cell from the row field value per the column's
// resolved renderer, falling back to [viewrender.RenderText] for the default
// (no `view:` tag) and for any coercion that does not fit the tagged renderer.
func renderCell(fv reflect.Value, c column) string {
	// Dereference pointer/interface cells: a nil one is MISSING data (the
	// empty display), a non-nil one renders its pointee through the same
	// renderer a plain value would, so *int64 money no longer shows "0" (#5462).
	for fv.Kind() == reflect.Pointer || fv.Kind() == reflect.Interface {
		if fv.IsNil() {
			return viewrender.EmptyDisplay
		}
		fv = fv.Elem()
	}
	switch c.renderer {
	case "money":
		if c.currency.IsValid() {
			return viewrender.RenderMoney(toInt64(fv), c.currency)
		}
		return viewrender.RenderInt64(toInt64(fv))
	case "badge":
		return viewrender.RenderBadge(toStringVal(fv))
	case "date", "date-short", "date-long", "datetime":
		t := toTimePtr(fv)
		if t == nil {
			// A date-tagged field that is not a time (a string date, an int
			// epoch) shows its own text rather than an em dash (#5463).
			break
		}
		switch c.renderer {
		case "date-long":
			return viewrender.RenderDateLong(t)
		case "datetime":
			return viewrender.RenderDateTime(t)
		}
		return viewrender.RenderDateShort(t)
	case "bool", "bool-yesno":
		if fv.Kind() == reflect.Bool {
			return viewrender.RenderBoolYesNo(fv.Bool())
		}
	case "":
		// Untagged bool: false is a value, not missing data, so default to
		// Yes/No instead of RenderText's em dash for false (#5463).
		if fv.Kind() == reflect.Bool {
			return viewrender.RenderBoolYesNo(fv.Bool())
		}
	}
	return viewrender.RenderText(fv.Interface())
}

// toInt64 coerces an integer-kinded reflect value to int64; non-integer kinds
// yield 0 (the money renderer then shows the currency's zero).
func toInt64(v reflect.Value) int64 {
	switch v.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int()
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		if u := v.Uint(); u <= math.MaxInt64 {
			return int64(u)
		}
		return math.MaxInt64
	default:
		return 0
	}
}

// toStringVal returns the string form of a string-kinded value; non-string
// kinds degrade to RenderText's rendering so a mistagged column still shows
// something meaningful rather than panicking.
func toStringVal(v reflect.Value) string {
	if v.Kind() == reflect.String {
		return v.String()
	}
	return viewrender.RenderText(v.Interface())
}

// toTimePtr returns a *time.Time from a time.Time or *time.Time value, or nil
// for any other kind (so the date renderer shows its empty display).
func toTimePtr(v reflect.Value) *time.Time {
	switch tv := v.Interface().(type) {
	case time.Time:
		return &tv
	case *time.Time:
		return tv
	default:
		return nil
	}
}

// humanizeHeader converts a snake_case json tag or a PascalCase Go field name
// into a title-cased column header: split on separators and lower→Upper case
// transitions, capitalize each word, join with a single space. Self-contained
// (the internal naming.Humanize is not importable from a runtime package).
func humanizeHeader(s string) string {
	var words []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			words = append(words, string(cur))
			cur = nil
		}
	}
	prev := rune(-1)
	for _, r := range s {
		switch {
		case r == '_' || r == '-' || r == ' ':
			flush()
		case unicode.IsUpper(r) && (unicode.IsLower(prev) || unicode.IsDigit(prev)):
			flush()
			cur = append(cur, r)
		default:
			cur = append(cur, r)
		}
		prev = r
	}
	flush()
	for i, w := range words {
		words[i] = capFirst(w)
	}
	return strings.Join(words, " ")
}

// capFirst upper-cases the first rune of w, leaving the rest unchanged.
func capFirst(w string) string {
	if w == "" {
		return w
	}
	r := []rune(w)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}
