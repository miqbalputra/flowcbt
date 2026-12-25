//go:build postgresql_integration

package students

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func studentLockPGStudentID(t *testing.T, rr *httptest.ResponseRecorder) string {
	t.Helper()
	if rr.Code != http.StatusOK {
		t.Fatalf("guest request gagal: %d %s", rr.Code, rr.Body.String())
	}
	var payload struct {
		Student struct {
			ID string `json:"id"`
		} `json:"student"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Student.ID == "" {
		t.Fatalf("student ID kosong: %s", rr.Body.String())
	}
	return payload.Student.ID
}

func TestPostgreSQLGuestShareConcurrentBatchAndStatusContract(t *testing.T) {
	env := newStudentLockPGEnv(t)
	const (
		tenantID = "11111111-1111-4111-8111-111111111111"
		examID   = "22222222-2222-4222-8222-222222222222"
		key      = "33333333-3333-4333-8333-333333333333"
	)
	env.insertExam(t, tenantID, examID, "BATCH", "TOKEN")
	router := env.router()
	payload := map[string]string{
		"exam_code": "BATCH", "token": "TOKEN", "name": "Tamu Batch", "gender": "P", "class_name": "X-1",
	}
	runBatch := func(idempotencyKey string) []*httptest.ResponseRecorder {
		const goroutines = 8
		start := make(chan struct{})
		responses := make([]*httptest.ResponseRecorder, goroutines)
		var wg sync.WaitGroup
		for i := 0; i < goroutines; i++ {
			wg.Add(1)
			go func(index int) {
				defer wg.Done()
				<-start
				rr := httptest.NewRecorder()
				router.ServeHTTP(rr, studentLockPGRequest(env.ctx, "/student/auth/guest", payload, idempotencyKey))
				responses[index] = rr
			}(i)
		}
		close(start)
		wg.Wait()
		return responses
	}
	activeSessions := func() int {
		var count int
		if err := env.conn.QueryRow(env.ctx, `SELECT COUNT(*) FROM refresh_tokens WHERE revoked=false`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}

	initial := runBatch(key)
	studentID := ""
	creators := 0
	for _, rr := range initial {
		id := studentLockPGStudentID(t, rr)
		if studentID == "" {
			studentID = id
		}
		if id != studentID {
			t.Fatalf("initial batch membuat identitas berbeda: %s vs %s", studentID, id)
		}
		if rr.Header().Get("Idempotency-Replayed") == "false" {
			creators++
		}
	}
	if creators != 1 {
		t.Fatalf("initial batch harus tepat satu creator, got %d", creators)
	}
	students, participants, sessions := env.counts(t)
	if students != 1 || participants != 1 || sessions != 8 || activeSessions() != 1 {
		t.Fatalf("initial batch duplicate: students=%d participants=%d sessions=%d active=%d", students, participants, sessions, activeSessions())
	}

	if _, err := env.conn.Exec(env.ctx, `UPDATE tenants SET status='read_only' WHERE id=$1`, tenantID); err != nil {
		t.Fatal(err)
	}
	replays := runBatch(key)
	for _, rr := range replays {
		if id := studentLockPGStudentID(t, rr); id != studentID {
			t.Fatalf("read_only replay berpindah identitas: %s vs %s", studentID, id)
		}
	}
	students, participants, sessions = env.counts(t)
	if students != 1 || participants != 1 || sessions != 16 || activeSessions() != 1 {
		t.Fatalf("read_only replay duplicate: students=%d participants=%d sessions=%d active=%d", students, participants, sessions, activeSessions())
	}

	newIdentity := httptest.NewRecorder()
	router.ServeHTTP(newIdentity, studentLockPGRequest(env.ctx, "/student/auth/guest", payload, "44444444-4444-4444-8444-444444444444"))
	if newIdentity.Code != http.StatusForbidden || !strings.Contains(newIdentity.Body.String(), "TENANT_READ_ONLY") {
		t.Fatalf("enrollment baru read_only harus ditolak: %d %s", newIdentity.Code, newIdentity.Body.String())
	}
	_, _, sessions = env.counts(t)
	if sessions != 16 {
		t.Fatalf("enrollment read_only yang ditolak menerbitkan session: %d", sessions)
	}

	if _, err := env.conn.Exec(env.ctx, `UPDATE tenants SET status='suspended' WHERE id=$1`, tenantID); err != nil {
		t.Fatal(err)
	}
	suspended := httptest.NewRecorder()
	router.ServeHTTP(suspended, studentLockPGRequest(env.ctx, "/student/auth/guest", payload, key))
	if suspended.Code != http.StatusForbidden || !strings.Contains(suspended.Body.String(), "TENANT_SUSPENDED") {
		t.Fatalf("replay suspended harus ditolak: %d %s", suspended.Code, suspended.Body.String())
	}
	students, participants, sessions = env.counts(t)
	if students != 1 || participants != 1 || sessions != 16 || activeSessions() != 1 {
		t.Fatalf("suspended replay mengubah data/session: students=%d participants=%d sessions=%d active=%d", students, participants, sessions, activeSessions())
	}
}
