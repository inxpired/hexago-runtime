package viewrender

import "testing"

// TestBadgeClass pins viewrender.BadgeClass — the enum/status pill class
// resolver added in the UX-B1 chrome-CSS cluster. It returns the base "badge"
// class plus a semantic tone modifier keyed off the displayed value so status
// is conveyed by colour, not text alone (WCAG 1.4.1). Unrecognised values stay
// the neutral "badge".
func TestBadgeClass(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		// success tokens (green)
		{"Active", "badge badge-success"},
		{"active", "badge badge-success"},
		{"Paid", "badge badge-success"},
		{"Approved", "badge badge-success"},
		{"Completed", "badge badge-success"},
		{"Resolved", "badge badge-success"},

		// warning tokens (amber)
		{"Pending", "badge badge-warning"},
		{"Processing", "badge badge-warning"},
		{"Draft", "badge badge-warning"},
		{"Partially Paid", "badge badge-warning"}, // "partially" wins (warning before success)
		{"partially_paid", "badge badge-warning"},

		// danger tokens (red)
		{"Failed", "badge badge-danger"},
		{"Cancelled", "badge badge-danger"},
		{"Overdue", "badge badge-danger"},
		{"Expired", "badge badge-danger"},
		{"Unpaid", "badge badge-danger"},   // whole-word "unpaid", NOT substring "paid"
		{"Inactive", "badge badge-danger"}, // whole-word "inactive", NOT substring "active"

		// compound — worst state wins (danger > warning > success)
		{"payment_failed", "badge badge-danger"},
		{"approval_pending", "badge badge-warning"},

		// negation — neutral, never the tone of the negated word (#5469)
		{"not_completed", "badge"},
		{"not_paid", "badge"},
		{"non_active", "badge"},
		{"No Errors", "badge"},
		{"Not Failed", "badge"},
		{"validation_errors", "badge badge-danger"},
		{"nothing", "badge"},

		// neutral — no recognised status word
		{"Male", "badge"},
		{"Female", "badge"},
		{"Bpjs", "badge"},
		{"Per M2", "badge"},
		{"Prepaid", "badge"}, // must NOT match "paid" (substring guard)
		{"", "badge"},
		{"—", "badge"},
	}
	for _, c := range cases {
		if got := BadgeClass(c.in); got != c.want {
			t.Errorf("BadgeClass(%q) = %q; want %q", c.in, got, c.want)
		}
	}
}

// TestBadgeClass_AlwaysCarriesBase asserts every result includes the base
// "badge" class, so a badge span is always stylable even when the value names
// no recognised status.
func TestBadgeClass_AlwaysCarriesBase(t *testing.T) {
	for _, v := range []string{"", "Active", "Pending", "Failed", "anything", "Male"} {
		got := BadgeClass(v)
		if got != "badge" && got != "badge badge-success" &&
			got != "badge badge-warning" && got != "badge badge-danger" {
			t.Errorf("BadgeClass(%q) = %q; want the base 'badge' plus at most one tone modifier", v, got)
		}
		// The literal "badge" token must always lead.
		if len(got) < 5 || got[:5] != "badge" {
			t.Errorf("BadgeClass(%q) = %q; must always lead with the base 'badge' class", v, got)
		}
	}
}
