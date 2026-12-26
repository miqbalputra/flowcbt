package users

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/app"
	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/config"
	"flowcbt/backend/internal/httpx"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type recoveryFakeRow struct {
	values []any
	err    error
}

func (r recoveryFakeRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != len(r.values) {
		return fmt.Errorf("scan destination %d != values %d", len(dest), len(r.values))
	}
	for i := range dest {
		switch d := dest[i].(type) {
		case *string:
			v, ok := r.values[i].(string)
			if !ok {
				return fmt.Errorf("kolom %d bukan string: %T", i, r.values[i])
			}
			*d = v
		case *int:
			v, ok := r.values[i].(int)
			if !ok {
				return fmt.Errorf("kolom %d bukan int: %T", i, r.values[i])
			}
			*d = v
		case *bool:
			v, ok := r.values[i].(bool)
			if !ok {
				return fmt.Errorf("kolom %d bukan bool: %T", i, r.values[i])
			}
			*d = v
		default:
			return fmt.Errorf("tipe scan kolom %d tidak didukung %T", i, dest[i])
		}
	}
	return nil
}

type recoveryCall struct {
	query string
	args  []any
}

type recoveryFakeTx struct {
	rows      []recoveryFakeRow
	rowIndex  int
	queries   []recoveryCall
	execs     []recoveryCall
	execErrOn string
}

func (f *recoveryFakeTx) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	f.queries = append(f.queries, recoveryCall{query: query, args: append([]any(nil), args...)})
	idx := f.rowIndex
	f.rowIndex++
	if idx >= len(f.rows) {
		return recoveryFakeRow{err: fmt.Errorf("query tak terduga: %s", query)}
	}
	return f.rows[idx]
}

func (f *recoveryFakeTx) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	f.execs = append(f.execs, recoveryCall{query: query, args: append([]any(nil), args...)})
	if f.execErrOn != "" && strings.Contains(strings.ToUpper(query), strings.ToUpper(f.execErrOn)) {
		return pgconn.CommandTag{}, errors.New("forced exec error")
	}
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func recoveryFindExec(tx *recoveryFakeTx, fragment string) *recoveryCall {
	for i := range tx.execs {
		if strings.Contains(strings.ToUpper(tx.execs[i].query), strings.ToUpper(fragment)) {
			return &tx.execs[i]
		}
	}
	return nil
}

func TestForgotPasswordTxHashesTokenAndEnqueuesEmail(t *testing.T) {
	tx := &recoveryFakeTx{rows: []recoveryFakeRow{{values: []any{"user-1", "tenant-1"}}}}
	const rawToken = "raw-reset-token"
	found, err := forgotPasswordTx(context.Background(), tx, " User@Example.COM ", rawToken, "email body")
	if err != nil || !found {
		t.Fatalf("forgotPasswordTx found=%v err=%v", found, err)
	}
	if len(tx.queries) != 1 || len(tx.queries[0].args) != 2 {
		t.Fatalf("query reset tidak sesuai: %+v", tx.queries)
	}
	args := tx.queries[0].args
	if args[0] != auth.SHA256Hex(rawToken) || args[0] == rawToken || args[1] != "user@example.com" {
		t.Errorf("token/email yang disimpan tidak aman: %#v", args)
	}
	job := recoveryFindExec(tx, "INSERT INTO jobs")
	if job == nil || len(job.args) != 2 || job.args[0] != "tenant-1" {
		t.Fatalf("email job tidak di-enqueue pada tenant yang benar: %+v", job)
	}
	var payload map[string]string
	if err := json.Unmarshal([]byte(job.args[1].(string)), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["to"] != "user@example.com" || payload["subject"] != "Reset password Nilayku" || payload["body"] != "email body" {
		t.Errorf("payload email salah: %+v", payload)
	}
}

func TestForgotPasswordTxUnknownAndQueueFailure(t *testing.T) {
	t.Run("email unknown tetap tanpa job", func(t *testing.T) {
		tx := &recoveryFakeTx{rows: []recoveryFakeRow{{err: pgx.ErrNoRows}}}
		found, err := forgotPasswordTx(context.Background(), tx, "missing@example.com", "raw", "body")
		if err != nil || found || len(tx.execs) != 0 {
			t.Fatalf("unknown email found=%v err=%v execs=%d", found, err, len(tx.execs))
		}
	})
	t.Run("kegagalan queue dikembalikan untuk rollback", func(t *testing.T) {
		tx := &recoveryFakeTx{
			rows:      []recoveryFakeRow{{values: []any{"user-1", "tenant-1"}}},
			execErrOn: "INSERT INTO jobs",
		}
		_, err := forgotPasswordTx(context.Background(), tx, "user@example.com", "raw", "body")
		if err == nil {
			t.Fatal("kegagalan enqueue tidak boleh diabaikan")
		}
	})
}

func TestResetPasswordTxUsesHashAndRevokesSessions(t *testing.T) {
	tx := &recoveryFakeTx{rows: []recoveryFakeRow{{values: []any{"user-1"}}, {values: []any{"user-1"}}}}
	const rawToken = "raw-reset-token"
	if err := resetPasswordTx(context.Background(), tx, rawToken, "new-password-hash"); err != nil {
		t.Fatal(err)
	}
	if len(tx.queries) != 2 || !strings.Contains(tx.queries[0].query, "FOR UPDATE") {
		t.Fatalf("reset harus lock user sebelum update/revoke: %+v", tx.queries)
	}
	lockArgs := tx.queries[0].args
	updateArgs := tx.queries[1].args
	if len(lockArgs) != 1 || lockArgs[0] != auth.SHA256Hex(rawToken) ||
		len(updateArgs) != 3 || updateArgs[0] != "new-password-hash" || updateArgs[1] != "user-1" ||
		updateArgs[2] != auth.SHA256Hex(rawToken) || updateArgs[2] == rawToken {
		t.Errorf("reset tidak memakai hash token dan guard yang sama: lock=%#v update=%#v", lockArgs, updateArgs)
	}
	revoke := recoveryFindExec(tx, "UPDATE refresh_tokens")
	if revoke == nil || len(revoke.args) != 1 || revoke.args[0] != "user-1" || !strings.Contains(revoke.query, "typ='staff'") {
		t.Fatalf("session staf tidak direvoke: %+v", revoke)
	}

	invalid := &recoveryFakeTx{rows: []recoveryFakeRow{{err: pgx.ErrNoRows}}}
	err := resetPasswordTx(context.Background(), invalid, "wrong", "new-hash")
	var apiErr *httpx.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "TOKEN_INVALID" || len(invalid.execs) != 0 {
		t.Fatalf("token invalid harus ditolak tanpa revokasi/efek lain: %v", err)
	}
}

func TestChangeEmailAndVerifyEmailTx(t *testing.T) {
	tx := &recoveryFakeTx{rows: []recoveryFakeRow{
		{values: []any{0}},
		{values: []any{"user-1"}},
	}}
	const rawToken = "raw-verify-token"
	if err := changeEmailTx(context.Background(), tx, "user-1", "tenant-1", "new@example.com", rawToken, "verify body"); err != nil {
		t.Fatal(err)
	}
	if len(tx.queries) != 2 || tx.queries[1].args[1] != auth.SHA256Hex(rawToken) {
		t.Fatalf("token verifikasi email baru tidak di-hash: %+v", tx.queries)
	}
	job := recoveryFindExec(tx, "INSERT INTO jobs")
	if job == nil {
		t.Fatal("change email tidak enqueue verifikasi")
	}
	var payload map[string]string
	if err := json.Unmarshal([]byte(job.args[1].(string)), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["to"] != "new@example.com" {
		t.Errorf("verifikasi harus dikirim ke email baru: %+v", payload)
	}

	verify := &recoveryFakeTx{rows: []recoveryFakeRow{{values: []any{"user-1", false}}}}
	if err := verifyEmailTx(context.Background(), verify, rawToken); err != nil {
		t.Fatal(err)
	}
	q := verify.queries[0]
	if len(q.args) != 1 || q.args[0] != auth.SHA256Hex(rawToken) ||
		!strings.Contains(q.query, "THEN pending_new_email") || !strings.Contains(q.query, "pending_new_email=NULL") {
		t.Errorf("verify email tidak menerapkan pending email dengan token hash: %+v", q)
	}
}

func TestUpdateMeTxRevokesOnlyOnPasswordChange(t *testing.T) {
	t.Run("password berubah", func(t *testing.T) {
		tx := &recoveryFakeTx{rows: []recoveryFakeRow{{values: []any{"user-1"}}}}
		hash := "new-hash"
		changed, err := updateMeTx(context.Background(), tx, "user-1", "Name", "", &hash)
		if err != nil || !changed || recoveryFindExec(tx, "UPDATE refresh_tokens") == nil {
			t.Fatalf("ubah password harus revoke session: changed=%v err=%v execs=%+v", changed, err, tx.execs)
		}
	})
	t.Run("hanya profil", func(t *testing.T) {
		tx := &recoveryFakeTx{rows: []recoveryFakeRow{{values: []any{"user-1"}}}}
		changed, err := updateMeTx(context.Background(), tx, "user-1", "Name", "", nil)
		if err != nil || changed || len(tx.execs) != 0 {
			t.Fatalf("update profil saja tidak boleh revoke session: changed=%v err=%v", changed, err)
		}
	})
}

func TestRecoveryHandlersInvokeValidatorBeforeDB(t *testing.T) {
	m := Init(app.New(&config.Config{Env: "test"}, nil))
	tests := []struct {
		name    string
		handler http.HandlerFunc
		body    string
	}{
		{"login", m.login, `{"email":"bukan-email","password":"x"}`},
		{"forgot", m.forgotPassword, `{"email":"bukan-email"}`},
		{"reset", m.resetPassword, `{"token":"x","new_password":"short"}`},
		{"change email", m.changeEmail, `{"new_email":"bukan-email"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body))
			rr := httptest.NewRecorder()
			tc.handler(rr, req)
			if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "VALIDATION") {
				t.Fatalf("validator harus menolak sebelum DB: code=%d body=%s", rr.Code, rr.Body.String())
			}
		})
	}
}

func TestAccountStatusFailClosed(t *testing.T) {
	if err := accountStatusError("active"); err != nil {
		t.Fatalf("active harus diterima: %v", err)
	}
	for status, code := range map[string]string{
		"pending_verification":    "ACCOUNT_PENDING",
		"suspended":               "ACCOUNT_SUSPENDED",
		"status-baru-tak-dikenal": "ACCOUNT_PENDING",
	} {
		err := accountStatusError(status)
		if err == nil || err.Code != code || err.Status != http.StatusForbidden {
			t.Errorf("status %q harus fail-closed dengan %s: %+v", status, code, err)
		}
	}
}

func TestPre2FABindingChangesWithPassword(t *testing.T) {
	const oldHash = "old-password-hash"
	claims := &auth.Claims{Typ: "pre2fa", SID: pre2FAPasswordBinding(oldHash)}
	if !validPre2FAPasswordBinding(claims, oldHash) {
		t.Fatal("binding pada versi password yang sama harus valid")
	}
	if validPre2FAPasswordBinding(claims, "new-password-hash") {
		t.Fatal("reset/ubah password harus membuat pre2fa token invalid")
	}
	claims.Typ = "staff"
	if validPre2FAPasswordBinding(claims, oldHash) {
		t.Fatal("token penuh tidak boleh dipakai sebagai pre2fa")
	}
}

func TestTwoFARoutesMountedAndRejectNonStaff(t *testing.T) {
	const secret = "users-2fa-route-test"
	m := Init(app.New(&config.Config{JWTSecret: secret}, nil))
	r := chi.NewRouter()
	m.Routes(r)

	studentToken, err := auth.SignAccessToken(secret, &auth.Claims{UserID: "s1", Role: "student", Typ: "student"}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/auth/2fa/status", nil)
	req.Header.Set("Authorization", "Bearer "+studentToken)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("JWT siswa harus ditolak dari 2FA staf: %d", rr.Code)
	}

	preToken, err := auth.SignAccessToken(secret, &auth.Claims{UserID: "u1", Role: "owner", Typ: "pre2fa"}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodGet, "/auth/2fa/status", nil)
	req.Header.Set("Authorization", "Bearer "+preToken)
	rr = httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("pre2fa tidak boleh mengakses route penuh: %d", rr.Code)
	}

	// Endpoint tahap kedua benar-benar mounted dan validator berjalan sebelum DB.
	req = httptest.NewRequest(http.MethodPost, "/auth/2fa/login", strings.NewReader(`{}`))
	rr = httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "VALIDATION") {
		t.Fatalf("route 2FA login/validator tidak aktif: %d %s", rr.Code, rr.Body.String())
	}
}
