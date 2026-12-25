package students

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
)

func TestStudentIssueTenantStatusAndLockOrder(t *testing.T) {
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
			exec := &studentSessionExec{id: 91, tenantStatus: tc.status}
			if tc.status == "missing" {
				// Gantikan row tenant dengan ErrNoRows melalui status sentinel yang
				// ditangani fake di bawah.
				exec.tenantStatus = "missing"
			}
			claims := &auth.Claims{UserID: "student-1", TenantID: "tenant-1", Role: "student", Typ: "student", SID: "student-1"}
			_, err := studentRefreshTestModule().issueStudentSessionTx(context.Background(), exec, claims, "agent", "raw", time.Now().Add(time.Hour))
			if tc.wantCode == "" {
				if err != nil || strings.Join(exec.order, ",") != "lock_tenant,lock_student,exec,insert" {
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
}

func TestStudentRefreshReadOnlyRotatesAndSuspendedRevokesWithoutInsert(t *testing.T) {
	t.Run("read only", func(t *testing.T) {
		store := newStudentRefreshStore("read-only-refresh")
		store.tenantStatus = "read_only"
		result, exec, err := store.runRefresh(studentRefreshTestModule(), "read-only-refresh")
		if err != nil || result.apiErr != nil || store.inserts != 1 {
			t.Fatalf("read_only harus tetap dapat rotasi: result=%+v err=%v inserts=%d", result, err, store.inserts)
		}
		if !strings.HasPrefix(strings.Join(exec.order, ","), "read_subject,lock_tenant,lock_student,lock_refresh") {
			t.Fatalf("lock order refresh salah: %#v", exec.order)
		}
	})

	t.Run("suspended", func(t *testing.T) {
		store := newStudentRefreshStore("suspended-refresh")
		store.tenantStatus = "suspended"
		result, exec, err := store.runRefresh(studentRefreshTestModule(), "suspended-refresh")
		if err != nil || result.apiErr == nil || result.apiErr.Code != "TENANT_SUSPENDED" || store.inserts != 0 {
			t.Fatalf("suspended harus ditolak tanpa INSERT: result=%+v err=%v inserts=%d", result, err, store.inserts)
		}
		if strings.Join(exec.order, ",") != "read_subject,lock_tenant,family_revoke" {
			t.Fatalf("suspended hanya boleh revoke family setelah tenant lock: %#v", exec.order)
		}
		for _, token := range store.tokens {
			if !token.revoked {
				t.Fatalf("family suspended harus tercabut: %+v", token)
			}
		}
	})
}

// Pastikan sentinel missing benar-benar dimaknai sebagai baris tenant tidak ada,
// bukan status unknown. Assertion SQL ini juga menjaga FOR SHARE tetap dipakai.
func TestStudentTenantMissingUsesNoRows(t *testing.T) {
	exec := &studentSessionExec{tenantStatus: "missing"}
	row := exec.QueryRow(context.Background(), `SELECT status FROM tenants WHERE id=$1 FOR SHARE`, "tenant-1")
	if err := row.Scan(new(string)); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("missing tenant harus pgx.ErrNoRows, got %v", err)
	}
}
