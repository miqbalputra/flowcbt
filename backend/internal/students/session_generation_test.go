package students

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/app"
	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/config"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type studentSessionRow struct{ id int64 }

func (r studentSessionRow) Scan(dest ...any) error {
	if len(dest) != 1 {
		return fmt.Errorf("scan destination=%d", len(dest))
	}
	out, ok := dest[0].(*int64)
	if !ok {
		return fmt.Errorf("scan type=%T", dest[0])
	}
	*out = r.id
	return nil
}

type studentSessionLockRow struct{ tenantID string }

func (r studentSessionLockRow) Scan(dest ...any) error {
	if len(dest) != 3 {
		return fmt.Errorf("lock scan destination=%d", len(dest))
	}
	*(dest[0].(*string)) = "active"
	*(dest[1].(*bool)) = false
	*(dest[2].(*string)) = r.tenantID
	return nil
}

type studentSessionTenantRow struct {
	status string
	err    error
}

func (r studentSessionTenantRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != 1 {
		return fmt.Errorf("tenant scan destination=%d", len(dest))
	}
	*(dest[0].(*string)) = r.status
	return nil
}

type studentSessionExec struct {
	id           int64
	tenantStatus string
	order        []string
	query        string
	args         []any
	execSQL      string
	execArgs     []any
}

func (f *studentSessionExec) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	f.order = append(f.order, "exec")
	f.execSQL = query
	f.execArgs = append([]any(nil), args...)
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func (f *studentSessionExec) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	upper := strings.ToUpper(query)
	switch {
	case strings.Contains(upper, "FROM TENANTS") && strings.Contains(upper, "FOR SHARE"):
		f.order = append(f.order, "lock_tenant")
		status := f.tenantStatus
		if status == "" {
			status = "active"
		}
		if status == "missing" {
			return studentSessionTenantRow{err: pgx.ErrNoRows}
		}
		return studentSessionTenantRow{status: status}
	case strings.Contains(upper, "FROM STUDENTS") && strings.Contains(upper, "FOR UPDATE"):
		if len(f.order) == 0 || f.order[len(f.order)-1] != "lock_tenant" {
			return studentSessionTenantRow{err: fmt.Errorf("student lock sebelum tenant")}
		}
		f.order = append(f.order, "lock_student")
		return studentSessionLockRow{tenantID: "tenant-1"}
	case strings.Contains(upper, "INSERT INTO REFRESH_TOKENS"):
		f.order = append(f.order, "insert")
		f.query = query
		f.args = append([]any(nil), args...)
		return studentSessionRow{id: f.id}
	default:
		return studentSessionTenantRow{err: fmt.Errorf("unexpected query: %s", query)}
	}
}

func TestIssueStudentSessionTxBindsGenerationAndPreservesStudentSID(t *testing.T) {
	const secret = "student-session-generation-test"
	m := Init(app.New(&config.Config{JWTSecret: secret, AccessTokenTTL: time.Hour}, nil))
	exec := &studentSessionExec{id: 73}
	claims := &auth.Claims{UserID: "student-1", TenantID: "tenant-1", Role: "student", Typ: "student", SID: "student-1"}
	const rawRefresh = "legacy-refresh-token"
	access, err := m.issueStudentSessionTx(context.Background(), exec, claims, "agent", rawRefresh, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := auth.VerifyAccessToken(secret, access)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.ID != "73" || claims.ID != "73" {
		t.Fatalf("jti=%q claims.ID=%q, mau 73", parsed.ID, claims.ID)
	}
	if parsed.SID != "student-1" || parsed.UserID != "student-1" {
		t.Fatalf("identitas siswa berubah: %+v", parsed)
	}
	if len(exec.args) != 6 || exec.args[3] != "student-1" || exec.args[2] != auth.SHA256Hex(rawRefresh) {
		t.Fatalf("INSERT tidak mempertahankan sid/hash legacy: %#v", exec.args)
	}
	if len(exec.execArgs) != 2 || exec.execArgs[0] != "student-1" || exec.execArgs[1] != "tenant-1" {
		t.Fatalf("revokasi tidak tenant-scoped: %#v", exec.execArgs)
	}
	if len(exec.order) != 4 || exec.order[0] != "lock_tenant" || exec.order[1] != "lock_student" || exec.order[2] != "exec" || exec.order[3] != "insert" || !strings.Contains(exec.query, "RETURNING id") {
		t.Fatalf("urutan/query session tidak sesuai: order=%#v query=%s", exec.order, exec.query)
	}
}
