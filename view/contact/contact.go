// Package contact provides a server-rendered contact form whose submit is
// JS-hijacked into a messaging-app deep link — no SMTP backend required.
//
// # Overview
//
// The pattern is useful for landing pages, portfolio sites, and "contact us"
// sections where sending a full email is overkill: the visitor fills in the
// form fields, clicks Submit, and a deep link opens in a new tab that drops
// them directly into WhatsApp, mailto, SMS, or Telegram with the message
// pre-populated.
//
// When JavaScript is unavailable the form falls back to a plain HTTP GET
// (action + method="GET") so the browser builds a query string from the
// field values — the server-side handler can then reconstruct the deep link
// or redirect accordingly.
//
// # Usage
//
//	import "github.com/inxpired/hexago-runtime/view/contact"
//
//	node := contact.HandoffForm(contact.HandoffOpts{
//	    Channel: contact.ChannelWhatsApp,
//	    Target:  "+6281234567890",
//	    Fields: []contact.FormField{
//	        {Name: "name",    Label: "Your name"},
//	        {Name: "message", Label: "Message", Multiline: true},
//	    },
//	    Template:    "Hi, my name is {{name}}.\n{{message}}",
//	    SubmitLabel: "Send via WhatsApp",
//	})
//
// Wire ContactScript() into the persistent layout shell's Body (or alongside
// the form in Page.Body) so the JS submit interceptor runs. Do NOT rely on
// Page.Head alone: htmx does not execute <script> tags in a swapped <head>,
// so on a boosted (hx-boost) navigation to the contact page the form would
// stay un-intercepted (#5464). The script re-initialises on htmx:afterSwap,
// guarded by a data-contact-init attribute so a form is wired once. Without ContactScript the form degrades
// gracefully to the no-JS GET fallback.
//
// # Accessibility
//
// HandoffForm targets WCAG 2.1 AA compliance out of the box:
//
//   - FormField.Required emits aria-required="true" + visible " *" indicator
//     (SC 3.3.2 / 1.3.1).
//   - Every field gets a stable id and a role="alert" error container wired
//     via aria-describedby so callers can inject validation messages (SC
//     1.3.1 / 4.1.3).
//   - FormField.Type threads the HTML input type to the browser and adds the
//     matching autocomplete attribute for "email" and "tel" (SC 1.3.5).
//   - HandoffOpts.AriaLabel / AriaLabelledBy give the form an accessible name
//     (ARIA APG form pattern / SC 4.1.2).
//
// # Channels
//
// Four channels are supported:
//
//   - ChannelWhatsApp ("whatsapp") — opens wa.me/<phone>?text=<message>.
//     Phone is normalized: the '+' prefix and all spaces and hyphens are
//     stripped before embedding in the URL.
//   - ChannelMailto ("mailto") — opens mailto:<address>?body=<message>.
//   - ChannelSMS ("sms") — opens sms:<phone>?body=<message>.
//   - ChannelTelegram ("telegram") — opens t.me/<username>?text=<message>.
//
// # Template expansion
//
// HandoffOpts.Template is a lightweight template string where {{name}}
// tokens are replaced with the corresponding FormField value at submit time.
// Empty fields are omitted from the expanded message — the JS strips any
// line that would be blank after substitution so the visitor doesn't see
// dangling "Name: " lines.
//
// # JavaScript
//
// The companion JS is embedded in this package via embed.FS. Call
// ContactScript() to get a view.Node <script> tag. The script uses the
// data-contact-form attribute to find forms, reads FormData on submit,
// expands the template, and opens the deep link in a new tab.
//
// See: issue #752.
package contact

import (
	_ "embed"
	"fmt"
	"net/url"
	"strings"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/urlsafe"
)

//go:embed contact.js
var contactJS string

// Channel is the bounded set of messaging-app deep-link schemes supported
// by HandoffForm.
//
// Each constant maps to a distinct URL scheme:
//
//   - ChannelWhatsApp → wa.me/<phone>?text=<message>
//   - ChannelMailto   → mailto:<address>?body=<message>
//   - ChannelSMS      → sms:<phone>?body=<message>
//   - ChannelTelegram → t.me/<username>?text=<message>
type Channel string

const (
	// ChannelWhatsApp opens a WhatsApp chat with the pre-populated message.
	// Target must be a phone number; the '+' prefix and all spaces and
	// hyphens are stripped before embedding in the wa.me URL.
	ChannelWhatsApp Channel = "whatsapp"

	// ChannelMailto opens the default mail client with the pre-populated
	// message body. Target must be a valid email address.
	ChannelMailto Channel = "mailto"

	// ChannelSMS opens the default SMS app with the pre-populated message
	// body. Target must be a phone number; normalization follows the same
	// rules as ChannelWhatsApp (strip '+', spaces, hyphens).
	ChannelSMS Channel = "sms"

	// ChannelTelegram opens a Telegram chat with the pre-populated message.
	// Target must be the Telegram username (without the '@' prefix).
	ChannelTelegram Channel = "telegram"
)

// FormField configures one visible input in the HandoffForm.
//
// Name is the HTML input name and the token key in HandoffOpts.Template
// (e.g. Name "email" matches the {{email}} token). Label is the visible
// label text rendered above the input. Multiline, when true, renders a
// <textarea> instead of a single-line <input>. Required, when true,
// emits both the HTML required attribute (browser-native validation) and
// aria-required="true" (WCAG SC 1.3.1 / 3.3.2); a visible " *" indicator
// is appended to the label text.
//
// Type sets the HTML input type attribute (e.g. "email", "tel", "text").
// It defaults to "text" when empty and is ignored for Multiline fields.
// Setting Type to "email" also emits autocomplete="email"; "tel" emits
// autocomplete="tel" — satisfying WCAG SC 1.3.5 autocomplete-purpose.
// When Type is non-empty and not a recognized token, no autocomplete
// attribute is emitted.
//
// Each rendered field receives a stable id derived from its Name (prefixed
// with "contact-field-") for label association and error-message wiring.
// An error-message container (id="contact-field-<Name>-error", role="alert",
// aria-live="polite") is emitted alongside every field so callers can write
// a validation message into it — satisfying WCAG SC 1.3.1 / 4.1.3.
//
// Placeholder, when non-empty, emits the placeholder attribute on the
// input or textarea. Empty Placeholder omits the attribute.
type FormField struct {
	// Name is the HTML name attribute and the template-token key.
	// It is also used as the basis for the field's stable id
	// ("contact-field-<Name>") and its error-message container id
	// ("contact-field-<Name>-error").
	Name string

	// Label is the visible label text rendered above the input element.
	// When Required is true a " *" indicator is appended automatically.
	Label string

	// Multiline, when true, renders a <textarea> instead of an <input>.
	// Use for message or note fields. The Type field is ignored for
	// Multiline fields.
	Multiline bool

	// Required, when true, emits the required attribute for browser-native
	// validation, aria-required="true" for screen readers (WCAG SC 1.3.1 /
	// 3.3.2), and appends a visible " *" indicator to the label.
	Required bool

	// Type is the HTML type attribute for single-line <input> fields.
	// Recognized values: "text" (default when empty), "email", "tel".
	// "email" additionally emits autocomplete="email"; "tel" emits
	// autocomplete="tel" (WCAG SC 1.3.5). Ignored for Multiline fields.
	Type string

	// Placeholder, when non-empty, emits the placeholder attribute.
	Placeholder string
}

// HandoffOpts configures the HandoffForm widget.
//
// Channel selects the messaging-app scheme (required). Target is the
// destination address — phone number for WhatsApp/SMS, email for mailto,
// username for Telegram (required). Fields defines the visible form
// inputs. Template is the message template where {{name}} tokens are
// replaced with field values at submit time; empty fields are omitted.
// SubmitLabel overrides the submit button text (defaults to "Send" when
// empty). Class is an optional CSS class on the outer <form> wrapper.
// ID is an optional id attribute on the outer <form> wrapper. FallbackAction
// is the form action for the no-JS GET fallback (defaults to "" which posts
// to the current URL when empty).
//
// AriaLabel and AriaLabelledBy expose the two standard ways to give the
// <form> an accessible name, making it a named ARIA landmark per the ARIA
// APG form pattern (WCAG SC 4.1.2). AriaLabel emits aria-label="…";
// AriaLabelledBy emits aria-labelledby="…". When both are set, AriaLabel
// takes precedence and AriaLabelledBy is omitted. When neither is set the
// form is unlabelled (previous behaviour, preserved for backward
// compatibility).
type HandoffOpts struct {
	// Channel selects the messaging-app deep-link scheme.
	Channel Channel

	// Target is the messaging-app destination: phone number for
	// ChannelWhatsApp / ChannelSMS, email address for ChannelMailto,
	// Telegram username (without '@') for ChannelTelegram.
	Target string

	// Fields are the visible form inputs rendered inside the <form>.
	// Empty Fields renders a form with only the submit button.
	Fields []FormField

	// Template is the message template. Tokens have the shape {{name}}
	// where name matches a FormField.Name. At JS submit time the JS
	// expands the template, omitting lines whose token resolved to an
	// empty value. For the no-JS fallback the raw template is encoded
	// into the deep-link action URL so the server can read it.
	Template string

	// SubmitLabel is the text of the submit button. Defaults to "Send"
	// when empty.
	SubmitLabel string

	// Class is an optional CSS class on the outer <form> element.
	// Empty Class emits no class attribute.
	Class string

	// ID is an optional id attribute on the outer <form> element.
	// Empty ID emits no id attribute.
	ID string

	// FallbackAction is the form's action attribute for the no-JS GET
	// fallback. When empty the form posts to the current URL by browser
	// default, which is typically fine for a server-side redirect handler.
	FallbackAction string

	// AriaLabel, when non-empty, emits aria-label="…" on the <form>
	// element, giving the form an accessible name per the ARIA APG form
	// pattern (WCAG SC 4.1.2). Takes precedence over AriaLabelledBy.
	AriaLabel string

	// AriaLabelledBy, when non-empty, emits aria-labelledby="…" on the
	// <form> element, associating the form with an existing heading
	// element by id. Ignored when AriaLabel is also set.
	AriaLabelledBy string
}

// normalizePhone strips the leading '+' and all spaces and hyphens from s.
// This is the canonical normalization applied to ChannelWhatsApp and
// ChannelSMS targets before building the deep-link URL.
func normalizePhone(s string) string {
	s = strings.TrimPrefix(s, "+")
	s = strings.ReplaceAll(s, " ", "")
	s = strings.ReplaceAll(s, "-", "")
	return s
}

// escapeURLPathSegment percent-encodes s for use as a path segment in a URL
// (the authority/path portion before the query string). It delegates to
// [url.PathEscape] and additionally encodes '&', which PathEscape leaves
// unescaped but which would corrupt query-string parsing in URI schemes such
// as mailto: that embed parameters after a '?' delimiter. This protects
// against injection via caller-supplied targets that contain '?', '&', or
// '#' characters.
func escapeURLPathSegment(s string) string {
	return strings.ReplaceAll(url.PathEscape(s), "&", "%26")
}

// DeepLink builds the no-JS fallback deep-link URL for the given channel,
// target, and message. The message is URL-encoded. Phone targets for
// ChannelWhatsApp and ChannelSMS are normalized via normalizePhone before
// embedding. For ChannelMailto and ChannelTelegram, the target is
// percent-encoded as a URL path segment via escapeURLPathSegment so that
// characters such as '?', '&', and '#' in the target cannot corrupt the
// query-string structure (e.g. a mailto target of "a@b.com?subject=x" would
// otherwise inject a second '?' before the "body=" parameter). An empty or
// unknown channel returns an empty string.
//
// DeepLink is exported so server-side handlers can build the redirect URL
// from the GET query parameters when JS is unavailable.
func DeepLink(channel Channel, target, message string) string {
	encoded := url.QueryEscape(message)
	switch channel {
	case ChannelWhatsApp:
		phone := normalizePhone(target)
		return fmt.Sprintf("https://wa.me/%s?text=%s", phone, encoded)
	case ChannelMailto:
		return fmt.Sprintf("mailto:%s?body=%s", escapeURLPathSegment(target), encoded)
	case ChannelSMS:
		phone := normalizePhone(target)
		return fmt.Sprintf("sms:%s?body=%s", phone, encoded)
	case ChannelTelegram:
		return fmt.Sprintf("https://t.me/%s?text=%s", escapeURLPathSegment(target), encoded)
	default:
		return ""
	}
}

// HandoffForm returns the complete contact handoff form as a view.Node tree.
//
// The returned markup is a server-rendered <form> that degrades gracefully
// when JS is absent: the form uses method="GET" and its action encodes the
// deep-link URL so the server can redirect, and the no-JS fallback action
// is set via HandoffOpts.FallbackAction (empty means the current URL).
//
// When ContactScript() is wired, the JS intercepts the submit event,
// reads the FormData, expands HandoffOpts.Template, and opens the deep
// link in a new tab — no network round-trip required.
//
// The form carries data-contact-form, data-contact-channel,
// data-contact-target, and data-contact-template attributes for the JS
// binder.
//
// # Accessibility
//
// HandoffForm targets WCAG 2.1 AA compliance:
//
//   - Required fields (FormField.Required = true) emit aria-required="true"
//     and a visible " *" indicator in the label (SC 3.3.2 / 1.3.1).
//   - Every field receives a stable id ("contact-field-<Name>") and an
//     error-message container (id="contact-field-<Name>-error",
//     role="alert", aria-live="polite") wired via aria-describedby (SC
//     1.3.1 / 4.1.3). Callers write validation messages into the container
//     via JS or server-side rendering.
//   - FormField.Type threads through to the <input type="…"> attribute and
//     adds the matching autocomplete attribute for "email" and "tel" (SC
//     1.3.5).
//   - HandoffOpts.AriaLabel / AriaLabelledBy make the form a named ARIA
//     landmark (ARIA APG form pattern / SC 4.1.2).
//
// When Fields is empty, HandoffForm still renders a form with only the
// submit button.
func HandoffForm(opts HandoffOpts) view.Node {
	submitLabel := opts.SubmitLabel
	if submitLabel == "" {
		submitLabel = "Send"
	}

	// Build the fallback action URL: the deep link with the raw template
	// as the message (JS not available). The server handler can redirect
	// from there.
	fallbackAction := opts.FallbackAction

	var sb strings.Builder

	// <form> opening tag.
	sb.WriteString(`<form`)
	sb.WriteString(` method="GET"`)
	if fallbackAction != "" {
		// safeURL blocks javascript:/data:/vbscript: in the form action —
		// a javascript: action executes when the user submits the form.
		// Mirrors the safeHref chokepoint in htmltmpl.renderForm (#824 class).
		sb.WriteString(` action="`)
		sb.WriteString(attrEscape(safeURL(fallbackAction)))
		sb.WriteString(`"`)
	}
	sb.WriteString(` data-contact-form`)
	sb.WriteString(` data-contact-channel="`)
	sb.WriteString(attrEscape(string(opts.Channel)))
	sb.WriteString(`"`)
	sb.WriteString(` data-contact-target="`)
	sb.WriteString(attrEscape(opts.Target))
	sb.WriteString(`"`)
	if opts.Template != "" {
		sb.WriteString(` data-contact-template="`)
		sb.WriteString(attrEscape(opts.Template))
		sb.WriteString(`"`)
	}
	if opts.Class != "" {
		sb.WriteString(` class="`)
		sb.WriteString(attrEscape(opts.Class))
		sb.WriteString(`"`)
	}
	if opts.ID != "" {
		sb.WriteString(` id="`)
		sb.WriteString(attrEscape(opts.ID))
		sb.WriteString(`"`)
	}
	// #816: named ARIA landmark — aria-label takes precedence over aria-labelledby.
	if opts.AriaLabel != "" {
		sb.WriteString(` aria-label="`)
		sb.WriteString(attrEscape(opts.AriaLabel))
		sb.WriteString(`"`)
	} else if opts.AriaLabelledBy != "" {
		sb.WriteString(` aria-labelledby="`)
		sb.WriteString(attrEscape(opts.AriaLabelledBy))
		sb.WriteString(`"`)
	}
	sb.WriteString(`>`)

	// Render each field.
	for _, f := range opts.Fields {
		// #813: stable field id used for label association and error wiring.
		fieldID := "contact-field-" + f.Name
		errorID := fieldID + "-error"

		sb.WriteString(`<div class="contact-field">`)
		// <label> wrapping the input — implicit association via nesting.
		sb.WriteString(`<label for="`)
		sb.WriteString(attrEscape(fieldID))
		sb.WriteString(`">`)
		sb.WriteString(`<span>`)
		sb.WriteString(htmlEscape(f.Label))
		// #812: visible required indicator.
		if f.Required {
			sb.WriteString(` <span aria-hidden="true">*</span>`)
		}
		sb.WriteString(`</span>`)
		if f.Multiline {
			sb.WriteString(`<textarea id="`)
			sb.WriteString(attrEscape(fieldID))
			sb.WriteString(`" name="`)
			sb.WriteString(attrEscape(f.Name))
			sb.WriteString(`"`)
			if f.Required {
				// #812: aria-required for screen readers (WCAG SC 1.3.1 / 3.3.2).
				sb.WriteString(` required aria-required="true"`)
			}
			// #813: error-message association.
			sb.WriteString(` aria-describedby="`)
			sb.WriteString(attrEscape(errorID))
			sb.WriteString(`"`)
			if f.Placeholder != "" {
				sb.WriteString(` placeholder="`)
				sb.WriteString(attrEscape(f.Placeholder))
				sb.WriteString(`"`)
			}
			sb.WriteString(`></textarea>`)
		} else {
			// #814: Type field — default to "text" when empty.
			inputType := f.Type
			if inputType == "" {
				inputType = "text"
			}
			sb.WriteString(`<input type="`)
			sb.WriteString(attrEscape(inputType))
			sb.WriteString(`" id="`)
			sb.WriteString(attrEscape(fieldID))
			sb.WriteString(`" name="`)
			sb.WriteString(attrEscape(f.Name))
			sb.WriteString(`"`)
			if f.Required {
				// #812: aria-required for screen readers (WCAG SC 1.3.1 / 3.3.2).
				sb.WriteString(` required aria-required="true"`)
			}
			// #813: error-message association.
			sb.WriteString(` aria-describedby="`)
			sb.WriteString(attrEscape(errorID))
			sb.WriteString(`"`)
			// #814: autocomplete-purpose mapping (WCAG SC 1.3.5).
			switch inputType {
			case "email":
				sb.WriteString(` autocomplete="email"`)
			case "tel":
				sb.WriteString(` autocomplete="tel"`)
			}
			if f.Placeholder != "" {
				sb.WriteString(` placeholder="`)
				sb.WriteString(attrEscape(f.Placeholder))
				sb.WriteString(`"`)
			}
			sb.WriteString(`>`)
		}
		sb.WriteString(`</label>`)
		// #813: error-message container — always emitted; caller writes into it.
		sb.WriteString(`<div id="`)
		sb.WriteString(attrEscape(errorID))
		sb.WriteString(`" role="alert" aria-live="polite" class="contact-field-error"></div>`)
		sb.WriteString(`</div>`)
	}

	// Submit button.
	sb.WriteString(`<button type="submit">`)
	sb.WriteString(htmlEscape(submitLabel))
	sb.WriteString(`</button>`)

	sb.WriteString(`</form>`)

	return view.RawHTML{HTML: sb.String()}
}

// ContactScript returns a view.Node inline <script> element containing the
// contact form submit interceptor. Place this at the end of Page.Body (or in
// the persistent layout shell), not only in Page.Head: htmx boosted swaps do
// not execute head scripts (#5464). It re-initialises on htmx:afterSwap.
//
// The script is inlined from the embedded contact.js file. It is safe to
// call ContactScript() multiple times per page — consumer templates that
// compose multiple contact forms should call it once and share the tag.
//
// The body is the verbatim JS source; it does not contain "</script>" so
// the renderer invariant (Body must not close the script element) is
// satisfied.
func ContactScript() view.Node {
	return view.Script{Body: contactJS}
}

// htmlEscape escapes the five HTML-special characters in a text context.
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

// attrEscape escapes a string for a double-quoted HTML attribute value.
func attrEscape(s string) string {
	r := strings.NewReplacer(
		`"`, "&quot;",
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
	)
	return r.Replace(s)
}

// safeURL returns url unchanged when its scheme is safe or unknown, and
// returns "#" when the scheme is known-dangerous (or when the input contains
// an ASCII control character — issue #1793 hardening).
// Delegates to [urlsafe.SanitizeURL] — the single hardened sanitiser for
// all view builder packages.
func safeURL(url string) string {
	return urlsafe.SanitizeURL(url)
}
