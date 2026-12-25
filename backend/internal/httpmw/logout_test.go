package httpmw

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/auth"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type logoutTestToken struct {
	id        int64
	hash      string
	subjectID string
	tenantID  string
	typ       string
	revoked   bool
	expiresAt time.Time
}

type logoutTestStore struct {
	tokens   map[string]*logoutTestToken
	subjects map[string]string
	tenants  map[string]bool
}

type logoutTestRow struct {
	values []any
	err    error
}

func (r logoutTestRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != len(r.values) {
		return fmt.Errorf("scan destination=%d values=%d", len(dest), len(r.values))
	}
	for i := range dest {
		switch out := dest[i].(type) {
		case *string:
			value, ok := r.values[i].(string)
			if !ok {
				return fmt.Errorf("kolom %d bukan string", i)
			}
			*out = value
		case *int64:
			value, ok := r.values[i].(int64)
			if !ok {
				return fmt.Errorf("kolom %d bukan int64", i)
			}
			*out = value
		default:
			return fmt.Errorf("scan tidak didukung %T", dest[i])
		}
	}
	return nil
}

type logoutTestTx struct {
	store        *logoutTestStore
	order        []string
	subjectLocks []string
	errOn        string
}

func logoutSubjectKey(typ, id string) string { return typ + "|" + id }

func (tx *logoutTestTx) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	upper := strings.Join(strings.Fields(strings.ToUpper(query)), " ")
	tx.order = append(tx.order, "query")
	switch {
	case strings.Contains(upper, "FROM REFRESH_TOKENS WHERE TOKEN_HASH=$1 AND TYP=$2"):
		tx.order[len(tx.order)-1] = "read_subject"
		if tx.errOn == "read_subject" {
			return logoutTestRow{err: errors.New("forced DB failure")}
		}
		token := tx.store.tokens[args[0].(string)]
		if token == nil || token.typ != args[1].(string) {
			return logoutTestRow{err: pgx.ErrNoRows}
		}
		return logoutTestRow{values: []any{token.subjectID, token.tenantID}}
	case strings.Contains(upper, "FROM TENANTS WHERE ID=$1 FOR KEY SHARE"):
		tx.order[len(tx.order)-1] = "lock_tenant"
		if !tx.store.tenants[args[0].(string)] {
			return logoutTestRow{err: pgx.ErrNoRows}
		}
		return logoutTestRow{values: []any{args[0].(string)}}
	case strings.Contains(upper, "FROM USERS WHERE ID=$1 FOR UPDATE"):
		tx.order[len(tx.order)-1] = "lock_user"
		tx.subjectLocks = append(tx.subjectLocks, args[0].(string))
		tenantID, ok := tx.store.subjects[logoutSubjectKey("staff", args[0].(string))]
		if !ok {
			return logoutTestRow{err: pgx.ErrNoRows}
		}
		return logoutTestRow{values: []any{tenantID}}
	case strings.Contains(upper, "FROM STUDENTS WHERE ID=$1 FOR UPDATE"):
		tx.order[len(tx.order)-1] = "lock_student"
		tx.subjectLocks = append(tx.subjectLocks, args[0].(string))
		tenantID, ok := tx.store.subjects[logoutSubjectKey("student", args[0].(string))]
		if !ok {
			return logoutTestRow{err: pgx.ErrNoRows}
		}
		return logoutTestRow{values: []any{tenantID}}
	case strings.Contains(upper, "FROM REFRESH_TOKENS RT WHERE RT.TOKEN_HASH=$1 AND RT.TYP=$2 FOR UPDATE"):
		tx.order[len(tx.order)-1] = "lock_refresh"
		token := tx.store.tokens[args[0].(string)]
		if token == nil || token.typ != args[1].(string) {
			return logoutTestRow{err: pgx.ErrNoRows}
		}
		return logoutTestRow{values: []any{token.id, token.subjectID, token.tenantID}}
	default:
		return logoutTestRow{err: fmt.Errorf("query logout tak terduga: %s", query)}
	}
}

func (tx *logoutTestTx) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	upper := strings.Join(strings.Fields(strings.ToUpper(query)), " ")
	if !strings.Contains(upper, "UPDATE REFRESH_TOKENS SET REVOKED=TRUE") {
		return pgconn.CommandTag{}, fmt.Errorf("exec logout tak terduga: %s", query)
	}
	tx.order = append(tx.order, "revoke_family")
	typ := "student"
	if strings.Contains(upper, "TYP='STAFF'") {
		typ = "staff"
	}
	subjectID := args[0].(string)
	tenantID := ""
	if typ == "student" {
		tenantID = args[1].(string)
	}
	count := 0
	for _, token := range tx.store.tokens {
		if token.typ == typ && token.subjectID == subjectID && (typ == "staff" || token.tenantID == tenantID) && !token.revoked {
			token.revoked = true
			count++
		}
	}
	return pgconn.NewCommandTag(fmt.Sprintf("UPDATE %d", count)), nil
}

func newLogoutTestStore(typ string) (*logoutTestStore, string) {
	const raw = "logout-refresh-secret"
	hash := auth.SHA256Hex(raw)
	tenantID := "tenant-1"
	subjectID := "subject-1"
	if typ == "staff" {
		subjectID = "user-1"
	}
	return &logoutTestStore{
		tokens: map[string]*logoutTestToken{hash: {
			id: 7, hash: hash, subjectID: subjectID, tenantID: tenantID, typ: typ, expiresAt: time.Now().Add(time.Hour),
		}},
		subjects: map[string]string{logoutSubjectKey(typ, subjectID): tenantID},
		tenants:  map[string]bool{tenantID: true},
	}, raw
}

func TestRevokeRefreshFamilyTxLockOrderAndInvalidCredential(t *testing.T) {
	for _, tc := range []struct {
		typ         string
		subjectLock string
	}{
		{typ: "staff", subjectLock: "lock_user"},
		{typ: "student", subjectLock: "lock_student"},
	} {
		t.Run(tc.typ, func(t *testing.T) {
			store, raw := newLogoutTestStore(tc.typ)
			tx := &logoutTestTx{store: store}
			result, err := RevokeRefreshFamilyTx(context.Background(), tx, raw, tc.typ)
			if err != nil || !result.Revoked {
				t.Fatalf("revokasi valid gagal: result=%+v err=%v", result, err)
			}
			want := "read_subject,lock_tenant," + tc.subjectLock + ",lock_refresh,revoke_family"
			if strings.Join(tx.order, ",") != want {
				t.Fatalf("lock order=%s, mau %s", strings.Join(tx.order, ","), want)
			}
			for _, token := range store.tokens {
				if !token.revoked {
					t.Fatalf("family tidak tercabut: %+v", token)
				}
			}

			invalidTx := &logoutTestTx{store: store}
			invalid, err := RevokeRefreshFamilyTx(context.Background(), invalidTx, "wrong", tc.typ)
			if err != nil || invalid.Revoked || strings.Join(invalidTx.order, ",") != "read_subject" {
				t.Fatalf("credential invalid harus no-op tanpa oracle DB: result=%+v err=%v order=%#v", invalid, err, invalidTx.order)
			}
		})
	}
}

func TestRevokeRefreshFamilyTxOldRevokedCredentialRevokesCurrentFamily(t *testing.T) {
	store, raw := newLogoutTestStore("student")
	old := store.tokens[auth.SHA256Hex(raw)]
	old.revoked = true
	old.expiresAt = time.Now().Add(-time.Hour)
	newHash := auth.SHA256Hex("new-active")
	store.tokens[newHash] = &logoutTestToken{id: 8, hash: newHash, subjectID: old.subjectID, tenantID: old.tenantID, typ: "student", expiresAt: time.Now().Add(time.Hour)}
	tx := &logoutTestTx{store: store}
	result, err := RevokeRefreshFamilyTx(context.Background(), tx, raw, "student")
	if err != nil || !result.Revoked || store.tokens[newHash].revoked == false {
		t.Fatalf("logout retry dengan token lama harus mencabut family baru: result=%+v err=%v new=%+v", result, err, store.tokens[newHash])
	}
}

func TestRevokeSubjectFamilyTxSuperadminWithoutTenant(t *testing.T) {
	store, _ := newLogoutTestStore("staff")
	store.subjects[logoutSubjectKey("staff", "root-1")] = ""
	hash := auth.SHA256Hex("root-refresh")
	store.tokens[hash] = &logoutTestToken{id: 9, hash: hash, subjectID: "root-1", typ: "staff", expiresAt: time.Now().Add(time.Hour)}
	tx := &logoutTestTx{store: store}
	result, err := RevokeSubjectFamilyTx(context.Background(), tx, "staff", "root-1", "")
	if err != nil || !result.Revoked || strings.Join(tx.order, ",") != "lock_user,revoke_family" || !store.tokens[hash].revoked {
		t.Fatalf("superadmin tanpa tenant harus tetap logout: result=%+v err=%v order=%#v", result, err, tx.order)
	}
}

func TestLogoutCSRFAndRefreshCredentialContract(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/logout", strings.NewReader(`{"refresh_token":"body-token"}`))
	req.Header.Set(LogoutCSRFHeader, LogoutCSRFValue)
	req.AddCookie(&http.Cookie{Name: "flowcbt_rt", Value: "cookie-token"})
	if !ValidLogoutCSRF(req) {
		t.Fatal("header CSRF tunggal harus diterima")
	}
	token, err := RefreshTokenFromRequest(req, "flowcbt_rt")
	if err != nil || token != "body-token" {
		t.Fatalf("body harus precedence: token=%q err=%v", token, err)
	}

	cookieReq := httptest.NewRequest(http.MethodPost, "/logout", nil)
	cookieReq.AddCookie(&http.Cookie{Name: "flowcbt_rt", Value: "cookie-token"})
	token, err = RefreshTokenFromRequest(cookieReq, "flowcbt_rt")
	if err != nil || token != "cookie-token" || ValidLogoutCSRF(cookieReq) {
		t.Fatalf("cookie fallback/CSRF salah: token=%q err=%v csrf=%v", token, err, ValidLogoutCSRF(cookieReq))
	}
	cookieReq.Header.Add(LogoutCSRFHeader, LogoutCSRFValue)
	cookieReq.Header.Add(LogoutCSRFHeader, LogoutCSRFValue)
	if ValidLogoutCSRF(cookieReq) {
		t.Fatal("header CSRF ganda harus ditolak")
	}
}

func TestRevokeRefreshFamilyTxPropagatesDBFailure(t *testing.T) {
	store, raw := newLogoutTestStore("staff")
	tx := &logoutTestTx{store: store, errOn: "read_subject"}
	result, err := RevokeRefreshFamilyTx(context.Background(), tx, raw, "staff")
	if err == nil || result.Revoked || strings.Join(tx.order, ",") != "read_subject" {
		t.Fatalf("DB error harus propagasi tanpa revokasi: result=%+v err=%v order=%#v", result, err, tx.order)
	}
	for _, token := range store.tokens {
		if token.revoked {
			t.Fatalf("DB error tidak boleh mengubah family: %+v", token)
		}
	}
}

func TestRefreshTokensFromRequestKeepsAllLogoutCredentials(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/logout", strings.NewReader(`{"refresh_token":"body-token"}`))
	req.AddCookie(&http.Cookie{Name: "flowcbt_rt", Value: "cookie-token"})
	tokens, err := RefreshTokensFromRequest(req, "flowcbt_rt")
	if err != nil || strings.Join(tokens, ",") != "body-token,cookie-token" {
		t.Fatalf("logout harus menerima body+cookie: tokens=%#v err=%v", tokens, err)
	}

	duplicate := httptest.NewRequest(http.MethodPost, "/logout", strings.NewReader(`{"refresh_token":"same-token"}`))
	duplicate.AddCookie(&http.Cookie{Name: "flowcbt_rt", Value: "same-token"})
	tokens, err = RefreshTokensFromRequest(duplicate, "flowcbt_rt")
	if err != nil || len(tokens) != 1 || tokens[0] != "same-token" {
		t.Fatalf("credential identik harus di-deduplikasi: tokens=%#v err=%v", tokens, err)
	}

	legacy := httptest.NewRequest(http.MethodPost, "/refresh", strings.NewReader(`{"refresh_token":"body-token"}`))
	legacy.AddCookie(&http.Cookie{Name: "flowcbt_rt", Value: "cookie-token"})
	token, err := RefreshTokenFromRequest(legacy, "flowcbt_rt")
	if err != nil || token != "body-token" {
		t.Fatalf("precedence refresh lama berubah: token=%q err=%v", token, err)
	}

	access := httptest.NewRequest(http.MethodPost, "/logout", nil)
	if HasLogoutAccessCredential(access) {
		t.Fatal("header Authorization kosong dianggap credential")
	}
	access.Header.Set("Authorization", "Bearer invalid-or-expired")
	if !HasLogoutAccessCredential(access) {
		t.Fatal("access invalid/expired yang dipresentasikan harus tetap generik")
	}
}

func TestRevokeLogoutCredentialsTxProcessesStaleCookieAndValidFallbacks(t *testing.T) {
	for _, typ := range []string{"staff", "student"} {
		t.Run(typ, func(t *testing.T) {
			store, accessRaw := newLogoutTestStore(typ)
			accessToken := store.tokens[auth.SHA256Hex(accessRaw)]
			secondSubject := "subject-2"
			if typ == "staff" {
				secondSubject = "user-2"
			}
			store.subjects[logoutSubjectKey(typ, secondSubject)] = accessToken.tenantID
			bodyRaw := "valid-body-refresh"
			bodyHash := auth.SHA256Hex(bodyRaw)
			store.tokens[bodyHash] = &logoutTestToken{
				id: 8, hash: bodyHash, subjectID: secondSubject, tenantID: accessToken.tenantID,
				typ: typ, expiresAt: time.Now().Add(time.Hour),
			}
			tx := &logoutTestTx{store: store}
			revocations, err := RevokeLogoutCredentialsTx(context.Background(), tx, typ,
				[]string{"stale-cookie-not-found", bodyRaw, bodyRaw},
				&auth.Claims{UserID: accessToken.subjectID, TenantID: accessToken.tenantID, Typ: typ},
			)
			if err != nil || len(revocations) != 2 {
				t.Fatalf("valid body+access harus sama-sama diproses: revocations=%+v err=%v", revocations, err)
			}
			if !accessToken.revoked || !store.tokens[bodyHash].revoked {
				t.Fatalf("stale cookie menutupi fallback: access=%+v body=%+v", accessToken, store.tokens[bodyHash])
			}
		})
	}
}

func TestRevokeLogoutCredentialsTxCanonicalSubjectLockOrder(t *testing.T) {
	for _, typ := range []string{"staff", "student"} {
		t.Run(typ, func(t *testing.T) {
			for _, reverse := range []bool{false, true} {
				store, rawOne := newLogoutTestStore(typ)
				first := store.tokens[auth.SHA256Hex(rawOne)]
				secondID := "subject-2"
				if typ == "staff" {
					secondID = "user-2"
				}
				rawTwo := "second-subject-refresh"
				store.subjects[logoutSubjectKey(typ, secondID)] = first.tenantID
				store.tokens[auth.SHA256Hex(rawTwo)] = &logoutTestToken{
					id: 8, hash: auth.SHA256Hex(rawTwo), subjectID: secondID,
					tenantID: first.tenantID, typ: typ, expiresAt: time.Now().Add(time.Hour),
				}
				raw, accessID := rawTwo, first.subjectID
				if reverse {
					raw, accessID = rawOne, secondID
				}
				tx := &logoutTestTx{store: store}
				revocations, err := RevokeLogoutCredentialsTx(context.Background(), tx, typ, []string{raw}, &auth.Claims{
					UserID: accessID, TenantID: first.tenantID, Typ: typ,
				})
				if err != nil || len(revocations) != 2 {
					t.Fatalf("reverse=%v revocations=%+v err=%v", reverse, revocations, err)
				}
				want := []string{first.subjectID, secondID}
				if strings.Join(tx.subjectLocks, ",") != strings.Join(want, ",") {
					t.Fatalf("reverse=%v lock order=%v, want canonical %v", reverse, tx.subjectLocks, want)
				}
			}
		})
	}
}

func TestRunLogoutTxWithRetryBoundedAndSharedBudget(t *testing.T) {
	t.Run("deadlock retry succeeds with same deadline", func(t *testing.T) {
		attempts := 0
		var deadlines []time.Time
		runner := func(_ context.Context, fn func(pgx.Tx) error) error {
			return fn(nil)
		}
		err := RunLogoutTxWithRetry(context.Background(), runner, func(ctx context.Context, _ pgx.Tx) error {
			attempts++
			deadline, ok := ctx.Deadline()
			if !ok {
				t.Fatal("retry context harus mempunyai budget bersama")
			}
			deadlines = append(deadlines, deadline)
			if attempts == 1 {
				return &pgconn.PgError{Code: "40P01"}
			}
			return nil
		})
		if err != nil || attempts != 2 || len(deadlines) != 2 || !deadlines[0].Equal(deadlines[1]) {
			t.Fatalf("attempts=%d deadlines=%v err=%v", attempts, deadlines, err)
		}
	})

	t.Run("non retry error is immediate", func(t *testing.T) {
		attempts := 0
		runner := func(_ context.Context, fn func(pgx.Tx) error) error { return fn(nil) }
		want := errors.New("database unavailable")
		err := RunLogoutTxWithRetry(context.Background(), runner, func(context.Context, pgx.Tx) error {
			attempts++
			return want
		})
		if !errors.Is(err, want) || attempts != 1 {
			t.Fatalf("attempts=%d err=%v", attempts, err)
		}
	})

	t.Run("retry is bounded", func(t *testing.T) {
		attempts := 0
		runner := func(_ context.Context, fn func(pgx.Tx) error) error { return fn(nil) }
		err := RunLogoutTxWithRetry(context.Background(), runner, func(context.Context, pgx.Tx) error {
			attempts++
			return &pgconn.PgError{Code: "40001"}
		})
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "40001" || attempts != logoutTxMaxAttempts {
			t.Fatalf("attempts=%d err=%v", attempts, err)
		}
	})
}
