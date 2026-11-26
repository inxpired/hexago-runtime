package view

// Behavior is the sealed marker for transport-level interactivity
// semantics on Form / Button / Link / Canvas / Select. Each Behavior
// implementation carries the attributes a particular transport
// (htmx, plain HTML, future Unpoly / Turbo / Alpine extensions)
// needs the renderer to emit on the wrapped element.
//
// The interface is sealed (the unexported behavior() method) so the
// set of supported transports can only grow from inside this package.
// Callers building IR pick the variant explicitly:
//
//	view.Button{Label: "Save", Kind: view.ButtonSubmit,
//	    Behavior: view.HTMXBehavior{Post: "/save", Target: "#row"}}
//
// or the explicit no-op for plain forms:
//
//	view.Form{Method: "POST", Action: "/save",
//	    Behavior: view.PlainHTMLBehavior{}}
//
// Leaving Behavior nil is also valid and produces the same output as
// PlainHTMLBehavior{} — no transport attributes emitted.
type Behavior interface {
	behavior()
}

// HTMXBehavior is the htmx transport's Behavior. Every field maps
// one-to-one onto an hx-* attribute; empty fields are omitted by the
// renderer.
//
// Explicit per-verb fields (Get/Post/Put/Delete) beat a single
// URL+Method pair because htmx does — htmx looks for these attribute
// names directly on the element. Carrying method as a string would
// invite typos that compile but silently do nothing at runtime.
//
// The "extended" verbs (Confirm/Vals/Boost/Indicator/Encoding/Sync/
// Disinherit) cover patterns surfaced as recurring Section.Attrs
// escape-hatches on production admin-portal sites: confirm dialogs
// on destructive actions (Confirm), payload augmentation (Vals),
// progressive enhancement of plain links (Boost), loading-spinner
// targeting (Indicator), file-upload encoding (Encoding), request
// coordination (Sync), and attribute inheritance opt-out
// (Disinherit). Each is emitted only when non-empty / set; zero
// values are skipped.
//
// On is the typed field for hx-on:* event handlers. Keys are htmx
// event names (e.g. "htmx:after-request", "click", "htmx:config-request");
// the renderer emits each as hx-on:<key>="<HTML-escaped value>".
//
// This is the ONLY supported path for hx-on event handlers. Caller-supplied
// Attrs["hx-on:..."] / Attrs["hx-on::..."] / Attrs["hx-on-..."] are blocked
// by the renderer (issue #3197) because htmx evaluates hx-on values as
// JavaScript, making them an active XSS sink when set from untrusted input.
//
// On is framework / trusted-author-controlled — never assign user-supplied
// strings to the map values. The renderer HTML-escapes each value for the
// double-quoted attribute context, but the result is still evaluated as
// JavaScript by htmx. Treat On values the same as Script.Body — only safe
// when the author controls the string.
//
// Nil On emits no hx-on attributes (back-compat; all pre-#3197 callers are
// unchanged). An empty-string value for a key is emitted as an empty attr.
type HTMXBehavior struct {
	Get        string
	Post       string
	Put        string
	Delete     string
	Target     string
	Swap       string
	Trigger    string
	PushURL    string
	Confirm    string
	Vals       string
	Boost      bool
	Indicator  string
	Encoding   string
	Sync       string
	Disinherit string
	// On maps htmx event names to JavaScript handler bodies for hx-on:*
	// attributes. See the HTMXBehavior type doc for the security contract.
	On map[string]string
}

func (HTMXBehavior) behavior() {}

// IsZero reports whether every field is empty / false. Renderers
// skip attr emission entirely on zero values to keep output tidy.
func (b HTMXBehavior) IsZero() bool {
	return b.Get == "" && b.Post == "" && b.Put == "" && b.Delete == "" &&
		b.Target == "" && b.Swap == "" && b.Trigger == "" && b.PushURL == "" &&
		b.Confirm == "" && b.Vals == "" && !b.Boost && b.Indicator == "" &&
		b.Encoding == "" && b.Sync == "" && b.Disinherit == "" &&
		len(b.On) == 0
}

// PlainHTMLBehavior is the explicit no-op Behavior. Use this on a
// Form / Button / Link / Canvas / Select that should render with no
// transport-specific attributes — e.g. a SEO-critical landing-page
// form, a zero-JS accessible button, a server-rendered link with no
// htmx swap.
//
// Leaving Behavior nil produces the same output, but
// PlainHTMLBehavior{} is the typed-intent shape: callers signal "I
// thought about this and chose plain HTML" rather than "I forgot to
// set Behavior".
type PlainHTMLBehavior struct{}

func (PlainHTMLBehavior) behavior() {}
