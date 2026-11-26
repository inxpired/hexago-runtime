// contact.js — messaging-app deep-link contact-form interceptor
// Ships embedded via contact.ContactScript() as a view.Node <script>.
//
// Behaviour:
//   - Finds every [data-contact-form] element and intercepts its submit event.
//   - Reads FormData from the form at submit time.
//   - Expands data-contact-template: replaces {{name}} tokens with the
//     corresponding field value; lines whose token resolved to an empty
//     string are omitted so the visitor never sees blank "Name: " lines.
//   - Builds the channel deep-link URL based on data-contact-channel:
//       whatsapp → https://wa.me/<phone>?text=<message>
//       mailto   → mailto:<address>?body=<message>
//       sms      → sms:<phone>?body=<message>
//       telegram → https://t.me/<username>?text=<message>
//   - Phone normalization (whatsapp / sms): strips leading '+' and all
//     spaces / hyphens before embedding in the URL.
//   - Opens the deep link in a new tab (window.open).
//   - Prevents the default form GET so the page does not navigate away.
//   - No-JS fallback: without this script the form submits via GET to
//     FallbackAction (or the current URL) so the server can handle it.
(function () {
  'use strict';

  /**
   * normalizePhone strips the leading '+' and all spaces / hyphens from a
   * phone string so it embeds cleanly in a wa.me or sms: URL.
   * @param {string} phone
   * @returns {string}
   */
  function normalizePhone(phone) {
    return phone.replace(/^\+/, '').replace(/[\s\-]/g, '');
  }

  /**
   * buildDeepLink constructs the channel-specific deep-link URL.
   * @param {string} channel - one of 'whatsapp' | 'mailto' | 'sms' | 'telegram'
   * @param {string} target  - phone / email / username
   * @param {string} message - the expanded message text
   * @returns {string}
   */
  function buildDeepLink(channel, target, message) {
    var encoded = encodeURIComponent(message);
    switch (channel) {
      case 'whatsapp':
        return 'https://wa.me/' + normalizePhone(target) + '?text=' + encoded;
      case 'mailto':
        return 'mailto:' + target + '?body=' + encoded;
      case 'sms':
        return 'sms:' + normalizePhone(target) + '?body=' + encoded;
      case 'telegram':
        return 'https://t.me/' + target + '?text=' + encoded;
      default:
        return '';
    }
  }

  /**
   * expandTemplate replaces {{name}} tokens with the matching FormData value.
   * Lines that become empty (or whitespace-only) after substitution are
   * omitted so the resulting message has no dangling "Name: " lines.
   * @param {string} tmpl   - the template string (data-contact-template)
   * @param {FormData} data - form data at submit time
   * @returns {string}
   */
  function expandTemplate(tmpl, data) {
    // Replace every {{token}} with the corresponding field value.
    var expanded = tmpl.replace(/\{\{([^}]+)\}\}/g, function (_, key) {
      var val = data.get(key.trim());
      return val !== null ? val : '';
    });

    // Filter out lines that are blank after substitution.
    var lines = expanded.split('\n');
    var kept = [];
    for (var i = 0; i < lines.length; i++) {
      if (lines[i].trim() !== '') {
        kept.push(lines[i]);
      }
    }
    return kept.join('\n');
  }

  /**
   * initContactForm wires the submit interceptor on a single form element.
   * @param {HTMLFormElement} form
   */
  function initContactForm(form) {
    // Idempotent: init() re-runs on every htmx swap (#5464), so an
    // already-wired form must not get a second submit listener (which
    // would open the deep link twice).
    if (form.hasAttribute('data-contact-init')) { return; }
    form.setAttribute('data-contact-init', '1');
    var channel  = form.getAttribute('data-contact-channel') || '';
    var target   = form.getAttribute('data-contact-target')  || '';
    var template = form.getAttribute('data-contact-template') || '';

    form.addEventListener('submit', function (e) {
      e.preventDefault();

      var data    = new FormData(form);
      var message = template ? expandTemplate(template, data) : '';

      // If no template was set, fall back to concatenating all field values.
      if (!template) {
        var parts = [];
        data.forEach(function (val) {
          if (val && String(val).trim() !== '') {
            parts.push(String(val).trim());
          }
        });
        message = parts.join('\n');
      }

      var href = buildDeepLink(channel, target, message);
      if (href) {
        window.open(href, '_blank', 'noopener,noreferrer');
      }
    });
  }

  function init() {
    var forms = Array.prototype.slice.call(
      document.querySelectorAll('[data-contact-form]')
    );
    forms.forEach(initContactForm);
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
  } else {
    init();
  }

  // Re-init after an htmx swap / boosted navigation (#5464): a form injected
  // by a swap would otherwise stay un-intercepted, and the no-JS GET
  // fallback would put the visitor's PII in the query string. The
  // data-contact-init guard makes this safe to run repeatedly. NOTE: htmx
  // does not execute <script> tags placed in a swapped <head>, so the
  // script must be loaded from Page.Body / the persistent layout shell.
  document.addEventListener('htmx:afterSwap', init);
})();
