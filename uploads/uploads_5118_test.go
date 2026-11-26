package uploads_test

import (
	"net/http"
	"strings"
	"testing"
)

// #5118: the opt-in SVG sanitizer must keep only SVG-namespace elements from a
// positive allow-list. XHTML-namespace iframe/embed/object/meta and the
// srcdoc/data/action attributes previously passed through unchanged.
func TestSVGSanitization_ForeignMarkupDropped(t *testing.T) {
	const xhtml = `xmlns="http://www.w3.org/1999/xhtml"`
	cases := map[string]string{
		"iframe-srcdoc":            `<iframe ` + xhtml + ` srcdoc="&lt;script&gt;alert(1)&lt;/script&gt;"/>`,
		"embed":                    `<embed ` + xhtml + ` src="https://evil.example/x.swf"/>`,
		"object":                   `<object ` + xhtml + ` data="https://evil.example/x.html"/>`,
		"meta-refresh":             `<meta ` + xhtml + ` http-equiv="refresh" content="0;url=https://evil.example"/>`,
		"prefixed-iframe":          `<h:iframe xmlns:h="http://www.w3.org/1999/xhtml" srcdoc="x"/>`,
		"unprefixed-svg-ns-iframe": `<iframe srcdoc="&lt;script&gt;alert(1)&lt;/script&gt;"/>`,
		"nested-in-g":              `<g><iframe ` + xhtml + ` srcdoc="x"/></g>`,
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><rect id="keep"/>` + payload + `</svg>`)
			stored, status := uploadSVGBody(t, svg)
			if status != http.StatusOK {
				t.Fatalf("want 200; got %d", status)
			}
			for _, bad := range []string{"iframe", "embed", "object", "meta", "srcdoc", "evil.example", "script"} {
				if strings.Contains(stored, bad) {
					t.Errorf("#5118: %q survived sanitization; stored=%s", bad, stored)
				}
			}
			if !strings.Contains(stored, `id="keep"`) {
				t.Errorf("sibling <rect> lost; stored=%s", stored)
			}
		})
	}
}

// Attributes srcdoc/data/action/formaction and foreign-namespace attributes
// are dropped even on an otherwise allowed SVG element.
func TestSVGSanitization_DangerousAttributesDropped(t *testing.T) {
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg" xmlns:h="http://www.w3.org/1999/xhtml">` +
		`<rect id="r" srcdoc="x" data="https://evil.example" action="https://evil.example" formaction="y" h:onclick="z" h:foo="bar"/>` +
		`</svg>`)
	stored, status := uploadSVGBody(t, svg)
	if status != http.StatusOK {
		t.Fatalf("want 200; got %d", status)
	}
	for _, bad := range []string{"srcdoc", "data=", "action", "evil.example", "h:foo", "bar"} {
		if strings.Contains(stored, bad) {
			t.Errorf("#5118: %q survived; stored=%s", bad, stored)
		}
	}
	if !strings.Contains(stored, `id="r"`) {
		t.Errorf("rect id lost; stored=%s", stored)
	}
}

// A representative benign SVG must round-trip: the allow-list must not eat
// ordinary content.
func TestSVGSanitization_BenignSVGPreserved(t *testing.T) {
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" viewBox="0 0 10 10">` +
		`<title>t</title><defs><linearGradient id="g"><stop offset="0" stop-color="red"/></linearGradient>` +
		`<clipPath id="c"><circle cx="5" cy="5" r="4"/></clipPath><filter id="f"><feGaussianBlur stdDeviation="1"/></filter></defs>` +
		`<g fill="url(#g)"><path d="M0 0L10 10"/><ellipse cx="1" cy="1" rx="1" ry="1"/><text x="1" y="1"><tspan>hi</tspan></text>` +
		`<use xlink:href="#c"/><animate attributeName="opacity" values="0;1" dur="1s"/></g></svg>`)
	stored, status := uploadSVGBody(t, svg)
	if status != http.StatusOK {
		t.Fatalf("want 200; got %d", status)
	}
	for _, want := range []string{"<title", "linearGradient", "<stop", "clipPath", "<circle", "feGaussianBlur", "<path", "<ellipse", "<tspan", "<use", "<animate", "viewBox"} {
		if !strings.Contains(stored, want) {
			t.Errorf("benign element/attr %q lost; stored=%s", want, stored)
		}
	}
}
