//go:build postgresql_integration

package students

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/httpx"
)

func (env *studentLockPGEnv) waitForStatusBlocked(t *testing.T, done <-chan error, pattern string) (bool, error) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-done:
			t.Errorf("UPDATE status selesai sementara validasi SHARE masih dipegang: %v", err)
			return true, err
		default:
		}
		var count int
		if err := env.conn.QueryRow(env.ctx, `
			SELECT COUNT(*) FROM pg_stat_activity
			WHERE datname=current_database() AND pid<>pg_backend_pid()
			  AND wait_event_type='Lock' AND query ILIKE $1`, pattern).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count > 0 {
			select {
			case err := <-done:
				t.Errorf("UPDATE status selesai sebelum lock dikonfirmasi: %v", err)
				return true, err
			default:
				return false, nil
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("status writer tidak terlihat menunggu lock dengan pola %q", pattern)
	return false, nil
}

func studentLockPGWaitResult(t *testing.T, done <-chan error, label string) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatalf("timeout menunggu %s", label)
		return nil
	}
}

func TestPostgreSQLGuestSuspendUnpublishAfterValidationZeroWrite(t *testing.T) {
	for _, tc := range []struct {
		name       string
		updateSQL  string
		wantStatus int
		wantCode   string
	}{
		{name: "suspend", updateSQL: `UPDATE tenants SET status='suspended' WHERE id=$1`, wantStatus: http.StatusForbidden, wantCode: "TENANT_SUSPENDED"},
		{name: "unpublish", updateSQL: `UPDATE exams SET status='archived' WHERE id=$1`, wantStatus: http.StatusUnauthorized, wantCode: "TOKEN_INVALID"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newStudentLockPGEnv(t)
			const (
				tenantID = "11111111-1111-4111-8111-111111111111"
				examID   = "22222222-2222-4222-8222-222222222222"
			)
			env.insertExam(t, tenantID, examID, "RACE", "TOKEN")
			router := env.router()

			// LOCK berikutnya menjeda request tepat setelah validateGuestEnrollmentTx
			// memegang exam+tenant SHARE dan sebelum student/participant INSERT.
			blocker, err := env.pool.Begin(env.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer blocker.Rollback(context.Background())
			if _, err := blocker.Exec(env.ctx, `LOCK TABLE exam_assignments IN ACCESS EXCLUSIVE MODE`); err != nil {
				t.Fatal(err)
			}
			guestCtx, cancelGuest := context.WithCancel(env.ctx)
			defer cancelGuest()
			initialDone := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				rr := httptest.NewRecorder()
				router.ServeHTTP(rr, studentLockPGRequest(guestCtx, "/student/auth/guest", map[string]string{
					"exam_code": "RACE", "token": "TOKEN", "name": "Tamu Race", "gender": "L",
				}, ""))
				initialDone <- rr
			}()
			env.waitForLockQuery(t, "%LOCK TABLE exam_assignments%")

			writer, err := env.pool.Begin(env.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Rollback(context.Background())
			statusDone := make(chan error, 1)
			go func() {
				_, err := writer.Exec(env.ctx, tc.updateSQL, map[string]string{"suspend": tenantID, "unpublish": examID}[tc.name])
				if err == nil {
					err = writer.Commit(env.ctx)
				}
				statusDone <- err
			}()
			statusPattern := map[string]string{"suspend": "%UPDATE tenants%", "unpublish": "%UPDATE exams%"}[tc.name]
			statusFinished, statusErr := env.waitForStatusBlocked(t, statusDone, statusPattern)
			students, participants, sessions := env.counts(t)
			if students != 0 || participants != 0 || sessions != 0 {
				t.Fatalf("request yang dijeda menulis data: students=%d participants=%d sessions=%d", students, participants, sessions)
			}

			// Batalkan enrollment yang sedang dijeda agar status writer dapat menang.
			// Ini membuktikan tidak ada write setelah suspend/unpublish menang; enrollment
			// yang sudah memegang SHARE lebih dulu memang linearizes sebelum writer.
			cancelGuest()
			select {
			case <-initialDone:
			case <-time.After(5 * time.Second):
				t.Fatal("initial guest tidak berhenti setelah context cancel")
			}
			if !statusFinished {
				statusErr = studentLockPGWaitResult(t, statusDone, "status writer")
			}
			if statusErr != nil {
				t.Fatalf("status writer gagal setelah guest rollback: %v", statusErr)
			}
			if err := blocker.Rollback(context.Background()); err != nil {
				t.Fatal(err)
			}

			retry := httptest.NewRecorder()
			router.ServeHTTP(retry, studentLockPGRequest(env.ctx, "/student/auth/guest", map[string]string{
				"exam_code": "RACE", "token": "TOKEN", "name": "Tamu Race", "gender": "L",
			}, ""))
			if retry.Code != tc.wantStatus || !strings.Contains(retry.Body.String(), tc.wantCode) {
				t.Fatalf("retry setelah status menang harus %d %s: %d %s", tc.wantStatus, tc.wantCode, retry.Code, retry.Body.String())
			}
			students, participants, sessions = env.counts(t)
			if students != 0 || participants != 0 || sessions != 0 {
				t.Fatalf("suspend/unpublish menang tetapi ada INSERT: students=%d participants=%d sessions=%d", students, participants, sessions)
			}
		})
	}
}

func TestPostgreSQLSessionIssuanceSuspendAfterTenantValidationZeroWrite(t *testing.T) {
	env := newStudentLockPGEnv(t)
	const (
		tenantID  = "11111111-1111-4111-8111-111111111111"
		studentID = "22222222-2222-4222-8222-222222222222"
	)
	if _, err := env.conn.Exec(env.ctx, `INSERT INTO tenants(id,status) VALUES ($1,'active')`, tenantID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.conn.Exec(env.ctx, `
		INSERT INTO students(id,tenant_id,student_code,name,gender,status,is_guest)
		VALUES ($1,$2,'ISSUE-001','Issue Student','L','active',false)`, studentID, tenantID); err != nil {
		t.Fatal(err)
	}
	module := Init(env.application)

	blocker, err := env.pool.Begin(env.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback(context.Background())
	if _, err := blocker.Exec(env.ctx, `SELECT id FROM students WHERE id=$1 FOR UPDATE`, studentID); err != nil {
		t.Fatal(err)
	}
	issueCtx, cancelIssue := context.WithCancel(env.ctx)
	defer cancelIssue()
	issueDone := make(chan error, 1)
	go func() {
		_, err := module.issueStudentSession(issueCtx, studentID, tenantID, "agent")
		issueDone <- err
	}()
	// Tenant SHARE sudah dipegang; issuance menunggu student lock berikutnya.
	env.waitForLockQuery(t, "%FROM students%FOR UPDATE%")

	writer, err := env.pool.Begin(env.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(context.Background())
	statusDone := make(chan error, 1)
	go func() {
		_, err := writer.Exec(env.ctx, `UPDATE tenants SET status='suspended' WHERE id=$1`, tenantID)
		if err == nil {
			err = writer.Commit(env.ctx)
		}
		statusDone <- err
	}()
	statusFinished, statusErr := env.waitForStatusBlocked(t, statusDone, "%UPDATE tenants%")
	_, _, sessions := env.counts(t)
	if sessions != 0 {
		t.Fatalf("issuance yang dijeda menulis session: %d", sessions)
	}

	cancelIssue()
	if err := studentLockPGWaitResult(t, issueDone, "issuance cancel"); err == nil {
		t.Fatal("issuance yang dibatalkan tidak boleh menerbitkan session")
	}
	if !statusFinished {
		statusErr = studentLockPGWaitResult(t, statusDone, "suspend writer")
	}
	if statusErr != nil {
		t.Fatalf("suspend gagal setelah issuance rollback: %v", statusErr)
	}
	if err := blocker.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}

	_, err = module.issueStudentSession(env.ctx, studentID, tenantID, "agent")
	var apiErr *httpx.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusForbidden || apiErr.Code != "TENANT_SUSPENDED" {
		t.Fatalf("retry issuance setelah suspend harus ditolak: %v", err)
	}
	students, participants, sessions := env.counts(t)
	if students != 1 || participants != 0 || sessions != 0 {
		t.Fatalf("suspend menang tetapi session/data tertulis: students=%d participants=%d sessions=%d", students, participants, sessions)
	}
}
