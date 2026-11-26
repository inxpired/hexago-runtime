package htmx_test

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/htmx"
)

// TestCSRFIssueMiddlewareWithOpts_InvalidCIDRPanics guards #5427: an invalid
// TrustedProxyCIDRs entry must fail loudly at wire time, never be dropped
// (which would leave an empty list that trusts X-Forwarded-Proto from anyone).
func TestCSRFIssueMiddlewareWithOpts_InvalidCIDRPanics(t *testing.T) {
	cases := map[string][]string{
		"all invalid":        {"10.0.0/8"},
		"one of several bad": {"127.0.0.1/32", "not-a-cidr", "10.0.0.0/8"},
		"bare ip":            {"10.0.0.1"},
	}
	for name, cidrs := range cases {
		t.Run(name, func(t *testing.T) {
			defer func() {
				r := recover()
				msg, ok := r.(string)
				if !ok {
					t.Errorf("expected a string panic for an invalid CIDR entry, got %v", r)
					return
				}
				if !strings.Contains(msg, "TrustedProxyCIDRs") {
					t.Errorf("panic message %q should name TrustedProxyCIDRs", msg)
				}
			}()
			_ = htmx.CSRFIssueMiddlewareWithOpts("csrf", htmx.CSRFIssueOpts{TrustedProxyCIDRs: cidrs})
		})
	}
}

// TestCSRFIssueMiddlewareWithOpts_ValidAndEmptyDoNotPanic pins that the
// existing valid and empty configurations still wire cleanly.
func TestCSRFIssueMiddlewareWithOpts_ValidAndEmptyDoNotPanic(t *testing.T) {
	_ = htmx.CSRFIssueMiddlewareWithOpts("csrf", htmx.CSRFIssueOpts{})
	_ = htmx.CSRFIssueMiddlewareWithOpts("csrf", htmx.CSRFIssueOpts{TrustedProxyCIDRs: []string{"127.0.0.1/32", "::1/128", "10.0.0.0/8"}})
}
