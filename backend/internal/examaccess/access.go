// Package examaccess centralizes student authorization for exams.
//
// Handlers use EnsureStudentExam for a single exam. Set-based queries use
// StudentExamGrantSQL so list and media authorization cannot drift from the
// participant/assignment policy enforced by detail, start, and snapshot replay.
package examaccess

import (
	"context"
	"net/http"

	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
)

// Exam is the authorization-relevant subset of an exam. The caller must load
// it inside the same tenant-scoped transaction used for the check.
type Exam struct {
	ID        string
	LoginMode string
}

// Student is the authorization-relevant subset of an active student. ID must
// come from the authenticated student SID, never from a request payload/cookie.
type Student struct {
	ID      string
	ClassID *string
	IsGuest bool
}

// StudentExamGrantSQL is the shared set-based form of EnsureStudentExam.
//
// Contract for callers:
//   - the exam table alias must be e;
//   - $1 is the authenticated student ID, $2 its nullable class ID, and $3 its
//     is_guest boolean;
//   - the caller remains responsible for tenant/RLS, publication, and schedule
//     predicates. The grant rechecks that the student is active and that its
//     guest/class attributes still match $2/$3 in the same SQL statement.
//     A media own-attempt branch must still include this grant so it cannot
//     bypass participant or assignment checks.
//
// Guests always need exam_participants for this exam. If any assignment exists,
// a guest additionally needs a direct student assignment; class assignment alone
// requires an account. Accounts do not need participant rows and may use either
// class or direct assignment. Unrestricted exams remain open to both modes.
const StudentExamGrantSQL = `(
	(e.login_mode='both'
		OR (e.login_mode='guest' AND $3::boolean)
		OR (e.login_mode='account' AND NOT $3::boolean))
	AND EXISTS (
		SELECT 1 FROM students me
		WHERE me.id=$1 AND me.status='active' AND me.is_guest=$3
			AND me.class_id IS NOT DISTINCT FROM $2::uuid
	)
	AND (
		($3::boolean AND EXISTS (
			SELECT 1 FROM exam_participants epg
			WHERE epg.exam_id=e.id AND epg.student_id=$1)
			AND (
				EXISTS(SELECT 1 FROM exam_assignments eag
					WHERE eag.exam_id=e.id AND eag.target_type='student' AND eag.student_id=$1)
				OR NOT EXISTS(SELECT 1 FROM exam_assignments eaa WHERE eaa.exam_id=e.id)
			))
		OR
		(NOT $3::boolean AND (
			EXISTS (
				SELECT 1 FROM exam_assignments ea
				WHERE ea.exam_id=e.id AND (
					(ea.target_type='class' AND ea.class_id=$2)
					OR (ea.target_type='student' AND ea.student_id=$1)))
			OR NOT EXISTS (SELECT 1 FROM exam_assignments ea2 WHERE ea2.exam_id=e.id)
		))
	)
)`

// EnsureStudentExam enforces login mode, guest enrollment, and assignment for
// one exam. Publication and schedule are deliberately left to the endpoint:
// list includes upcoming exams, while detail/start/media apply their own window
// rules. The student must already be authenticated and active in this tenant tx.
func EnsureStudentExam(ctx context.Context, tx pgx.Tx, exam Exam, student Student) error {
	if exam.ID == "" || student.ID == "" {
		return httpx.NewErr(http.StatusForbidden, "FORBIDDEN", "Identitas ujian/peserta tidak valid")
	}
	if exam.LoginMode == "guest" && !student.IsGuest {
		return httpx.NewErr(http.StatusForbidden, "FORBIDDEN", "Ujian ini khusus mode tamu")
	}
	if exam.LoginMode == "account" && student.IsGuest {
		return httpx.NewErr(http.StatusForbidden, "FORBIDDEN", "Ujian ini memerlukan akun siswa")
	}
	if exam.LoginMode != "both" && exam.LoginMode != "guest" && exam.LoginMode != "account" {
		return httpx.NewErr(http.StatusForbidden, "FORBIDDEN", "Mode login ujian tidak valid")
	}

	if student.IsGuest {
		// Participant proves that exam_code+token was valid for THIS exam. It
		// never bypasses assignments and never grants access to another exam.
		var participant, directAssigned, restricted bool
		if err := tx.QueryRow(ctx, `
			SELECT
				EXISTS(SELECT 1 FROM exam_participants ep
					WHERE ep.exam_id=$1 AND ep.student_id=$2),
				EXISTS(SELECT 1 FROM exam_assignments ea
					WHERE ea.exam_id=$1 AND ea.target_type='student' AND ea.student_id=$2),
				EXISTS(SELECT 1 FROM exam_assignments ea2 WHERE ea2.exam_id=$1)`,
			exam.ID, student.ID).Scan(&participant, &directAssigned, &restricted); err != nil {
			return err
		}
		if !participant {
			return httpx.NewErr(http.StatusForbidden, "NOT_ASSIGNED", "Sesi tamu belum mempunyai enrollment untuk ujian ini")
		}
		if restricted && !directAssigned {
			return httpx.NewErr(http.StatusForbidden, "ACCOUNT_LOGIN_REQUIRED", "Ujian dengan penugasan kelas/siswa memerlukan login akun sekolah; sesi tamu tidak dapat dilanjutkan")
		}
		return nil
	}

	var assigned int
	if err := tx.QueryRow(ctx, `SELECT COUNT(1) FROM exam_assignments WHERE exam_id=$1`, exam.ID).Scan(&assigned); err != nil {
		return err
	}
	if assigned == 0 {
		return nil
	}
	var ok bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM exam_assignments
			WHERE exam_id=$1 AND (
				(target_type='student' AND student_id=$2)
				OR (target_type='class' AND class_id=$3)))`, exam.ID, student.ID, student.ClassID).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return httpx.NewErr(http.StatusForbidden, "NOT_ASSIGNED", "Anda tidak terdaftar pada ujian ini")
	}
	return nil
}
