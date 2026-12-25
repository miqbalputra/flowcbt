package users

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/app"
	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/config"
	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type sessionIssuerRow struct {
	values []any
	err    error
}

func (r sessionIssuerRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != len(r.values) {
		return fmt.Errorf("scan destination %d != values %d", len(dest), len(r.values))
	}
	for i := range dest {
		switch out := dest[i].(type) {
		case *string:
			value, ok := r.values[i].(string)
			if !ok {
				return fmt.Errorf("column %d is %T, not string", i, r.values[i])
			}
			*out = value
		case *bool:
			value, ok := r.values[i].(bool)
			if !ok {
				return fmt.Errorf("column %d is %T, not bool", i, r.values[i])
			}
			*out = value
		case *int64:
			value, ok := r.values[i].(int64)
			if !ok {
				return fmt.Errorf("column %d is %T, not int64", i, r.values[i])
			}
			*out = value
		case **time.Time:
			if r.values[i] == nil {
				*out = nil
				continue
			}
			value, ok := r.values[i].(time.Time)
			if !ok {
				return fmt.Errorf("column %d is %T, not time.Time", i, r.values[i])
			}
			*out = &value
		case *time.Time:
			value, ok := r.values[i].(time.Time)
			if !ok {
				return fmt.Errorf("column %d is %T, not time.Time", i, r.values[i])
			}
			*out = value
		default:
			return fmt.Errorf("unsupported scan type %T", dest[i])
		}
	}
	return nil
}

type sessionIssuerExec struct {
	id           int64
	current      staffCurrentUser
	tenantStatus string
	order        []string
	query        string
	args         []any
	execSQL      string
}

func (f *sessionIssuerExec) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	f.order = append(f.order, "exec")
	f.execSQL = query
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func (f *sessionIssuerExec) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	upper := strings.ToUpper(query)
	switch {
	case strings.Contains(upper, "FROM TENANTS") &&
		((strings.Contains(upper, "SELECT STATUS") && strings.Contains(upper, "FOR SHARE")) ||
			(strings.Contains(upper, "SELECT ID::TEXT") && strings.Contains(upper, "FOR KEY SHARE"))):
		f.order = append(f.order, "lock_tenant")
		status := f.tenantStatus
		if status == "" {
			status = "active"
		}
		if status == "missing" {
			return sessionIssuerRow{err: pgx.ErrNoRows}
		}
		return sessionIssuerRow{values: []any{status}}
	case strings.Contains(upper, "FROM USERS") && strings.Contains(upper, "FOR UPDATE"):
		if f.current.tenantID != "" && (len(f.order) == 0 || f.order[len(f.order)-1] != "lock_tenant") {
			return sessionIssuerRow{err: fmt.Errorf("user lock sebelum tenant")}
		}
		f.order = append(f.order, "lock_user")
		var confirmed any
		if f.current.confirmedAt != nil {
			confirmed = *f.current.confirmedAt
		}
		return sessionIssuerRow{values: []any{
			f.current.passwordHash, f.current.status, f.current.role, f.current.tenantID,
			f.current.totpEnabled, f.current.totpSecret, confirmed,
		}}
	case strings.Contains(upper, "INSERT INTO REFRESH_TOKENS"):
		f.order = append(f.order, "insert")
		f.query = query
		f.args = append([]any(nil), args...)
		return sessionIssuerRow{values: []any{f.id}}
	default:
		return sessionIssuerRow{err: fmt.Errorf("unexpected query: %s", query)}
	}
}

func activeStaffCurrentUser() staffCurrentUser {
	return staffCurrentUser{passwordHash: "hash", status: "active", role: "owner", tenantID: "tenant-1"}
}

func staffIssueTestModule() *Module {
	return Init(app.New(&config.Config{
		JWTSecret: "staff-session-generation-test", AccessTokenTTL: time.Hour, RefreshTokenTTL: 24 * time.Hour,
	}, nil))
}

func TestIssueTxBindsJWTGenerationToInsertedRefreshRow(t *testing.T) {
	m := staffIssueTestModule()
	exec := &sessionIssuerExec{id: 42, current: activeStaffCurrentUser()}
	claims := &auth.Claims{UserID: "user-1", TenantID: "tenant-1", Role: "owner", Typ: "staff", SID: "sid-staff"}
	expected := staffIssueExpectation{Purpose: staffIssueRefresh, PasswordHash: "hash", Role: "owner", TenantID: "tenant-1"}
	resp, err := m.issueTx(context.Background(), exec, "user-1", "agent", claims, expected)
	if err != nil {
		t.Fatal(err)
	}
	access, ok := resp["access_token"].(string)
	if !ok || access == "" {
		t.Fatalf("access token tidak diterbitkan: %#v", resp)
	}
	parsed, err := auth.VerifyAccessToken("staff-session-generation-test", access)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.ID != "42" || claims.ID != "42" {
		t.Fatalf("jti=%q claims.ID=%q, mau 42", parsed.ID, claims.ID)
	}
	if parsed.SID != "sid-staff" || len(exec.args) != 7 || exec.args[5] != "sid-staff" {
		t.Fatalf("sid legacy berubah: claims=%q args=%#v", parsed.SID, exec.args)
	}
	if len(exec.order) != 4 || exec.order[0] != "lock_tenant" || exec.order[1] != "lock_user" || exec.order[2] != "exec" || exec.order[3] != "insert" {
		t.Fatalf("lock harus mendahului revoke+INSERT: %#v", exec.order)
	}
	if !strings.Contains(exec.query, "RETURNING id") || !strings.Contains(exec.execSQL, "UPDATE refresh_tokens SET revoked=true") {
		t.Fatalf("query session generation tidak sesuai: insert=%s revoke=%s", exec.query, exec.execSQL)
	}
	if exec.args[1] != auth.SHA256Hex(resp["refresh_token"].(string)) {
		t.Fatal("refresh token yang disimpan bukan hash token yang dikembalikan")
	}
}

func TestIssueTxRevalidatesCredentialsBeforeWriting(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name     string
		mutate   func(*staffCurrentUser, *staffIssueExpectation)
		wantCode string
	}{
		{name: "password hash berubah", mutate: func(current *staffCurrentUser, _ *staffIssueExpectation) {
			current.passwordHash = "new-hash"
		}, wantCode: "CREDENTIALS_CHANGED"},
		{name: "status suspended", mutate: func(current *staffCurrentUser, _ *staffIssueExpectation) {
			current.status = "suspended"
		}, wantCode: "ACCOUNT_SUSPENDED"},
		{name: "role berubah", mutate: func(current *staffCurrentUser, _ *staffIssueExpectation) {
			current.role = "teacher"
		}, wantCode: "CREDENTIALS_CHANGED"},
		{name: "tenant berubah", mutate: func(current *staffCurrentUser, _ *staffIssueExpectation) {
			current.tenantID = "tenant-lain"
		}, wantCode: "CREDENTIALS_CHANGED"},
		{name: "2FA diaktifkan sebelum password issuance", mutate: func(current *staffCurrentUser, expected *staffIssueExpectation) {
			current.totpEnabled = true
			expected.Purpose = staffIssuePassword
		}, wantCode: "TOTP_REQUIRED"},
		{name: "binding pra2FA dari password lama", mutate: func(current *staffCurrentUser, expected *staffIssueExpectation) {
			current.passwordHash = "new-hash"
			current.totpEnabled = true
			current.totpSecret = "secret"
			current.confirmedAt = &now
			expected.Purpose = staffIssuePre2FA
			expected.PasswordHash = "new-hash"
			expected.Pre2FASID = pre2FAPasswordBinding("old-hash")
			expected.TOTPSecret = "secret"
		}, wantCode: "TOKEN_INVALID"},
		{name: "secret TOTP berubah", mutate: func(current *staffCurrentUser, expected *staffIssueExpectation) {
			current.totpEnabled = true
			current.totpSecret = "new-secret"
			current.confirmedAt = &now
			expected.Purpose = staffIssuePre2FA
			expected.Pre2FASID = pre2FAPasswordBinding("hash")
			expected.TOTPSecret = "old-secret"
		}, wantCode: "TOKEN_INVALID"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			current := activeStaffCurrentUser()
			expected := staffIssueExpectation{Purpose: staffIssueRefresh, PasswordHash: "hash", Role: "owner", TenantID: "tenant-1"}
			tc.mutate(&current, &expected)
			exec := &sessionIssuerExec{id: 42, current: current}
			claims := &auth.Claims{UserID: "user-1", TenantID: "tenant-1", Role: "owner", Typ: "staff"}
			_, err := staffIssueTestModule().issueTx(context.Background(), exec, "user-1", "agent", claims, expected)
			var apiErr *httpx.APIError
			if !errors.As(err, &apiErr) || apiErr.Code != tc.wantCode {
				t.Fatalf("error=%v, mau code %s", err, tc.wantCode)
			}
			if len(exec.order) != 2 || exec.order[0] != "lock_tenant" || exec.order[1] != "lock_user" || exec.query != "" || exec.execSQL != "" {
				t.Fatalf("kredensial stale tidak boleh revoke/INSERT: order=%#v query=%q exec=%q", exec.order, exec.query, exec.execSQL)
			}
		})
	}
}

func TestIssueTxAcceptsCurrentPre2FABinding(t *testing.T) {
	now := time.Now()
	current := activeStaffCurrentUser()
	current.totpEnabled = true
	current.totpSecret = "secret"
	current.confirmedAt = &now
	exec := &sessionIssuerExec{id: 43, current: current}
	claims := &auth.Claims{UserID: "user-1", TenantID: "tenant-1", Role: "owner", Typ: "staff"}
	expected := staffIssueExpectation{
		Purpose: staffIssuePre2FA, PasswordHash: "hash", Role: "owner", TenantID: "tenant-1",
		Pre2FASID: pre2FAPasswordBinding("hash"), TOTPSecret: "secret",
	}
	resp, err := staffIssueTestModule().issueTx(context.Background(), exec, "user-1", "agent", claims, expected)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := auth.VerifyAccessToken("staff-session-generation-test", resp["access_token"].(string))
	if err != nil || parsed.ID != "43" {
		t.Fatalf("sesi 2FA current harus valid dengan jti=43: claims=%+v err=%v", parsed, err)
	}
}

func TestStaffTokenInvalidErrorIsUnauthorized(t *testing.T) {
	if got := staffTokenInvalidError(); got.Status != http.StatusUnauthorized || got.Code != "TOKEN_INVALID" {
		t.Fatalf("error token tidak fail-closed: %+v", got)
	}
}
