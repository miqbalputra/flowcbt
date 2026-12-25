package students

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/ctxinfo"
	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
)

type studentWriteFakeRow struct {
	values []any
	err    error
}

func (r studentWriteFakeRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != len(r.values) {
		return fmt.Errorf("scan destination=%d values=%d", len(dest), len(r.values))
	}
	for index, value := range r.values {
		switch target := dest[index].(type) {
		case *string:
			typed, ok := value.(string)
			if !ok {
				return fmt.Errorf("column %d: expected string, got %T", index, value)
			}
			*target = typed
		case *[]byte:
			typed, ok := value.([]byte)
			if !ok {
				return fmt.Errorf("column %d: expected []byte, got %T", index, value)
			}
			*target = append((*target)[:0], typed...)
		case *int:
			typed, ok := value.(int)
			if !ok {
				return fmt.Errorf("column %d: expected int, got %T", index, value)
			}
			*target = typed
		case *bool:
			typed, ok := value.(bool)
			if !ok {
				return fmt.Errorf("column %d: expected bool, got %T", index, value)
			}
			*target = typed
		default:
			return fmt.Errorf("column %d: unsupported destination %T", index, dest[index])
		}
	}
	return nil
}

type studentWriteFakeTx struct {
	rows    []studentWriteFakeRow
	queries []string
}

func (tx *studentWriteFakeTx) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	tx.queries = append(tx.queries, sql)
	index := len(tx.queries) - 1
	if index >= len(tx.rows) {
		return studentWriteFakeRow{err: fmt.Errorf("unexpected query %d: %s", index+1, sql)}
	}
	return tx.rows[index]
}

func studentWriteTestContext(role string) context.Context {
	return ctxinfo.WithClaims(context.Background(), &auth.Claims{
		UserID: "22222222-2222-4222-8222-222222222222", TenantID: "11111111-1111-4111-8111-111111111111",
		Role: role, Typ: "staff",
	})
}

func studentWriteErrorCode(t *testing.T, err error) string {
	t.Helper()
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var apiErr *httpx.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected APIError, got %T: %v", err, err)
	}
	return apiErr.Code
}

func TestLockStudentWriteAuthorizationOrderAndFreshPlanCount(t *testing.T) {
	const (
		tenantID = "11111111-1111-4111-8111-111111111111"
		actorID  = "22222222-2222-4222-8222-222222222222"
		classID  = "33333333-3333-4333-8333-333333333333"
	)
	tx := &studentWriteFakeTx{rows: []studentWriteFakeRow{
		{values: []any{"active"}},
		{values: []any{"teacher", "active", []byte(`["` + classID + `"]`), tenantID}},
		{values: []any{0, true}}, // monthly plan dengan max=0 mengikuti billing.Quota -> 100.
		{values: []any{7}},
	}}
	out, err := lockStudentWriteAuthorization(studentWriteTestContext("teacher"), tx, tenantID, actorID)
	if err != nil {
		t.Fatal(err)
	}
	if out.tenantStatus != "active" || out.actorRole != "teacher" || out.maxStudents != 100 || out.currentStudents != 7 {
		t.Fatalf("authorization tidak fresh: %+v", out)
	}
	if !out.access.allows(classID) || out.access.allows("44444444-4444-4444-8444-444444444444") {
		t.Fatalf("class access tidak dibangun dari row terkini: %+v", out.access)
	}
	if len(tx.queries) != 4 {
		t.Fatalf("query count=%d want 4: %#v", len(tx.queries), tx.queries)
	}
	for index, fragment := range []string{"FROM tenants", "FROM users", "FROM subscriptions", "FROM students"} {
		if !strings.Contains(tx.queries[index], fragment) {
			t.Errorf("query %d tidak memuat %q: %s", index+1, fragment, tx.queries[index])
		}
	}
	for _, index := range []int{0, 1} {
		if !strings.Contains(tx.queries[index], "FOR UPDATE") {
			t.Errorf("lock query %d tidak FOR UPDATE: %s", index+1, tx.queries[index])
		}
	}
	if !strings.Contains(tx.queries[3], "tenant_id=$1") {
		t.Fatalf("count harus explicit tenant scoped: %s", tx.queries[3])
	}
}

func TestLockStudentWriteAuthorizationRejectsTenantBeforeActor(t *testing.T) {
	for _, tc := range []struct {
		status   string
		rowError error
		wantCode string
	}{
		{status: "read_only", wantCode: "READ_ONLY"},
		{status: "suspended", wantCode: "TENANT_SUSPENDED"},
		{status: "unknown", wantCode: "TENANT_STATUS_INVALID"},
		{rowError: pgx.ErrNoRows, wantCode: "TENANT_NOT_FOUND"},
	} {
		t.Run(tc.wantCode, func(t *testing.T) {
			tx := &studentWriteFakeTx{rows: []studentWriteFakeRow{{values: []any{tc.status}, err: tc.rowError}}}
			_, err := lockStudentWriteAuthorization(studentWriteTestContext("owner"), tx,
				"11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222")
			if got := studentWriteErrorCode(t, err); got != tc.wantCode {
				t.Fatalf("code=%s want=%s (err=%v)", got, tc.wantCode, err)
			}
			if len(tx.queries) != 1 {
				t.Fatalf("tenant ditolak harus sebelum actor/plan/count: %#v", tx.queries)
			}
		})
	}
}

func TestLockStudentWriteAuthorizationRejectsStaleActorBeforePlanCount(t *testing.T) {
	const (
		tenantID = "11111111-1111-4111-8111-111111111111"
		actorID  = "22222222-2222-4222-8222-222222222222"
	)
	for _, tc := range []struct {
		name          string
		claimsRole    string
		actorRole     string
		actorStatus   string
		currentTenant string
		wantCode      string
	}{
		{name: "suspended", claimsRole: "owner", actorRole: "owner", actorStatus: "suspended", currentTenant: tenantID, wantCode: "ACCOUNT_SUSPENDED"},
		{name: "pending", claimsRole: "owner", actorRole: "owner", actorStatus: "pending_verification", currentTenant: tenantID, wantCode: "ACCOUNT_PENDING"},
		{name: "demoted", claimsRole: "owner", actorRole: "teacher", actorStatus: "active", currentTenant: tenantID, wantCode: "ROLE_CHANGED"},
		{name: "invalid role", claimsRole: "superadmin", actorRole: "superadmin", actorStatus: "active", currentTenant: tenantID, wantCode: "ROLE_CHANGED"},
		{name: "tenant mismatch", claimsRole: "owner", actorRole: "owner", actorStatus: "active", currentTenant: "99999999-9999-4999-8999-999999999999", wantCode: "TENANT_MISMATCH"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := &studentWriteFakeTx{rows: []studentWriteFakeRow{
				{values: []any{"active"}},
				{values: []any{tc.actorRole, tc.actorStatus, []byte(`[]`), tc.currentTenant}},
			}}
			_, err := lockStudentWriteAuthorization(studentWriteTestContext(tc.claimsRole), tx, tenantID, actorID)
			if got := studentWriteErrorCode(t, err); got != tc.wantCode {
				t.Fatalf("code=%s want=%s (err=%v)", got, tc.wantCode, err)
			}
			if len(tx.queries) != 2 {
				t.Fatalf("actor ditolak harus sebelum plan/count: %#v", tx.queries)
			}
		})
	}
}

func TestLockStudentWriteAuthorizationRequiresMatchingClaims(t *testing.T) {
	const (
		tenantID = "11111111-1111-4111-8111-111111111111"
		actorID  = "22222222-2222-4222-8222-222222222222"
		otherID  = "33333333-3333-4333-8333-333333333333"
	)
	for _, tc := range []struct {
		name     string
		ctx      context.Context
		wantCode string
	}{
		{name: "nil claims", ctx: context.Background(), wantCode: "UNAUTHORIZED"},
		{
			name: "user mismatch",
			ctx: ctxinfo.WithClaims(context.Background(), &auth.Claims{
				UserID: otherID, TenantID: tenantID, Role: "owner", Typ: "staff",
			}),
			wantCode: "FORBIDDEN",
		},
		{
			name: "tenant mismatch",
			ctx: ctxinfo.WithClaims(context.Background(), &auth.Claims{
				UserID: actorID, TenantID: otherID, Role: "owner", Typ: "staff",
			}),
			wantCode: "TENANT_MISMATCH",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := &studentWriteFakeTx{}
			_, err := lockStudentWriteAuthorization(tc.ctx, tx, tenantID, actorID)
			if got := studentWriteErrorCode(t, err); got != tc.wantCode {
				t.Fatalf("code=%s want=%s (err=%v)", got, tc.wantCode, err)
			}
			if len(tx.queries) != 0 {
				t.Fatalf("claims invalid harus ditolak sebelum lock/query: %#v", tx.queries)
			}
		})
	}
}
