package students

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	guestTestExamID    = "77777777-7777-4777-8777-777777777777"
	guestTestTenantID  = "55555555-5555-4555-8555-555555555555"
	guestTestStudentID = "22222222-2222-4222-8222-222222222222"
)

func guestAuthorizationFakeRow(exam guestExamAuthorization, err error) guestAssignmentFakeRow {
	return guestAssignmentFakeRow{scan: func(dest ...any) error {
		if err != nil {
			return err
		}
		if len(dest) != 5 {
			return fmt.Errorf("guest authorization scan destination=%d", len(dest))
		}
		*(dest[0].(*string)) = exam.ExamID
		*(dest[1].(*string)) = exam.TenantID
		*(dest[2].(*string)) = exam.LoginMode
		*(dest[3].(*bool)) = exam.GuestNISRequired
		*(dest[4].(*string)) = exam.TenantStatus
		return nil
	}}
}

func newGuestEnrollmentFake(exam guestExamAuthorization, queryErr error) *guestAssignmentFakeTx {
	return &guestAssignmentFakeTx{queryRow: func(sql string, args ...any) pgx.Row {
		upper := strings.ToUpper(sql)
		switch {
		case strings.Contains(upper, "FROM EXAMS E") && strings.Contains(upper, "FOR SHARE OF E, T"):
			return guestAuthorizationFakeRow(exam, queryErr)
		case strings.Contains(upper, "SELECT EXISTS"):
			return guestAssignmentFakeRow{scan: func(dest ...any) error {
				*(dest[0].(*bool)) = false
				return nil
			}}
		case strings.Contains(upper, "INSERT INTO STUDENTS"):
			return guestAssignmentFakeRow{scan: func(dest ...any) error {
				*(dest[0].(*string)) = guestTestStudentID
				return nil
			}}
		default:
			return guestAssignmentFakeRow{scan: func(...any) error {
				return fmt.Errorf("unexpected guest query: %s", sql)
			}}
		}
	}}
}

func activeGuestExamAuthorization() guestExamAuthorization {
	return guestExamAuthorization{
		ExamID: guestTestExamID, TenantID: guestTestTenantID, LoginMode: "both", TenantStatus: "active",
	}
}

func TestGuestEnrollmentValidatesTenantAndExamBeforeInsert(t *testing.T) {
	tests := []struct {
		name      string
		mutate    func(*guestExamAuthorization)
		wantCode  string
		wantCalls int
	}{
		{name: "active valid", wantCalls: 5},
		{name: "read only", mutate: func(exam *guestExamAuthorization) { exam.TenantStatus = "read_only" }, wantCode: "TENANT_READ_ONLY", wantCalls: 1},
		{name: "suspended", mutate: func(exam *guestExamAuthorization) { exam.TenantStatus = "suspended" }, wantCode: "TENANT_SUSPENDED", wantCalls: 1},
		{name: "unknown tenant status", mutate: func(exam *guestExamAuthorization) { exam.TenantStatus = "baru" }, wantCode: "TENANT_STATUS_INVALID", wantCalls: 1},
		{name: "account only", mutate: func(exam *guestExamAuthorization) { exam.LoginMode = "account" }, wantCode: "GUEST_NOT_ALLOWED", wantCalls: 1},
		{name: "NIS required", mutate: func(exam *guestExamAuthorization) { exam.GuestNISRequired = true }, wantCode: "ACCOUNT_LOGIN_REQUIRED", wantCalls: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			exam := activeGuestExamAuthorization()
			if tc.mutate != nil {
				tc.mutate(&exam)
			}
			tx := newGuestEnrollmentFake(exam, nil)
			enrollment, err := createGuestEnrollmentTx(context.Background(), tx, "CODE", "TOKEN", "Tamu", "L")
			if tc.wantCode == "" {
				if err != nil || enrollment.StudentID != guestTestStudentID || enrollment.TenantID != guestTestTenantID || enrollment.ExamID != guestTestExamID {
					t.Fatalf("active enrollment gagal: enrollment=%+v err=%v", enrollment, err)
				}
			} else {
				var apiErr *httpx.APIError
				if !errors.As(err, &apiErr) || apiErr.Code != tc.wantCode {
					t.Fatalf("error=%v, mau %s", err, tc.wantCode)
				}
			}
			if len(tx.calls) != tc.wantCalls {
				t.Fatalf("calls=%d, mau %d: %#v", len(tx.calls), tc.wantCalls, tx.calls)
			}
			validation := tx.calls[0]
			upper := strings.ToUpper(validation.sql)
			for _, fragment := range []string{
				"JOIN TENANTS T", "E.STATUS='PUBLISHED'", "E.TOKEN_ACTIVE", "NOT E.PAUSED",
				"NOW() >= E.OPEN_AT", "NOW() <= E.CLOSE_AT", "FOR SHARE OF E, T",
			} {
				if !strings.Contains(upper, fragment) {
					t.Errorf("validasi tamu tidak memuat %s: %s", fragment, validation.sql)
				}
			}
			if len(validation.args) != 2 || validation.args[0] != "CODE" || validation.args[1] != "TOKEN" {
				t.Errorf("code/token tidak di-bound pada validasi: %#v", validation.args)
			}
			students, participants := 0, 0
			for _, call := range tx.calls {
				switch call.kind {
				case "insert_student":
					students++
				case "insert_participant":
					participants++
				}
			}
			if tc.wantCode == "" && (students != 1 || participants != 1) {
				t.Errorf("active enrollment harus tepat satu student+participant tanpa loop: student=%d participant=%d", students, participants)
			}
			if tc.wantCode != "" && (students != 0 || participants != 0) {
				t.Errorf("penolakan menulis student/participant: student=%d participant=%d", students, participants)
			}
		})
	}
}

func TestGuestEnrollmentInvalidTokenAndAssignmentRemainClosed(t *testing.T) {
	t.Run("invalid token", func(t *testing.T) {
		tx := newGuestEnrollmentFake(guestExamAuthorization{}, pgx.ErrNoRows)
		_, err := createGuestEnrollmentTx(context.Background(), tx, "BAD", "BAD", "Tamu", "L")
		var apiErr *httpx.APIError
		if !errors.As(err, &apiErr) || apiErr.Code != "TOKEN_INVALID" || len(tx.calls) != 1 {
			t.Fatalf("invalid token harus stop sebelum assignment/INSERT: err=%v calls=%#v", err, tx.calls)
		}
	})

	t.Run("assignment restricted", func(t *testing.T) {
		tx := newGuestEnrollmentFake(activeGuestExamAuthorization(), nil)
		baseQuery := tx.queryRow
		tx.queryRow = func(sql string, args ...any) pgx.Row {
			if strings.Contains(strings.ToUpper(sql), "SELECT EXISTS") {
				return guestAssignmentFakeRow{scan: func(dest ...any) error {
					*(dest[0].(*bool)) = true
					return nil
				}}
			}
			return baseQuery(sql, args...)
		}
		_, err := createGuestEnrollmentTx(context.Background(), tx, "CODE", "TOKEN", "Tamu", "L")
		if !errors.Is(err, errGuestAssignmentRequired) || len(tx.calls) != 3 {
			t.Fatalf("assignment harus tetap menolak sebelum INSERT: err=%v calls=%#v", err, tx.calls)
		}
		for _, call := range tx.calls {
			if call.kind == "insert_student" || call.kind == "insert_participant" {
				t.Fatalf("assignment restricted menulis enrollment: %#v", tx.calls)
			}
		}
	})
}

type guestEnrollmentRaceStore struct {
	// RWMutex memodelkan SHARE bersama untuk enrollment/session dan
	// LOCK eksklusif untuk UPDATE status/suspend tenant.
	mu                sync.RWMutex
	status            string
	writes            int
	writeAfterSuspend bool
}

type guestEnrollmentRaceTx struct {
	*guestAssignmentFakeTx
	store  *guestEnrollmentRaceStore
	locked bool
}

func (tx *guestEnrollmentRaceTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	upper := strings.ToUpper(sql)
	if strings.Contains(upper, "FROM EXAMS E") && strings.Contains(upper, "FOR SHARE OF E, T") {
		tx.store.mu.RLock()
		tx.locked = true
	}
	return tx.guestAssignmentFakeTx.QueryRow(ctx, sql, args...)
}

func (tx *guestEnrollmentRaceTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(strings.ToUpper(sql), "INSERT INTO EXAM_PARTICIPANTS") {
		tx.store.writes++
		if tx.store.status != "active" {
			tx.store.writeAfterSuspend = true
		}
	}
	return tx.guestAssignmentFakeTx.Exec(ctx, sql, args...)
}

func newGuestEnrollmentRaceTx(store *guestEnrollmentRaceStore) *guestEnrollmentRaceTx {
	base := newGuestEnrollmentFake(activeGuestExamAuthorization(), nil)
	baseQuery := base.queryRow
	base.queryRow = func(sql string, args ...any) pgx.Row {
		upper := strings.ToUpper(sql)
		if strings.Contains(upper, "FROM EXAMS E") && strings.Contains(upper, "FOR SHARE OF E, T") {
			exam := activeGuestExamAuthorization()
			exam.TenantStatus = store.status
			return guestAuthorizationFakeRow(exam, nil)
		}
		return baseQuery(sql, args...)
	}
	return &guestEnrollmentRaceTx{guestAssignmentFakeTx: base, store: store}
}

func TestGuestEnrollmentSuspendRaceNeverWritesAfterSuspend(t *testing.T) {
	for iteration := 0; iteration < 20; iteration++ {
		store := &guestEnrollmentRaceStore{status: "active"}
		start := make(chan struct{})
		var wg sync.WaitGroup
		var enrollment guestEnrollment
		var enrollErr error
		var tx *guestEnrollmentRaceTx
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			tx = newGuestEnrollmentRaceTx(store)
			enrollment, enrollErr = createGuestEnrollmentTx(context.Background(), tx, "CODE", "TOKEN", "Tamu", "L")
			if tx.locked {
				store.mu.RUnlock()
			}
		}()
		go func() {
			defer wg.Done()
			<-start
			store.mu.Lock()
			store.status = "suspended"
			store.mu.Unlock()
		}()
		close(start)
		wg.Wait()

		if store.writeAfterSuspend {
			t.Fatalf("iterasi %d: participant ditulis setelah tenant tidak aktif", iteration)
		}
		if enrollErr == nil {
			if enrollment.StudentID != guestTestStudentID || store.writes != 1 {
				t.Fatalf("iterasi %d: enroll aktif harus satu write: enrollment=%+v writes=%d", iteration, enrollment, store.writes)
			}
		} else {
			var apiErr *httpx.APIError
			if !errors.As(enrollErr, &apiErr) || apiErr.Code != "TENANT_SUSPENDED" || store.writes != 0 {
				t.Fatalf("iterasi %d: suspend lebih dulu harus zero write: err=%v writes=%d", iteration, enrollErr, store.writes)
			}
		}
	}
}
