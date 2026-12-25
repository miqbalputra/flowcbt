package examaccess

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
)

const (
	testExamID    = "77777777-7777-4777-8777-777777777777"
	testStudentID = "22222222-2222-4222-8222-222222222222"
	testClassID   = "88888888-8888-4888-8888-888888888888"
)

type fakeTx struct {
	pgx.Tx
	queryRow func(sql string, args ...any) pgx.Row
}

func (tx *fakeTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	if tx.queryRow != nil {
		return tx.queryRow(sql, args...)
	}
	return fakeRow{}
}

type fakeRow struct {
	scan func(dest ...any) error
}

func (r fakeRow) Scan(dest ...any) error {
	if r.scan != nil {
		return r.scan(dest...)
	}
	return pgx.ErrNoRows
}

func requireAPIError(t *testing.T, err error, status int, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected %s, got nil", code)
	}
	var apiErr *httpx.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected APIError, got %T: %v", err, err)
	}
	if apiErr.Status != status || apiErr.Code != code {
		t.Fatalf("error=%+v, want status=%d code=%s", apiErr, status, code)
	}
}

func TestEnsureStudentExamGuestParticipantAndDirectAssignment(t *testing.T) {
	for _, tc := range []struct {
		name        string
		participant bool
		direct      bool
		restricted  bool
		wantCode    string
	}{
		{name: "participant exam lain tidak berlaku", participant: false, restricted: false, wantCode: "NOT_ASSIGNED"},
		{name: "restricted tanpa direct meski participant", participant: true, restricted: true, wantCode: "ACCOUNT_LOGIN_REQUIRED"},
		{name: "direct assigned legacy", participant: true, direct: true, restricted: true},
		{name: "unrestricted dengan participant", participant: true, restricted: false},
		{name: "direct tanpa participant tetap ditolak", participant: false, direct: true, restricted: true, wantCode: "NOT_ASSIGNED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := &fakeTx{queryRow: func(sql string, args ...any) pgx.Row {
				upper := strings.ToUpper(sql)
				if !strings.Contains(upper, "EXAM_PARTICIPANTS") || !strings.Contains(upper, "EXAM_ASSIGNMENTS") ||
					len(args) != 2 || args[0] != testExamID || args[1] != testStudentID {
					t.Errorf("guest gate tidak di-scope exam+SID: %s %#v", sql, args)
				}
				return fakeRow{scan: func(dest ...any) error {
					*(dest[0].(*bool)) = tc.participant
					*(dest[1].(*bool)) = tc.direct
					*(dest[2].(*bool)) = tc.restricted
					return nil
				}}
			}}
			err := EnsureStudentExam(context.Background(), tx,
				Exam{ID: testExamID, LoginMode: "both"},
				Student{ID: testStudentID, IsGuest: true})
			if tc.wantCode == "" {
				if err != nil {
					t.Fatalf("akses sah ditolak: %v", err)
				}
				return
			}
			requireAPIError(t, err, http.StatusForbidden, tc.wantCode)
		})
	}
}

func TestEnsureStudentExamAccountAssignment(t *testing.T) {
	classID := testClassID
	for _, tc := range []struct {
		name     string
		assigned int
		matches  bool
		wantCode string
	}{
		{name: "unrestricted tanpa participant", assigned: 0},
		{name: "class atau direct assignment", assigned: 1, matches: true},
		{name: "restricted tanpa assignment yang cocok", assigned: 1, matches: false, wantCode: "NOT_ASSIGNED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			queries := 0
			tx := &fakeTx{queryRow: func(sql string, args ...any) pgx.Row {
				queries++
				if tc.assigned == 0 || queries == 1 {
					return fakeRow{scan: func(dest ...any) error {
						*(dest[0].(*int)) = tc.assigned
						return nil
					}}
				}
				if len(args) != 3 || args[0] != testExamID || args[1] != testStudentID || args[2] != &classID {
					t.Errorf("account assignment tidak memakai exam+SID+class: %#v", args)
				}
				return fakeRow{scan: func(dest ...any) error {
					*(dest[0].(*bool)) = tc.matches
					return nil
				}}
			}}
			err := EnsureStudentExam(context.Background(), tx,
				Exam{ID: testExamID, LoginMode: "account"},
				Student{ID: testStudentID, ClassID: &classID})
			if tc.wantCode == "" && err != nil {
				t.Fatalf("account normal ditolak: %v", err)
			}
			if tc.wantCode != "" {
				requireAPIError(t, err, http.StatusForbidden, tc.wantCode)
			}
		})
	}
}

func TestEnsureStudentExamRejectsModeMismatchBeforeQuery(t *testing.T) {
	for _, tc := range []struct {
		mode    string
		isGuest bool
	}{
		{mode: "account", isGuest: true},
		{mode: "guest", isGuest: false},
		{mode: "invalid", isGuest: false},
	} {
		tx := &fakeTx{queryRow: func(sql string, args ...any) pgx.Row {
			t.Errorf("mode mismatch mencapai query: %s", sql)
			return fakeRow{}
		}}
		err := EnsureStudentExam(context.Background(), tx,
			Exam{ID: testExamID, LoginMode: tc.mode},
			Student{ID: testStudentID, IsGuest: tc.isGuest})
		requireAPIError(t, err, http.StatusForbidden, "FORBIDDEN")
	}
}

func TestEnsureStudentExamRejectsEmptyIdentityBeforeQuery(t *testing.T) {
	for _, tc := range []struct {
		exam    Exam
		student Student
	}{
		{exam: Exam{LoginMode: "both"}, student: Student{ID: testStudentID}},
		{exam: Exam{ID: testExamID, LoginMode: "both"}, student: Student{}},
	} {
		tx := &fakeTx{queryRow: func(sql string, args ...any) pgx.Row {
			t.Errorf("identitas kosong mencapai query: %s", sql)
			return fakeRow{}
		}}
		err := EnsureStudentExam(context.Background(), tx, tc.exam, tc.student)
		requireAPIError(t, err, http.StatusForbidden, "FORBIDDEN")
	}
}

func TestStudentExamGrantSQLContract(t *testing.T) {
	normalized := strings.Join(strings.Fields(strings.ToUpper(StudentExamGrantSQL)), " ")
	for _, wanted := range []string{
		"$3::BOOLEAN AND EXISTS",
		"ME.ID=$1 AND ME.STATUS='ACTIVE' AND ME.IS_GUEST=$3",
		"EPG.EXAM_ID=E.ID AND EPG.STUDENT_ID=$1",
		"EAG.TARGET_TYPE='STUDENT' AND EAG.STUDENT_ID=$1",
		"EA.TARGET_TYPE='CLASS' AND EA.CLASS_ID=$2",
		"OR NOT EXISTS(SELECT 1 FROM EXAM_ASSIGNMENTS EAA WHERE EAA.EXAM_ID=E.ID)",
	} {
		if !strings.Contains(normalized, wanted) {
			t.Errorf("shared grant kehilangan predicate %q", wanted)
		}
	}
}
