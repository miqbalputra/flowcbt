package users

import (
	"context"
	"errors"
	"strings"
	"testing"

	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/httpx"
)

func TestStaffIssueTenantStatusAndSuperadminWithoutTenant(t *testing.T) {
	for _, tc := range []struct {
		status   string
		wantCode string
	}{
		{status: "active"},
		{status: "read_only"},
		{status: "suspended", wantCode: "TENANT_SUSPENDED"},
		{status: "unknown", wantCode: "TENANT_STATUS_INVALID"},
		{status: "missing", wantCode: "TENANT_NOT_FOUND"},
	} {
		t.Run(tc.status, func(t *testing.T) {
			current := activeStaffCurrentUser()
			exec := &sessionIssuerExec{id: 52, current: current, tenantStatus: tc.status}
			claims := &auth.Claims{UserID: "user-1", TenantID: "tenant-1", Role: "owner", Typ: "staff"}
			expected := staffIssueExpectation{Purpose: staffIssuePassword, PasswordHash: "hash", Role: "owner", TenantID: "tenant-1"}
			_, err := staffIssueTestModule().issueTx(context.Background(), exec, "user-1", "agent", claims, expected)
			if tc.wantCode == "" {
				if err != nil || strings.Join(exec.order, ",") != "lock_tenant,lock_user,exec,insert" {
					t.Fatalf("status %s harus issuance dengan lock order benar: err=%v order=%#v", tc.status, err, exec.order)
				}
				return
			}
			var apiErr *httpx.APIError
			if !errors.As(err, &apiErr) || apiErr.Code != tc.wantCode || exec.query != "" || exec.execSQL != "" {
				t.Fatalf("status %s harus ditolak sebelum INSERT: err=%v order=%#v", tc.status, err, exec.order)
			}
		})
	}

	t.Run("superadmin platform tanpa tenant", func(t *testing.T) {
		current := activeStaffCurrentUser()
		current.role = "superadmin"
		current.tenantID = ""
		exec := &sessionIssuerExec{id: 53, current: current, tenantStatus: "suspended"}
		claims := &auth.Claims{UserID: "root-1", Role: "superadmin", Typ: "staff"}
		expected := staffIssueExpectation{Purpose: staffIssuePassword, PasswordHash: "hash", Role: "superadmin"}
		if _, err := staffIssueTestModule().issueTx(context.Background(), exec, "root-1", "agent", claims, expected); err != nil {
			t.Fatalf("superadmin tanpa tenant tidak boleh membutuhkan lock tenant: %v", err)
		}
		if strings.Join(exec.order, ",") != "lock_user,exec,insert" {
			t.Fatalf("superadmin harus user->refresh tanpa tenant lock: %#v", exec.order)
		}
	})
}
