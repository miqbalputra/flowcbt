//go:build postgresql_integration

package students

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/app"
	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/config"
	flowdb "flowcbt/backend/internal/db"
	"flowcbt/backend/internal/httpmw"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
)

const studentResetHandlerPGSecret = "student-reset-handler-integration-secret-32-byte"

func studentResetHandlerPGSession(t *testing.T, ctx context.Context, conn *pgx.Conn, tenantID, subjectID, typ, raw string) string {
	t.Helper()
	var sessionID int64
	if err := conn.QueryRow(ctx, `
		INSERT INTO refresh_tokens(tenant_id,user_id,token_hash,typ,sid,expires_at)
		VALUES ($1,$2,$3,$4,$5,now()+interval '1 hour') RETURNING id`,
		tenantID, subjectID, auth.SHA256Hex(raw), typ, subjectID).Scan(&sessionID); err != nil {
		t.Fatalf("seed %s session: %v", typ, err)
	}
	role := "student"
	claims := &auth.Claims{UserID: subjectID, TenantID: tenantID, Role: role, Typ: typ, SID: subjectID}
	if typ == "staff" {
		claims.Role = "owner"
		claims.SID = ""
	}
	token, err := httpmw.SignSessionAccessToken(studentResetHandlerPGSecret, claims, 15*time.Minute, strconv.FormatInt(sessionID, 10))
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func studentResetHandlerPGRequest(router http.Handler, method, path, token string, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)
	return rr
}

func TestPostgreSQLResetPasswordRevokesSessionsAndPassword(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	fixture := newStudentWritePGFixture(t, ctx)
	// refresh_tokens.user_id boleh menunjuk students setelah migrasi sesi siswa.
	migration := flowdb.EmbeddedMigrations()["0002_student_sessions.up.sql"]
	if migration == "" {
		t.Fatal("migration 0002 tidak tersedia")
	}
	if _, err := fixture.admin.Exec(ctx, migration); err != nil {
		t.Fatalf("apply 0002: %v", err)
	}
	tenant := fixture.seedTenant(t, ctx, "owner", 5)
	oldHash, err := auth.HashPassword("old-password")
	if err != nil {
		t.Fatal(err)
	}
	studentID := studentWritePGUUID(t)
	if _, err := fixture.admin.Exec(ctx, `
		INSERT INTO students(id,tenant_id,student_code,name,gender,class_id,username,password_hash,status,is_guest)
		VALUES ($1,$2,'RESET-001','Reset Student','L',$3,'reset-user',$4,'active',false)`,
		studentID, tenant.tenantID, tenant.classID, oldHash); err != nil {
		t.Fatalf("seed student: %v", err)
	}
	staffToken := studentResetHandlerPGSession(t, ctx, fixture.admin, tenant.tenantID, tenant.actorID, "staff", "staff-old-raw")
	studentToken := studentResetHandlerPGSession(t, ctx, fixture.admin, tenant.tenantID, studentID, "student", "student-old-raw")

	cfg := &config.Config{
		Env: "test", JWTSecret: studentResetHandlerPGSecret,
		AccessTokenTTL: 15 * time.Minute, RefreshTokenTTL: time.Hour,
		PublicBaseURL: "http://127.0.0.1", Argon2Concurrency: 1,
	}
	application := app.New(cfg, &flowdb.DB{Admin: fixture.adminPool, App: fixture.appPool})
	module := Init(application)
	router := chi.NewRouter()
	checker := httpmw.NewCurrentStatusChecker(fixture.adminPool, httpmw.CurrentStatusOptions{})
	router.Use(httpmw.WithCurrentStatusChecker(checker))
	module.Routes(router)
	router.Group(func(r chi.Router) {
		r.Use(httpmw.RequireAuth(studentResetHandlerPGSecret, "student"))
		r.Get("/student/status", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		})
	})

	// Mengisi cache status sebelum reset membuat invalidasi setelah commit
	// menjadi bagian yang dibuktikan, bukan sekadar revokasi SQL.
	before := studentResetHandlerPGRequest(router, http.MethodGet, "/student/status", studentToken, "")
	if before.Code != http.StatusOK {
		t.Fatalf("student token sebelum reset harus valid: %d %s", before.Code, before.Body.String())
	}
	reset := studentResetHandlerPGRequest(router, http.MethodPost, "/students/"+studentID+"/reset-password", staffToken, "")
	if reset.Code != http.StatusOK {
		t.Fatalf("reset password gagal: %d %s", reset.Code, reset.Body.String())
	}
	var resetPayload struct {
		Data struct {
			Username     string `json:"username"`
			TempPassword string `json:"temp_password"`
		} `json:"data"`
	}
	if err := json.Unmarshal(reset.Body.Bytes(), &resetPayload); err != nil {
		t.Fatal(err)
	}
	if resetPayload.Data.Username != "reset-user" || resetPayload.Data.TempPassword == "" {
		t.Fatalf("credential reset tidak lengkap: %s", reset.Body.String())
	}

	after := studentResetHandlerPGRequest(router, http.MethodGet, "/student/status", studentToken, "")
	if after.Code != http.StatusUnauthorized {
		t.Fatalf("access token lama masih diterima setelah reset: %d %s", after.Code, after.Body.String())
	}
	refresh := studentResetHandlerPGRequest(router, http.MethodPost, "/student/auth/refresh", "", `{"refresh_token":"student-old-raw"}`)
	if refresh.Code != http.StatusUnauthorized {
		t.Fatalf("refresh token lama masih dapat dirotasi: %d %s", refresh.Code, refresh.Body.String())
	}
	oldLogin := studentResetHandlerPGRequest(router, http.MethodPost, "/student/auth/login", "", `{"username":"reset-user","password":"old-password"}`)
	if oldLogin.Code != http.StatusUnauthorized || !strings.Contains(oldLogin.Body.String(), "INVALID_CREDENTIALS") {
		t.Fatalf("password lama masih diterima: %d %s", oldLogin.Code, oldLogin.Body.String())
	}
	var revoked int
	if err := fixture.admin.QueryRow(ctx, `SELECT COUNT(1) FROM refresh_tokens
		WHERE user_id=$1 AND typ='student' AND revoked=true`, studentID).Scan(&revoked); err != nil {
		t.Fatal(err)
	}
	if revoked != 1 {
		t.Fatalf("refresh lama harus ter-revoke tepat satu, got %d", revoked)
	}

	newLoginBody, _ := json.Marshal(map[string]string{"username": "reset-user", "password": resetPayload.Data.TempPassword})
	newLogin := studentResetHandlerPGRequest(router, http.MethodPost, "/student/auth/login", "", string(newLoginBody))
	if newLogin.Code != http.StatusOK {
		t.Fatalf("password baru tidak dapat login: %d %s", newLogin.Code, newLogin.Body.String())
	}
	var active int
	if err := fixture.admin.QueryRow(ctx, `SELECT COUNT(1) FROM refresh_tokens
		WHERE user_id=$1 AND typ='student' AND revoked=false AND expires_at>now()`, studentID).Scan(&active); err != nil {
		t.Fatal(err)
	}
	if active != 1 {
		t.Fatalf("login baru harus memiliki tepat satu family aktif, got %d", active)
	}
	// Login baru tidak boleh menghidupkan kembali access token generasi lama.
	afterNewLogin := studentResetHandlerPGRequest(router, http.MethodGet, "/student/status", studentToken, "")
	if afterNewLogin.Code != http.StatusUnauthorized {
		t.Fatalf("token lama hidup kembali setelah login baru: %d %s", afterNewLogin.Code, afterNewLogin.Body.String())
	}
}
