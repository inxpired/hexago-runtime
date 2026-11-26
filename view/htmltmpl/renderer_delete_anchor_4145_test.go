package htmltmpl_test

// renderer_delete_anchor_4145_test.go — the renderer half of the #4145 no-JS
// delete control. The generated row control is a view.Link carrying a FULL
// HTMXBehavior (verb + confirm + swap + target + a typed On handler), a
// composition nothing else exercised: the existing hx-on positive control uses
// a Canvas, and the Link tests use bare hrefs. If any one of these attributes
// silently stopped being emitted on an <a>, the control would degrade to a
// plain navigation (never issuing the htmx DELETE) or to an unconfirmed
// one-click delete — both silent, both destructive.

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view"
)

func TestDeleteAnchor_CarriesEveryHTMXAttribute(t *testing.T) {
	got := renderFragmentStr(t, view.Link{
		Href:      "/widgets/delete/w1",
		Label:     "Delete",
		Class:     "widget-delete-link row-action-delete",
		AriaLabel: "Delete widget",
		Behavior: view.HTMXBehavior{
			Delete:  "/widgets/w1",
			Confirm: "Delete widget Acme?",
			Swap:    "none",
			Target:  "this",
			On: map[string]string{
				"htmx:after-request": "if(!event.detail.xhr.getResponseHeader('HX-Trigger')){var s=document.getElementById('widget-form-errors');if(s){s.classList.add('flash','flash-error');}}",
			},
		},
		Attrs: map[string]string{
			"data-msg-confirm-ok":     "Delete",
			"data-msg-confirm-cancel": "Cancel",
		},
	})

	for _, want := range []string{
		// The no-JS half: a real anchor to the confirmation page. htmx cancels
		// its default navigation when JS is present (shouldCancel matches an
		// <a href> with a non-fragment target), so the two halves never race.
		`<a href="/widgets/delete/w1"`,
		`class="widget-delete-link row-action-delete"`,
		`hx-delete="/widgets/w1"`,
		`hx-confirm="Delete widget Acme?"`,
		`hx-swap="none"`,
		`hx-target="this"`,
		`aria-label="Delete widget"`,
		// The typed On field is the ONLY supported hx-on path (#3197); the
		// Attrs path is blocked, so an emission regression here would silently
		// drop the #4146 error toast with no other signal.
		`hx-on:htmx:after-request="`,
		"getResponseHeader(&#39;HX-Trigger&#39;)",
		// The chrome themed-dialog labels ride the same element htmx reports
		// as evt.detail.elt.
		`data-msg-confirm-ok="Delete"`,
		`data-msg-confirm-cancel="Cancel"`,
		`>Delete</a>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("rendered delete anchor missing %s; got:\n%s", want, got)
		}
	}
	// A Link takes no Tier-2 Kind→class defaults (#625), so nothing competes
	// with row-action-delete's own danger styling in the utilities layer.
	if strings.Contains(got, "bg-primary") || strings.Contains(got, "text-white") {
		t.Errorf("the delete anchor must carry no primary-CTA default tokens; got:\n%s", got)
	}
}
