//go:build postgresql_integration

package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"flowcbt/backend/internal/app"
	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/config"
	"flowcbt/backend/internal/db"
	"flowcbt/backend/internal/httpmw"
	"flowcbt/backend/internal/students"
	"flowcbt/backend/internal/testutil"
	"flowcbt/backend/internal/users"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func logoutFlowPGIdentifier(value string) string {
	return `"` + strings.ReplaceAll(value, `"`, `""`) + `"`
}

func logoutFlowRequest(handler http.Handler, path, rawToken, accessToken string, csrf bool) *httptest.ResponseRecorder {
	return logoutFlowRequestWithCookie(handler, path, rawToken, "", "", accessToken, csrf)
}

func logoutFlowRequestWithCookie(
	handler http.Handler,
	path, rawToken, cookieName, cookieToken, accessToken string,
	csrf bool,
) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]string{"refresh_token": rawToken})
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	if cookieName != "" {
		req.AddCookie(&http.Cookie{Name: cookieName, Value: cookieToken})
	}
	if accessToken != "" {
		req.Header.Set("Authorization", "Bearer "+accessToken)
	}
	if csrf {
		req.Header.Set(httpmw.LogoutCSRFHeader, httpmw.LogoutCSRFValue)
	}
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	return rr
}

func TestPostgreSQLExpiredAccessLogoutRefreshFlow(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("FLOWCBT_TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("set FLOWCBT_TEST_POSTGRES_DSN ke PostgreSQL disposable loopback")
	}
	if err := testutil.RequireDisposablePostgres(dsn); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	ip := net.ParseIP(cfg.Host)
	if cfg.Host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		t.Fatalf("refusing non-loopback test host %q", cfg.Host)
	}
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = map[string]string{}
	}
	cfg.RuntimeParams["client_encoding"] = "UTF8"
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var suffixRaw [6]byte
	if _, err := rand.Read(suffixRaw[:]); err != nil {
		t.Fatal(err)
	}
	schema := "logout_flow_" + hex.EncodeToString(suffixRaw[:])
	quoted := logoutFlowPGIdentifier(schema)
	defer func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanupCancel()
		_, _ = conn.Exec(cleanupCtx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %s CASCADE`, quoted))
	}()
	for _, statement := range []string{
		fmt.Sprintf(`CREATE SCHEMA %s`, quoted),
		fmt.Sprintf(`SET search_path TO %s`, quoted),
		`CREATE TABLE tenants (id UUID PRIMARY KEY, status TEXT NOT NULL)`,
		`CREATE TABLE users (
			id UUID PRIMARY KEY, tenant_id UUID, password_hash TEXT NOT NULL, role TEXT NOT NULL,
			status TEXT NOT NULL, totp_enabled BOOLEAN NOT NULL DEFAULT false,
			totp_secret TEXT, totp_confirmed_at TIMESTAMPTZ
		)`,
		`CREATE TABLE students (id UUID PRIMARY KEY, tenant_id UUID NOT NULL, status TEXT NOT NULL, merged_into_id UUID)`,
		`CREATE TABLE refresh_tokens (
			id BIGSERIAL PRIMARY KEY, tenant_id UUID, user_id UUID NOT NULL,
			token_hash TEXT NOT NULL UNIQUE, typ TEXT NOT NULL, sid TEXT, user_agent TEXT,
			expires_at TIMESTAMPTZ NOT NULL, revoked BOOLEAN NOT NULL DEFAULT false,
			created_at TIMESTAMPTZ NOT NULL DEFAULT now()
		)`,
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	const (
		tenantID       = "11111111-1111-4111-8111-111111111111"
		userID         = "22222222-2222-4222-8222-222222222222"
		studentID      = "33333333-3333-4333-8333-333333333333"
		otherUserID    = "44444444-4444-4444-8444-444444444444"
		otherStudentID = "55555555-5555-4555-8555-555555555555"
	)
	for _, statement := range []string{
		fmt.Sprintf(`INSERT INTO tenants(id,status) VALUES ('%s','active')`, tenantID),
		fmt.Sprintf(`INSERT INTO users(id,tenant_id,password_hash,role,status) VALUES ('%s','%s','hash','owner','active')`, userID, tenantID),
		fmt.Sprintf(`INSERT INTO users(id,tenant_id,password_hash,role,status) VALUES ('%s','%s','hash','owner','active')`, otherUserID, tenantID),
		fmt.Sprintf(`INSERT INTO students(id,tenant_id,status) VALUES ('%s','%s','active')`, studentID, tenantID),
		fmt.Sprintf(`INSERT INTO students(id,tenant_id,status) VALUES ('%s','%s','active')`, otherStudentID, tenantID),
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	poolCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	poolCfg.ConnConfig = cfg
	poolCfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	const secret = "0123456789abcdef0123456789abcdef"
	application := app.New(&config.Config{
		JWTSecret: secret, AccessTokenTTL: time.Hour, RefreshTokenTTL: time.Hour,
		PublicBaseURL: "https://cbt.example.test",
	}, &db.DB{Admin: pool})
	staffRouter := chi.NewRouter()
	users.Init(application).Routes(staffRouter)
	studentRouter := chi.NewRouter()
	students.Init(application).Routes(studentRouter)

	for _, tc := range []struct {
		name            string
		router          http.Handler
		logoutPath      string
		refreshPath     string
		rawToken        string
		subjectID       string
		otherSubjectID  string
		cookieName      string
		typ             string
		role            string
		sid             string
		wantRefreshCode string
	}{
		{name: "staff", router: staffRouter, logoutPath: "/auth/logout", refreshPath: "/auth/refresh", rawToken: "staff-raw-refresh", subjectID: userID, otherSubjectID: otherUserID, cookieName: "flowcbt_rt", typ: "staff", role: "owner", sid: "staff-sid", wantRefreshCode: "TOKEN_INVALID"},
		{name: "student", router: studentRouter, logoutPath: "/student/auth/logout", refreshPath: "/student/auth/refresh", rawToken: "student-raw-refresh", subjectID: studentID, otherSubjectID: otherStudentID, cookieName: "flowcbt_student_rt", typ: "student", role: "student", sid: studentID, wantRefreshCode: "TOKEN_REUSE_DETECTED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var tokenID int64
			if err := conn.QueryRow(ctx, `
				INSERT INTO refresh_tokens(tenant_id,user_id,token_hash,typ,sid,expires_at)
				VALUES ($1,$2,$3,$4,$5,now()+interval '1 hour') RETURNING id`,
				tenantID, tc.subjectID, auth.SHA256Hex(tc.rawToken), tc.typ, tc.sid).Scan(&tokenID); err != nil {
				t.Fatal(err)
			}
			claims := &auth.Claims{UserID: tc.subjectID, TenantID: tenantID, Role: tc.role, Typ: tc.typ, SID: tc.sid}
			expired, err := httpmw.SignSessionAccessToken(secret, claims, -time.Minute, fmt.Sprint(tokenID))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := auth.VerifyAccessToken(secret, expired); err == nil {
				t.Fatal("access token test belum expired")
			}
			logout := logoutFlowRequest(tc.router, tc.logoutPath, tc.rawToken, expired, true)
			if logout.Code != http.StatusOK || !strings.Contains(logout.Body.String(), "Logout berhasil") {
				t.Fatalf("logout dengan access expired gagal: %d %s", logout.Code, logout.Body.String())
			}
			refresh := logoutFlowRequest(tc.router, tc.refreshPath, tc.rawToken, "", false)
			if refresh.Code != http.StatusUnauthorized || !strings.Contains(refresh.Body.String(), tc.wantRefreshCode) {
				t.Fatalf("refresh setelah logout menghidupkan sesi: %d %s", refresh.Code, refresh.Body.String())
			}

			// Credential revoked dan invalid yang dipresentasikan mendapat respons
			// sukses seragam; missing credential dibedakan tanpa oracle valid/invalid.
			revokedLogout := logoutFlowRequest(tc.router, tc.logoutPath, tc.rawToken, "", true)
			invalidLogout := logoutFlowRequest(tc.router, tc.logoutPath, "invalid-refresh", "", true)
			if revokedLogout.Code != http.StatusOK || invalidLogout.Code != http.StatusOK || revokedLogout.Body.String() != invalidLogout.Body.String() {
				t.Fatalf("respons credential menjadi oracle: revoked=%d/%s invalid=%d/%s", revokedLogout.Code, revokedLogout.Body.String(), invalidLogout.Code, invalidLogout.Body.String())
			}
			expiredOnly := logoutFlowRequest(tc.router, tc.logoutPath, "", expired, true)
			if expiredOnly.Code != http.StatusOK || expiredOnly.Body.String() != invalidLogout.Body.String() {
				t.Fatalf("expired access menjadi oracle: expired=%d/%s invalid=%d/%s", expiredOnly.Code, expiredOnly.Body.String(), invalidLogout.Code, invalidLogout.Body.String())
			}
			missing := logoutFlowRequest(tc.router, tc.logoutPath, "", "", true)
			if missing.Code != http.StatusBadRequest || !strings.Contains(missing.Body.String(), "LOGOUT_CREDENTIAL_REQUIRED") {
				t.Fatalf("missing credential harus eksplisit: %d %s", missing.Code, missing.Body.String())
			}

			// H1: preferred cookie stale tidak boleh menutupi valid body dan valid
			// access. Subject berbeda membuktikan keduanya diproses, bukan sekadar
			// precedence body/cookie atau revokasi family yang sama.
			accessRaw := tc.rawToken + "-access-family"
			bodyRaw := tc.rawToken + "-body-family"
			for _, credential := range []struct{ subjectID, raw string }{
				{subjectID: tc.subjectID, raw: accessRaw},
				{subjectID: tc.otherSubjectID, raw: bodyRaw},
			} {
				if _, err := conn.Exec(ctx, `
					INSERT INTO refresh_tokens(tenant_id,user_id,token_hash,typ,sid,expires_at)
					VALUES ($1,$2,$3,$4,$5,now()+interval '1 hour')`,
					tenantID, credential.subjectID, auth.SHA256Hex(credential.raw), tc.typ, credential.subjectID); err != nil {
					t.Fatal(err)
				}
			}
			validAccess, err := auth.SignAccessToken(secret, claims, time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			allCredentials := logoutFlowRequestWithCookie(
				tc.router, tc.logoutPath, bodyRaw, tc.cookieName, "stale-cookie-not-found", validAccess, true,
			)
			if allCredentials.Code != http.StatusOK || allCredentials.Body.String() != invalidLogout.Body.String() {
				t.Fatalf("respons semua-credential menjadi oracle: %d %s", allCredentials.Code, allCredentials.Body.String())
			}
			for _, raw := range []string{accessRaw, bodyRaw} {
				var revoked bool
				if err := conn.QueryRow(ctx, `SELECT revoked FROM refresh_tokens WHERE token_hash=$1`, auth.SHA256Hex(raw)).Scan(&revoked); err != nil {
					t.Fatal(err)
				}
				if !revoked {
					t.Fatalf("stale cookie menutupi credential valid: raw=%s revoked=%v", raw, revoked)
				}
			}
		})
	}

	var total, active int
	if err := conn.QueryRow(ctx, `SELECT COUNT(*),COUNT(*) FILTER (WHERE NOT revoked) FROM refresh_tokens`).Scan(&total, &active); err != nil {
		t.Fatal(err)
	}
	// Dua fixture awal + dua family H1 untuk masing-masing staf/siswa.
	if total != 6 || active != 0 {
		t.Fatalf("refresh membuat row baru/membiarkan family aktif: total=%d active=%d", total, active)
	}
}

func TestPostgreSQLLogoutOppositeSubjectOrder(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("FLOWCBT_TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("set FLOWCBT_TEST_POSTGRES_DSN ke PostgreSQL disposable loopback")
	}
	if err := testutil.RequireDisposablePostgres(dsn); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = map[string]string{}
	}
	cfg.RuntimeParams["client_encoding"] = "UTF8"
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var suffixRaw [6]byte
	if _, err := rand.Read(suffixRaw[:]); err != nil {
		t.Fatal(err)
	}
	schema := "logout_race_" + hex.EncodeToString(suffixRaw[:])
	quoted := logoutFlowPGIdentifier(schema)
	defer func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanupCancel()
		_, _ = conn.Exec(cleanupCtx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %s CASCADE`, quoted))
	}()
	for _, statement := range []string{
		fmt.Sprintf(`CREATE SCHEMA %s`, quoted),
		fmt.Sprintf(`SET search_path TO %s`, quoted),
		`CREATE TABLE tenants (id UUID PRIMARY KEY, status TEXT NOT NULL)`,
		`CREATE TABLE users (
			id UUID PRIMARY KEY, tenant_id UUID, password_hash TEXT NOT NULL, role TEXT NOT NULL,
			status TEXT NOT NULL, totp_enabled BOOLEAN NOT NULL DEFAULT false,
			totp_secret TEXT, totp_confirmed_at TIMESTAMPTZ
		)`,
		`CREATE TABLE refresh_tokens (
			id BIGSERIAL PRIMARY KEY, tenant_id UUID, user_id UUID NOT NULL,
			token_hash TEXT NOT NULL UNIQUE, typ TEXT NOT NULL, sid TEXT, user_agent TEXT,
			expires_at TIMESTAMPTZ NOT NULL, revoked BOOLEAN NOT NULL DEFAULT false,
			created_at TIMESTAMPTZ NOT NULL DEFAULT now()
		)`,
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	const (
		tenantID = "11111111-1111-4111-8111-111111111111"
		userA    = "22222222-2222-4222-8222-222222222222"
		userB    = "44444444-4444-4444-8444-444444444444"
		rawA     = "canonical-subject-a"
		rawB     = "canonical-subject-b"
	)
	for _, statement := range []string{
		fmt.Sprintf(`INSERT INTO tenants(id,status) VALUES ('%s','active')`, tenantID),
		fmt.Sprintf(`INSERT INTO users(id,tenant_id,password_hash,role,status) VALUES ('%s','%s','hash','owner','active')`, userA, tenantID),
		fmt.Sprintf(`INSERT INTO users(id,tenant_id,password_hash,role,status) VALUES ('%s','%s','hash','owner','active')`, userB, tenantID),
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	for _, credential := range []struct{ subjectID, raw string }{{userA, rawA}, {userB, rawB}} {
		if _, err := conn.Exec(ctx, `
			INSERT INTO refresh_tokens(tenant_id,user_id,token_hash,typ,sid,expires_at)
			VALUES ($1,$2,$3,'staff',$4,now()+interval '1 hour')`,
			tenantID, credential.subjectID, auth.SHA256Hex(credential.raw), credential.subjectID); err != nil {
			t.Fatal(err)
		}
	}
	poolCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	poolCfg.ConnConfig = cfg
	poolCfg.ConnConfig.RuntimeParams["search_path"] = schema
	poolCfg.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	database := &db.DB{Admin: pool}
	claimsA := &auth.Claims{UserID: userA, TenantID: tenantID, Role: "owner", Typ: "staff", SID: "sid-a"}
	claimsB := &auth.Claims{UserID: userB, TenantID: tenantID, Role: "owner", Typ: "staff", SID: "sid-b"}
	transactions := []struct {
		raw    string
		access *auth.Claims
	}{{rawA, claimsB}, {rawB, claimsA}}

	// Dua transaksi PostgreSQL sungguhan dimulai bersama dengan urutan input
	// subjek berlawanan. Canonical ordering harus membuat keduanya lock A->B;
	// retry bounded tetap menjadi backstop bila issuance memakai urutan lain.
	for iteration := 0; iteration < 12; iteration++ {
		start := make(chan struct{})
		errs := make(chan error, len(transactions))
		var ready, done sync.WaitGroup
		ready.Add(len(transactions))
		done.Add(len(transactions))
		for _, transaction := range transactions {
			go func() {
				defer done.Done()
				ready.Done()
				<-start
				errs <- httpmw.RunLogoutTxWithRetry(ctx, database.WithAdminTx, func(ctx context.Context, tx pgx.Tx) error {
					_, err := httpmw.RevokeLogoutCredentialsTx(ctx, tx, "staff", []string{transaction.raw}, transaction.access)
					return err
				})
			}()
		}
		ready.Wait()
		close(start)
		done.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("iterasi %d transaksi berlawanan gagal: %v", iteration, err)
			}
		}
	}
	for _, raw := range []string{rawA, rawB} {
		var revoked bool
		if err := conn.QueryRow(ctx, `SELECT revoked FROM refresh_tokens WHERE token_hash=$1`, auth.SHA256Hex(raw)).Scan(&revoked); err != nil {
			t.Fatal(err)
		}
		if !revoked {
			t.Fatalf("family %s tidak tercabut setelah transaksi berlawanan", raw)
		}
	}
}
