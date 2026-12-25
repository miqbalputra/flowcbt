package students

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type studentPasswordIssueExec struct {
	currentHash  string
	tenantStatus string
	order        []string
	tenantQuery  string
	inserts      int
	revokes      int
}

func (f *studentPasswordIssueExec) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	upper := strings.ToUpper(query)
	switch {
	case strings.Contains(upper, "FROM TENANTS") && (strings.Contains(upper, "FOR KEY SHARE") || strings.Contains(upper, "FOR SHARE")):
		f.order = append(f.order, "lock_tenant")
		f.tenantQuery = query
		status := f.tenantStatus
		if status == "" {
			status = "active"
		}
		return studentRefreshRow{scan: func(dest ...any) error {
			*(dest[0].(*string)) = status
			return nil
		}}
	case strings.Contains(upper, "FROM STUDENTS") && strings.Contains(upper, "FOR UPDATE"):
		f.order = append(f.order, "lock_student")
		if strings.Contains(upper, "PASSWORD_HASH") {
			return studentRefreshRow{scan: func(dest ...any) error {
				if len(dest) != 4 {
					return fmt.Errorf("password lock scan destination=%d", len(dest))
				}
				*(dest[0].(*string)) = "active"
				*(dest[1].(*bool)) = false
				*(dest[2].(*string)) = "tenant-1"
				*(dest[3].(*string)) = f.currentHash
				return nil
			}}
		}
		return studentRefreshRow{scan: func(dest ...any) error {
			if len(dest) != 3 {
				return fmt.Errorf("generic lock scan destination=%d", len(dest))
			}
			*(dest[0].(*string)) = "active"
			*(dest[1].(*bool)) = false
			*(dest[2].(*string)) = "tenant-1"
			return nil
		}}
	case strings.Contains(upper, "INSERT INTO REFRESH_TOKENS"):
		f.order = append(f.order, "insert")
		f.inserts++
		return studentSessionRow{id: 77}
	default:
		return studentRefreshRow{scan: func(...any) error { return fmt.Errorf("unexpected query: %s", query) }}
	}
}

func (f *studentPasswordIssueExec) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	if !strings.Contains(strings.ToUpper(query), "UPDATE REFRESH_TOKENS SET REVOKED=TRUE") {
		return pgconn.CommandTag{}, fmt.Errorf("unexpected exec: %s", query)
	}
	f.order = append(f.order, "revoke")
	f.revokes++
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func TestStudentPasswordIssueRevalidatesExpectedHashBeforeWrites(t *testing.T) {
	m := studentRefreshTestModule()
	claims := &auth.Claims{UserID: "student-1", TenantID: "tenant-1", Role: "student", Typ: "student", SID: "student-1"}

	t.Run("hash current", func(t *testing.T) {
		exec := &studentPasswordIssueExec{currentHash: "old-hash"}
		access, err := m.issueStudentSessionForPasswordTx(context.Background(), exec, claims, "agent", "raw", time.Now().Add(time.Hour), "old-hash")
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := auth.VerifyAccessToken("student-refresh-transaction-test", access)
		if err != nil || parsed.ID != "77" {
			t.Fatalf("jti issuance berubah: claims=%+v err=%v", parsed, err)
		}
		if strings.Join(exec.order, ",") != "lock_tenant,lock_student,revoke,insert" || exec.revokes != 1 || exec.inserts != 1 {
			t.Fatalf("urutan issuance tidak benar: order=%#v revokes=%d inserts=%d", exec.order, exec.revokes, exec.inserts)
		}
		upperTenantQuery := strings.ToUpper(exec.tenantQuery)
		if !strings.Contains(upperTenantQuery, "FOR SHARE") || strings.Contains(upperTenantQuery, "FOR KEY SHARE") {
			t.Fatalf("login akun harus memakai tenant FOR SHARE: %s", exec.tenantQuery)
		}
	})

	t.Run("hash reset sebelum lock", func(t *testing.T) {
		exec := &studentPasswordIssueExec{currentHash: "new-hash"}
		_, err := m.issueStudentSessionForPasswordTx(context.Background(), exec, claims, "agent", "raw", time.Now().Add(time.Hour), "old-hash")
		var apiErr *httpx.APIError
		if !errors.As(err, &apiErr) || apiErr.Status != 401 || apiErr.Code != "INVALID_CREDENTIALS" {
			t.Fatalf("hash stale harus 401 INVALID_CREDENTIALS: %v", err)
		}
		if strings.Join(exec.order, ",") != "lock_tenant,lock_student" || exec.revokes != 0 || exec.inserts != 0 {
			t.Fatalf("hash stale mencapai revoke/INSERT: order=%#v revokes=%d inserts=%d", exec.order, exec.revokes, exec.inserts)
		}
	})

	t.Run("expected hash kosong ditolak sebelum query", func(t *testing.T) {
		exec := &studentPasswordIssueExec{currentHash: "old-hash"}
		_, err := m.issueStudentSessionForPasswordTx(context.Background(), exec, claims, "agent", "raw", time.Now().Add(time.Hour), "")
		var apiErr *httpx.APIError
		if !errors.As(err, &apiErr) || apiErr.Status != 401 || len(exec.order) != 0 || exec.inserts != 0 {
			t.Fatalf("expected hash kosong tidak fail closed: err=%v order=%#v", err, exec.order)
		}
	})

	t.Run("jalur non-password tetap kompatibel", func(t *testing.T) {
		exec := &studentPasswordIssueExec{currentHash: "new-hash"}
		if _, err := m.issueStudentSessionTx(context.Background(), exec, claims, "agent", "raw", time.Now().Add(time.Hour)); err != nil {
			t.Fatalf("guest/non-password tidak boleh membutuhkan password expectation: %v", err)
		}
		if exec.inserts != 1 {
			t.Fatalf("jalur non-password tidak menerbitkan session: %d", exec.inserts)
		}
	})
}
