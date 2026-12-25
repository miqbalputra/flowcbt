package exams

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func finalGuestAssignmentRow(participant, directAssigned, restricted bool) followupFakeRow {
	return followupFakeRow{scan: func(dest ...any) error {
		*(dest[0].(*bool)) = participant
		*(dest[1].(*bool)) = directAssigned
		*(dest[2].(*bool)) = restricted
		return nil
	}}
}

func TestFinalGuestBothAssignmentContractDetailStart(t *testing.T) {
	for _, tc := range []struct {
		name        string
		participant bool
		direct      bool
		restricted  bool
		wantCode    string
	}{
		{name: "participant saja tetap ditolak saat assignment ada", participant: true, direct: false, restricted: true, wantCode: "ACCOUNT_LOGIN_REQUIRED"},
		{name: "session tamu untuk exam lain", participant: false, direct: false, restricted: true, wantCode: "NOT_ASSIGNED"},
		{name: "legacy direct assigned tetap diizinkan", participant: true, direct: true, restricted: true},
		{name: "exam tanpa assignment tetap terbuka untuk enrollment", participant: true, direct: false, restricted: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := &followupFakeTx{queryRow: func(sql string, args ...any) pgx.Row {
				upper := strings.ToUpper(sql)
				if !strings.Contains(upper, "EXAM_PARTICIPANTS") || !strings.Contains(upper, "EXAM_ASSIGNMENTS") ||
					len(args) != 2 || args[0] != followupExamID || args[1] != followupStudentID {
					t.Errorf("assignment gate tidak di-scope exam+SID: %s %#v", sql, args)
				}
				return finalGuestAssignmentRow(tc.participant, tc.direct, tc.restricted)
			}}
			e := &examRecord{ID: followupExamID, LoginMode: "both"}
			err := ensureStudentExamLoginAndAssignment(context.Background(), tx, e, followupStudentID, nil, true)
			if tc.wantCode == "" {
				if err != nil {
					t.Fatalf("kontrak sah ditolak: %v", err)
				}
				return
			}
			apiErr := followupAPIError(t, err)
			if apiErr.Status != http.StatusForbidden || apiErr.Code != tc.wantCode {
				t.Fatalf("error=%+v, want 403 %s", apiErr, tc.wantCode)
			}
		})
	}
}

func TestFinalGuestLoginModeMismatchFailsBeforeAssignmentQuery(t *testing.T) {
	for _, tc := range []struct {
		mode    string
		isGuest bool
	}{
		{mode: "account", isGuest: true},
		{mode: "guest", isGuest: false},
	} {
		tx := &followupFakeTx{queryRow: func(sql string, args ...any) pgx.Row {
			t.Errorf("mode mismatch mencapai query assignment: %s", sql)
			return followupFakeRow{}
		}}
		e := &examRecord{ID: followupExamID, LoginMode: tc.mode}
		if err := ensureStudentExamLoginAndAssignment(context.Background(), tx, e, followupStudentID, nil, tc.isGuest); followupAPIError(t, err).Code != "FORBIDDEN" {
			t.Fatalf("mode %s/isGuest=%v harus FORBIDDEN: %v", tc.mode, tc.isGuest, err)
		}
	}
}

func TestFinalSnapshotMediaUsesSameGuestContract(t *testing.T) {
	for _, tc := range []struct {
		name        string
		participant bool
		direct      bool
		restricted  bool
		wantCode    string
	}{
		{name: "media participant restricted", participant: true, direct: false, restricted: true, wantCode: "ACCOUNT_LOGIN_REQUIRED"},
		{name: "media direct assigned", participant: true, direct: true, restricted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := &followupFakeTx{}
			queries := 0
			tx.queryRow = func(sql string, args ...any) pgx.Row {
				queries++
				switch queries {
				case 1:
					if !strings.Contains(strings.ToUpper(sql), "FROM STUDENTS") || len(args) != 1 || args[0] != followupStudentID {
						t.Errorf("student media gate tidak di-scope SID: %s %#v", sql, args)
					}
					return followupFakeRow{scan: func(dest ...any) error {
						*(dest[0].(*bool)) = true
						*(dest[1].(**string)) = nil
						return nil
					}}
				case 2:
					return finalGuestAssignmentRow(tc.participant, tc.direct, tc.restricted)
				default:
					t.Errorf("query media tambahan: %s", sql)
					return followupFakeRow{}
				}
			}
			e := &examRecord{ID: followupExamID, LoginMode: "both"}
			a := &attemptRecord{ID: followupAttemptID, ExamID: followupExamID, StudentID: followupStudentID}
			err := ensureSnapshotStudentAccess(context.Background(), tx, e, a)
			if tc.wantCode == "" && err != nil {
				t.Fatalf("media sah ditolak: %v", err)
			}
			if tc.wantCode != "" && followupAPIError(t, err).Code != tc.wantCode {
				t.Fatalf("media error=%v, want %s", err, tc.wantCode)
			}
			if len(tx.execs) != 0 {
				t.Fatalf("gate media tidak boleh menulis object/database: %#v", tx.execs)
			}
		})
	}
}

func TestFinalGuestContractWiringListDetailStartMedia(t *testing.T) {
	normalizedList := strings.Join(strings.Fields(strings.ToUpper(myExamsSQL)), " ")
	for _, wanted := range []string{
		"$3::BOOLEAN AND EXISTS",
		"EPG.STUDENT_ID=$1",
		"EAG.TARGET_TYPE='STUDENT' AND EAG.STUDENT_ID=$1",
		"OR NOT EXISTS(SELECT 1 FROM EXAM_ASSIGNMENTS EAA WHERE EAA.EXAM_ID=E.ID)",
	} {
		if !strings.Contains(normalizedList, wanted) {
			t.Errorf("list tidak menegakkan participant+assignment: %q", wanted)
		}
	}
	for _, tc := range []struct {
		file     string
		fragment string
		minCount int
	}{
		{file: "handlers_student.go", fragment: "ensureStudentExamLoginAndAssignment(ctx, tx, e, sid, classID, isGuest)", minCount: 1},
		{file: "handlers_student_view.go", fragment: "ensureStudentExamLoginAndAssignment(ctx, tx, e, sid, classID, isGuest)", minCount: 1},
		{file: "handlers_grading.go", fragment: "ensureSnapshotStudentAccess(ctx, tx, e, a)", minCount: 1},
	} {
		raw, err := os.ReadFile(tc.file)
		if err != nil {
			t.Fatal(err)
		}
		if count := strings.Count(string(raw), tc.fragment); count < tc.minCount {
			t.Errorf("%s kehilangan gate %q (count=%d)", tc.file, tc.fragment, count)
		}
	}
}
