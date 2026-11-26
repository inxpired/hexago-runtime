package contact_test

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
	"github.com/inxpired/hexago-runtime/view/contact"
)

// ─────────────────────────── helpers ───────────────────────────

// htmlOf extracts the raw HTML string from the view.RawHTML returned by
// HandoffForm. It fails the test immediately if the node type changes.
func htmlOf(t *testing.T, n view.Node) string {
	t.Helper()
	rh, ok := n.(view.RawHTML)
	if !ok {
		t.Fatalf("HandoffForm returned %T, want view.RawHTML", n)
	}
	return rh.HTML
}

// ─────────────────────────── DeepLink ───────────────────────────

func TestDeepLink_WhatsApp_NormalizesPhone(t *testing.T) {
	cases := []struct {
		phone string
		want  string
	}{
		{"+62 812-3456-7890", "6281234567890"},
		{"628123456789", "628123456789"},
		{"+1-800-555-0199", "18005550199"},
	}
	for _, tc := range cases {
		link := contact.DeepLink(contact.ChannelWhatsApp, tc.phone, "hello")
		if !strings.Contains(link, "wa.me/"+tc.want) {
			t.Errorf("DeepLink WhatsApp phone=%q: want wa.me/%s in %q", tc.phone, tc.want, link)
		}
	}
}

func TestDeepLink_WhatsApp_EncodesMessage(t *testing.T) {
	link := contact.DeepLink(contact.ChannelWhatsApp, "+6281234567890", "Hello World & More")
	// space → %2B or + or %20; & → %26
	if strings.Contains(link, " ") {
		t.Errorf("message not URL-encoded (space found): %q", link)
	}
	if strings.Contains(link, "&More") {
		t.Errorf("ampersand not URL-encoded: %q", link)
	}
}

func TestDeepLink_Mailto(t *testing.T) {
	link := contact.DeepLink(contact.ChannelMailto, "alice@example.com", "Hi there")
	if !strings.HasPrefix(link, "mailto:alice@example.com?body=") {
		t.Errorf("unexpected mailto link: %q", link)
	}
}

func TestDeepLink_SMS_NormalizesPhone(t *testing.T) {
	link := contact.DeepLink(contact.ChannelSMS, "+1-800-555-0199", "Test")
	if !strings.HasPrefix(link, "sms:18005550199") {
		t.Errorf("unexpected sms link: %q", link)
	}
}

func TestDeepLink_Telegram(t *testing.T) {
	link := contact.DeepLink(contact.ChannelTelegram, "acme_channel", "Hello")
	if !strings.HasPrefix(link, "https://t.me/acme_channel?text=") {
		t.Errorf("unexpected telegram link: %q", link)
	}
}

func TestDeepLink_UnknownChannel_ReturnsEmpty(t *testing.T) {
	link := contact.DeepLink(contact.Channel("unknown"), "target", "message")
	if link != "" {
		t.Errorf("unknown channel should return empty string, got %q", link)
	}
}

// TestDeepLink_Mailto_TargetWithQueryInjection is a regression test for
// issue #2881: a mailto target containing '?' must not inject a second
// query-string delimiter, corrupting the 'body=' parameter.
func TestDeepLink_Mailto_TargetWithQueryInjection(t *testing.T) {
	link := contact.DeepLink(contact.ChannelMailto, "a@b.com?subject=x", "Hello")
	// The '?' in the target must be percent-encoded so 'body=' is the only
	// query parameter. If it is raw the URL has two '?' which breaks parsing.
	if strings.Contains(link, "?subject=x&") || strings.Contains(link, "?subject=x?") {
		t.Errorf("mailto target '?' not encoded — double-query injection: %q", link)
	}
	// Must have exactly one '?' in the URL (the one before 'body=').
	if count := strings.Count(link, "?"); count != 1 {
		t.Errorf("mailto link must have exactly one '?' but got %d: %q", count, link)
	}
	if !strings.Contains(link, "?body=") {
		t.Errorf("mailto link missing ?body= parameter: %q", link)
	}
}

// TestDeepLink_Mailto_TargetWithAmpersandInjection is a regression test for
// issue #2881: a mailto target containing '&' must be encoded so it cannot
// inject an additional query parameter.
func TestDeepLink_Mailto_TargetWithAmpersandInjection(t *testing.T) {
	link := contact.DeepLink(contact.ChannelMailto, "a@b.com&cc=c@d.com", "Hello")
	// The '&' in the target must be percent-encoded.
	if strings.HasPrefix(link, "mailto:a@b.com&") {
		t.Errorf("mailto target '&' not encoded — extra parameter injection: %q", link)
	}
	if !strings.Contains(link, "%26") {
		t.Errorf("expected '&' in target to be percent-encoded to %%26: %q", link)
	}
}

// TestDeepLink_Mailto_TargetWithHashInjection is a regression test for
// issue #2881: a '#' in the mailto target must be encoded.
func TestDeepLink_Mailto_TargetWithHashInjection(t *testing.T) {
	link := contact.DeepLink(contact.ChannelMailto, "a#fragment@example.com", "Hi")
	if strings.Contains(link, "#") {
		t.Errorf("mailto target '#' not encoded — fragment injection: %q", link)
	}
}

// TestDeepLink_Telegram_TargetWithQueryInjection is a regression test for
// issue #2881: a Telegram target containing '?' must not inject an extra
// query parameter before 'text='.
func TestDeepLink_Telegram_TargetWithQueryInjection(t *testing.T) {
	link := contact.DeepLink(contact.ChannelTelegram, "hexago?start=foo", "Hello")
	// Must have exactly one '?' in the URL.
	if count := strings.Count(link, "?"); count != 1 {
		t.Errorf("telegram link must have exactly one '?' but got %d: %q", count, link)
	}
	if !strings.Contains(link, "?text=") {
		t.Errorf("telegram link missing ?text= parameter: %q", link)
	}
}

// TestDeepLink_Mailto_CleanTarget_Unchanged verifies that a well-formed
// email address is not mangled by the encoding step.
func TestDeepLink_Mailto_CleanTarget_Unchanged(t *testing.T) {
	link := contact.DeepLink(contact.ChannelMailto, "alice@example.com", "Hi")
	if !strings.HasPrefix(link, "mailto:alice@example.com?body=") {
		t.Errorf("clean mailto target should not be mangled: %q", link)
	}
}

// TestDeepLink_Telegram_CleanTarget_Unchanged verifies that a clean Telegram
// username is not mangled by the encoding step.
func TestDeepLink_Telegram_CleanTarget_Unchanged(t *testing.T) {
	link := contact.DeepLink(contact.ChannelTelegram, "acme_channel", "Hello")
	if !strings.HasPrefix(link, "https://t.me/acme_channel?text=") {
		t.Errorf("clean telegram target should not be mangled: %q", link)
	}
}

// ─────────────────────────── HandoffForm structure ───────────────────────────

func TestHandoffForm_ReturnsRawHTML(t *testing.T) {
	n := contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelWhatsApp,
		Target:  "+6281234567890",
	})
	if _, ok := n.(view.RawHTML); !ok {
		t.Fatalf("HandoffForm returned %T, want view.RawHTML", n)
	}
}

func TestHandoffForm_CarriesDataAttributes(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel:  contact.ChannelWhatsApp,
		Target:   "+628111222333",
		Template: "Hi {{name}}",
	}))

	if !strings.Contains(html, `data-contact-form`) {
		t.Errorf("missing data-contact-form attribute: %s", html)
	}
	if !strings.Contains(html, `data-contact-channel="whatsapp"`) {
		t.Errorf("missing data-contact-channel: %s", html)
	}
	if !strings.Contains(html, `data-contact-target="+628111222333"`) {
		t.Errorf("missing data-contact-target: %s", html)
	}
	if !strings.Contains(html, `data-contact-template="Hi {{name}}"`) {
		t.Errorf("missing data-contact-template: %s", html)
	}
}

func TestHandoffForm_NoTemplate_OmitsTemplateAttr(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelMailto,
		Target:  "hi@example.com",
	}))
	if strings.Contains(html, "data-contact-template") {
		t.Errorf("no Template → data-contact-template should be absent: %s", html)
	}
}

// ─────────────────────────── method="GET" no-JS fallback ───────────────────────────

func TestHandoffForm_MethodIsGET(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelMailto,
		Target:  "hi@example.com",
	}))
	if !strings.Contains(html, `method="GET"`) {
		t.Errorf("form must carry method=GET for no-JS fallback: %s", html)
	}
}

func TestHandoffForm_FallbackAction_Emitted(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel:        contact.ChannelWhatsApp,
		Target:         "+6281234567890",
		FallbackAction: "/contact/redirect",
	}))
	if !strings.Contains(html, `action="/contact/redirect"`) {
		t.Errorf("FallbackAction not emitted: %s", html)
	}
}

func TestHandoffForm_NoFallbackAction_ActionAttrAbsent(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelWhatsApp,
		Target:  "+6281234567890",
	}))
	if strings.Contains(html, ` action=`) {
		t.Errorf("no FallbackAction → action attr should be absent: %s", html)
	}
}

// ─────────────────────────── fields ───────────────────────────

func TestHandoffForm_Fields_RenderedAsInputs(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelWhatsApp,
		Target:  "+6281234567890",
		Fields: []contact.FormField{
			{Name: "name", Label: "Your name"},
			{Name: "phone", Label: "Phone"},
		},
	}))

	if count := strings.Count(html, `<input type="text"`); count != 2 {
		t.Errorf("want 2 text inputs, got %d: %s", count, html)
	}
	if !strings.Contains(html, `name="name"`) {
		t.Errorf("missing name=name attr: %s", html)
	}
	if !strings.Contains(html, `name="phone"`) {
		t.Errorf("missing name=phone attr: %s", html)
	}
	if !strings.Contains(html, "Your name") {
		t.Errorf("missing label text 'Your name': %s", html)
	}
}

func TestHandoffForm_MultilineField_RendersTextarea(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelWhatsApp,
		Target:  "+6281234567890",
		Fields: []contact.FormField{
			{Name: "message", Label: "Message", Multiline: true},
		},
	}))

	if !strings.Contains(html, `<textarea`) {
		t.Errorf("Multiline:true should render <textarea>: %s", html)
	}
	if strings.Contains(html, `<input type="text"`) {
		t.Errorf("Multiline:true should not render <input type=text>: %s", html)
	}
}

func TestHandoffForm_RequiredField_EmitsRequiredAttr(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelWhatsApp,
		Target:  "+6281234567890",
		Fields: []contact.FormField{
			{Name: "name", Label: "Name", Required: true},
		},
	}))

	if !strings.Contains(html, ` required`) {
		t.Errorf("Required:true should emit required attr: %s", html)
	}
}

func TestHandoffForm_Placeholder_EmittedWhenSet(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelWhatsApp,
		Target:  "+6281234567890",
		Fields: []contact.FormField{
			{Name: "name", Label: "Name", Placeholder: "e.g. Alice"},
		},
	}))

	if !strings.Contains(html, `placeholder="e.g. Alice"`) {
		t.Errorf("Placeholder not emitted: %s", html)
	}
}

func TestHandoffForm_NoPlaceholder_AttrAbsent(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelWhatsApp,
		Target:  "+6281234567890",
		Fields: []contact.FormField{
			{Name: "name", Label: "Name"},
		},
	}))

	if strings.Contains(html, "placeholder") {
		t.Errorf("empty Placeholder should omit placeholder attr: %s", html)
	}
}

// ─────────────────────────── empty fields ───────────────────────────

func TestHandoffForm_EmptyFields_OnlySubmitButton(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelWhatsApp,
		Target:  "+6281234567890",
	}))

	if strings.Contains(html, `<input`) {
		t.Errorf("no Fields → no <input> expected: %s", html)
	}
	if !strings.Contains(html, `<button type="submit"`) {
		t.Errorf("missing submit button: %s", html)
	}
}

// ─────────────────────────── SubmitLabel ───────────────────────────

func TestHandoffForm_DefaultSubmitLabel(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelWhatsApp,
		Target:  "+6281234567890",
	}))

	if !strings.Contains(html, `>Send</button>`) {
		t.Errorf("default SubmitLabel should be 'Send': %s", html)
	}
}

func TestHandoffForm_CustomSubmitLabel(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel:     contact.ChannelWhatsApp,
		Target:      "+6281234567890",
		SubmitLabel: "Chat via WhatsApp",
	}))

	if !strings.Contains(html, `>Chat via WhatsApp</button>`) {
		t.Errorf("custom SubmitLabel not found: %s", html)
	}
}

// ─────────────────────────── Class and ID ───────────────────────────

func TestHandoffForm_Class_Emitted(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelWhatsApp,
		Target:  "+6281234567890",
		Class:   "contact-form mt-8",
	}))

	if !strings.Contains(html, `class="contact-form mt-8"`) {
		t.Errorf("Class not emitted: %s", html)
	}
}

func TestHandoffForm_ID_Emitted(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelWhatsApp,
		Target:  "+6281234567890",
		ID:      "contact-section",
	}))

	if !strings.Contains(html, `id="contact-section"`) {
		t.Errorf("ID not emitted: %s", html)
	}
}

func TestHandoffForm_NoClassNoID_AttrsAbsent(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelWhatsApp,
		Target:  "+6281234567890",
	}))

	if strings.Contains(html, ` class=`) {
		t.Errorf("empty Class should emit no class attr: %s", html)
	}
	if strings.Contains(html, ` id=`) {
		t.Errorf("empty ID should emit no id attr: %s", html)
	}
}

// ─────────────────────────── each channel data-contact-channel ───────────────────────────

func TestHandoffForm_ChannelMailto(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelMailto,
		Target:  "hi@example.com",
	}))
	if !strings.Contains(html, `data-contact-channel="mailto"`) {
		t.Errorf("channel not set to 'mailto': %s", html)
	}
}

func TestHandoffForm_ChannelSMS(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelSMS,
		Target:  "+628111222333",
	}))
	if !strings.Contains(html, `data-contact-channel="sms"`) {
		t.Errorf("channel not set to 'sms': %s", html)
	}
}

func TestHandoffForm_ChannelTelegram(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelTelegram,
		Target:  "hexagobot",
	}))
	if !strings.Contains(html, `data-contact-channel="telegram"`) {
		t.Errorf("channel not set to 'telegram': %s", html)
	}
}

// ─────────────────────────── XSS / escaping ───────────────────────────

func TestHandoffForm_TargetEscaped(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelWhatsApp,
		Target:  `"><script>alert(1)</script>`,
	}))
	if strings.Contains(html, `"><script>`) {
		t.Errorf("target not escaped — XSS surface: %s", html)
	}
}

func TestHandoffForm_SubmitLabelEscaped(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel:     contact.ChannelWhatsApp,
		Target:      "+6281234567890",
		SubmitLabel: "<script>alert(1)</script>",
	}))
	if strings.Contains(html, `<script>alert`) {
		t.Errorf("SubmitLabel not escaped — XSS surface: %s", html)
	}
	if !strings.Contains(html, `&lt;script&gt;`) {
		t.Errorf("expected escaped SubmitLabel: %s", html)
	}
}

func TestHandoffForm_FieldLabelEscaped(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelWhatsApp,
		Target:  "+6281234567890",
		Fields: []contact.FormField{
			{Name: "x", Label: `<img onerror="alert(1)">`},
		},
	}))
	if strings.Contains(html, `<img onerror`) {
		t.Errorf("field label not escaped — XSS surface: %s", html)
	}
}

// ─────────────────────────── ContactScript ───────────────────────────

func TestContactScript_ReturnsViewScript(t *testing.T) {
	n := contact.ContactScript()
	if _, ok := n.(view.Script); !ok {
		t.Fatalf("ContactScript must return view.Script, got %T", n)
	}
}

func TestContactScript_BodyNotEmpty(t *testing.T) {
	sc := contact.ContactScript().(view.Script)
	if strings.TrimSpace(sc.Body) == "" {
		t.Error("ContactScript body must not be empty")
	}
}

func TestContactScript_ContainsDeepLinkBuilder(t *testing.T) {
	sc := contact.ContactScript().(view.Script)
	// The script must contain the wa.me deep-link scheme.
	if !strings.Contains(sc.Body, "wa.me") {
		t.Error("ContactScript must contain wa.me deep-link logic")
	}
}

func TestContactScript_ContainsTemplateExpander(t *testing.T) {
	sc := contact.ContactScript().(view.Script)
	// The template expander uses a regex replacement on {{...}} tokens.
	if !strings.Contains(sc.Body, "expandTemplate") {
		t.Error("ContactScript must contain expandTemplate function")
	}
}

func TestContactScript_ContainsNormalizePhone(t *testing.T) {
	sc := contact.ContactScript().(view.Script)
	if !strings.Contains(sc.Body, "normalizePhone") {
		t.Error("ContactScript must contain normalizePhone function")
	}
}

func TestContactScript_BodyDoesNotContainScriptClose(t *testing.T) {
	sc := contact.ContactScript().(view.Script)
	// The renderer invariant: Body must not contain "</script>" to avoid
	// terminating the script element early.
	if strings.Contains(sc.Body, "</script>") {
		t.Error("ContactScript body must not contain </script>")
	}
}

// ─────────────────────────── #812 aria-required + visible indicator ───────────────────────────

func TestHandoffForm_RequiredField_EmitsAriaRequired(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelWhatsApp,
		Target:  "+6281234567890",
		Fields: []contact.FormField{
			{Name: "name", Label: "Name", Required: true},
		},
	}))

	if !strings.Contains(html, `aria-required="true"`) {
		t.Errorf("Required:true should emit aria-required=true (WCAG SC 1.3.1 / 3.3.2): %s", html)
	}
}

func TestHandoffForm_RequiredField_EmitsVisibleIndicator(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelWhatsApp,
		Target:  "+6281234567890",
		Fields: []contact.FormField{
			{Name: "name", Label: "Name", Required: true},
		},
	}))

	// Visible " *" indicator wrapped in an aria-hidden span so screen
	// readers rely on aria-required and not the symbol.
	if !strings.Contains(html, `aria-hidden="true">*</span>`) {
		t.Errorf("Required:true should emit a visible * indicator (WCAG SC 3.3.2): %s", html)
	}
}

func TestHandoffForm_OptionalField_NoAriaRequired(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelWhatsApp,
		Target:  "+6281234567890",
		Fields: []contact.FormField{
			{Name: "name", Label: "Name"},
		},
	}))

	if strings.Contains(html, `aria-required`) {
		t.Errorf("optional field should not emit aria-required: %s", html)
	}
	if strings.Contains(html, `aria-hidden="true">*`) {
		t.Errorf("optional field should not emit * indicator: %s", html)
	}
}

func TestHandoffForm_RequiredTextarea_EmitsAriaRequired(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelWhatsApp,
		Target:  "+6281234567890",
		Fields: []contact.FormField{
			{Name: "message", Label: "Message", Multiline: true, Required: true},
		},
	}))

	if !strings.Contains(html, `aria-required="true"`) {
		t.Errorf("required textarea should emit aria-required=true: %s", html)
	}
}

// ─────────────────────────── #813 stable ids + error scaffolding ───────────────────────────

func TestHandoffForm_Fields_HaveStableIDs(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelWhatsApp,
		Target:  "+6281234567890",
		Fields: []contact.FormField{
			{Name: "name", Label: "Name"},
			{Name: "email", Label: "Email"},
		},
	}))

	if !strings.Contains(html, `id="contact-field-name"`) {
		t.Errorf("field 'name' should have id=contact-field-name (WCAG SC 1.3.1): %s", html)
	}
	if !strings.Contains(html, `id="contact-field-email"`) {
		t.Errorf("field 'email' should have id=contact-field-email (WCAG SC 1.3.1): %s", html)
	}
}

func TestHandoffForm_Fields_EmitErrorContainer(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelWhatsApp,
		Target:  "+6281234567890",
		Fields: []contact.FormField{
			{Name: "name", Label: "Name"},
		},
	}))

	// role=alert + aria-live=polite error container.
	if !strings.Contains(html, `id="contact-field-name-error"`) {
		t.Errorf("missing error container id (WCAG SC 4.1.3): %s", html)
	}
	if !strings.Contains(html, `role="alert"`) {
		t.Errorf("error container must have role=alert (WCAG SC 4.1.3): %s", html)
	}
	if !strings.Contains(html, `aria-live="polite"`) {
		t.Errorf("error container must have aria-live=polite: %s", html)
	}
}

func TestHandoffForm_Fields_InputAriaDescribedBy(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelWhatsApp,
		Target:  "+6281234567890",
		Fields: []contact.FormField{
			{Name: "name", Label: "Name"},
		},
	}))

	// Input must be wired to its error container.
	if !strings.Contains(html, `aria-describedby="contact-field-name-error"`) {
		t.Errorf("input missing aria-describedby wired to error container (WCAG SC 1.3.1): %s", html)
	}
}

func TestHandoffForm_Fields_LabelForAssociation(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelWhatsApp,
		Target:  "+6281234567890",
		Fields: []contact.FormField{
			{Name: "name", Label: "Name"},
		},
	}))

	// <label for="contact-field-name"> must be present.
	if !strings.Contains(html, `<label for="contact-field-name"`) {
		t.Errorf("label missing for= association with field id (WCAG SC 1.3.1): %s", html)
	}
}

// ─────────────────────────── #814 FormField.Type + autocomplete ───────────────────────────

func TestHandoffForm_TypeEmail_EmitsEmailInput(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelWhatsApp,
		Target:  "+6281234567890",
		Fields: []contact.FormField{
			{Name: "email", Label: "Email", Type: "email"},
		},
	}))

	if !strings.Contains(html, `type="email"`) {
		t.Errorf("Type:email should emit type=email (WCAG SC 1.3.5): %s", html)
	}
	if !strings.Contains(html, `autocomplete="email"`) {
		t.Errorf("Type:email should emit autocomplete=email (WCAG SC 1.3.5): %s", html)
	}
}

func TestHandoffForm_TypeTel_EmitsTelInput(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelWhatsApp,
		Target:  "+6281234567890",
		Fields: []contact.FormField{
			{Name: "phone", Label: "Phone", Type: "tel"},
		},
	}))

	if !strings.Contains(html, `type="tel"`) {
		t.Errorf("Type:tel should emit type=tel (WCAG SC 1.3.5): %s", html)
	}
	if !strings.Contains(html, `autocomplete="tel"`) {
		t.Errorf("Type:tel should emit autocomplete=tel (WCAG SC 1.3.5): %s", html)
	}
}

func TestHandoffForm_TypeEmpty_DefaultsToText(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelWhatsApp,
		Target:  "+6281234567890",
		Fields: []contact.FormField{
			{Name: "name", Label: "Name"},
		},
	}))

	if !strings.Contains(html, `type="text"`) {
		t.Errorf("empty Type should default to type=text: %s", html)
	}
	// Default text type should not emit an autocomplete attribute.
	if strings.Contains(html, `autocomplete=`) {
		t.Errorf("default type=text should not emit autocomplete attr: %s", html)
	}
}

func TestHandoffForm_TypeText_ExplicitNoAutocomplete(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelWhatsApp,
		Target:  "+6281234567890",
		Fields: []contact.FormField{
			{Name: "name", Label: "Name", Type: "text"},
		},
	}))

	if !strings.Contains(html, `type="text"`) {
		t.Errorf("explicit Type:text should emit type=text: %s", html)
	}
	if strings.Contains(html, `autocomplete=`) {
		t.Errorf("explicit Type:text should not emit autocomplete attr: %s", html)
	}
}

func TestHandoffForm_TypeIgnoredForMultiline(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelWhatsApp,
		Target:  "+6281234567890",
		Fields: []contact.FormField{
			{Name: "message", Label: "Message", Multiline: true, Type: "email"},
		},
	}))

	// Multiline fields always render <textarea>; Type is irrelevant.
	if !strings.Contains(html, `<textarea`) {
		t.Errorf("Multiline:true must render textarea regardless of Type: %s", html)
	}
	if strings.Contains(html, `type="email"`) {
		t.Errorf("Multiline:true must not emit type attr from Type field: %s", html)
	}
}

// ─────────────────────────── #816 AriaLabel / AriaLabelledBy ───────────────────────────

func TestHandoffForm_AriaLabel_Emitted(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel:   contact.ChannelWhatsApp,
		Target:    "+6281234567890",
		AriaLabel: "Contact us form",
	}))

	if !strings.Contains(html, `aria-label="Contact us form"`) {
		t.Errorf("AriaLabel not emitted on form element (WCAG SC 4.1.2): %s", html)
	}
}

func TestHandoffForm_AriaLabelledBy_Emitted(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel:        contact.ChannelWhatsApp,
		Target:         "+6281234567890",
		AriaLabelledBy: "contact-heading",
	}))

	if !strings.Contains(html, `aria-labelledby="contact-heading"`) {
		t.Errorf("AriaLabelledBy not emitted on form element (WCAG SC 4.1.2): %s", html)
	}
}

func TestHandoffForm_AriaLabel_TakesPrecedenceOverLabelledBy(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel:        contact.ChannelWhatsApp,
		Target:         "+6281234567890",
		AriaLabel:      "Contact us",
		AriaLabelledBy: "contact-heading",
	}))

	if !strings.Contains(html, `aria-label="Contact us"`) {
		t.Errorf("AriaLabel should be emitted when both AriaLabel and AriaLabelledBy are set: %s", html)
	}
	if strings.Contains(html, `aria-labelledby=`) {
		t.Errorf("AriaLabelledBy should be suppressed when AriaLabel is also set: %s", html)
	}
}

func TestHandoffForm_NoAriaLabel_NoAriaLandmark(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel: contact.ChannelWhatsApp,
		Target:  "+6281234567890",
	}))

	if strings.Contains(html, `aria-label=`) {
		t.Errorf("no AriaLabel set → aria-label should be absent: %s", html)
	}
	if strings.Contains(html, `aria-labelledby=`) {
		t.Errorf("no AriaLabelledBy set → aria-labelledby should be absent: %s", html)
	}
}

func TestHandoffForm_AriaLabel_Escaped(t *testing.T) {
	html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
		Channel:   contact.ChannelWhatsApp,
		Target:    "+6281234567890",
		AriaLabel: `"><script>alert(1)</script>`,
	}))
	if strings.Contains(html, `"><script>`) {
		t.Errorf("AriaLabel not escaped — XSS surface: %s", html)
	}
}

// ─────────────────────────── FallbackAction URL security (sec3-C) ───────────────────────────

// TestHandoffForm_FallbackAction_DangerousSchemeNeutralised asserts that a
// javascript:/data:/vbscript: FallbackAction does not survive into the
// form action= attribute. A javascript: form action executes when the user
// submits the form — same XSS vector as href.
func TestHandoffForm_FallbackAction_DangerousSchemeNeutralised(t *testing.T) {
	payloads := []string{
		"javascript:alert(1)",
		"JaVaScRiPt:alert(1)",
		"data:text/html,<form>",
		"vbscript:msgbox(1)",
	}
	for _, payload := range payloads {
		t.Run(payload, func(t *testing.T) {
			html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
				Channel:        contact.ChannelWhatsApp,
				Target:         "+6281234567890",
				FallbackAction: payload,
			}))
			lower := strings.ToLower(html)
			for _, scheme := range []string{"javascript:", "vbscript:", "data:"} {
				if strings.Contains(lower, scheme) {
					t.Errorf("dangerous scheme %q survived in form action for payload %q\n HTML: %s",
						scheme, payload, html)
				}
			}
		})
	}
}

// TestHandoffForm_FallbackAction_LegitimatePassThrough guards against
// over-blocking: a real /relative or https:// FallbackAction must survive.
func TestHandoffForm_FallbackAction_LegitimatePassThrough(t *testing.T) {
	for _, action := range []string{"/contact/fallback", "https://example.com/contact"} {
		t.Run(action, func(t *testing.T) {
			html := htmlOf(t, contact.HandoffForm(contact.HandoffOpts{
				Channel:        contact.ChannelWhatsApp,
				Target:         "+6281234567890",
				FallbackAction: action,
			}))
			if !strings.Contains(html, `action="`+action+`"`) {
				t.Errorf("legitimate FallbackAction %q was blocked\n HTML: %s", action, html)
			}
		})
	}
}

// ─────────────────────────── channel constants ───────────────────────────

func TestChannelConstants(t *testing.T) {
	cases := []struct {
		constant contact.Channel
		want     string
	}{
		{contact.ChannelWhatsApp, "whatsapp"},
		{contact.ChannelMailto, "mailto"},
		{contact.ChannelSMS, "sms"},
		{contact.ChannelTelegram, "telegram"},
	}
	for _, tc := range cases {
		if string(tc.constant) != tc.want {
			t.Errorf("Channel constant %q = %q, want %q", tc.constant, string(tc.constant), tc.want)
		}
	}
}

// ─────────────────────────── #5464: htmx re-init + idempotence guard ───────────────────────────

// TestContactJS_HTMXAfterSwapReinitWithGuard pins #5464: the script must
// re-run init on htmx:afterSwap (a boosted navigation does not fire
// DOMContentLoaded and does not execute head scripts) and guard each form
// with data-contact-init so repeated runs do not double-bind the submit
// listener.
func TestContactJS_HTMXAfterSwapReinitWithGuard(t *testing.T) {
	sc, ok := contact.ContactScript().(view.Script)
	if !ok {
		t.Fatal("ContactScript must return a view.Script node")
	}
	for _, want := range []string{"htmx:afterSwap", "data-contact-init"} {
		if !strings.Contains(sc.Body, want) {
			t.Errorf("contact.js must contain %q (issue #5464)", want)
		}
	}
}
