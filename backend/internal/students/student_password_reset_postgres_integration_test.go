//go:build postgresql_integration

package students

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/auth"
)

func TestPostgreSQLStudentLoginResetRaceRejectsOldPasswordWithoutSession(t *testing.T) {
	env := newStudentLockPGEnv(t)
	oldHash, err := auth.HashPassword("old-password")
	if err != nil {
		t.Fatal(err)
	}
	newHash, err := auth.HashPassword("new-password")
	if err != nil {
		t.Fatal(err)
	}
	const (
		tenantID  = "11111111-1111-4111-8111-111111111111"
		studentID = "22222222-2222-4222-8222-222222222222"
	)
	if _, err := env.conn.Exec(env.ctx, `INSERT INTO tenants(id,status) VALUES ($1,'active')`, tenantID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.conn.Exec(env.ctx, `
		INSERT INTO students(id,tenant_id,student_code,name,gender,username,password_hash,status,is_guest)
		VALUES ($1,$2,'RACE-001','Race Student','L','race-user',$3,'active',false)`,
		studentID, tenantID, oldHash); err != nil {
		t.Fatal(err)
	}

	// Reset memegang row lebih dulu. Login hanya dapat menunggu lock ini setelah
	// findStudentCandidates dan VerifyPassword(old) selesai.
	resetTx, err := env.pool.Begin(env.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer resetTx.Rollback(context.Background())
	if _, err := resetTx.Exec(env.ctx, `SELECT id FROM students WHERE id=$1 FOR UPDATE`, studentID); err != nil {
		t.Fatal(err)
	}

	router := env.router()
	loginCtx, cancelLogin := context.WithCancel(env.ctx)
	defer cancelLogin()
	oldDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, studentLockPGRequest(loginCtx, "/student/auth/login", map[string]string{
			"username": "race-user", "password": "old-password",
		}, ""))
		oldDone <- rr
	}()
	env.waitForLockQuery(t, "%FROM students%FOR UPDATE%")

	// Reset menang sebelum issuance membaca ulang hash di bawah lock yang sama.
	if _, err := resetTx.Exec(env.ctx, `UPDATE students SET password_hash=$1 WHERE id=$2`, newHash, studentID); err != nil {
		t.Fatal(err)
	}
	if err := resetTx.Commit(env.ctx); err != nil {
		t.Fatal(err)
	}

	var oldResponse *httptest.ResponseRecorder
	select {
	case oldResponse = <-oldDone:
	case <-time.After(5 * time.Second):
		t.Fatal("login lama tidak selesai setelah reset commit")
	}
	if oldResponse.Code != http.StatusUnauthorized || !strings.Contains(oldResponse.Body.String(), "INVALID_CREDENTIALS") {
		t.Fatalf("password lama harus 401 setelah reset: %d %s", oldResponse.Code, oldResponse.Body.String())
	}
	students, participants, sessions := env.counts(t)
	if students != 1 || participants != 0 || sessions != 0 {
		t.Fatalf("login lama menulis session/data: students=%d participants=%d sessions=%d", students, participants, sessions)
	}

	// Kontrol: kredensial baru tetap dapat login dan menerbitkan tepat satu session.
	newResponse := httptest.NewRecorder()
	router.ServeHTTP(newResponse, studentLockPGRequest(env.ctx, "/student/auth/login", map[string]string{
		"username": "race-user", "password": "new-password",
	}, ""))
	if newResponse.Code != http.StatusOK {
		t.Fatalf("password baru harus tetap dapat login: %d %s", newResponse.Code, newResponse.Body.String())
	}
	_, _, sessions = env.counts(t)
	if sessions != 1 {
		t.Fatalf("login kontrol harus tepat satu session, got %d", sessions)
	}
}
