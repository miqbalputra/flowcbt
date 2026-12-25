package students

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type guestAssignmentCall struct {
	kind string
	sql  string
	args []any
}

type guestAssignmentFakeTx struct {
	pgx.Tx
	calls    []guestAssignmentCall
	queryRow func(sql string, args ...any) pgx.Row
}

func (tx *guestAssignmentFakeTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	kind := "exec"
	upper := strings.ToUpper(sql)
	switch {
	case strings.Contains(upper, "LOCK TABLE"):
		kind = "lock"
	case strings.Contains(upper, "INSERT INTO EXAM_PARTICIPANTS"):
		kind = "insert_participant"
	case strings.Contains(upper, "INSERT INTO STUDENTS"):
		kind = "insert_student"
	}
	tx.calls = append(tx.calls, guestAssignmentCall{kind: kind, sql: sql, args: append([]any(nil), args...)})
	return pgconn.NewCommandTag("OK 1"), nil
}

func (tx *guestAssignmentFakeTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	kind := "query"
	upper := strings.ToUpper(sql)
	if strings.Contains(upper, "INSERT INTO STUDENTS") {
		kind = "insert_student"
	} else if strings.Contains(upper, "SELECT EXISTS") {
		kind = "assignment_check"
	}
	tx.calls = append(tx.calls, guestAssignmentCall{kind: kind, sql: sql, args: append([]any(nil), args...)})
	if tx.queryRow != nil {
		return tx.queryRow(sql, args...)
	}
	return guestAssignmentFakeRow{}
}

type guestAssignmentFakeRow struct {
	scan func(dest ...any) error
}

func (row guestAssignmentFakeRow) Scan(dest ...any) error {
	if row.scan != nil {
		return row.scan(dest...)
	}
	return pgx.ErrNoRows
}

func TestFinalGuestAssignmentRejectedBeforeStudentOrEnrollment(t *testing.T) {
	const examID = "77777777-7777-4777-8777-777777777777"
	tx := &guestAssignmentFakeTx{queryRow: func(sql string, args ...any) pgx.Row {
		if !strings.Contains(strings.ToUpper(sql), "FROM EXAM_ASSIGNMENTS") || len(args) != 1 || args[0] != examID {
			t.Errorf("assignment check tidak di-scope exam: %s %#v", sql, args)
		}
		return guestAssignmentFakeRow{scan: func(dest ...any) error {
			*(dest[0].(*bool)) = true
			return nil
		}}
	}}
	id, err := createGuestStudentTx(context.Background(), tx, "tenant", examID, "Tamu", "L")
	if !errors.Is(err, errGuestAssignmentRequired) || id != "" {
		t.Fatalf("assignment harus menolak sebelum ID dibuat: id=%q err=%v", id, err)
	}
	if len(tx.calls) != 2 || tx.calls[0].kind != "lock" || tx.calls[1].kind != "assignment_check" {
		t.Fatalf("jalur ditolak harus hanya LOCK+preflight: %#v", tx.calls)
	}
	for _, call := range tx.calls {
		upper := strings.ToUpper(call.sql)
		if strings.Contains(upper, "INSERT INTO STUDENTS") || strings.Contains(upper, "INSERT INTO EXAM_PARTICIPANTS") || strings.Contains(upper, "REFRESH_TOKENS") {
			t.Fatalf("student/enrollment/session tidak boleh dibuat saat ditolak: %#v", call)
		}
	}
	if !strings.Contains(strings.ToUpper(tx.calls[0].sql), "LOCK TABLE EXAM_ASSIGNMENTS IN SHARE MODE") {
		t.Fatalf("race assignment tidak ditutup dengan lock: %s", tx.calls[0].sql)
	}

	apiErr := guestCreationHTTPError(err)
	var httpErr *httpx.APIError
	if !errors.As(apiErr, &httpErr) || httpErr.Status != http.StatusForbidden || httpErr.Code != "ACCOUNT_LOGIN_REQUIRED" {
		t.Fatalf("error harus mengarah ke login akun tanpa retry tamu: %+v", apiErr)
	}
}

func TestFinalGuestAssignmentOpenAllowsAtomicEnrollment(t *testing.T) {
	const (
		tenantID = "55555555-5555-4555-8555-555555555555"
		examID   = "77777777-7777-4777-8777-777777777777"
		student  = "22222222-2222-4222-8222-222222222222"
	)
	tx := &guestAssignmentFakeTx{queryRow: func(sql string, args ...any) pgx.Row {
		upper := strings.ToUpper(sql)
		if strings.Contains(upper, "SELECT EXISTS") {
			return guestAssignmentFakeRow{scan: func(dest ...any) error {
				*(dest[0].(*bool)) = false
				return nil
			}}
		}
		if strings.Contains(upper, "INSERT INTO STUDENTS") {
			return guestAssignmentFakeRow{scan: func(dest ...any) error {
				*(dest[0].(*string)) = student
				return nil
			}}
		}
		t.Errorf("query tak terduga: %s", sql)
		return guestAssignmentFakeRow{}
	}}
	id, err := createGuestStudentTx(context.Background(), tx, tenantID, examID, "Tamu", "P")
	if err != nil || id != student {
		t.Fatalf("exam tanpa assignment harus tetap dapat enrollment atomik: id=%q err=%v", id, err)
	}
	if len(tx.calls) != 4 || tx.calls[0].kind != "lock" || tx.calls[1].kind != "assignment_check" ||
		tx.calls[2].kind != "insert_student" || tx.calls[3].kind != "insert_participant" {
		t.Fatalf("urutan lock/check/student/participant tidak atomik: %#v", tx.calls)
	}
	participant := tx.calls[3]
	if len(participant.args) != 3 || participant.args[0] != tenantID || participant.args[1] != examID || participant.args[2] != student {
		t.Fatalf("participant tidak terikat tenant+exam+student: %#v", participant.args)
	}
}

func TestFinalGuestCreationErrorPreservesUnexpectedFailures(t *testing.T) {
	unexpected := errors.New("database unavailable")
	if got := guestCreationHTTPError(unexpected); !errors.Is(got, unexpected) {
		t.Fatalf("error tak terduga tidak boleh disamarkan menjadi validasi: %v", got)
	}
}
