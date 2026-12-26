// handlers_student_view.go — view siswa untuk mulai & pemulihan attempt:
//
//	GET /student/exams/{examID}   — info ujian + tata tertib (tanpa soal)
//	(alias top-level /attempts/{id} didefinisikan di module.go)
package exams

import (
	"context"
	"net/http"
	"time"

	"flowcbt/backend/internal/ctxinfo"
	"flowcbt/backend/internal/examaccess"
	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
)

type examRulesView struct {
	AntiCheatEnabled  bool    `json:"anti_cheat_enabled"`
	ToleranceSeconds  int     `json:"tolerance_seconds"`
	PenaltyPoints     float64 `json:"penalty_points"`
	MaxPenalty        float64 `json:"max_penalty"`
	FlagThreshold     int     `json:"flag_threshold"`
	AutoSubmit        bool    `json:"auto_submit"`
	CameraEnabled     bool    `json:"camera_enabled"`
	CameraRequired    bool    `json:"camera_required"`
	SnapshotMinS      int     `json:"snapshot_min_s"`
	SnapshotMaxS      int     `json:"snapshot_max_s"`
	RequireAndroidApp bool    `json:"require_android_app"`
}

type studentExamView struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	SubjectName string `json:"subject_name"`
	// ExamCode hanya dikembalikan setelah endpoint menegakkan autentikasi,
	// enrollment/assignment, publikasi, jadwal, dan mode login. Field yang sama
	// memang sudah menjadi bagian kontrak daftar ujian resmi peserta.
	ExamCode           string        `json:"exam_code"`
	OpenAt             time.Time     `json:"open_at"`
	CloseAt            time.Time     `json:"close_at"`
	DurationMinutes    int           `json:"duration_minutes"`
	MaxAttempts        int           `json:"max_attempts"`
	AttemptsUsed       int           `json:"attempts_used"`
	LoginMode          string        `json:"login_mode"`
	Paused             bool          `json:"paused"`
	ScoreReleased      bool          `json:"score_released"`
	RequireAllAnswered bool          `json:"require_all_answered"`
	FreeNavigation     bool          `json:"free_navigation"`
	QuestionCount      int           `json:"question_count"`
	TotalPoints        float64       `json:"total_points"`
	Rules              examRulesView `json:"rules"`
}

// studentExamWindowError menegakkan publikasi dan jadwal sebelum metadata
// ujian dikembalikan. Pesan tidak memuat exam_code/token.
func studentExamWindowError(e *examRecord, now time.Time) error {
	if e.Status != "published" {
		return httpx.NewErr(http.StatusForbidden, "NOT_OPEN", "Ujian tidak sedang terbuka")
	}
	if now.Before(e.OpenAt) {
		return httpx.NewErr(http.StatusForbidden, "NOT_OPEN", "Ujian belum dibuka")
	}
	if now.After(e.CloseAt) {
		return httpx.NewErr(http.StatusForbidden, "EXAM_CLOSED", "Waktu ujian sudah ditutup")
	}
	return nil
}

// ensureStudentExamAssignment mempertahankan helper lama untuk pemanggil yang
// sudah memeriksa login_mode. Gate otoritatif berada di internal/examaccess.
func ensureStudentExamAssignment(ctx context.Context, tx pgx.Tx, examID, studentID string, classID *string, isGuest bool) error {
	return examaccess.EnsureStudentExam(ctx, tx,
		examaccess.Exam{ID: examID, LoginMode: "both"},
		examaccess.Student{ID: studentID, ClassID: classID, IsGuest: isGuest})
}

// ensureStudentExamLoginAndAssignment adalah adapter detail/start/snapshot ke
// gate bersama yang juga dipakai list dan media bank soal.
func ensureStudentExamLoginAndAssignment(ctx context.Context, tx pgx.Tx, e *examRecord,
	studentID string, classID *string, isGuest bool) error {
	return examaccess.EnsureStudentExam(ctx, tx,
		examaccess.Exam{ID: e.ID, LoginMode: e.LoginMode},
		examaccess.Student{ID: studentID, ClassID: classID, IsGuest: isGuest})
}

// studentExam GET /student/exams/{examID}
func (m *Module) studentExam(w http.ResponseWriter, r *http.Request) {
	tenantID, okT := m.tenant(w, r)
	if !okT {
		return
	}
	examID, err := urlUUID(r, "examID")
	if err != nil {
		httpx.Error(w, err)
		return
	}
	sid := ctxinfo.StudentID(r.Context())
	if sid == "" {
		httpx.Error(w, httpx.ErrUnauthorized)
		return
	}
	ctx := r.Context()
	var out studentExamView
	err = m.a.DB.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		// Reset juga pada retry transaksi agar metadata dari callback yang
		// gagal tidak pernah terbawa ke respons berikutnya.
		out = studentExamView{}
		now := nowTS()
		e, err := loadExam(ctx, tx, examID)
		if err != nil {
			return err
		}
		if err := studentExamWindowError(e, now); err != nil {
			return err
		}

		var isGuest bool
		var classID *string
		if err := tx.QueryRow(ctx, `
			SELECT is_guest, class_id::text FROM students
			WHERE id=$1 AND status='active'`, sid).Scan(&isGuest, &classID); err != nil {
			if err == pgx.ErrNoRows {
				return httpx.NewErr(http.StatusForbidden, "FORBIDDEN", "Peserta tidak aktif")
			}
			return err
		}
		if err := ensureStudentExamLoginAndAssignment(ctx, tx, e, sid, classID, isGuest); err != nil {
			return err
		}

		ac := e.antiCheat()
		out = studentExamView{
			ID: e.ID, Name: e.Name, SubjectName: e.SubjectName, ExamCode: e.ExamCode,
			OpenAt: e.OpenAt, CloseAt: e.CloseAt,
			DurationMinutes: e.DurationMinutes, MaxAttempts: e.MaxAttempts,
			LoginMode: e.LoginMode, Paused: e.Paused, ScoreReleased: e.ScoreReleased,
			RequireAllAnswered: e.RequireAllAnswered, FreeNavigation: e.FreeNavigation,
			Rules: examRulesView{
				AntiCheatEnabled: ac.Enabled, ToleranceSeconds: ac.ToleranceSeconds,
				PenaltyPoints: ac.PenaltyPoints, MaxPenalty: ac.MaxPenalty,
				FlagThreshold: ac.FlagThreshold, AutoSubmit: ac.AutoSubmit,
				CameraEnabled: ac.CameraEnabled, CameraRequired: ac.CameraMode == "wajib",
				SnapshotMinS: ac.SnapshotMinS, SnapshotMaxS: ac.SnapshotMaxS,
				RequireAndroidApp: ac.RequireAndroidApp,
			},
		}
		if e.QuestionSetVersionID != "" {
			if err := tx.QueryRow(ctx, `
				SELECT COUNT(1), COALESCE(SUM(points),0) FROM questions WHERE set_version_id=$1`,
				e.QuestionSetVersionID).Scan(&out.QuestionCount, &out.TotalPoints); err != nil {
				return err
			}
		}
		if err := tx.QueryRow(ctx, `
			SELECT COUNT(1) FROM attempts WHERE exam_id=$1 AND student_id=$2`,
			examID, sid).Scan(&out.AttemptsUsed); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		httpx.Error(w, err)
		return
	}
	httpx.OK(w, map[string]any{"data": out})
}
