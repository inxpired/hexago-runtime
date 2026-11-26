package htmltmpl_test

// This file exercises the branch-level behaviors of the renderer that
// the conformance fixtures (which assert end-to-end shape on happy
// paths) don't reach. The goal is unit-level pinning of:
//
//   - Per-IR-node-type validation errors (unknown enum values, out-of-range
//     fields, ragged tables, page-as-child, paragraph block children).
//   - Mode-specific output branches inside renderField (text/email/checkbox/
//     textarea/password/number) that the fixtures don't all cover.
//   - HTMX attribute emission ordering and the IsZero short-circuit.
//   - Writer-failure propagation: every render function has many
//     `if err != nil { return err }` writer-error returns. Those branches
//     are the bulk of the missing coverage; we drive them with a
//     failingWriter that errors on the Nth write.
//   - The isTruthy classifier the checkbox renderer relies on.
//
// Pattern note: writer-failure tests don't assert byte-stable output —
// they only pin "renderer surfaces the writer error rather than masking
// it or panicking". That's the design property: bytes-out shape is
// covered by conformance; writer-error propagation is its own contract.

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/htmltmpl"
)

// captureSlogHandler captures slog.Record values emitted at Warn level or
// above. Callers swap it in as the default logger for a test and restore
// the original afterward. Thread-safe so it can be used in t.Parallel tests.
type captureSlogHandler struct {
	mu      sync.Mutex
	records []slog.Record
}

func (h *captureSlogHandler) Enabled(_ context.Context, l slog.Level) bool {
	return l >= slog.LevelWarn
}
func (h *captureSlogHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	h.records = append(h.records, r)
	h.mu.Unlock()
	return nil
}
func (h *captureSlogHandler) WithAttrs(_ []slog.Attr) slog.Handler { return h }
func (h *captureSlogHandler) WithGroup(_ string) slog.Handler      { return h }

func (h *captureSlogHandler) msgs() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, len(h.records))
	for i, r := range h.records {
		out[i] = r.Message
	}
	return out
}

// withSlogCapture installs a capturing handler as the slog default for the
// duration of fn and restores the previous default afterward.
func withSlogCapture(fn func(h *captureSlogHandler)) {
	h := &captureSlogHandler{}
	prev := slog.Default()
	slog.SetDefault(slog.New(h))
	defer slog.SetDefault(prev)
	fn(h)
}

// failingWriter fails on the Nth Write call (1-indexed). It exists so
// tests can drive every `if _, err := io.WriteString(...); err != nil`
// branch in the renderer without stubbing each helper. failAt = 0
// means "fail immediately on the first Write".
type failingWriter struct {
	calls  int
	failAt int
}

var errBoom = errors.New("boom")

func (f *failingWriter) Write(p []byte) (int, error) {
	f.calls++
	if f.calls > f.failAt {
		return 0, errBoom
	}
	return len(p), nil
}

// Tripped reports whether this failingWriter's injected failure was
// actually reached — i.e. Write was called more times than failAt, so at
// least one call returned errBoom. Added for issue #4390: without this,
// nothing in the writer-error-propagation test family confirmed that
// errBoom was ever genuinely observed by the render call under test.
func (f *failingWriter) Tripped() bool {
	return f.calls > f.failAt
}

// renderFragmentVia is a tiny indirection so each writer-error test
// reads as a single line of intent: "render this node into a writer
// that will fail on the Nth byte; expect errBoom back."
func renderFragmentVia(t *testing.T, w io.Writer, n view.Node) error {
	t.Helper()
	return htmltmpl.New().RenderFragment(context.Background(), w, n)
}

// assertWriterFailurePropagation drives fn — a render call parameterized by
// the writer to use — once per failAt value in [0, n), and asserts the
// writer-error-propagation contract: every failAt that produces a non-nil
// error must produce errBoom specifically (never a masked or different
// error), AND at least one failAt value across the whole range must
// actually observe errBoom.
//
// The second half is the fix for issue #4390: before this helper existed,
// ~55 near-identical hand-rolled loops across this test family only
// checked the first half ("if err is non-nil, it must be errBoom") and
// silently accepted err == nil on every single iteration as a passing run.
// A future refactor that drops the error check on the LAST write in some
// render branch (e.g. `_, _ = io.WriteString(w, x)`) would make that
// branch's failAt value return err == nil — a value every one of those
// loops already treated as fine — and the regression would ship with the
// suite still green. Requiring at least one genuine errBoom sighting turns
// each loop into a real "the write path is actually exercised and its
// error surfaces" contract instead of a no-op that can vacuously pass.
func assertWriterFailurePropagation(t *testing.T, n int, fn func(w io.Writer) error) {
	t.Helper()
	tripped := false
	for i := range n {
		fw := &failingWriter{failAt: i}
		err := fn(fw)
		if err == nil {
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			tripped = true
		}
	}
	if !tripped {
		t.Fatalf("no failAt value in [0, %d) ever observed errBoom — loop bound too small to exercise the write path (#4390)", n)
	}
}

// -----------------------------------------------------------------------------
// Validation-error branches — one test per "unknown enum value" branch.
// Property under test: each render*() function rejects out-of-set values
// with errors that wrap view.ErrUnsupportedNode (or ErrWrongRootKind for
// Page-as-child). Wrapping matters because callers use errors.Is to
// classify; if the wrap drifts, downstream switches break silently.
// -----------------------------------------------------------------------------

func TestRenderHeadingLevelOutOfRange(t *testing.T) {
	// Property: Heading with Level outside [1,6] is rejected with
	// ErrUnsupportedNode. Pins both the floor (Level=0) and the
	// ceiling (Level=7) so a future renderer can't widen the set
	// without updating the contract test.
	for _, lvl := range []int{0, -1, 7, 99} {
		err := renderFragmentVia(t, &bytes.Buffer{}, view.Heading{Level: lvl, Text: "x"})
		if !errors.Is(err, view.ErrUnsupportedNode) {
			t.Fatalf("level=%d: got %v, want ErrUnsupportedNode", lvl, err)
		}
	}
}

func TestRenderInlineRejectsUnknownStyle(t *testing.T) {
	// Property: Inline with Style not in {strong,em,code} is rejected.
	// Guards against an IR-side enum addition that lands without a
	// renderer arm.
	err := renderFragmentVia(t, &bytes.Buffer{}, view.Inline{Style: "mark", Value: "x"})
	if !errors.Is(err, view.ErrUnsupportedNode) {
		t.Fatalf("got %v, want ErrUnsupportedNode", err)
	}
}

func TestRenderParagraphRejectsBlockChild(t *testing.T) {
	// Property: <p> may contain phrasing-content only (Text, Inline,
	// Link). A block child (e.g., a nested Section) is a renderer
	// error — emitting it would produce HTML the parser silently
	// auto-closes the <p> for, which is exactly the kind of drift
	// IR is meant to prevent.
	err := renderFragmentVia(t, &bytes.Buffer{}, view.Paragraph{
		Children: []view.Node{view.Section{Tag: view.SectionDiv}},
	})
	if !errors.Is(err, view.ErrUnsupportedNode) {
		t.Fatalf("got %v, want ErrUnsupportedNode", err)
	}
}

func TestRenderParagraphAcceptsLinkChild(t *testing.T) {
	// Regression for #485. <p> wrapping <a> is valid HTML5 phrasing
	// content; rejecting it broke perfectly normal copy with embedded
	// links (e.g. brand footers like "© 2026 Acme. <Link>.").
	// The conformance fixture pins the byte shape across renderers;
	// this test pins the no-error path locally for fast feedback.
	// Issue #625: bare Link renders without a class attribute.
	var buf bytes.Buffer
	err := renderFragmentVia(t, &buf, view.Paragraph{
		Children: []view.Node{
			view.Text{Value: "see "},
			view.Link{Href: "/x", Label: "here"},
			view.Text{Value: "."},
		},
	})
	if err != nil {
		t.Fatalf("Paragraph wrapping Link: unexpected error: %v", err)
	}
	want := `<p>see <a href="/x">here</a>.</p>`
	if got := buf.String(); got != want {
		t.Fatalf("Paragraph wrapping Link:\n  got:  %q\n  want: %q", got, want)
	}
}

func TestRenderFieldRejectsUnknownType(t *testing.T) {
	// Property: Field with Type outside the renderer's whitelist is
	// rejected. The whitelist is tighter than HTML's — adding
	// "color" or "date" requires an IR change.
	err := renderFragmentVia(t, &bytes.Buffer{}, view.Field{Type: "color", Name: "n"})
	if !errors.Is(err, view.ErrUnsupportedNode) {
		t.Fatalf("got %v, want ErrUnsupportedNode", err)
	}
}

func TestRenderButtonRejectsUnknownKind(t *testing.T) {
	// Property: Button with Kind outside {submit,action,link} is
	// rejected. Drift catch.
	err := renderFragmentVia(t, &bytes.Buffer{}, view.Button{Kind: "ghost", Label: "x"})
	if !errors.Is(err, view.ErrUnsupportedNode) {
		t.Fatalf("got %v, want ErrUnsupportedNode", err)
	}
}

func TestRenderAlertRejectsUnknownLevel(t *testing.T) {
	// Property: Alert with Level outside the four enums is rejected.
	err := renderFragmentVia(t, &bytes.Buffer{}, view.Alert{Level: "fatal", Message: "x"})
	if !errors.Is(err, view.ErrUnsupportedNode) {
		t.Fatalf("got %v, want ErrUnsupportedNode", err)
	}
}

func TestRenderTableRejectsRaggedRows(t *testing.T) {
	// Property: rows must each have exactly len(Columns) cells. A
	// ragged row is a structural bug; the renderer surfaces it
	// rather than emit half a <tr>.
	err := renderFragmentVia(t, &bytes.Buffer{}, view.Table{
		Columns: []string{"A", "B"},
		Rows: [][]view.Node{
			{view.Text{Value: "1"}, view.Text{Value: "2"}},
			{view.Text{Value: "only-one-cell"}},
		},
	})
	if !errors.Is(err, view.ErrUnsupportedNode) {
		t.Fatalf("got %v, want ErrUnsupportedNode", err)
	}
}

func TestRenderRejectsPageAsChild(t *testing.T) {
	// Property: a Page node nested inside another node is illegal —
	// Page is a top-level shell, not a child. The render() switch
	// returns ErrWrongRootKind for this rather than emitting a
	// nested <html> document.
	err := renderFragmentVia(t, &bytes.Buffer{}, view.Fragment{
		Children: []view.Node{view.Page{Title: "nope"}},
	})
	if !errors.Is(err, view.ErrWrongRootKind) {
		t.Fatalf("got %v, want ErrWrongRootKind", err)
	}
}

// Note: the render() switch has a `default` arm that returns
// ErrUnsupportedNode for any view.Node not matched by an explicit
// case. That arm is only reachable if a new IR kind is added to the
// view package without a corresponding switch arm here. Because
// view.Node uses an unexported sealed-method pattern, no external
// package can construct a satisfying value, so the default arm is
// safety-net dead code and not unit-testable from outside the view
// package. The conformance test catches the drift it guards against.

// -----------------------------------------------------------------------------
// Mode-specific renderField branches — pin the distinguishing markup of
// each input variant. Conformance fixtures don't necessarily cover every
// type × every flag combination; these do.
// Property family: each FieldType produces a recognizable, distinct
// output element (input/textarea), with name/value/placeholder/required
// flags appearing exactly when set.
// -----------------------------------------------------------------------------

func TestRenderFieldText(t *testing.T) {
	// Property: a plain text field emits <input type="text">, the
	// label, and any value/placeholder/required attributes only when
	// the corresponding fields are non-empty / true.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:        "user",
		Label:       "User",
		Type:        view.FieldText,
		Value:       "alice",
		Required:    true,
		Placeholder: "username",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`type="text"`,
		`name="user"`,
		`placeholder="username"`,
		`value="alice"`,
		` required`,
		`<span class="field-label block text-sm font-medium text-zinc-700 dark:text-zinc-300">User<span aria-hidden="true" class="ml-0.5 text-red-500">*</span>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("output missing %q\n got: %s", want, got)
		}
	}
}

func TestRenderFieldTextOmitsOptionals(t *testing.T) {
	// Property: when Value/Placeholder are empty and Required is
	// false, those attributes are NOT emitted. This pins that the
	// renderer's "optional attr" branches actually skip — emitting
	// `value=""` would be a regression that breaks form-default
	// expectations on the consumer side.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:  "user",
		Label: "User",
		Type:  view.FieldText,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, unwanted := range []string{`placeholder=`, `value=`, ` required`} {
		if strings.Contains(got, unwanted) {
			t.Errorf("output unexpectedly contains %q\n got: %s", unwanted, got)
		}
	}
}

func TestRenderFieldEmailEmitsCorrectType(t *testing.T) {
	// Property: FieldEmail emits type="email", not type="text".
	// Important because browsers do email-shape validation on this
	// type — an off-by-one in the switch would silently widen what
	// the form accepts.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name: "e", Label: "E", Type: view.FieldEmail,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(buf.String(), `type="email"`) {
		t.Fatalf("missing type=email\n got: %s", buf.String())
	}
}

func TestRenderFieldNumberEmitsCorrectType(t *testing.T) {
	// Property: FieldNumber emits type="number".
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name: "n", Label: "N", Type: view.FieldNumber,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(buf.String(), `type="number"`) {
		t.Fatalf("missing type=number\n got: %s", buf.String())
	}
}

func TestRenderFieldPasswordEmitsCorrectType(t *testing.T) {
	// Property: FieldPassword emits type="password".
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name: "pw", Label: "PW", Type: view.FieldPassword,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(buf.String(), `type="password"`) {
		t.Fatalf("missing type=password\n got: %s", buf.String())
	}
}

func TestRenderFieldCheckboxChecked(t *testing.T) {
	// Property: a checkbox with a truthy Value emits ` checked`. The
	// checkbox arm is its own switch case (not just a type swap)
	// because the markup wraps the input differently than text-like
	// inputs do.
	//
	// The checkbox uses the checkbox-specific default classes
	// (inline-flex wrapper + native-sized input + non-block label) so
	// the rendered widget reads as a checkbox row, not a full-width
	// bordered text-input box stacked on top of the label. Closes
	// #1485 (CSS half).
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:     "agree",
		Label:    "Agree",
		Type:     view.FieldCheckbox,
		Value:    "true",
		Required: true,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`type="checkbox"`,
		`name="agree"`,
		` checked`,
		` required`,
		// Block-level flex wrapper around the checkbox row — the checkbox
		// and label read on one row (items-center gap-2) while the wrapper
		// occupies its own line so a trailing checkbox row does not collide
		// with the form's Submit button (UX-B block-clear fix).
		`<label class="field flex items-center gap-2"`,
		// Native-sized checkbox class (h-4 w-4 inline-block, not the
		// `block w-full rounded-lg border …` text-input class).
		`class="field-checkbox inline-block align-middle h-4 w-4`,
		// Label span without `block` so the label reads inline with
		// the checkbox. Required marker appended (Closes #2742).
		`<span class="field-label text-sm font-medium text-zinc-700 dark:text-zinc-300">Agree<span aria-hidden="true" class="ml-0.5 text-red-500">*</span><span class="sr-only"> (required)</span></span>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("output missing %q\n got: %s", want, got)
		}
	}
	// The text-input shape must NOT appear on the checkbox input —
	// that was the #1485 regression (checkbox rendered as a full-width
	// bordered box).
	if strings.Contains(got, `type="checkbox" name="agree" value="true" checked required class="block w-full rounded-lg`) {
		t.Errorf("checkbox carrying text-input class string (#1485 regression):\n got: %s", got)
	}
}

func TestRenderFieldCheckboxUnchecked(t *testing.T) {
	// Property: a checkbox with a falsy Value omits ` checked`. The
	// inverse of TestRenderFieldCheckboxChecked — pins the isTruthy
	// gate in checkbox rendering.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:  "agree",
		Label: "Agree",
		Type:  view.FieldCheckbox,
		Value: "false",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, " checked") {
		t.Fatalf("checkbox unexpectedly checked\n got: %s", got)
	}
	if strings.Contains(got, " required") {
		t.Fatalf("checkbox unexpectedly required\n got: %s", got)
	}
}

func TestRenderFieldTextarea(t *testing.T) {
	// Property: textarea wraps Value as element content (not as an
	// attribute) and supports placeholder + required. Because this
	// is the only field type where Value goes into element-text
	// position, the escape context is different — pin that.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:        "bio",
		Label:       "Bio",
		Type:        view.FieldTextarea,
		Value:       "hello",
		Placeholder: "tell us",
		Required:    true,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		"<textarea",
		`name="bio"`,
		`placeholder="tell us"`,
		" required",
		">hello</textarea>",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("output missing %q\n got: %s", want, got)
		}
	}
}

func TestRenderFieldTextareaOmitsOptionals(t *testing.T) {
	// Property: textarea without placeholder/required omits those
	// attrs. Same drift-catch as TestRenderFieldTextOmitsOptionals
	// but for the textarea code path.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:  "bio",
		Label: "Bio",
		Type:  view.FieldTextarea,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, unwanted := range []string{"placeholder=", " required"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("textarea unexpectedly contains %q\n got: %s", unwanted, got)
		}
	}
}

// -----------------------------------------------------------------------------
// Section / Fragment optional attributes
// -----------------------------------------------------------------------------

func TestRenderFragmentWithID(t *testing.T) {
	// Property: Fragment.ID emits id="…" on the wrapping <div>;
	// that's the htmx swap target. Empty ID omits the attribute,
	// already covered by conformance; non-empty is the new path.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Fragment{
		ID:       "panel",
		Children: []view.Node{view.Text{Value: "ok"}},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(buf.String(), `id="panel"`) {
		t.Fatalf("missing id\n got: %s", buf.String())
	}
}

func TestRenderSectionWithClassAndID(t *testing.T) {
	// Property: Section emits class= and id= attributes when set.
	// Both attributes are optional; the renderer has separate
	// branches for each. Each branch is a `if s.X != "" { ... }`
	// guard — exercise both at once.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Section{
		Tag:   view.SectionArticle,
		Class: "card",
		ID:    "main",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `class="card"`) {
		t.Errorf("missing class\n got: %s", got)
	}
	if !strings.Contains(got, `id="main"`) {
		t.Errorf("missing id\n got: %s", got)
	}
}

// -----------------------------------------------------------------------------
// Form / Button / Link HTMX path
// -----------------------------------------------------------------------------

func TestRenderFormWithMethodActionAndHTMX(t *testing.T) {
	// Property: Form emits method, action, and every set hx-* attr,
	// in the renderer's stable order. Conformance covers the basic
	// shape; this test pins that all four hx-verb attrs round-trip
	// when set together.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Form{
		Method: "POST",
		Action: "/save",
		Behavior: view.HTMXBehavior{
			Get:     "/g",
			Post:    "/p",
			Put:     "/u",
			Delete:  "/d",
			Target:  "#out",
			Swap:    "innerHTML",
			Trigger: "click",
			PushURL: "true",
		},
		Submit: &view.Button{Kind: view.ButtonSubmit, Label: "Save"},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`method="POST"`,
		`action="/save"`,
		`hx-get="/g"`,
		`hx-post="/p"`,
		`hx-put="/u"`,
		`hx-delete="/d"`,
		`hx-target="#out"`,
		`hx-swap="innerHTML"`,
		`hx-trigger="click"`,
		`hx-push-url="true"`,
		`type="submit"`,
		`>Save</button>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
}

func TestRenderFormHTMXOrderIsStable(t *testing.T) {
	// Property: hx-* attrs emit in a fixed order (get,post,put,
	// delete,target,swap,trigger,push-url). Conformance fixtures
	// rely on byte-stability for diffs; if the order drifts, every
	// fixture goes red. Pin it directly.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Form{
		Behavior: view.HTMXBehavior{
			PushURL: "true",
			Trigger: "click",
			Swap:    "innerHTML",
			Target:  "#out",
			Delete:  "/d",
			Put:     "/u",
			Post:    "/p",
			Get:     "/g",
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	order := []string{"hx-get", "hx-post", "hx-put", "hx-delete", "hx-target", "hx-swap", "hx-trigger", "hx-push-url"}
	last := -1
	for _, attr := range order {
		idx := strings.Index(got, attr)
		if idx < 0 {
			t.Fatalf("%s missing\n got: %s", attr, got)
		}
		if idx <= last {
			t.Fatalf("%s out of order at idx=%d, last=%d\n got: %s", attr, idx, last, got)
		}
		last = idx
	}
}

func TestRenderFormWithoutSubmit(t *testing.T) {
	// Property: Form.Submit is optional — when nil, no <button> is
	// emitted. Pins the `if f.Submit != nil` branch's negative side.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Form{
		Method: "GET",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if strings.Contains(buf.String(), "<button") {
		t.Fatalf("unexpected <button> when Submit is nil\n got: %s", buf.String())
	}
}

func TestRenderButtonAction(t *testing.T) {
	// Property: ButtonAction renders type="button" (not "submit")
	// and emits its hx-* attrs. The kind→type mapping is a
	// 3-arm switch; this covers the non-submit arm.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Button{
		Kind:     view.ButtonAction,
		Label:    "Run",
		Behavior: view.HTMXBehavior{Post: "/r"},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `type="button"`) {
		t.Errorf("missing type=button\n got: %s", got)
	}
	if !strings.Contains(got, `hx-post="/r"`) {
		t.Errorf("missing hx-post\n got: %s", got)
	}
}

func TestRenderButtonLink(t *testing.T) {
	// Property: ButtonLink also maps to type="button". Pins the
	// third arm of the kind switch.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Button{
		Kind:  view.ButtonLink,
		Label: "Go",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(buf.String(), `type="button"`) {
		t.Fatalf("missing type=button\n got: %s", buf.String())
	}
}

func TestRenderLinkWithHrefAndHTMX(t *testing.T) {
	// Property: Link emits href and hx-* attrs; Label goes inside
	// the anchor body, escaped.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Link{
		Href:     "/about",
		Label:    "About",
		Behavior: view.HTMXBehavior{Get: "/about", Target: "#x"},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{`href="/about"`, `hx-get="/about"`, `hx-target="#x"`, `>About</a>`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
}

func TestRenderLinkWithoutHref(t *testing.T) {
	// Property: Link with empty Href omits the href attr (rather
	// than emitting href=""). Empty href changes browser navigation
	// semantics — that's exactly the kind of attribute drift the
	// renderer's `if l.Href != ""` guard prevents.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Link{Label: "X"}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if strings.Contains(buf.String(), "href=") {
		t.Fatalf("unexpected href on empty-Href link\n got: %s", buf.String())
	}
}

func TestRenderLinkWithClass(t *testing.T) {
	// Property: Link.Class emits class="…" verbatim — no Tier-2 default
	// is prepended (issue #625 removed auto-injection). The caller's class
	// is the entire class attribute value.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Link{
		Href:  "/dashboard",
		Label: "Dashboard",
		Class: "block px-4 py-2 hover:bg-gray-100",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	wantClass := `class="block px-4 py-2 hover:bg-gray-100"`
	for _, want := range []string{`href="/dashboard"`, wantClass, `>Dashboard</a>`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
}

func TestRenderLinkClassEscapesAttrValue(t *testing.T) {
	// Property: Class values are escaped (writeAttr applies
	// html.EscapeString). Mirrors the same defense on Href and on
	// the other Class-bearing nodes.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Link{
		Href:  "/x",
		Label: "X",
		Class: `evil" onclick="alert(1)`,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if strings.Contains(buf.String(), `onclick="alert(1)`) {
		t.Fatalf("unescaped Class value leaked\n got: %s", buf.String())
	}
}

func TestLink_NoClassByDefault(t *testing.T) {
	// Property: a bare Link (no Class field) renders without any class
	// attribute. Issue #625 removed auto-injection of the Tier-2 default.
	// Callers that want the canonical inline-anchor styling must opt in
	// with view.LinkClass():
	//   view.Link{Class: view.LinkClass(), ...}
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Link{Href: "/x", Label: "X"}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, `class=`) {
		t.Fatalf("bare Link must not emit a class attribute, got: %s", got)
	}
	if got != `<a href="/x">X</a>` {
		t.Fatalf("bare Link output shape incorrect\n got:  %q\n want: %q", got, `<a href="/x">X</a>`)
	}
}

func TestLink_RespectsExplicitClass(t *testing.T) {
	// Property: when Class is set, it renders verbatim as the class
	// attribute value with no merging of Tier-2 defaults. The explicit
	// class string is the complete class attribute value.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Link{
		Href:  "/dashboard",
		Label: "Dashboard",
		Class: "nav-link active",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	want := `<a href="/dashboard" class="nav-link active">Dashboard</a>`
	if got := buf.String(); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestLinkClass_ReturnsCanonicalString(t *testing.T) {
	// Property: view.LinkClass() returns the canonical Tailwind class
	// string for inline anchors. The returned value must be non-empty
	// and must produce the standard visual treatment when applied as
	// Link.Class. This test locks the helper's return value to the
	// same string that was previously auto-injected (before #625).
	got := view.LinkClass()
	if got == "" {
		t.Fatal("view.LinkClass() must not return an empty string")
	}
	// Lock the canonical string so a future change to the design
	// language is explicit and intentional.
	want := htmltmpl.DefaultLinkClass
	if got != want {
		t.Fatalf("view.LinkClass() = %q, want %q (DefaultLinkClass)", got, want)
	}
	// Verify it flows through rendering correctly.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Link{
		Href:  "/help",
		Label: "Help",
		Class: view.LinkClass(),
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	wantClass := `class="` + want + `"`
	if !strings.Contains(buf.String(), wantClass) {
		t.Fatalf("LinkClass not applied correctly\n got: %s", buf.String())
	}
}

// TestRenderLinkChildrenComposesIconAndLabel covers the #401 Link
// expansion: when Children is non-empty, the renderer emits each
// child node inside the <a> in order and ignores Label. Sidebar nav
// links (icon SVG + label text inside the same anchor) are the
// driving use-case.
func TestRenderLinkChildrenComposesIconAndLabel(t *testing.T) {
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Link{
		Href:  "/dashboard",
		Class: "flex items-center p-3",
		Children: []view.Node{
			view.SVG{Class: "w-5 h-5 mr-3", Markup: `<path d="M3 12h18"/>`},
			view.Text{Value: "Dashboard"},
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	// Issue #625: Link.Class is emitted verbatim — no default prefix.
	wantClass := `class="flex items-center p-3"`
	for _, want := range []string{
		`<a`,
		`href="/dashboard"`,
		wantClass,
		`<svg class="w-5 h-5 mr-3"`,
		`<path d="M3 12h18"/>`,
		`Dashboard`,
		`</a>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
	// SVG must appear BEFORE the text label so the icon renders to
	// the left when the anchor is laid out left-to-right.
	if strings.Index(got, `<svg`) > strings.Index(got, `Dashboard`) {
		t.Errorf("expected <svg> before label\n got: %s", got)
	}
}

// TestRenderLinkLabelFallbackWhenChildrenEmpty pins backward-compat:
// when Children is empty (zero-value or explicit nil), the renderer
// falls back to Label exactly as before #401. Any existing
// view.Link{Label: "..."} call site keeps producing byte-stable
// output.
func TestRenderLinkLabelFallbackWhenChildrenEmpty(t *testing.T) {
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Link{
		Href:  "/x",
		Label: "Plain link",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `>Plain link</a>`) {
		t.Errorf("Label not emitted as anchor body\n got: %s", got)
	}
}

// TestRenderLinkChildrenWinsOverLabel pins precedence: when both
// Children and Label are set, Children wins and Label is discarded.
// Documenting the silent-prefer behavior so a caller who accidentally
// fills both doesn't ship a duplicate-label anchor.
func TestRenderLinkChildrenWinsOverLabel(t *testing.T) {
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Link{
		Href:  "/x",
		Label: "should not appear",
		Children: []view.Node{
			view.Text{Value: "from-children"},
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `from-children`) {
		t.Errorf("Children body missing\n got: %s", got)
	}
	if strings.Contains(got, `should not appear`) {
		t.Errorf("Label should be ignored when Children set\n got: %s", got)
	}
}

// TestRenderLinkChildrenPropagatesChildError pins error propagation:
// if a child render fails (e.g. a nested Heading with an out-of-range
// Level), the parent renderLink surfaces the wrapped
// ErrUnsupportedNode rather than swallowing it.
func TestRenderLinkChildrenPropagatesChildError(t *testing.T) {
	err := renderFragmentVia(t, &bytes.Buffer{}, view.Link{
		Href: "/x",
		Children: []view.Node{
			view.Heading{Level: 99, Text: "bad"}, // out of [1,6]
		},
	})
	if !errors.Is(err, view.ErrUnsupportedNode) {
		t.Fatalf("got %v, want ErrUnsupportedNode", err)
	}
}

// -----------------------------------------------------------------------------
// Page rendering — language attribute branches
// -----------------------------------------------------------------------------

func TestRenderPageDefaultsLangToEn(t *testing.T) {
	// Property: Page.Lang="" defaults to "en" in the rendered <html
	// lang>. The conformance fixtures may set Lang explicitly; this
	// pins the default-fallback branch (`if lang == "" { lang = "en" }`).
	var buf bytes.Buffer
	err := htmltmpl.New().RenderPage(context.Background(), &buf, view.Page{Title: "T"})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(buf.String(), `<html lang="en">`) {
		t.Fatalf("expected default lang=en\n got: %s", buf.String())
	}
}

func TestRenderPageHonorsExplicitLang(t *testing.T) {
	// Property: explicit Lang overrides the default.
	var buf bytes.Buffer
	err := htmltmpl.New().RenderPage(context.Background(), &buf, view.Page{
		Title: "T",
		Lang:  "id",
	})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(buf.String(), `<html lang="id">`) {
		t.Fatalf("expected lang=id\n got: %s", buf.String())
	}
}

func TestRenderPageWithHeadAndBody(t *testing.T) {
	// Property: Page renders Head children before </head> and Body
	// children inside <body>. Pins that the for-loops over Head and
	// Body actually iterate (the loop bodies are coverage gaps when
	// Head/Body are empty). The head child here is a Meta node — one
	// of the head-legal IR primitives added in #393.
	var buf bytes.Buffer
	err := htmltmpl.New().RenderPage(context.Background(), &buf, view.Page{
		Title: "T",
		Head:  []view.Node{view.Meta{Name: "head-marker", Content: "x"}},
		Body:  []view.Node{view.Heading{Level: 1, Text: "B"}},
	})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	hIdx := strings.Index(got, `name="head-marker"`)
	bodyIdx := strings.Index(got, "<body>")
	headerIdx := strings.Index(got, `<h1>B</h1>`)
	if hIdx < 0 || bodyIdx < 0 || headerIdx < 0 {
		t.Fatalf("missing pieces (h=%d body=%d header=%d)\n got: %s", hIdx, bodyIdx, headerIdx, got)
	}
	if hIdx >= bodyIdx || bodyIdx >= headerIdx {
		t.Fatalf("ordering wrong (h=%d body=%d header=%d)\n got: %s", hIdx, bodyIdx, headerIdx, got)
	}
}

// -----------------------------------------------------------------------------
// Writer-error propagation — drives every `if err := ... ; err != nil`
// branch in each render function. Each test selects a renderable node
// and walks the failAt counter from 0 upward through enough writes to
// touch every conditional return inside that function.
//
// Property family (one for the whole block): when the underlying writer
// fails on byte N, the renderer surfaces errBoom (or io.ErrShortWrite,
// here unified via failingWriter) without panicking and without ignoring
// the error. We don't pin which N hits which branch; we pin "for every
// reachable failure point, the error is propagated, never swallowed."
// -----------------------------------------------------------------------------

func TestWriterFailurePropagation_Heading(t *testing.T) {
	tripped := false
	for i := range 4 {
		fw := &failingWriter{failAt: i}
		err := renderFragmentVia(t, fw, view.Heading{Level: 2, Text: "x"})
		if err == nil {
			// Some early failAt values will fully render (small node);
			// keep walking — the goal is exhaustively driving each
			// internal write call so the per-branch return-on-error
			// edges are reached.
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			tripped = true
		}
	}
	if !tripped {
		t.Fatalf("no failAt value in [0, %d) ever observed errBoom — loop bound too small to exercise the write path (#4390)", 4)
	}
}

func TestWriterFailurePropagation_Fragment(t *testing.T) {
	frag := view.Fragment{
		ID:       "panel",
		Children: []view.Node{view.Text{Value: "x"}},
	}
	tripped := false
	for i := range 8 {
		fw := &failingWriter{failAt: i}
		err := renderFragmentVia(t, fw, frag)
		if err == nil {
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			tripped = true
		}
	}
	if !tripped {
		t.Fatalf("no failAt value in [0, %d) ever observed errBoom — loop bound too small to exercise the write path (#4390)", 8)
	}
}

func TestWriterFailurePropagation_Section(t *testing.T) {
	sec := view.Section{
		Tag:      view.SectionArticle,
		Class:    "c",
		ID:       "i",
		Children: []view.Node{view.Text{Value: "x"}},
	}
	tripped := false
	for i := range 12 {
		fw := &failingWriter{failAt: i}
		err := renderFragmentVia(t, fw, sec)
		if err == nil {
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			tripped = true
		}
	}
	if !tripped {
		t.Fatalf("no failAt value in [0, %d) ever observed errBoom — loop bound too small to exercise the write path (#4390)", 12)
	}
}

func TestWriterFailurePropagation_Paragraph(t *testing.T) {
	p := view.Paragraph{Children: []view.Node{view.Text{Value: "x"}}}
	tripped := false
	for i := range 6 {
		fw := &failingWriter{failAt: i}
		err := renderFragmentVia(t, fw, p)
		if err == nil {
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			tripped = true
		}
	}
	if !tripped {
		t.Fatalf("no failAt value in [0, %d) ever observed errBoom — loop bound too small to exercise the write path (#4390)", 6)
	}
}

func TestWriterFailurePropagation_Inline(t *testing.T) {
	tripped := false
	for i := range 4 {
		fw := &failingWriter{failAt: i}
		err := renderFragmentVia(t, fw, view.Inline{Style: view.InlineStrong, Value: "x"})
		if err == nil {
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			tripped = true
		}
	}
	if !tripped {
		t.Fatalf("no failAt value in [0, %d) ever observed errBoom — loop bound too small to exercise the write path (#4390)", 4)
	}
}

func TestWriterFailurePropagation_List(t *testing.T) {
	l := view.List{Ordered: true, Items: []view.Node{view.Text{Value: "x"}}}
	tripped := false
	for i := range 8 {
		fw := &failingWriter{failAt: i}
		err := renderFragmentVia(t, fw, l)
		if err == nil {
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			tripped = true
		}
	}
	if !tripped {
		t.Fatalf("no failAt value in [0, %d) ever observed errBoom — loop bound too small to exercise the write path (#4390)", 8)
	}
}

func TestWriterFailurePropagation_Table(t *testing.T) {
	tbl := view.Table{
		Columns: []string{"A"},
		Rows:    [][]view.Node{{view.Text{Value: "1"}}},
	}
	tripped := false
	for i := range 14 {
		fw := &failingWriter{failAt: i}
		err := renderFragmentVia(t, fw, tbl)
		if err == nil {
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			tripped = true
		}
	}
	if !tripped {
		t.Fatalf("no failAt value in [0, %d) ever observed errBoom — loop bound too small to exercise the write path (#4390)", 14)
	}
}

func TestWriterFailurePropagation_FormText(t *testing.T) {
	form := view.Form{
		Method:   "POST",
		Action:   "/save",
		Behavior: view.HTMXBehavior{Post: "/p"},
		Fields: []view.Node{view.Field{
			Name: "u", Label: "U", Type: view.FieldText,
			Value: "v", Placeholder: "p", Required: true,
		}},
		Submit: &view.Button{Kind: view.ButtonSubmit, Label: "S"},
	}
	tripped := false
	for i := range 40 {
		fw := &failingWriter{failAt: i}
		err := renderFragmentVia(t, fw, form)
		if err == nil {
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			tripped = true
		}
	}
	if !tripped {
		t.Fatalf("no failAt value in [0, %d) ever observed errBoom — loop bound too small to exercise the write path (#4390)", 40)
	}
}

func TestWriterFailurePropagation_FieldCheckbox(t *testing.T) {
	fld := view.Field{
		Name:     "agree",
		Label:    "Agree",
		Type:     view.FieldCheckbox,
		Value:    "yes",
		Required: true,
	}
	tripped := false
	for i := range 12 {
		fw := &failingWriter{failAt: i}
		err := renderFragmentVia(t, fw, fld)
		if err == nil {
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			tripped = true
		}
	}
	if !tripped {
		t.Fatalf("no failAt value in [0, %d) ever observed errBoom — loop bound too small to exercise the write path (#4390)", 12)
	}
}

func TestWriterFailurePropagation_FieldTextarea(t *testing.T) {
	fld := view.Field{
		Name:        "bio",
		Label:       "Bio",
		Type:        view.FieldTextarea,
		Value:       "v",
		Placeholder: "p",
		Required:    true,
	}
	tripped := false
	for i := range 14 {
		fw := &failingWriter{failAt: i}
		err := renderFragmentVia(t, fw, fld)
		if err == nil {
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			tripped = true
		}
	}
	if !tripped {
		t.Fatalf("no failAt value in [0, %d) ever observed errBoom — loop bound too small to exercise the write path (#4390)", 14)
	}
}

func TestWriterFailurePropagation_Button(t *testing.T) {
	btn := view.Button{
		Kind:     view.ButtonAction,
		Label:    "x",
		Behavior: view.HTMXBehavior{Post: "/p"},
	}
	tripped := false
	for i := range 8 {
		fw := &failingWriter{failAt: i}
		err := renderFragmentVia(t, fw, btn)
		if err == nil {
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			tripped = true
		}
	}
	if !tripped {
		t.Fatalf("no failAt value in [0, %d) ever observed errBoom — loop bound too small to exercise the write path (#4390)", 8)
	}
}

func TestWriterFailurePropagation_Link(t *testing.T) {
	link := view.Link{
		Href:     "/x",
		Label:    "X",
		Behavior: view.HTMXBehavior{Get: "/x"},
	}
	tripped := false
	for i := range 8 {
		fw := &failingWriter{failAt: i}
		err := renderFragmentVia(t, fw, link)
		if err == nil {
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			tripped = true
		}
	}
	if !tripped {
		t.Fatalf("no failAt value in [0, %d) ever observed errBoom — loop bound too small to exercise the write path (#4390)", 8)
	}
}

func TestWriterFailurePropagation_Alert(t *testing.T) {
	tripped := false
	for i := range 4 {
		fw := &failingWriter{failAt: i}
		err := renderFragmentVia(t, fw, view.Alert{Level: view.AlertInfo, Message: "x"})
		if err == nil {
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			tripped = true
		}
	}
	if !tripped {
		t.Fatalf("no failAt value in [0, %d) ever observed errBoom — loop bound too small to exercise the write path (#4390)", 4)
	}
}

func TestWriterFailurePropagation_Page(t *testing.T) {
	page := view.Page{
		Title: "T",
		Lang:  "en",
		Head:  []view.Node{view.Meta{Name: "k", Content: "v"}},
		Body:  []view.Node{view.Heading{Level: 1, Text: "B"}},
	}
	r := htmltmpl.New()
	tripped := false
	for i := range 30 {
		fw := &failingWriter{failAt: i}
		err := r.RenderPage(context.Background(), fw, page)
		if err == nil {
			continue
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("failAt=%d: got %v, want errBoom", i, err)
		}
		if fw.Tripped() {
			tripped = true
		}
	}
	if !tripped {
		t.Fatalf("no failAt value in [0, %d) ever observed errBoom — loop bound too small to exercise the write path (#4390)", 30)
	}
}

// -----------------------------------------------------------------------------
// Helper-level coverage for branches that don't surface from a top-level
// node: writeAttr's first-write failure, the HTMXBehavior.IsZero short-circuit
// (caught implicitly elsewhere but pinned here for reviewer clarity), and
// the isTruthy classifier.
// -----------------------------------------------------------------------------

func TestHTMXBehaviorZeroSkipsEmission(t *testing.T) {
	// Property: when HTMXBehavior.IsZero() is true, writeHTMXAttrs is a
	// no-op. Pinned via a Button with no Behavior set: the output must
	// contain no "hx-" substring at all.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Button{
		Kind:  view.ButtonSubmit,
		Label: "x",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if strings.Contains(buf.String(), "hx-") {
		t.Fatalf("unexpected hx-* on empty HTMXBehavior\n got: %s", buf.String())
	}
}

// TestPlainHTMLBehaviorEmitsNoTransportAttrs covers the explicit
// no-op Behavior. PlainHTMLBehavior signals "this element renders
// with no transport-specific attributes" (SEO landing forms,
// zero-JS accessible buttons) — output must be byte-equivalent to
// leaving Behavior nil.
func TestPlainHTMLBehaviorEmitsNoTransportAttrs(t *testing.T) {
	var nilBuf, plainBuf bytes.Buffer
	nilButton := view.Button{Kind: view.ButtonSubmit, Label: "x"}
	plainButton := view.Button{Kind: view.ButtonSubmit, Label: "x", Behavior: view.PlainHTMLBehavior{}}
	if err := renderFragmentVia(t, &nilBuf, nilButton); err != nil {
		t.Fatalf("nil render: %v", err)
	}
	if err := renderFragmentVia(t, &plainBuf, plainButton); err != nil {
		t.Fatalf("plain render: %v", err)
	}
	if nilBuf.String() != plainBuf.String() {
		t.Errorf("PlainHTMLBehavior diverges from nil:\n  nil:   %s\n  plain: %s", nilBuf.String(), plainBuf.String())
	}
	if strings.Contains(plainBuf.String(), "hx-") {
		t.Errorf("PlainHTMLBehavior leaked hx-* attrs:\n got: %s", plainBuf.String())
	}
}

// Note: the writeBehavior default-arm error path cannot be exercised
// from outside the view package — view.Behavior is a sealed
// interface (unexported behavior() method), so no foreign type can
// satisfy it. The seal itself is the safety net; a conformance test
// here would be a tautology against Go's type system.

func TestIsTruthyViaCheckbox(t *testing.T) {
	// Property: isTruthy returns false for the empty-string and the
	// "false-y" set ("0", "false", "no", "off", any case, with
	// surrounding whitespace) and true for everything else. Driven
	// through the checkbox renderer because isTruthy is unexported.
	checked := func(value string) bool {
		var buf bytes.Buffer
		if err := renderFragmentVia(t, &buf, view.Field{
			Name: "n", Label: "L", Type: view.FieldCheckbox, Value: value,
		}); err != nil {
			t.Fatalf("render: %v", err)
		}
		return strings.Contains(buf.String(), " checked")
	}
	for _, falsy := range []string{"", "0", "false", "FALSE", " False ", "no", "NO", "off", "Off"} {
		if checked(falsy) {
			t.Errorf("value %q: expected unchecked, got checked", falsy)
		}
	}
	for _, truthy := range []string{"1", "true", "yes", "on", "anything-else"} {
		if !checked(truthy) {
			t.Errorf("value %q: expected checked, got unchecked", truthy)
		}
	}
}

func TestRenderListUnordered(t *testing.T) {
	// Property: List with Ordered=false emits <ul>, not <ol>. The
	// conformance fixtures may cover one direction; pin the other.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.List{
		Ordered: false,
		Items:   []view.Node{view.Text{Value: "x"}},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.HasPrefix(got, `<ul class="entity-list">`) || !strings.HasSuffix(got, "</ul>") {
		t.Fatalf("expected <ul class=\"entity-list\">…</ul>\n got: %s", got)
	}
}

func TestRenderListOrdered(t *testing.T) {
	// Property: List with Ordered=true emits <ol>.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.List{
		Ordered: true,
		Items:   []view.Node{view.Text{Value: "x"}},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.HasPrefix(got, `<ol class="entity-list">`) || !strings.HasSuffix(got, "</ol>") {
		t.Fatalf("expected <ol class=\"entity-list\">…</ol>\n got: %s", got)
	}
}

func TestRenderEmptyFragment(t *testing.T) {
	// Property: Fragment with no children and no ID still emits a
	// well-formed <div></div>. Edge input.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Fragment{}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if buf.String() != "<div></div>" {
		t.Fatalf("got %q want <div></div>", buf.String())
	}
}

func TestRenderPageEmpty(t *testing.T) {
	// Property: Page with only a Title (no Head, no Body, no Lang)
	// renders a complete shell. Edge input — empty Head and Body
	// for-loops in renderPage.
	var buf bytes.Buffer
	err := htmltmpl.New().RenderPage(context.Background(), &buf, view.Page{Title: "T"})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`<!doctype html>`, `<html lang="en">`, `<head>`, `<title>T</title>`, `</head>`, `<body>`, `</body></html>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
}

// TestRenderFieldClassMinMaxStep covers the #402 Field expansion:
// Class lands on the input element; Min/Max/Step land as attributes
// on number/date inputs; all are HTML-escaped for the double-quoted
// attribute context.
func TestRenderFieldClassMinMaxStep(t *testing.T) {
	cases := []struct {
		name string
		f    view.Field
		want []string
	}{
		{
			name: "number with bounds + step + class",
			f: view.Field{
				Name:  "qty",
				Label: "Qty",
				Type:  view.FieldNumber,
				Class: "w-32 text-right",
				Min:   "0",
				Max:   "100",
				Step:  "1",
			},
			want: []string{
				`type="number"`,
				`min="0"`,
				`max="100"`,
				`step="1"`,
				// Consumer's `w-32` displaces the default's `w-full`
				// (same width group key) at the default's position; the
				// novel `text-right` (text-align group) appends at end.
				// We assert on the discriminating tokens rather than the
				// full merged literal so a future TailwindMergeClass
				// extension (e.g. better ordering rules) doesn't break
				// the test.
				`w-32`,
				`text-right`,
				`text-sm`, // from default
				`rounded-lg`,
			},
		},
		{
			name: "date input with bounds",
			f: view.Field{
				Name: "d", Label: "D", Type: view.FieldDate,
				Min: "2020-01-01", Max: "2099-12-31",
			},
			want: []string{
				`type="date"`,
				`min="2020-01-01"`,
				`max="2099-12-31"`,
			},
		},
		{
			name: "month input with class only",
			f: view.Field{
				Name: "m", Label: "M", Type: view.FieldMonth,
				Class: "hidden",
			},
			want: []string{
				`type="month"`,
				// `hidden` is a display utility; default has `block`
				// (also display) — consumer's `hidden` wins at default's
				// position. Assert on the discriminating tokens.
				`hidden`,
				`text-sm`,
				`rounded-lg`,
			},
		},
		{
			name: "select with class",
			f: view.Field{
				Name: "s", Label: "S", Type: view.FieldSelect,
				Class: "rounded-lg",
				Options: []view.SelectOption{
					{Value: "a", Label: "A"},
				},
			},
			want: []string{
				`<select`,
				// `rounded-lg` is part of the Tier-2 default; the consumer
				// override targets the same group key so the merge dedupes
				// the duplicate — final output is the select default class
				// string (with appearance-none + pr-9 for the custom chevron).
				`class="field-select ` + htmltmpl.DefaultFieldSelectClass + `"`,
			},
		},
		{
			name: "textarea with class",
			f: view.Field{
				Name: "t", Label: "T", Type: view.FieldTextarea,
				Class: "min-h-32",
			},
			want: []string{
				`<textarea`,
				`class="field-textarea ` + htmltmpl.DefaultFieldInputClass + ` min-h-32"`,
			},
		},
		{
			name: "checkbox with class",
			f: view.Field{
				Name: "c", Label: "C", Type: view.FieldCheckbox,
				Class: "h-4 w-4",
			},
			want: []string{
				`type="checkbox"`,
				// `h-4` (height) and `w-4` (width) displace the default's
				// height (none — not set) and `w-full` (width). Assert on
				// the consumer-supplied tokens plus a discriminating
				// default-only token.
				`h-4`,
				` w-4`, // leading space so this matches `w-4` (not `w-full`)
				`text-sm`,
			},
		},
		{
			name: "file with class",
			f: view.Field{
				Name: "f", Label: "F", Type: view.FieldFile,
				Class: "block w-full",
			},
			want: []string{
				`type="file"`,
				// `block` (display) and `w-full` (width) are already part
				// of the Tier-2 default — the merge dedupes both into the
				// default's positions, so output is the default class
				// string.
				`class="field-input ` + htmltmpl.DefaultFieldInputClass + `"`,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			if err := renderFragmentVia(t, &buf, tc.f); err != nil {
				t.Fatalf("render: %v", err)
			}
			got := buf.String()
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("missing %q\n got: %s", want, got)
				}
			}
		})
	}
}

// TestRenderFieldClassMinMaxStepEmptySkipsEmission pins that empty
// Min / Max / Step values produce no min= / max= / step= attribute
// (no extra whitespace). The Class attribute is now ALWAYS emitted
// (it carries the Tier-2 renderer default per the design-language
// commitments) — the pre-#402 "no class attr when Class==\"\"" shape is
// intentionally retired alongside the Tier-2 refresh.
func TestRenderFieldClassMinMaxStepEmptySkipsEmission(t *testing.T) {
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name: "n", Label: "N", Type: view.FieldNumber,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, banned := range []string{`min=`, `max=`, `step=`} {
		if strings.Contains(got, banned) {
			t.Errorf("unexpected %q in zero-fields output\n got: %s", banned, got)
		}
	}
	// Class IS expected — it's the Tier-2 default for the input.
	if !strings.Contains(got, `class="field-input `+htmltmpl.DefaultFieldInputClass+`"`) {
		t.Errorf("missing default Field input class\n got: %s", got)
	}
}

// TestRenderFieldClassEscaping pins that Class is HTML-escaped for
// the double-quoted attribute context. Defends against accidental
// quote-injection if a caller ever lets user input flow into Class.
// The quote in the input must show up as `&#34;` (or `&quot;`), not
// as a raw `"` that would let an attacker break out of the attribute.
func TestRenderFieldClassEscaping(t *testing.T) {
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name: "n", Label: "N", Type: view.FieldText,
		Class: `evil" onclick="alert(1)`,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	// The class attribute must have its delimiting double-quote pair
	// intact — an unescaped `"` in the value would let `onclick="…"`
	// bleed outside the class attribute. With the Tier-2 default
	// prepended, the consumer's evil string follows the default class
	// tokens; we assert on a substring that includes the default's
	// trailing space + the start of the evil token.
	if !strings.Contains(got, `evil`) {
		t.Errorf("class attribute missing the evil token: %s", got)
	}
	if strings.Contains(got, `onclick="alert(1)`) {
		t.Errorf("unescaped quote break-out leaked\n got: %s", got)
	}
	// The user's literal `"` must appear escaped, not raw. We accept
	// either of Go's html-escape outputs (`&#34;` or `&quot;`).
	if !strings.Contains(got, `&#34;`) && !strings.Contains(got, `&quot;`) {
		t.Errorf("class value not escaped — got: %s", got)
	}
}

// TestRenderFieldHidden covers the FieldHidden type: synthetic
// binding inputs (CSRF, URL-derived ids carried into POST handlers).
// The output must NOT include a <label class="field block"> or <span> wrapper — hidden
// inputs are payloads, not user-facing controls.
func TestRenderFieldHidden(t *testing.T) {
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:  "csrf_token",
		Type:  view.FieldHidden,
		Value: "abc123",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`<input type="hidden"`,
		`name="csrf_token"`,
		`value="abc123"`,
		`>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
	// Hidden inputs MUST NOT carry a label wrapper — that would make
	// them tab-stops and visible. Pin the absence.
	for _, banned := range []string{`<label`, `<span`} {
		if strings.Contains(got, banned) {
			t.Errorf("unexpected %q on FieldHidden output\n got: %s", banned, got)
		}
	}
}

// TestRenderFieldHiddenEmptyValueOmitsValueAttr pins that an empty
// Value skips the value="" attribute (consistent with how the other
// Field paths treat empty strings).
func TestRenderFieldHiddenEmptyValueOmitsValueAttr(t *testing.T) {
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name: "x",
		Type: view.FieldHidden,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, `value=`) {
		t.Errorf("unexpected value= attr on empty-Value hidden field\n got: %s", got)
	}
}

// -----------------------------------------------------------------------------
// G1: view.Link.Attrs — arbitrary-attribute escape hatch.
// -----------------------------------------------------------------------------

func TestRenderLinkAttrs(t *testing.T) {
	// Property: Link.Attrs entries render as ` key="value"` after the
	// standard attrs, in alphabetical key order. Drives the
	// `target="_blank"` / `download` / `rel` / `aria-label` / `title`
	// (tooltip) cases that delete-tile and open-in-new-tab link
	// patterns surfaced in real-world usage.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Link{
		Href:  "/x",
		Label: "X",
		Attrs: map[string]string{
			"target":     "_blank",
			"rel":        "noopener",
			"aria-label": "open in new tab",
			"title":      "tooltip",
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`aria-label="open in new tab"`,
		`rel="noopener"`,
		`target="_blank"`,
		`title="tooltip"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
	// Alphabetical key order: aria-label < rel < target < title.
	order := []string{"aria-label", "rel", "target", "title"}
	last := -1
	for _, k := range order {
		idx := strings.Index(got, k+"=")
		if idx <= last {
			t.Fatalf("key %q out of order at idx=%d, last=%d\n got: %s", k, idx, last, got)
		}
		last = idx
	}
}

func TestRenderLinkEmptyAttrsOmitsExtraAttrs(t *testing.T) {
	// Property: empty / nil Attrs map produces no extra attributes and
	// no class attribute (issue #625 removed auto-injection of the Tier-2
	// default). The bare <a> is unstyled; callers opt in via LinkClass().
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Link{Href: "/x", Label: "X"}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	want := `<a href="/x">X</a>`
	if got != want {
		t.Fatalf("unexpected output\n got: %s\n want: %s", got, want)
	}
}

func TestRenderLinkAttrsValuesEscaped(t *testing.T) {
	// Property: Attrs values are HTML-escaped for the double-quoted
	// attribute context. Defends against quote-injection.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Link{
		Href:  "/x",
		Label: "X",
		Attrs: map[string]string{"title": `"; onclick="alert(1)`},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, `onclick="alert(1)`) {
		t.Fatalf("unescaped Attrs value leaked\n got: %s", got)
	}
}

// -----------------------------------------------------------------------------
// G2: view.Button.Children — composition seam.
// -----------------------------------------------------------------------------

func TestRenderButtonChildrenComposesIconAndLabel(t *testing.T) {
	// Property: Button.Children non-empty emits each child between
	// <button>...</button> and IGNORES Label. Mirrors Link.Children
	// (#401).
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Button{
		Kind:  view.ButtonAction,
		Label: "should not appear",
		Children: []view.Node{
			view.SVG{Class: "w-5 h-5", Markup: `<path/>`},
			view.Text{Value: "Save"},
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`<button`,
		`<svg class="w-5 h-5"`,
		`Save`,
		`</button>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
	if strings.Contains(got, "should not appear") {
		t.Errorf("Label leaked when Children set\n got: %s", got)
	}
}

func TestRenderButtonLabelFallbackWhenChildrenEmpty(t *testing.T) {
	// Property: pre-#427 callers (Label only) keep producing the same
	// output. Backward-compat pin.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Button{
		Kind:  view.ButtonAction,
		Label: "Click",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `>Click</button>`) {
		t.Fatalf("Label not emitted\n got: %s", got)
	}
}

// -----------------------------------------------------------------------------
// G3: view.Form.Enctype — explicit + auto-detect.
// -----------------------------------------------------------------------------

func TestRenderFormExplicitEnctype(t *testing.T) {
	// Property: explicit Enctype emits enctype="..." attribute.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Form{
		Method:  "POST",
		Action:  "/up",
		Enctype: "multipart/form-data",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `enctype="multipart/form-data"`) {
		t.Fatalf("missing enctype\n got: %s", got)
	}
}

func TestRenderFormAutoDetectMultipartOnFileField(t *testing.T) {
	// Property: when Enctype is empty AND any descendant Field has
	// Type == FieldFile, the renderer auto-emits
	// enctype="multipart/form-data". Belt + suspenders.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Form{
		Method: "POST",
		Action: "/up",
		Fields: []view.Node{
			view.Field{Name: "f", Label: "F", Type: view.FieldFile},
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `enctype="multipart/form-data"`) {
		t.Fatalf("missing auto-detected enctype\n got: %s", got)
	}
}

func TestRenderFormNoEnctypeForTextOnlyForm(t *testing.T) {
	// Property: text-only forms don't get enctype emitted (both
	// auto-detect and explicit are off). Backward-compat pin.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Form{
		Method: "POST",
		Action: "/save",
		Fields: []view.Node{
			view.Field{Name: "n", Label: "N", Type: view.FieldText},
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if strings.Contains(buf.String(), `enctype=`) {
		t.Fatalf("unexpected enctype on text-only form\n got: %s", buf.String())
	}
}

func TestRenderFormExplicitEnctypeOverridesAutoDetect(t *testing.T) {
	// Property: explicit Enctype is not overridden by auto-detect
	// even when a FieldFile is present.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Form{
		Method:  "POST",
		Action:  "/up",
		Enctype: "application/x-www-form-urlencoded",
		Fields: []view.Node{
			view.Field{Name: "f", Label: "F", Type: view.FieldFile},
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `enctype="application/x-www-form-urlencoded"`) {
		t.Fatalf("explicit enctype lost\n got: %s", got)
	}
	if strings.Contains(got, `enctype="multipart/form-data"`) {
		t.Fatalf("auto-detect overrode explicit Enctype\n got: %s", got)
	}
}

// G3b: nested FieldFile enctype auto-detect (issue #785).
// A FieldFile inside a Section nested inside Form.Fields must still
// trigger enctype="multipart/form-data" auto-detection.
// -----------------------------------------------------------------------------

func TestRenderFormAutoDetectMultipartFileNestedOneLevel(t *testing.T) {
	// Property: FieldFile one level deep inside a Section in Form.Fields
	// triggers enctype="multipart/form-data" auto-detect (regression for #785).
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Form{
		Method: "POST",
		Action: "/up",
		Fields: []view.Node{
			view.Section{
				Tag: view.SectionDiv,
				Children: []view.Node{
					view.Field{Name: "f", Label: "F", Type: view.FieldFile},
				},
			},
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(buf.String(), `enctype="multipart/form-data"`) {
		t.Fatalf("missing auto-detected enctype for 1-level nested FieldFile\n got: %s", buf.String())
	}
}

func TestRenderFormAutoDetectMultipartFileNestedTwoLevels(t *testing.T) {
	// Property: FieldFile two levels deep inside nested Sections in Form.Fields
	// still triggers enctype="multipart/form-data" auto-detect (regression for #785).
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Form{
		Method: "POST",
		Action: "/up",
		Fields: []view.Node{
			view.Section{
				Tag: view.SectionDiv,
				Children: []view.Node{
					view.Section{
						Tag: view.SectionDiv,
						Children: []view.Node{
							view.Field{Name: "f", Label: "F", Type: view.FieldFile},
						},
					},
				},
			},
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(buf.String(), `enctype="multipart/form-data"`) {
		t.Fatalf("missing auto-detected enctype for 2-level nested FieldFile\n got: %s", buf.String())
	}
}

func TestRenderFormNoEnctypeForSectionWithNoFileField(t *testing.T) {
	// Property: a Section in Form.Fields with only text fields does NOT
	// trigger enctype auto-detect — byte-stable for forms with no file field.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Form{
		Method: "POST",
		Action: "/save",
		Fields: []view.Node{
			view.Section{
				Tag: view.SectionDiv,
				Children: []view.Node{
					view.Field{Name: "n", Label: "N", Type: view.FieldText},
				},
			},
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if strings.Contains(buf.String(), `enctype=`) {
		t.Fatalf("unexpected enctype for section-wrapped text-only form\n got: %s", buf.String())
	}
}

func TestRenderFormExplicitEnctypeOverridesNestedAutoDetect(t *testing.T) {
	// Property: explicit Enctype is not overridden by auto-detect even when
	// a FieldFile is nested inside a Section.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Form{
		Method:  "POST",
		Action:  "/up",
		Enctype: "application/x-www-form-urlencoded",
		Fields: []view.Node{
			view.Section{
				Tag: view.SectionDiv,
				Children: []view.Node{
					view.Field{Name: "f", Label: "F", Type: view.FieldFile},
				},
			},
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `enctype="application/x-www-form-urlencoded"`) {
		t.Fatalf("explicit enctype lost for nested FieldFile\n got: %s", got)
	}
	if strings.Contains(got, `enctype="multipart/form-data"`) {
		t.Fatalf("auto-detect overrode explicit Enctype on nested FieldFile\n got: %s", got)
	}
}

// -----------------------------------------------------------------------------
// G4: view.Field.Multiple.
// -----------------------------------------------------------------------------

func TestRenderFieldFileMultiple(t *testing.T) {
	// Property: FieldFile + Multiple=true emits the `multiple`
	// attribute. Drives the multi-invoice-attachment case.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:     "files",
		Label:    "Files",
		Type:     view.FieldFile,
		Multiple: true,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(buf.String(), " multiple") {
		t.Fatalf("missing multiple attr\n got: %s", buf.String())
	}
}

func TestRenderFieldSelectMultiple(t *testing.T) {
	// Property: FieldSelect + Multiple=true emits the `multiple`
	// attribute on <select>.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:     "tags",
		Label:    "Tags",
		Type:     view.FieldSelect,
		Multiple: true,
		Options:  []view.SelectOption{{Value: "a", Label: "A"}},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(buf.String(), " multiple") {
		t.Fatalf("missing multiple attr\n got: %s", buf.String())
	}
}

func TestRenderFieldMultipleNoOpOnTextField(t *testing.T) {
	// Property: Multiple is silently a no-op on Field types that
	// don't honor it (text/email/etc.) — no error, no leaked attr.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:     "n",
		Label:    "N",
		Type:     view.FieldText,
		Multiple: true,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if strings.Contains(buf.String(), " multiple") {
		t.Fatalf("multiple leaked onto FieldText\n got: %s", buf.String())
	}
}

func TestRenderFieldMultipleOmittedWhenFalse(t *testing.T) {
	// Property: Multiple=false (default) omits the attribute.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:  "f",
		Label: "F",
		Type:  view.FieldFile,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if strings.Contains(buf.String(), " multiple") {
		t.Fatalf("unexpected multiple attr\n got: %s", buf.String())
	}
}

func TestRenderFieldSelectSelectSize(t *testing.T) {
	// Property: FieldSelect + SelectSize > 0 emits size="N" on <select>.
	// Closes #1928: multi-select listboxes need an explicit size so the
	// browser renders them as a scrollable list rather than a collapsed
	// dropdown.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:       "tags",
		Label:      "Tags",
		Type:       view.FieldSelect,
		Multiple:   true,
		SelectSize: 5,
		Options:    []view.SelectOption{{Value: "a", Label: "A"}},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `size="5"`) {
		t.Fatalf("missing size=5\n got: %s", got)
	}
}

func TestRenderFieldSelectSizeZeroOmitted(t *testing.T) {
	// Property: SelectSize == 0 (default) omits the size attribute so
	// single-select FieldSelect keeps its collapsed-dropdown appearance.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:    "s",
		Label:   "S",
		Type:    view.FieldSelect,
		Options: []view.SelectOption{{Value: "x", Label: "X"}},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, ` size=`) {
		t.Fatalf("unexpected size attr\n got: %s", got)
	}
}

func TestRenderFieldSelectHelperText(t *testing.T) {
	// Property: FieldSelect + HelperText non-empty emits a <p> with the
	// field-helper-text semantic class below the <select> and above any
	// Errors. Closes #1928: multi-select fields need visible guidance
	// ("Hold Ctrl/Cmd to select multiple items").
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:       "tags",
		Label:      "Tags",
		Type:       view.FieldSelect,
		HelperText: "Hold Ctrl to select multiple",
		Options:    []view.SelectOption{{Value: "a", Label: "A"}},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `field-helper-text`) {
		t.Fatalf("missing field-helper-text class\n got: %s", got)
	}
	if !strings.Contains(got, "Hold Ctrl to select multiple") {
		t.Fatalf("missing helper text content\n got: %s", got)
	}
	// HelperText must appear AFTER </select> (below the input).
	selectEnd := strings.Index(got, "</select>")
	helperStart := strings.Index(got, "field-helper-text")
	if selectEnd < 0 || helperStart < 0 || helperStart < selectEnd {
		t.Fatalf("field-helper-text must appear after </select>; got: %s", got)
	}
}

func TestRenderFieldSelectHelperTextEmptyOmitted(t *testing.T) {
	// Property: empty HelperText emits nothing extra (backward-compat
	// with pre-#1928 callers that don't set HelperText).
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:    "s",
		Label:   "S",
		Type:    view.FieldSelect,
		Options: []view.SelectOption{{Value: "x", Label: "X"}},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, "field-helper-text") {
		t.Fatalf("unexpected field-helper-text in output\n got: %s", got)
	}
}

func TestRenderFieldSelectHelperTextIsHTMLEscaped(t *testing.T) {
	// Property: HelperText is HTML-escaped so XSS is impossible.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:       "s",
		Label:      "S",
		Type:       view.FieldSelect,
		HelperText: `Use "Ctrl+Click" to <select> many`,
		Options:    []view.SelectOption{{Value: "x", Label: "X"}},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	// HTML-escaped: < → &lt; > → &gt; " → &#34; (html/template escaping)
	if strings.Contains(got, "<select> many") {
		t.Fatalf("HelperText not HTML-escaped\n got: %s", got)
	}
	if !strings.Contains(got, "&lt;select&gt;") {
		t.Fatalf("expected HTML-escaped HelperText\n got: %s", got)
	}
}

// ─── #2137: HelperText for non-select field types ─────────────────────────────

// TestRenderFieldTextareaHelperText asserts that HelperText is emitted for
// FieldTextarea — closes #2137 (HelperText was previously only wired in the
// FieldSelect arm).
func TestRenderFieldTextareaHelperText(t *testing.T) {
	// Property: FieldTextarea + HelperText non-empty emits a <p class="field-helper-text …">
	// below the <textarea> and before any errors.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:       "bio",
		Label:      "Bio",
		Type:       view.FieldTextarea,
		HelperText: "Max 500 characters",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, "field-helper-text") {
		t.Fatalf("missing field-helper-text class for FieldTextarea\n got: %s", got)
	}
	if !strings.Contains(got, "Max 500 characters") {
		t.Fatalf("missing helper text content for FieldTextarea\n got: %s", got)
	}
	// HelperText must appear AFTER </textarea>.
	textareaEnd := strings.Index(got, "</textarea>")
	helperStart := strings.Index(got, "field-helper-text")
	if textareaEnd < 0 || helperStart < 0 || helperStart < textareaEnd {
		t.Fatalf("field-helper-text must appear after </textarea>; got: %s", got)
	}
}

// TestRenderFieldFileHelperText asserts that HelperText is emitted for
// FieldFile — part of #2137.
func TestRenderFieldFileHelperText(t *testing.T) {
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:       "avatar",
		Label:      "Avatar",
		Type:       view.FieldFile,
		HelperText: "PNG or JPG up to 5 MB",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, "field-helper-text") {
		t.Fatalf("missing field-helper-text class for FieldFile\n got: %s", got)
	}
	if !strings.Contains(got, "PNG or JPG up to 5 MB") {
		t.Fatalf("missing helper text content for FieldFile\n got: %s", got)
	}
}

// TestRenderFieldCheckboxHelperText asserts that HelperText is emitted for
// FieldCheckbox — part of #2137.
func TestRenderFieldCheckboxHelperText(t *testing.T) {
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:       "agree",
		Label:      "I agree",
		Type:       view.FieldCheckbox,
		HelperText: "Required to continue",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, "field-helper-text") {
		t.Fatalf("missing field-helper-text class for FieldCheckbox\n got: %s", got)
	}
	if !strings.Contains(got, "Required to continue") {
		t.Fatalf("missing helper text content for FieldCheckbox\n got: %s", got)
	}
}

// TestRenderFieldRangeHelperText asserts that HelperText is emitted for
// FieldRange — part of #2137.
func TestRenderFieldRangeHelperText(t *testing.T) {
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:       "volume",
		Label:      "Volume",
		Type:       view.FieldRange,
		Min:        "0",
		Max:        "100",
		HelperText: "Drag to set volume",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, "field-helper-text") {
		t.Fatalf("missing field-helper-text class for FieldRange\n got: %s", got)
	}
	if !strings.Contains(got, "Drag to set volume") {
		t.Fatalf("missing helper text content for FieldRange\n got: %s", got)
	}
}

// TestRenderFieldRadioHelperText asserts that HelperText is emitted for
// FieldRadio — part of #2137.
func TestRenderFieldRadioHelperText(t *testing.T) {
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:       "size",
		Label:      "Size",
		Type:       view.FieldRadio,
		HelperText: "Choose one",
		Options: []view.SelectOption{
			{Value: "s", Label: "Small"},
			{Value: "m", Label: "Medium"},
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, "field-helper-text") {
		t.Fatalf("missing field-helper-text class for FieldRadio\n got: %s", got)
	}
	if !strings.Contains(got, "Choose one") {
		t.Fatalf("missing helper text content for FieldRadio\n got: %s", got)
	}
}

// TestRenderFieldTextHelperText asserts that HelperText is emitted for
// the default-text path (FieldText) — part of #2137.
func TestRenderFieldTextHelperText(t *testing.T) {
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:       "username",
		Label:      "Username",
		Type:       view.FieldText,
		HelperText: "3–20 characters, letters and numbers only",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, "field-helper-text") {
		t.Fatalf("missing field-helper-text class for FieldText\n got: %s", got)
	}
	if !strings.Contains(got, "3–20 characters") {
		t.Fatalf("missing helper text content for FieldText\n got: %s", got)
	}
}

// TestRenderFieldHelperTextHTMLEscaped_NonSelect checks that HelperText is
// HTML-escaped in non-select field arms (same property as the FieldSelect
// test, applied to FieldTextarea to ensure the shared writeFieldHelperText
// helper escapes consistently). Part of #2137.
func TestRenderFieldHelperTextHTMLEscaped_NonSelect(t *testing.T) {
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:       "note",
		Label:      "Note",
		Type:       view.FieldTextarea,
		HelperText: `Use <em>markdown</em> and "quotes"`,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, "<em>markdown</em>") {
		t.Fatalf("HelperText not HTML-escaped in FieldTextarea\n got: %s", got)
	}
	if !strings.Contains(got, "&lt;em&gt;") {
		t.Fatalf("expected HTML-escaped HelperText in FieldTextarea\n got: %s", got)
	}
}

// -----------------------------------------------------------------------------
// G5: view.SVG.Attrs.
// -----------------------------------------------------------------------------

func TestRenderSVGAttrs(t *testing.T) {
	// Property: SVG.Attrs entries render as ` key="value"` after
	// Class, in alphabetical key order. Drives the viewBox / xmlns /
	// fill / aria-hidden cases.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.SVG{
		Class: "w-5 h-5",
		Attrs: map[string]string{
			"viewBox":     "0 0 24 24",
			"xmlns":       "http://www.w3.org/2000/svg",
			"fill":        "none",
			"aria-hidden": "true",
		},
		Markup: `<path d="M3 12h18"/>`,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`class="w-5 h-5"`,
		`viewBox="0 0 24 24"`,
		`xmlns="http://www.w3.org/2000/svg"`,
		`fill="none"`,
		`aria-hidden="true"`,
		`<path d="M3 12h18"/>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
}

func TestRenderSVGEmptyAttrsOmitsExtraAttrs(t *testing.T) {
	// Property: empty / nil Attrs produces no extra attributes
	// (backward-compat).
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.SVG{
		Class:  "w-5 h-5",
		Markup: `<path/>`,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if got != `<svg class="w-5 h-5"><path/></svg>` {
		t.Fatalf("unexpected output\n got: %s", got)
	}
}

// -----------------------------------------------------------------------------
// G6: HTMXBehavior extended fields (Confirm/Vals/Boost/Indicator/
// Encoding/Sync/Disinherit).
// -----------------------------------------------------------------------------

func TestRenderHTMXBehaviorExtendedFields(t *testing.T) {
	// Property: each new HTMXBehavior field renders as the matching
	// hx-* attribute when set; emit order matches the struct field
	// order so fixtures stay byte-stable.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Button{
		Kind:  view.ButtonAction,
		Label: "Delete",
		Behavior: view.HTMXBehavior{
			Delete:     "/x",
			Confirm:    "Sure?",
			Vals:       `{"id":1}`,
			Boost:      true,
			Indicator:  "#spinner",
			Encoding:   "multipart/form-data",
			Sync:       "this:abort",
			Disinherit: "*",
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`hx-delete="/x"`,
		`hx-confirm="Sure?"`,
		`hx-indicator="#spinner"`,
		`hx-encoding="multipart/form-data"`,
		`hx-sync="this:abort"`,
		`hx-disinherit="*"`,
		`hx-boost="true"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
	// hx-vals embeds a JSON literal whose `"` characters are escaped
	// for the attribute context, so a literal substring match would
	// be brittle. Match the attribute key only and verify the JSON
	// payload survived in escaped form.
	if !strings.Contains(got, `hx-vals=`) {
		t.Errorf("missing hx-vals\n got: %s", got)
	}
	if !strings.Contains(got, `id`) {
		t.Errorf("hx-vals JSON payload missing\n got: %s", got)
	}
}

func TestRenderHTMXBehaviorBoostOnly(t *testing.T) {
	// Property: Boost=true alone emits hx-boost="true" — the other
	// hx-* attrs stay absent. Pins the canonical encoding of a
	// boolean htmx attribute.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Link{
		Href:     "/x",
		Label:    "X",
		Behavior: view.HTMXBehavior{Boost: true},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `hx-boost="true"`) {
		t.Fatalf("missing hx-boost\n got: %s", got)
	}
	for _, banned := range []string{`hx-get`, `hx-post`, `hx-confirm`, `hx-vals`} {
		if strings.Contains(got, banned) {
			t.Errorf("unexpected %q\n got: %s", banned, got)
		}
	}
}

func TestRenderHTMXBehaviorBoostFalseOmitted(t *testing.T) {
	// Property: Boost=false (zero) omits the attribute.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Link{
		Href:     "/x",
		Label:    "X",
		Behavior: view.HTMXBehavior{Get: "/x"},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if strings.Contains(buf.String(), `hx-boost`) {
		t.Fatalf("unexpected hx-boost on Boost=false\n got: %s", buf.String())
	}
}

func TestHTMXBehaviorIsZeroExtendedFields(t *testing.T) {
	// Property: IsZero covers every field — setting any one of the
	// new fields makes IsZero return false (renderer would otherwise
	// short-circuit and the new attrs would never emit).
	cases := []view.HTMXBehavior{
		{Confirm: "?"},
		{Vals: "{}"},
		{Boost: true},
		{Indicator: "#x"},
		{Encoding: "x"},
		{Sync: "x"},
		{Disinherit: "x"},
	}
	for i, b := range cases {
		if b.IsZero() {
			t.Errorf("case %d: expected IsZero=false, got true", i)
		}
	}
	if !(view.HTMXBehavior{}).IsZero() {
		t.Errorf("zero value should be IsZero")
	}
}

// -----------------------------------------------------------------------------
// G7: SectionButton whitelist entry.
// -----------------------------------------------------------------------------

func TestRenderSectionButtonTag(t *testing.T) {
	// Property: SectionButton renders as <button>...</button> with
	// optional Class / ID / Attrs, mirroring every other Section
	// shape. Drives the "I need a <button> with arbitrary
	// `@click` Alpine attrs but no Hexago Button semantics" case.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Section{
		Tag:   view.SectionButton,
		Class: "btn",
		Attrs: map[string]string{"@click": "open=!open"},
		Children: []view.Node{
			view.Text{Value: "Toggle"},
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`<button`,
		`class="btn"`,
		`@click=`,
		`Toggle`,
		`</button>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
}

// -----------------------------------------------------------------------------
// G8: view.Modal — <dialog> primitive.
// -----------------------------------------------------------------------------

func TestRenderModalClosed(t *testing.T) {
	// Property: Modal emits <dialog> with id/class but no `open`
	// attribute when Open=false (browser-default closed state).
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Modal{
		ID:    "confirm",
		Class: "modal",
		Children: []view.Node{
			view.Heading{Level: 2, Text: "Sure?"},
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	wantClass := `class="` + htmltmpl.DefaultModalClass + ` modal"`
	for _, want := range []string{
		`<dialog`,
		`id="confirm"`,
		wantClass,
		`<h2>Sure?</h2>`,
		`</dialog>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
	if strings.Contains(got, " open") {
		t.Errorf("unexpected open attr\n got: %s", got)
	}
}

func TestRenderModalOpen(t *testing.T) {
	// Property: Open=true emits data-open="true" and a companion showModal()
	// script — NOT the boolean `open` attribute — so the browser promotes the
	// dialog to the top layer with native focus-trap / backdrop / ESC. Closes #2664.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Modal{
		ID:   "x",
		Open: true,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, " open>") || strings.Contains(got, " open\n") {
		t.Fatalf("must NOT emit boolean open attr (non-modal)\n got: %s", got)
	}
	if !strings.Contains(got, `data-open="true"`) {
		t.Fatalf("missing data-open marker\n got: %s", got)
	}
	if !strings.Contains(got, "showModal()") {
		t.Fatalf("missing showModal() companion script\n got: %s", got)
	}
}

func TestRenderModalEmpty(t *testing.T) {
	// Property: zero-value Modal emits <dialog class="{Tier-2 default}"
	// aria-modal="true"></dialog> — no id, no open, no children, but the
	// class attribute always carries the Tier-2 modal panel default and
	// aria-modal="true" is always emitted for legacy AT (Closes #2800).
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Modal{}); err != nil {
		t.Fatalf("render: %v", err)
	}
	want := `<dialog class="` + htmltmpl.DefaultModalClass + `" aria-modal="true"></dialog>`
	if buf.String() != want {
		t.Fatalf("got %q want %q", buf.String(), want)
	}
}

// -----------------------------------------------------------------------------
// G9: Field.Pattern / MinLength / MaxLength validation attrs.
// -----------------------------------------------------------------------------

func TestRenderFieldTextValidation(t *testing.T) {
	// Property: Pattern / MinLength / MaxLength emit on text-shaped
	// inputs (text/email/password) when set.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:      "user",
		Label:     "User",
		Type:      view.FieldText,
		Pattern:   `[a-z0-9]+`,
		MinLength: 3,
		MaxLength: 20,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`pattern="[a-z0-9]+"`,
		`minlength="3"`,
		`maxlength="20"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
}

func TestRenderFieldTextareaValidation(t *testing.T) {
	// Property: textarea honors MinLength / MaxLength too. Pattern
	// is only meaningful for text-shaped inputs but we don't error
	// — render permissively.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:      "bio",
		Label:     "Bio",
		Type:      view.FieldTextarea,
		MinLength: 10,
		MaxLength: 500,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`minlength="10"`,
		`maxlength="500"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
}

func TestRenderFieldValidationOmittedWhenZero(t *testing.T) {
	// Property: empty Pattern / zero MinLength / zero MaxLength emit
	// nothing. Backward-compat for pre-#427 callers.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name: "n", Label: "N", Type: view.FieldText,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, banned := range []string{`pattern=`, `minlength=`, `maxlength=`} {
		if strings.Contains(got, banned) {
			t.Errorf("unexpected %q\n got: %s", banned, got)
		}
	}
}

// -----------------------------------------------------------------------------
// G10: view.Datalist + Field.ListID.
// -----------------------------------------------------------------------------

func TestRenderDatalist(t *testing.T) {
	// Property: Datalist emits <datalist id=...><option ...></datalist>.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Datalist{
		ID: "vendors",
		Options: []view.DatalistOption{
			{Value: "Acme"},
			{Value: "Initech", Label: "Initech Corp."},
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`<datalist`,
		`id="vendors"`,
		`<option value="Acme">`,
		`<option value="Initech" label="Initech Corp.">`,
		`</datalist>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
}

func TestRenderDatalistEmpty(t *testing.T) {
	// Property: zero-value Datalist emits a bare <datalist></datalist>.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Datalist{}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if buf.String() != `<datalist></datalist>` {
		t.Fatalf("got %q want <datalist></datalist>", buf.String())
	}
}

func TestRenderFieldListID(t *testing.T) {
	// Property: Field.ListID emits list="..." attribute on the
	// rendered input.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:   "vendor",
		Label:  "Vendor",
		Type:   view.FieldText,
		ListID: "vendors",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(buf.String(), `list="vendors"`) {
		t.Fatalf("missing list attr\n got: %s", buf.String())
	}
}

func TestRenderFieldListIDOmittedWhenEmpty(t *testing.T) {
	// Property: empty ListID emits nothing.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name: "n", Label: "N", Type: view.FieldText,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if strings.Contains(buf.String(), `list=`) {
		t.Fatalf("unexpected list attr\n got: %s", buf.String())
	}
}

// -----------------------------------------------------------------------------
// G11: view.Image.
// -----------------------------------------------------------------------------

func TestRenderImage(t *testing.T) {
	// Property: Image emits <img> with src/alt + optional
	// class/width/height/loading + Attrs map.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Image{
		Src:     "/img/avatar.png",
		Alt:     "Avatar",
		Class:   "rounded-full",
		Width:   64,
		Height:  64,
		Loading: "lazy",
		Attrs:   map[string]string{"decoding": "async"},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`<img`,
		`src="/img/avatar.png"`,
		`alt="Avatar"`,
		`class="rounded-full"`,
		`width="64"`,
		`height="64"`,
		`loading="lazy"`,
		`decoding="async"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
}

func TestRenderImageMinimal(t *testing.T) {
	// Property: Image with only Src+Alt emits exactly those (alt is
	// always emitted even when empty for accessibility tooling).
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Image{
		Src: "/x.png",
		Alt: "X",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if got != `<img src="/x.png" alt="X">` {
		t.Fatalf("got %q want <img src=\"/x.png\" alt=\"X\">", got)
	}
}

// -----------------------------------------------------------------------------
// G12: Heading.Children + Attrs.
// -----------------------------------------------------------------------------

func TestRenderHeadingChildren(t *testing.T) {
	// Property: Heading.Children non-empty emits each child between
	// <hN>...</hN> and IGNORES Text.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Heading{
		Level: 2,
		Text:  "should not appear",
		Class: "flex items-center",
		Children: []view.Node{
			view.SVG{Class: "w-5 h-5", Markup: `<path/>`},
			view.Text{Value: "Section title"},
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`<h2`,
		`class="flex items-center"`,
		`<svg`,
		`Section title`,
		`</h2>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
	if strings.Contains(got, "should not appear") {
		t.Errorf("Text leaked when Children set\n got: %s", got)
	}
}

func TestRenderHeadingTextFallback(t *testing.T) {
	// Property: pre-#427 callers (Text only) keep producing the same
	// output. Backward-compat pin.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Heading{
		Level: 1,
		Text:  "Hello",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if buf.String() != `<h1>Hello</h1>` {
		t.Fatalf("got %q want <h1>Hello</h1>", buf.String())
	}
}

func TestRenderHeadingAttrs(t *testing.T) {
	// Property: Heading.Attrs entries render after Class, in
	// alphabetical key order.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Heading{
		Level: 1,
		Text:  "X",
		Attrs: map[string]string{"id": "page-title", "data-stable": "1"},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`data-stable="1"`,
		`id="page-title"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
}

// -----------------------------------------------------------------------------
// G13: view.Avatar.
// -----------------------------------------------------------------------------

func TestRenderAvatarInitials(t *testing.T) {
	// Property: Avatar with empty ImageURL emits a <div> with the
	// default circle-styling classes plus the Initials as element
	// text. role="img" + aria-label expose the avatar as a labelled
	// image to AT (closes #1917).
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Avatar{
		Initials: "AB",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`<div`,
		`rounded-full`,
		`bg-gray-300`,
		`role="img"`,
		`aria-label="AB"`,
		`>AB</div>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
}

func TestRenderAvatarImage(t *testing.T) {
	// Property: Avatar with non-empty ImageURL emits an <img>.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Avatar{
		Initials: "AB",
		ImageURL: "/u/ab.png",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`<img`,
		`rounded-full`,
		`src="/u/ab.png"`,
		`alt="AB"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
}

func TestRenderAvatarCustomClass(t *testing.T) {
	// Property: Avatar.Class is appended to the default classes.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Avatar{
		Initials: "AB",
		Class:    "w-16 h-16",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `rounded-full`) || !strings.Contains(got, `w-16 h-16`) {
		t.Fatalf("expected default + custom class\n got: %s", got)
	}
}

// -----------------------------------------------------------------------------
// G15: view.Accordion (issue #439).
// -----------------------------------------------------------------------------

func TestRenderAccordionEmpty(t *testing.T) {
	// Property: zero-value Accordion emits a bare <div></div> wrapper.
	// Callers can wire Accordion unconditionally and rely on the
	// renderer to skip the <details> markup when there's nothing to
	// show.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Accordion{}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if got != `<div></div>` {
		t.Fatalf("expected bare wrapper\n got: %s", got)
	}
}

func TestRenderAccordionSingleClosed(t *testing.T) {
	// Property: a single closed item emits <details name="..."><summary>...</summary>BODY</details>
	// without the `open` attribute. The name= attribute is now always emitted for
	// exclusive-open grouping (HTML5 named <details> accordion). Closes #2702.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Accordion{
		Items: []view.AccordionItem{
			{Title: "Vendor A", Body: []view.Node{view.Text{Value: "line"}}},
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`<details name="accordion-9aefb194">`,
		`<summary>Vendor A</summary>`,
		`line`,
		`</details>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
	if strings.Contains(got, `<details open`) {
		t.Errorf("unexpected `open` attribute\n got: %s", got)
	}
}

func TestRenderAccordionOpenByDefault(t *testing.T) {
	// Property: OpenByDefault=true emits <details name="..." open>. Closes #2702.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Accordion{
		Items: []view.AccordionItem{
			{Title: "A", Body: []view.Node{view.Text{Value: "x"}}, OpenByDefault: true},
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `<details name="accordion-c00b4d3c" open>`) {
		t.Fatalf("missing `<details name=\"accordion-c00b4d3c\" open>`\n got: %s", got)
	}
}

func TestRenderAccordionTitleEscaped(t *testing.T) {
	// Property: AccordionItem.Title is HTML-escaped — it's plain text,
	// not markup. Pins the security contract.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Accordion{
		Items: []view.AccordionItem{
			{Title: `<script>alert(1)</script>`, Body: []view.Node{view.Text{Value: "ok"}}},
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, `<script>`) {
		t.Fatalf("Title was not escaped — XSS risk\n got: %s", got)
	}
	if !strings.Contains(got, `&lt;script&gt;`) {
		t.Fatalf("expected escaped Title\n got: %s", got)
	}
}

func TestRenderAccordionWithClassAndAttrs(t *testing.T) {
	// Property: Class lands on the wrapper; Attrs follow in alpha key
	// order (deterministic byte-stable output).
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Accordion{
		Class: "divide-y",
		Attrs: map[string]string{
			"x-data":     "{open:false}",
			"aria-label": "Vendor breakdown",
		},
		Items: []view.AccordionItem{
			{Title: "T", Body: []view.Node{view.Text{Value: "b"}}},
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`class="divide-y"`,
		`aria-label="Vendor breakdown"`,
		`x-data="{open:false}"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
	// Alphabetical order: aria-label before x-data.
	ariaIdx := strings.Index(got, `aria-label="Vendor breakdown"`)
	xDataIdx := strings.Index(got, `x-data="{open:false}"`)
	if ariaIdx < 0 || xDataIdx < 0 || ariaIdx > xDataIdx {
		t.Errorf("Attrs not in alphabetical order\n got: %s", got)
	}
}

func TestRenderAccordionNestedBody(t *testing.T) {
	// Property: arbitrary Node children can live in Body — accordion is
	// a layout primitive, not a leaf. Headings, lists, even nested
	// Sections all render correctly.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Accordion{
		Items: []view.AccordionItem{
			{
				Title: "Group",
				Body: []view.Node{
					view.Heading{Level: 4, Text: "subhead"},
					view.List{Items: []view.Node{view.Text{Value: "x"}, view.Text{Value: "y"}}},
				},
			},
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{`<h4>subhead</h4>`, `<ul class="entity-list"><li>x</li><li>y</li></ul>`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
}

func TestRenderAccordionMultipleItemsOrder(t *testing.T) {
	// Property: Items render in slice order (not Go map order — they're
	// a slice). Pins the determinism contract.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Accordion{
		Items: []view.AccordionItem{
			{Title: "First", Body: []view.Node{view.Text{Value: "1"}}, OpenByDefault: true},
			{Title: "Second", Body: []view.Node{view.Text{Value: "2"}}},
			{Title: "Third", Body: []view.Node{view.Text{Value: "3"}}},
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	firstIdx := strings.Index(got, `<summary>First</summary>`)
	secondIdx := strings.Index(got, `<summary>Second</summary>`)
	thirdIdx := strings.Index(got, `<summary>Third</summary>`)
	if firstIdx < 0 || secondIdx < 0 || thirdIdx < 0 {
		t.Fatalf("missing one or more summaries\n got: %s", got)
	}
	if firstIdx >= secondIdx || secondIdx >= thirdIdx {
		t.Errorf("Items not in declared order\n got: %s", got)
	}
}

// -----------------------------------------------------------------------------
// Field.Errors: server-side validation feedback rendered below the input.
// -----------------------------------------------------------------------------

func TestRenderFieldErrors(t *testing.T) {
	// Property: non-empty Errors renders <ul id="{name}-errors class="field-errors">
	// with each entry as <li> inside the label wrapper, after the input.
	// The input also emits aria-invalid="true" and aria-describedby="{name}-errors"
	// so screen readers associate the error list with the invalid input.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:   "email",
		Label:  "Email",
		Type:   view.FieldEmail,
		Errors: []string{"Required", "Must contain @"},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	want := `<label class="field block"><span class="` + htmltmpl.DefaultFieldLabelClass + `">Email</span><input type="email" name="email" autocomplete="email" class="field-input ` + htmltmpl.DefaultFieldInputClass + `" aria-invalid="true" aria-describedby="email-errors"><ul id="email-errors" class="field-errors ` + htmltmpl.DefaultFieldErrorListClass + `"><li>Required</li><li>Must contain @</li></ul></label>`
	if got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

func TestRenderFieldErrorsEmpty(t *testing.T) {
	// Property: empty Errors emits nothing — back-compat with pre-#447
	// callers. No <ul class="field-errors"> in output.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:  "title",
		Label: "Title",
		Type:  view.FieldText,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, "field-errors") {
		t.Errorf("expected no field-errors marker for empty Errors\n got: %s", got)
	}
}

func TestRenderFieldErrorsEscaped(t *testing.T) {
	// Property: error messages are HTML-escaped (defense against XSS via
	// server-side validation messages that include user input).
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:   "title",
		Label:  "Title",
		Type:   view.FieldText,
		Errors: []string{"a <b> & 'c'"},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `<li>a &lt;b&gt; &amp; &#39;c&#39;</li>`) {
		t.Errorf("expected error message escaped\n got: %s", got)
	}
}

func TestRenderFieldErrorsCheckbox(t *testing.T) {
	// Property: Errors render after the checkbox's label span, before
	// </label> — verifies the per-arm wiring isn't text-only.
	// The checkbox also emits aria-invalid="true" and aria-describedby
	// so screen readers associate the error list with the invalid field.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:   "agree",
		Label:  "Agree",
		Type:   view.FieldCheckbox,
		Errors: []string{"You must agree"},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	// aria-invalid and aria-describedby on the input
	if !strings.Contains(got, `aria-invalid="true"`) {
		t.Errorf("expected aria-invalid on checkbox with errors\n got: %s", got)
	}
	if !strings.Contains(got, `aria-describedby="agree-errors"`) {
		t.Errorf("expected aria-describedby on checkbox with errors\n got: %s", got)
	}
	// error list carries the id so aria-describedby resolves
	wantTrailing := `<ul id="agree-errors" class="field-errors ` + htmltmpl.DefaultFieldErrorListClass + `"><li>You must agree</li></ul></label>`
	if !strings.Contains(got, wantTrailing) {
		t.Errorf("expected errors inside checkbox label\n got: %s", got)
	}
}

func TestRenderFieldErrorsHidden(t *testing.T) {
	// Property: Errors on FieldHidden emit after the input (no label
	// wrapper). A hidden field with errors is a smell but the renderer
	// emits anyway so caller intent is preserved.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:   "csrf",
		Type:   view.FieldHidden,
		Value:  "x",
		Errors: []string{"Token expired"},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	wantSuffix := `<ul class="field-errors ` + htmltmpl.DefaultFieldErrorListClass + `"><li>Token expired</li></ul>`
	if !strings.HasSuffix(got, wantSuffix) {
		t.Errorf("expected errors trailing hidden input\n got: %s", got)
	}
}

// -----------------------------------------------------------------------------
// Field ARIA attributes — aria-required, aria-invalid, aria-describedby.
// -----------------------------------------------------------------------------

func TestRenderFieldARIARequired(t *testing.T) {
	// Property: Required=true emits aria-required="true" on the input so
	// screen reader / browser pairs that don't propagate the HTML5 `required`
	// boolean to the ARIA tree still announce the field as required.
	for _, tc := range []struct {
		name  string
		field view.Field
	}{
		{"text", view.Field{Name: "n", Label: "N", Type: view.FieldText, Required: true}},
		{"email", view.Field{Name: "n", Label: "N", Type: view.FieldEmail, Required: true}},
		{"password", view.Field{Name: "n", Label: "N", Type: view.FieldPassword, Required: true}},
		{"date", view.Field{Name: "n", Label: "N", Type: view.FieldDate, Required: true}},
		{"select", view.Field{Name: "n", Label: "N", Type: view.FieldSelect, Required: true}},
		{"textarea", view.Field{Name: "n", Label: "N", Type: view.FieldTextarea, Required: true}},
		{"file", view.Field{Name: "n", Label: "N", Type: view.FieldFile, Required: true}},
		{"checkbox", view.Field{Name: "n", Label: "N", Type: view.FieldCheckbox, Required: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			if err := renderFragmentVia(t, &buf, tc.field); err != nil {
				t.Fatalf("render: %v", err)
			}
			got := buf.String()
			if !strings.Contains(got, `aria-required="true"`) {
				t.Errorf("expected aria-required=\"true\" for Required field\n got: %s", got)
			}
		})
	}
}

func TestRenderFieldARIARequiredOmittedWhenFalse(t *testing.T) {
	// Property: Required=false (the zero value) emits no aria-required attribute.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name: "q", Label: "Q", Type: view.FieldText,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if strings.Contains(buf.String(), "aria-required") {
		t.Errorf("unexpected aria-required on non-required field\n got: %s", buf.String())
	}
}

func TestRenderFieldARIAInvalidAndDescribedby(t *testing.T) {
	// Property: Errors non-empty emits aria-invalid="true" and
	// aria-describedby="{name}-errors" on the input; the error list carries
	// id="{name}-errors" so the browser can resolve the cross-reference.
	for _, tc := range []struct {
		name  string
		field view.Field
	}{
		{"text", view.Field{Name: "city", Label: "City", Type: view.FieldText, Errors: []string{"Required"}}},
		{"email", view.Field{Name: "city", Label: "City", Type: view.FieldEmail, Errors: []string{"Required"}}},
		{"textarea", view.Field{Name: "city", Label: "City", Type: view.FieldTextarea, Errors: []string{"Required"}}},
		{"select", view.Field{Name: "city", Label: "City", Type: view.FieldSelect, Errors: []string{"Required"}}},
		{"file", view.Field{Name: "city", Label: "City", Type: view.FieldFile, Errors: []string{"Required"}}},
		{"checkbox", view.Field{Name: "city", Label: "City", Type: view.FieldCheckbox, Errors: []string{"Required"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			if err := renderFragmentVia(t, &buf, tc.field); err != nil {
				t.Fatalf("render: %v", err)
			}
			got := buf.String()
			if !strings.Contains(got, `aria-invalid="true"`) {
				t.Errorf("expected aria-invalid=\"true\" for field with errors\n got: %s", got)
			}
			if !strings.Contains(got, `aria-describedby="city-errors"`) {
				t.Errorf("expected aria-describedby=\"city-errors\"\n got: %s", got)
			}
			if !strings.Contains(got, `id="city-errors"`) {
				t.Errorf("expected id=\"city-errors\" on error list\n got: %s", got)
			}
		})
	}
}

func TestRenderFieldHiddenOmitsARIA(t *testing.T) {
	// Property: FieldHidden never emits aria-* attributes (no label wrapper,
	// never focused by users). Errors still render as the bare <ul> (with no
	// id attr) — the caller can't see them but intent is preserved.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:   "csrf",
		Type:   view.FieldHidden,
		Value:  "tok",
		Errors: []string{"expired"},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, "aria-") {
		t.Errorf("FieldHidden must not emit ARIA attributes\n got: %s", got)
	}
	// Error list still present but without id= (no describedby partner)
	if !strings.Contains(got, `class="field-errors `+htmltmpl.DefaultFieldErrorListClass+`"`) {
		t.Errorf("expected field-errors class on hidden errors\n got: %s", got)
	}
}

// -----------------------------------------------------------------------------
// Button.AriaLabel and Link.AriaLabel.
// -----------------------------------------------------------------------------

func TestRenderButtonAriaLabel(t *testing.T) {
	// Property: non-empty AriaLabel emits aria-label="..." after the
	// transport attrs.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Button{
		Label:     "X",
		Kind:      view.ButtonAction,
		AriaLabel: "Close",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `aria-label="Close"`) {
		t.Errorf("expected aria-label\n got: %s", got)
	}
}

func TestRenderButtonAriaLabelOmittedWhenEmpty(t *testing.T) {
	// Property: empty AriaLabel emits no aria-label attribute.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Button{
		Label: "Save",
		Kind:  view.ButtonSubmit,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, "aria-label") {
		t.Errorf("expected no aria-label for empty AriaLabel\n got: %s", got)
	}
}

func TestRenderLinkAriaLabel(t *testing.T) {
	// Property: non-empty AriaLabel on Link emits aria-label="..." on
	// the anchor.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Link{
		Href:      "/help",
		Label:     "?",
		AriaLabel: "Open help",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `aria-label="Open help"`) {
		t.Errorf("expected aria-label\n got: %s", got)
	}
}

func TestRenderLinkAriaLabelEscaped(t *testing.T) {
	// Property: AriaLabel value is HTML-escaped for the double-quoted
	// attribute context.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Link{
		Href:      "/x",
		Label:     "x",
		AriaLabel: `a "b" & <c>`,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `aria-label="a &#34;b&#34; &amp; &lt;c&gt;"`) {
		t.Errorf("expected escaped aria-label\n got: %s", got)
	}
}

// -----------------------------------------------------------------------------
// Section.Role: ARIA landmark / widget role.
// -----------------------------------------------------------------------------

func TestRenderSectionRole(t *testing.T) {
	// Property: Section.Role emits role="..." after id, before Attrs.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Section{
		Tag:      view.SectionDiv,
		Class:    "search",
		Role:     view.RoleSearch,
		Children: []view.Node{view.Text{Value: "x"}},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	want := `<div class="search" role="search">x</div>`
	if got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

func TestRenderSectionRoleEmpty(t *testing.T) {
	// Property: empty Role emits no role attribute — back-compat.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Section{
		Tag:      view.SectionDiv,
		Children: []view.Node{view.Text{Value: "x"}},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, "role=") {
		t.Errorf("expected no role= for empty Role\n got: %s", got)
	}
}

// -----------------------------------------------------------------------------
// Image.Srcset: typed promotion from Attrs["srcset"].
// -----------------------------------------------------------------------------

func TestRenderImageSrcset(t *testing.T) {
	// Property: non-empty Srcset emits srcset="..." after loading.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Image{
		Src:    "/img.png",
		Alt:    "X",
		Srcset: "/img.png 1x, /img@2x.png 2x",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	// Note: safeSrcset always tokenises every candidate (no fast-path shortcut
	// — see issue #2949), which normalises inter-candidate whitespace: the
	// space after the comma separator is consumed by TrimSpace. The semantic
	// srcset content (URLs + descriptors) is preserved; only the cosmetic
	// intra-list whitespace changes.
	want := `<img src="/img.png" alt="X" srcset="/img.png 1x,/img@2x.png 2x">`
	if got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

func TestRenderImageSrcsetWinsOverAttrs(t *testing.T) {
	// Property: when both typed Srcset and Attrs["srcset"] are set, the
	// typed field wins and the Attrs entry is dropped — single srcset
	// in output, no double-emission.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Image{
		Src:    "/img.png",
		Alt:    "X",
		Srcset: "/typed.png 1x",
		Attrs:  map[string]string{"srcset": "/attrs.png 1x", "decoding": "async"},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if strings.Count(got, "srcset=") != 1 {
		t.Errorf("expected exactly one srcset attr\n got: %s", got)
	}
	if !strings.Contains(got, `srcset="/typed.png 1x"`) {
		t.Errorf("expected typed srcset to win\n got: %s", got)
	}
	if strings.Contains(got, "/attrs.png") {
		t.Errorf("expected Attrs srcset entry to be dropped\n got: %s", got)
	}
	// Other Attrs entries still emit.
	if !strings.Contains(got, `decoding="async"`) {
		t.Errorf("expected other Attrs entries to still emit\n got: %s", got)
	}
}

func TestRenderImageSrcsetBackCompatAttrs(t *testing.T) {
	// Property: pre-#451 callers that wired srcset via Attrs["srcset"]
	// (no typed Srcset) keep producing the same output.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Image{
		Src:   "/img.png",
		Alt:   "X",
		Attrs: map[string]string{"srcset": "/img.png 1x"},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `srcset="/img.png 1x"`) {
		t.Errorf("expected Attrs srcset back-compat\n got: %s", got)
	}
}

// -----------------------------------------------------------------------------
// view.Icon: bounded Lucide icon enum.
// -----------------------------------------------------------------------------

func TestRenderIconDefault(t *testing.T) {
	// Property: default Size is 20; default class is "inline-block";
	// the matching Lucide path data is embedded. aria-hidden="true"
	// hides the decorative glyph from AT (closes #1916).
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Icon{Name: view.IconCheck}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`<svg`,
		`class="inline-block"`,
		`width="20" height="20"`,
		`viewBox="0 0 24 24"`,
		`stroke="currentColor"`,
		`aria-hidden="true"`,
		`<path d="M20 6 9 17l-5-5"/>`,
		`</svg>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q\n got: %s", want, got)
		}
	}
}

func TestRenderIconCustomSizeAndClass(t *testing.T) {
	// Property: Size sets width+height; Class appends to default.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Icon{
		Name:  view.IconHome,
		Size:  16,
		Class: "text-emerald-600 mr-2",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `class="inline-block text-emerald-600 mr-2"`) {
		t.Errorf("expected appended class\n got: %s", got)
	}
	if !strings.Contains(got, `width="16" height="16"`) {
		t.Errorf("expected size=16\n got: %s", got)
	}
}

func TestRenderIconUnknownName(t *testing.T) {
	// Property: unknown Name renders an empty <svg> fallback AND logs a
	// warning via slog so operators can catch typos in application logs
	// without breaking the page (issue #599).
	withSlogCapture(func(h *captureSlogHandler) {
		var buf bytes.Buffer
		if err := renderFragmentVia(t, &buf, view.Icon{Name: view.IconName("nope-not-a-real-icon")}); err != nil {
			t.Fatalf("render: %v", err)
		}
		got := buf.String()
		// Must emit <svg ...></svg> with no inner path.
		if !strings.HasPrefix(got, "<svg") || !strings.HasSuffix(got, "</svg>") {
			t.Fatalf("expected <svg></svg> shape\n got: %s", got)
		}
		if strings.Contains(got, "<path") {
			t.Errorf("expected no <path> for unknown icon\n got: %s", got)
		}
		// A slog Warn must have been emitted so the typo surfaces in logs.
		msgs := h.msgs()
		if len(msgs) == 0 {
			t.Errorf("expected slog.Warn for unknown icon name, got no log records")
		}
		found := false
		for _, m := range msgs {
			if strings.Contains(m, "unknown icon name") {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("slog warning must mention 'unknown icon name'; got msgs=%v", msgs)
		}
	})
}

func TestRenderIconEmptyName(t *testing.T) {
	// Property: zero-value IconName (empty string) is "unknown" — logs a
	// warning and falls back to empty <svg>. Makes view.Icon{} a diagnosable
	// no-op rather than a silent build-time landmine.
	withSlogCapture(func(h *captureSlogHandler) {
		var buf bytes.Buffer
		if err := renderFragmentVia(t, &buf, view.Icon{}); err != nil {
			t.Fatalf("render: %v", err)
		}
		got := buf.String()
		if strings.Contains(got, "<path") {
			t.Errorf("expected no <path> for empty IconName\n got: %s", got)
		}
		// Empty icon name is also unknown — a slog Warn must fire.
		if len(h.msgs()) == 0 {
			t.Errorf("expected slog.Warn for empty icon name, got no log records")
		}
	})
}

// -----------------------------------------------------------------------------
// view.PageMeta: SEO / OpenGraph / JSON-LD head block on Page.
// -----------------------------------------------------------------------------

func renderPageVia(t *testing.T, w io.Writer, n view.Node) error {
	t.Helper()
	return htmltmpl.New().RenderPage(context.Background(), w, n)
}

func TestRenderPageMetaNilEmitsNothingExtra(t *testing.T) {
	// Property: Page.Meta == nil emits a default viewport (closes #2685)
	// but no SEO / OpenGraph / twitter / canonical / JSON-LD tags.
	var buf bytes.Buffer
	if err := renderPageVia(t, &buf, view.Page{Title: "X"}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	// Viewport MUST be present as a fallback (#2685).
	if !strings.Contains(got, `name="viewport"`) {
		t.Errorf("expected fallback viewport for nil Meta\n got: %s", got)
	}
	// SEO / social / canonical tags must NOT appear (no PageMeta set).
	for _, marker := range []string{
		"og:title",
		"og:image",
		"og:type",
		"og:url",
		"twitter:",
		"name=\"description\"",
		"rel=\"canonical\"",
		"ld+json",
		"noindex",
	} {
		if strings.Contains(got, marker) {
			t.Errorf("expected no %q marker for nil Meta\n got: %s", marker, got)
		}
	}
}

func TestRenderPageMetaOGTitleAlwaysEmitsWhenMetaSet(t *testing.T) {
	// Property: Meta != nil always emits og:title; Meta.Title wins;
	// falls back to Page.Title.
	var buf bytes.Buffer
	if err := renderPageVia(t, &buf, view.Page{
		Title: "Page-Title",
		Meta:  &view.PageMeta{Title: "OG-Title"},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `<meta property="og:title" content="OG-Title">`) {
		t.Errorf("expected og:title to use Meta.Title\n got: %s", got)
	}

	buf.Reset()
	if err := renderPageVia(t, &buf, view.Page{
		Title: "Page-Title",
		Meta:  &view.PageMeta{},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got = buf.String()
	if !strings.Contains(got, `<meta property="og:title" content="Page-Title">`) {
		t.Errorf("expected og:title to fall back to Page.Title\n got: %s", got)
	}
}

func TestRenderPageMetaNoIndex(t *testing.T) {
	// Property: NoIndex emits <meta name="robots" content="noindex">.
	var buf bytes.Buffer
	if err := renderPageVia(t, &buf, view.Page{
		Title: "Internal",
		Meta:  &view.PageMeta{NoIndex: true},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `<meta name="robots" content="noindex">`) {
		t.Errorf("expected robots noindex\n got: %s", got)
	}
}

func TestRenderPageMetaJSONLD(t *testing.T) {
	// Property: JSONLD non-nil emits <script type="application/ld+json">
	// with the marshalled JSON.
	var buf bytes.Buffer
	if err := renderPageVia(t, &buf, view.Page{
		Title: "X",
		Meta: &view.PageMeta{
			JSONLD: map[string]string{"a": "b"},
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `<script type="application/ld+json">{"a":"b"}</script>`) {
		t.Errorf("expected ld+json script\n got: %s", got)
	}
}

func TestRenderPageMetaJSONLDMarshalErrorSkipped(t *testing.T) {
	// Property: a JSONLD value that can't be marshalled by encoding/json
	// (e.g. a channel) is silently skipped — the rest of the head still
	// emits, the renderer doesn't fail.
	ch := make(chan int)
	var buf bytes.Buffer
	if err := renderPageVia(t, &buf, view.Page{
		Title: "X",
		Meta: &view.PageMeta{
			Description: "D",
			JSONLD:      ch,
		},
	}); err != nil {
		t.Fatalf("render must not fail on marshal error: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, "ld+json") {
		t.Errorf("expected no ld+json when marshal fails\n got: %s", got)
	}
	if !strings.Contains(got, `<meta name="description" content="D">`) {
		t.Errorf("expected the rest of head to still emit\n got: %s", got)
	}
}

func TestRenderPageMetaEmissionOrder(t *testing.T) {
	// Property: PageMeta fields emit in the documented order:
	// viewport → description → canonical → og:title → og:url →
	// og:image → og:type → twitter:card → twitter:title →
	// twitter:description → twitter:image → robots → JSON-LD.
	// Pin the order so byte-stable output is guaranteed.
	var buf bytes.Buffer
	if err := renderPageVia(t, &buf, view.Page{
		Title: "X",
		Meta: &view.PageMeta{
			Description: "d",
			Canonical:   "https://c",
			OGURL:       "https://u",
			OGImage:     "https://i",
			OGType:      "website",
			NoIndex:     true,
			JSONLD:      map[string]int{"n": 1},
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	indices := []struct {
		marker string
		offset int
	}{
		{`name="viewport"`, strings.Index(got, `name="viewport"`)},
		{`name="description"`, strings.Index(got, `name="description"`)},
		{`rel="canonical"`, strings.Index(got, `rel="canonical"`)},
		{`property="og:title"`, strings.Index(got, `property="og:title"`)},
		{`property="og:url"`, strings.Index(got, `property="og:url"`)},
		{`property="og:image"`, strings.Index(got, `property="og:image"`)},
		{`property="og:type"`, strings.Index(got, `property="og:type"`)},
		{`name="twitter:card"`, strings.Index(got, `name="twitter:card"`)},
		{`name="twitter:title"`, strings.Index(got, `name="twitter:title"`)},
		{`name="twitter:description"`, strings.Index(got, `name="twitter:description"`)},
		{`name="twitter:image"`, strings.Index(got, `name="twitter:image"`)},
		{`name="robots"`, strings.Index(got, `name="robots"`)},
		{`ld+json`, strings.Index(got, `ld+json`)},
	}
	for i, m := range indices {
		if m.offset < 0 {
			t.Fatalf("missing marker %q\n got: %s", m.marker, got)
		}
		if i > 0 && m.offset <= indices[i-1].offset {
			t.Errorf("marker %q out of order: offset=%d prev=%d\n got: %s",
				m.marker, m.offset, indices[i-1].offset, got)
		}
	}
}

func TestRenderPageMetaUserHeadWinsByPosition(t *testing.T) {
	// Property: PageMeta-derived tags emit AFTER user Page.Head nodes
	// so a hand-declared meta in Page.Head appears FIRST.
	var buf bytes.Buffer
	if err := renderPageVia(t, &buf, view.Page{
		Title: "X",
		Head: []view.Node{
			view.Meta{Name: "description", Content: "user-declared"},
		},
		Meta: &view.PageMeta{Description: "page-meta"},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	userIdx := strings.Index(got, `content="user-declared"`)
	metaIdx := strings.Index(got, `content="page-meta"`)
	if userIdx < 0 || metaIdx < 0 {
		t.Fatalf("expected both descriptions present\n got: %s", got)
	}
	if userIdx >= metaIdx {
		t.Errorf("expected user Page.Head meta to come first\n userIdx=%d metaIdx=%d\n got: %s", userIdx, metaIdx, got)
	}
}

func TestRenderPageMetaViewportDefault(t *testing.T) {
	// Property: PageMeta set with empty Viewport emits the sensible
	// default "width=device-width, initial-scale=1" — closes #871.
	var buf bytes.Buffer
	if err := renderPageVia(t, &buf, view.Page{
		Title: "Mobile",
		Meta:  &view.PageMeta{},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `<meta name="viewport" content="width=device-width, initial-scale=1">`) {
		t.Errorf("expected default viewport meta\n got: %s", got)
	}
}

func TestRenderPageMetaViewportOverride(t *testing.T) {
	// Property: a non-empty Viewport field overrides the default value —
	// closes #871.
	var buf bytes.Buffer
	if err := renderPageVia(t, &buf, view.Page{
		Title: "Custom",
		Meta:  &view.PageMeta{Viewport: "width=device-width, initial-scale=1, viewport-fit=cover"},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `<meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover">`) {
		t.Errorf("expected custom viewport meta\n got: %s", got)
	}
	// Default must not also appear.
	if strings.Contains(got, `content="width=device-width, initial-scale=1"`) && !strings.Contains(got, "viewport-fit") {
		t.Errorf("default viewport leaked alongside override\n got: %s", got)
	}
}

func TestRenderPageMetaViewportNilMetaFallback(t *testing.T) {
	// Property: when Meta is nil the renderer now emits a fallback viewport
	// so bare view.Page{} doesn't lose mobile scaling. Closes #2685.
	var buf bytes.Buffer
	if err := renderPageVia(t, &buf, view.Page{Title: "NoMeta"}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `name="viewport"`) {
		t.Errorf("expected fallback viewport when Meta is nil\n got: %s", got)
	}
}

func TestRenderPageMetaTwitterCardSummaryLargeImage(t *testing.T) {
	// Property: when OGImage is set, twitter:card is "summary_large_image"
	// and twitter:image mirrors OGImage — closes #873.
	var buf bytes.Buffer
	if err := renderPageVia(t, &buf, view.Page{
		Title: "Article",
		Meta: &view.PageMeta{
			OGImage: "https://example.com/img.png",
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `<meta name="twitter:card" content="summary_large_image">`) {
		t.Errorf("expected twitter:card summary_large_image\n got: %s", got)
	}
	if !strings.Contains(got, `<meta name="twitter:image" content="https://example.com/img.png">`) {
		t.Errorf("expected twitter:image mirroring og:image\n got: %s", got)
	}
}

func TestRenderPageMetaTwitterCardSummaryNoImage(t *testing.T) {
	// Property: when OGImage is empty, twitter:card is "summary" and
	// twitter:image is not emitted — closes #873.
	var buf bytes.Buffer
	if err := renderPageVia(t, &buf, view.Page{
		Title: "Landing",
		Meta:  &view.PageMeta{},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `<meta name="twitter:card" content="summary">`) {
		t.Errorf("expected twitter:card summary\n got: %s", got)
	}
	if strings.Contains(got, `twitter:image`) {
		t.Errorf("twitter:image must not appear when OGImage is empty\n got: %s", got)
	}
}

func TestRenderPageMetaTwitterTitleAlwaysEmits(t *testing.T) {
	// Property: twitter:title always emits when PageMeta is set,
	// mirroring the resolved og:title value — closes #873.
	var buf bytes.Buffer
	if err := renderPageVia(t, &buf, view.Page{
		Title: "Page-Title",
		Meta:  &view.PageMeta{Title: "OG-Title"},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `<meta name="twitter:title" content="OG-Title">`) {
		t.Errorf("expected twitter:title to use Meta.Title\n got: %s", got)
	}

	// Fallback: when Meta.Title is empty, twitter:title uses Page.Title.
	var buf2 bytes.Buffer
	if err := renderPageVia(t, &buf2, view.Page{
		Title: "Fallback",
		Meta:  &view.PageMeta{},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got2 := buf2.String()
	if !strings.Contains(got2, `<meta name="twitter:title" content="Fallback">`) {
		t.Errorf("expected twitter:title to fall back to Page.Title\n got: %s", got2)
	}
}

func TestRenderPageMetaTwitterDescriptionConditional(t *testing.T) {
	// Property: twitter:description emits when Description is non-empty,
	// does not emit when empty — no empty-content spam — closes #873.
	var buf bytes.Buffer
	if err := renderPageVia(t, &buf, view.Page{
		Title: "X",
		Meta:  &view.PageMeta{Description: "Great page."},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `<meta name="twitter:description" content="Great page.">`) {
		t.Errorf("expected twitter:description\n got: %s", got)
	}

	var buf2 bytes.Buffer
	if err := renderPageVia(t, &buf2, view.Page{
		Title: "X",
		Meta:  &view.PageMeta{},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got2 := buf2.String()
	if strings.Contains(got2, "twitter:description") {
		t.Errorf("twitter:description must not appear when Description is empty\n got: %s", got2)
	}
}

func TestRenderPageMetaOGURL(t *testing.T) {
	// Property: OGURL non-empty emits og:url; empty OGURL emits nothing —
	// no empty-content spam — closes #873.
	var buf bytes.Buffer
	if err := renderPageVia(t, &buf, view.Page{
		Title: "X",
		Meta:  &view.PageMeta{OGURL: "https://example.com/page"},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `<meta property="og:url" content="https://example.com/page">`) {
		t.Errorf("expected og:url\n got: %s", got)
	}

	var buf2 bytes.Buffer
	if err := renderPageVia(t, &buf2, view.Page{
		Title: "X",
		Meta:  &view.PageMeta{},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got2 := buf2.String()
	if strings.Contains(got2, "og:url") {
		t.Errorf("og:url must not appear when OGURL is empty\n got: %s", got2)
	}
}

func TestRenderPageMetaInjectionEscaping(t *testing.T) {
	// Property: HTML-special characters in Title, Description, OGURL, OGImage
	// are escaped in attribute context — no XSS via PageMeta fields.
	var buf bytes.Buffer
	if err := renderPageVia(t, &buf, view.Page{
		Title: `<Evil>`,
		Meta: &view.PageMeta{
			Title:       `"><script>bad()</script>`,
			Description: `Say "hello" & more`,
			OGURL:       `https://example.com/path?a=1&b=2`,
			OGImage:     `https://cdn.example.com/img.png?v=1&format=webp`,
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	// Must not contain unescaped attack vectors.
	for _, bad := range []string{
		`"><script>`,
		`</script>`,
	} {
		if strings.Contains(got, bad) {
			t.Errorf("unescaped injection in output for %q\n got: %s", bad, got)
		}
	}
	// Ampersands in URLs must be escaped as &amp; in attribute context.
	if !strings.Contains(got, `&amp;`) {
		t.Errorf("expected &amp; escaping for & in attribute values\n got: %s", got)
	}
}

// TestRenderFieldCheckbox_LabelClassOverride pins that a caller-set
// LabelClass takes precedence over the checkbox-specific label
// default (#1485). Mirrors the LabelClass override for text inputs;
// the checkbox arm must honor it too.
func TestRenderFieldCheckbox_LabelClassOverride(t *testing.T) {
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:       "agree",
		Label:      "Agree",
		Type:       view.FieldCheckbox,
		LabelClass: "my-custom-class",
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `<span class="my-custom-class">Agree</span>`) {
		t.Errorf("FieldCheckbox LabelClass override missing in output:\n got: %s", got)
	}
	if strings.Contains(got, `text-sm font-medium`) {
		t.Errorf("FieldCheckbox LabelClass override must replace default label class:\n got: %s", got)
	}
}

// TestRenderFieldCheckbox_LabelHiddenScreenReader pins the sr-only
// fallback when LabelHidden is set on a checkbox field. The visible
// label is suppressed but the screen-reader-only label is emitted so
// the input still has an accessible name (WCAG SC 3.3.2).
func TestRenderFieldCheckbox_LabelHiddenScreenReader(t *testing.T) {
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:        "agree",
		Label:       "Agree",
		Type:        view.FieldCheckbox,
		LabelHidden: true,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `<span class="sr-only">Agree</span>`) {
		t.Errorf("FieldCheckbox LabelHidden must emit sr-only label:\n got: %s", got)
	}
}

// -----------------------------------------------------------------------------
// #1888 — Page.Dir attribute
// -----------------------------------------------------------------------------

// TestRenderPage_DirAttr verifies that Page.Dir is emitted as dir="..." on
// the <html> element alongside lang="...", and that an empty Dir omits the
// attribute entirely (backward-compatible default).
func TestRenderPage_DirAttr(t *testing.T) {
	// Non-empty Dir: expect lang="ar" dir="rtl".
	var buf bytes.Buffer
	if err := renderPageVia(t, &buf, view.Page{Title: "T", Lang: "ar", Dir: "rtl"}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `lang="ar" dir="rtl"`) {
		t.Errorf("expected lang=\"ar\" dir=\"rtl\" in output\n got: %s", got)
	}

	// Empty Dir: dir= must be absent.
	var buf2 bytes.Buffer
	if err := renderPageVia(t, &buf2, view.Page{Title: "T", Lang: "en", Dir: ""}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got2 := buf2.String()
	if strings.Contains(got2, "dir=") {
		t.Errorf("empty Dir should omit dir= attribute\n got: %s", got2)
	}
}

// -----------------------------------------------------------------------------
// #1882 — Field.Values multi-select pre-population
// -----------------------------------------------------------------------------

// TestRenderField_MultiSelectPreSelection verifies that Field.Values marks
// multiple options selected on a FieldSelect{Multiple:true}, and that the
// single-value Value field continues to work for backward compatibility.
func TestRenderField_MultiSelectPreSelection(t *testing.T) {
	opts := []view.SelectOption{
		{Value: "a", Label: "A"},
		{Value: "b", Label: "B"},
		{Value: "c", Label: "C"},
	}

	// Multi-select with Values: options a and c should be selected, not b.
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Field{
		Name:     "tags",
		Label:    "Tags",
		Type:     view.FieldSelect,
		Multiple: true,
		Values:   []string{"a", "c"},
		Options:  opts,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	// Find option positions.
	aIdx := strings.Index(got, `value="a"`)
	bIdx := strings.Index(got, `value="b"`)
	cIdx := strings.Index(got, `value="c"`)
	if aIdx < 0 || bIdx < 0 || cIdx < 0 {
		t.Fatalf("rendered output missing expected options\n got: %s", got)
	}
	// "a" option block should contain selected; "b" should not; "c" should.
	aBlock := got[aIdx : aIdx+30]
	bBlock := got[bIdx : bIdx+30]
	cBlock := got[cIdx : cIdx+30]
	if !strings.Contains(aBlock, "selected") {
		t.Errorf("option a should be selected\n got option a block: %s", aBlock)
	}
	if strings.Contains(bBlock, "selected") {
		t.Errorf("option b should NOT be selected\n got option b block: %s", bBlock)
	}
	if !strings.Contains(cBlock, "selected") {
		t.Errorf("option c should be selected\n got option c block: %s", cBlock)
	}

	// Backward compat: Values nil, single Value="b" → only b selected.
	var buf2 bytes.Buffer
	if err := renderFragmentVia(t, &buf2, view.Field{
		Name:    "tags",
		Label:   "Tags",
		Type:    view.FieldSelect,
		Value:   "b",
		Options: opts,
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got2 := buf2.String()
	aIdx2 := strings.Index(got2, `value="a"`)
	bIdx2 := strings.Index(got2, `value="b"`)
	cIdx2 := strings.Index(got2, `value="c"`)
	if aIdx2 < 0 || bIdx2 < 0 || cIdx2 < 0 {
		t.Fatalf("rendered output missing expected options\n got: %s", got2)
	}
	bBlock2 := got2[bIdx2 : bIdx2+30]
	aBlock2 := got2[aIdx2 : aIdx2+30]
	cBlock2 := got2[cIdx2 : cIdx2+30]
	if !strings.Contains(bBlock2, "selected") {
		t.Errorf("backward compat: option b should be selected\n got: %s", bBlock2)
	}
	if strings.Contains(aBlock2, "selected") {
		t.Errorf("backward compat: option a should NOT be selected\n got: %s", aBlock2)
	}
	if strings.Contains(cBlock2, "selected") {
		t.Errorf("backward compat: option c should NOT be selected\n got: %s", cBlock2)
	}
}

// -----------------------------------------------------------------------------
// #1875 — hx-encoding auto-sync for file forms with HTMXBehavior
// -----------------------------------------------------------------------------

// TestRenderForm_FileAutoHXEncoding verifies that a Form containing a FieldFile
// child with an HTMXBehavior (no explicit Encoding) emits both
// enctype="multipart/form-data" and hx-encoding="multipart/form-data".
func TestRenderForm_FileAutoHXEncoding(t *testing.T) {
	var buf bytes.Buffer
	if err := renderFragmentVia(t, &buf, view.Form{
		Method:   "POST",
		Behavior: view.HTMXBehavior{Post: "/up"},
		Fields: []view.Node{
			view.Field{Name: "file", Label: "File", Type: view.FieldFile},
		},
	}); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, `enctype="multipart/form-data"`) {
		t.Errorf("expected enctype=\"multipart/form-data\"\n got: %s", got)
	}
	if !strings.Contains(got, `hx-encoding="multipart/form-data"`) {
		t.Errorf("expected hx-encoding=\"multipart/form-data\"\n got: %s", got)
	}

	// When HTMXBehavior has an explicit Encoding, hx-encoding should not be
	// auto-emitted (would duplicate the explicit value the caller already set).
	var buf2 bytes.Buffer
	if err := renderFragmentVia(t, &buf2, view.Form{
		Method:   "POST",
		Behavior: view.HTMXBehavior{Post: "/up", Encoding: "multipart/form-data"},
		Fields: []view.Node{
			view.Field{Name: "file", Label: "File", Type: view.FieldFile},
		},
	}); err != nil {
		t.Fatalf("render explicit-encoding: %v", err)
	}
	got2 := buf2.String()
	// hx-encoding should appear exactly once (from writeBehavior via Encoding).
	count := strings.Count(got2, `hx-encoding=`)
	if count != 1 {
		t.Errorf("explicit Encoding: expected exactly 1 hx-encoding attr, got %d\n got: %s", count, got2)
	}
}
