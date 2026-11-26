package intersvcauth

import (
	"context"
	"testing"
)

// TestWithTenantContext pins both branches of the public tenant-stamp
// helper (currently 0% covered): a non-empty tenant ID is stamped and
// reads back via TenantFromContext[OK]; an empty tenant ID is a no-op
// (the context key stays absent, so TenantFromContextOK reports false —
// the contract that makes "no tenant_id claim" reliably detectable).
func TestWithTenantContext(t *testing.T) {
	ctx := WithTenantContext(context.Background(), "org-7")
	if got := TenantFromContext(ctx); got != "org-7" {
		t.Errorf("TenantFromContext after WithTenantContext = %q; want org-7", got)
	}
	if v, ok := TenantFromContextOK(ctx); !ok || v != "org-7" {
		t.Errorf("TenantFromContextOK = (%q,%v); want (org-7,true)", v, ok)
	}

	same := WithTenantContext(context.Background(), "")
	if v, ok := TenantFromContextOK(same); ok || v != "" {
		t.Errorf("empty tenant must be a no-op; TenantFromContextOK = (%q,%v); want (\"\",false)", v, ok)
	}
}
