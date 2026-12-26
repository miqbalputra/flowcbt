// handlers_student.go — klien CBT siswa (PRD M6): daftar ujian siswa,
// start/resume attempt (paket soal dikunci & acak stabil), ambil paket
// tanpa kunci jawaban, hasil per soal, dan riwayat pengerjaan.
package exams

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"flowcbt/backend/internal/ctxinfo"
	"flowcbt/backend/internal/examaccess"
	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
)

// ---------------------------------------------------------------------------
// GET /student/me/exams — kategori {upcoming, open, done} per ujian (FR-6.1)
// ---------------------------------------------------------------------------

// studentExamItem satu ujian untuk daftar siswa.
type studentExamItem struct {
	ID              string    `json:"id"`
	Name            string    `json:"name"`
	SubjectName     string    `json:"subject_name"`
	ExamCode        string    `json:"exam_code"`
	OpenAt          time.Time `json:"open_at"`
	CloseAt         time.Time `json:"close_at"`
	DurationMinutes int       `json:"duration_minutes"`
	MaxAttempts     int       `json:"max_attempts"`
	AttemptsUsed    int       `json:"attempts_used"`
	BestScore       *float64  `json:"best_score"` // null bila nilai belum dirilis
	ActiveAttemptID *string   `json:"active_attempt_id"`
	Status          string    `json:"status_peserta"` // upcoming|open|done
	Paused          bool      `json:"paused"`
	ScoreReleased   bool      `json:"score_released"`
}

const myExamsSQL = `
SELECT e.id::text, e.name, e.subject_name, e.exam_code, e.open_at, e.close_at,
	e.duration_minutes, COALESCE(ep.attempts_override, e.max_attempts) AS max_eff,
	e.score_released, e.paused, e.login_mode,
	(SELECT COUNT(1) FROM attempts a WHERE a.exam_id=e.id AND a.student_id=$1) AS attempts_used,
	(SELECT MAX(a.final_score::float8) FROM attempts a
		WHERE a.exam_id=e.id AND a.student_id=$1 AND a.status IN ('graded','submitted')) AS best_score,
	(SELECT a.id::text FROM attempts a
		WHERE a.exam_id=e.id AND a.student_id=$1 AND a.status IN ('in_progress','pending_sync')
		ORDER BY a.started_at DESC LIMIT 1) AS active_attempt_id
FROM exams e
LEFT JOIN exam_participants ep ON ep.exam_id=e.id AND ep.student_id=$1
WHERE e.status='published' AND ` + examaccess.StudentExamGrantSQL + `
ORDER BY e.open_at ASC, e.id ASC`

func (m *Module) myExams(w http.ResponseWriter, r *http.Request) {
	tenantID, okT := m.tenant(w, r)
	if !okT {
		return
	}
	sid := ctxinfo.StudentID(r.Context())
	if sid == "" {
		httpx.Error(w, httpx.ErrUnauthorized)
		return
	}
	// Guest-only exam hanya tampil untuk pesertanya (student record is_guest).
	var isGuest bool
	var classID *string
	ctx := r.Context()
	err := m.a.DB.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx,
			`SELECT is_guest, class_id::text FROM students WHERE id=$1 AND status='active'`, sid).
			Scan(&isGuest, &classID)
	})
	if err != nil {
		if err == pgx.ErrNoRows {
			httpx.Error(w, httpx.ErrForbidden)
			return
		}
		httpx.Error(w, err)
		return
	}
	var cid any
	if classID != nil {
		cid = *classID
	}

	items := []studentExamItem{}
	now := nowTS()
	err = m.a.DB.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, myExamsSQL, sid, cid, isGuest)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var it studentExamItem
			var best *float64
			var loginMode string
			if err := rows.Scan(&it.ID, &it.Name, &it.SubjectName, &it.ExamCode,
				&it.OpenAt, &it.CloseAt, &it.DurationMinutes, &it.MaxAttempts,
				&it.ScoreReleased, &it.Paused, &loginMode, &it.AttemptsUsed, &best,
				&it.ActiveAttemptID); err != nil {
				return err
			}
			// Ujian khusus guest tidak muncul untuk peserta akun, dan sebaliknya.
			if loginMode == "guest" && !isGuest {
				continue
			}
			if loginMode == "account" && isGuest {
				continue
			}
			// Best score sensitif rilis nilai (FR-5.4).
			if it.ScoreReleased && best != nil {
				it.BestScore = best
			}
			it.Status = examPhase(now, it.OpenAt, it.CloseAt, it.AttemptsUsed, it.MaxAttempts, it.ActiveAttemptID != nil)
			items = append(items, it)
		}
		return rows.Err()
	})
	if err != nil {
		httpx.Error(w, err)
		return
	}
	// Kelompokkan sesuai kontrak FE: {upcoming, open, done} (PRD FR-6.1).
	grouped := map[string][]studentExamItem{"upcoming": {}, "open": {}, "done": {}}
	for _, it := range items {
		bucket := it.Status
		if bucket != "upcoming" && bucket != "open" && bucket != "done" {
			bucket = "done"
		}
		grouped[bucket] = append(grouped[bucket], it)
	}
	httpx.OK(w, map[string]any{"data": grouped})
}

// examPhase kategori status peserta terhadap satu ujian.
func examPhase(now, openAt, closeAt time.Time, attemptsUsed, maxAttempts int, hasActive bool) string {
	switch {
	case now.Before(openAt):
		return "upcoming"
	case now.After(closeAt):
		return "done"
	case hasActive:
		// Attempt yang belum disubmit tetap bisa dilanjutkan walau kuota
		// percobaan sudah terpakai (FR-6.1 tombol Mulai/Lanjutkan).
		return "open"
	case attemptsUsed > 0 && attemptsUsed >= maxAttempts:
		return "done"
	default:
		return "open"
	}
}

// lockStudentExamStart menserialkan start/resume untuk satu tenant+exam+SID.
// Hash collision hanya menyebabkan serialisasi tambahan yang tidak membahayakan;
// lock dilepaskan otomatis saat transaksi commit/rollback.
func lockStudentExamStart(ctx context.Context, tx pgx.Tx, tenantID, examID, studentID string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1), hashtext($2))`,
		tenantID, advisoryLockNamespace("student-start", examID, studentID))
	return err
}

func resumeAttemptStatusError(status string) error {
	switch status {
	case "in_progress":
		return nil
	case "pending_sync":
		return httpx.NewErr(http.StatusConflict, "ATTEMPT_PENDING_SYNC", "Attempt menunggu sinkronisasi offline; selesaikan sync sebelum memulai attempt lain")
	default:
		return httpx.NewErr(http.StatusConflict, "ATTEMPT_ACTIVE_CONFLICT", "Attempt tidak dapat diresume pada status "+status)
	}
}

// ---------------------------------------------------------------------------
// POST /student/exams/{examID}/start {token, device_info?} — mulai/lanjut.
// ---------------------------------------------------------------------------

func (m *Module) studentStart(w http.ResponseWriter, r *http.Request) {
	tenantID, okT := m.tenant(w, r)
	if !okT {
		return
	}
	examID, err := urlUUID(r, "examID")
	if err != nil {
		httpx.Error(w, err)
		return
	}
	var req startReq
	if !m.decode(w, r, &req) {
		return
	}
	sid := ctxinfo.StudentID(r.Context())
	if sid == "" {
		httpx.Error(w, httpx.ErrUnauthorized)
		return
	}
	ctx := r.Context()
	var out startResp
	err = m.a.DB.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		out = startResp{}
		// Kunci sebelum membaca active attempt, count, override, atau insert.
		// now diambil setelah menunggu lock agar deadline tidak basi.
		if err := lockStudentExamStart(ctx, tx, tenantID, examID, sid); err != nil {
			return err
		}
		now := nowTS()
		// (a) Ujian harus published, token cocok, jendela terbuka.
		e, err := loadExam(ctx, tx, examID)
		if err != nil {
			return err
		}
		if e.Status != "published" {
			return httpx.NewErr(http.StatusForbidden, "NOT_OPEN", "Ujian tidak sedang terbuka")
		}
		if !e.TokenActive || normalizeToken(e.Token) != normalizeToken(req.Token) {
			return httpx.NewErr(http.StatusForbidden, "TOKEN_INVALID", "Token ujian salah atau sudah dimatikan")
		}
		if e.Paused {
			return httpx.NewErr(http.StatusConflict, "EXAM_PAUSED",
				"Ujian dijeda pengawas; tunggu instruksi")
		}
		if now.Before(e.OpenAt) {
			return httpx.NewErr(http.StatusForbidden, "NOT_OPEN", "Ujian belum dibuka")
		}
		if now.After(e.CloseAt) {
			return httpx.NewErr(http.StatusForbidden, "EXAM_CLOSED", "Waktu ujian sudah ditutup")
		}
		if err := ensureAndroidDeviceGate(ctx, tx, e.antiCheat(), sid, r); err != nil {
			return err
		}

		// (b) Data siswa & aturan login_mode.
		var stuName string
		var isGuest bool
		var classID *string
		if err := tx.QueryRow(ctx,
			`SELECT name, is_guest, class_id::text FROM students WHERE id=$1 AND status='active'`, sid).
			Scan(&stuName, &isGuest, &classID); err != nil {
			if err == pgx.ErrNoRows {
				return httpx.NewErr(http.StatusForbidden, "FORBIDDEN", "Peserta tidak aktif")
			}
			return err
		}
		// (c) Gate login_mode+assignment yang sama dengan detail dan media.
		// Participant tamu tidak mem-bypass assignment pada login_mode=both.
		if err := ensureStudentExamLoginAndAssignment(ctx, tx, e, sid, classID, isGuest); err != nil {
			return err
		}

		// (d) Peserta: override attempt & tambahan waktu (FR-5.7).
		maxEff, extraSeconds := e.MaxAttempts, 0
		var override *int
		err = tx.QueryRow(ctx, `
			SELECT attempts_override, extra_time_seconds
			FROM exam_participants WHERE exam_id=$1 AND student_id=$2`,
			examID, sid).Scan(&override, &extraSeconds)
		if err != nil && err != pgx.ErrNoRows {
			return err
		}
		if override != nil {
			maxEff = *override
		}

		// (e) Resume attempt nonfinal. pending_sync tidak boleh dibuka sebagai
		// attempt baru sebelum antrean offline selesai disinkronkan.
		existing, err := scanAttemptRecord(tx.QueryRow(ctx, `
			SELECT `+attemptSelect+` FROM attempts
			WHERE exam_id=$1 AND student_id=$2 AND status IN ('in_progress','pending_sync')
			ORDER BY attempt_no DESC LIMIT 1`, examID, sid))
		if err != nil && err != pgx.ErrNoRows {
			return err
		}
		if existing != nil {
			if err := resumeAttemptStatusError(existing.Status); err != nil {
				return err
			}
			// Sertakan paket soal saat resume juga — tanpa ini FE menyimpan
			// questions=[] di IndexedDB dan UI pengerjaan tampil tanpa badan soal.
			pkgResume, err := buildStartPackage(ctx, tx, existing.ID, e)
			if err != nil {
				return err
			}
			out = startResp{AttemptID: existing.ID, Resume: true,
				StartedAt: existing.StartedAt, DeadlineAt: existing.DeadlineAt, ServerTime: now, Package: pkgResume}
			// Pastikan cookie perangkat tetap ada & device_token terisi.
			if err := ensureDeviceCookie(tx, tenantID, existing, r, w, req.DeviceInfo); err != nil {
				return err
			}
			return nil
		}

		// (f) Batas attempt.
		var attemptsUsed int
		if err := tx.QueryRow(ctx,
			`SELECT COUNT(1) FROM attempts WHERE exam_id=$1 AND student_id=$2`, examID, sid).
			Scan(&attemptsUsed); err != nil {
			return err
		}
		if attemptsUsed >= maxEff {
			return httpx.NewErr(http.StatusConflict, "ATTEMPT_LIMIT",
				"Jumlah pengerjaan sudah habis untuk ujian ini")
		}

		// (g) Snapshot kelas & nama saat mulai.
		var className *string
		if classID != nil {
			_ = tx.QueryRow(ctx, `SELECT name FROM classes WHERE id=$1`, *classID).Scan(&className)
		}
		classSnap := map[string]any{"id": classID, "name": className}

		// (h) Buat attempt + kunci paket soal. ID dibuat di aplikasi agar
		// device token dapat diikat ke attempt+SID sebelum INSERT atomik.
		attemptID, err := newUUID()
		if err != nil {
			return err
		}
		deviceToken, err := newBoundDeviceToken(attemptID, sid)
		if err != nil {
			return err
		}
		deadline := now.Add(time.Duration(e.DurationMinutes)*time.Minute +
			time.Duration(extraSeconds)*time.Second)
		var startedAt time.Time
		if err := tx.QueryRow(ctx, `
			INSERT INTO attempts(id, tenant_id, exam_id, student_id, attempt_no, class_snapshot,
				name_snapshot, status, device_token, device_info, started_at, deadline_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,'in_progress',$8,$9,$10,$11)
			RETURNING started_at`,
			attemptID, tenantID, examID, sid, attemptsUsed+1, jsonRaw(classSnap), stuName,
			deviceToken, jsonRaw(req.DeviceInfo), now, deadline).
			Scan(&startedAt); err != nil {
			return examDBError(err)
		}

		// Kunci urutan soal & opsi untuk attempt ini (AC-6 stabil).
		if err := lockAttemptPackage(ctx, tx, e, attemptID); err != nil {
			return err
		}

		// Pra-muat paket untuk klien (FR-7.2): soal tanpa kunci + rules.
		pkg, err := buildStartPackage(ctx, tx, attemptID, e)
		if err != nil {
			return err
		}
		out = startResp{AttemptID: attemptID, Resume: false,
			StartedAt: &startedAt, DeadlineAt: &deadline, ServerTime: now, Package: pkg}
		setDeviceCookie(w, deviceToken, &deadline, now)
		return nil
	})
	if err != nil {
		httpx.Error(w, err)
		return
	}
	// Respons FLAT (tanpa pembungkus "data") — sesuai kontrak FE siswa
	// (startExam mengharapkan attempt_id di level atas). Pembungkus "data"
	// membuat FE membaca attempt_id=undefined → navigasi ke /s/attempt/undefined.
	httpx.Created(w, out)
}

// buildStartPackage rangkai paket soal attempt (tanpa kunci) untuk pra-muat.
func buildStartPackage(ctx context.Context, tx pgx.Tx, attemptID string, e *examRecord) (*startPackage, error) {
	var a attemptRecord
	if err := tx.QueryRow(ctx, `SELECT id FROM attempts WHERE id=$1`, attemptID).
		Scan(&a.ID); err != nil {
		if err == pgx.ErrNoRows {
			return nil, httpx.NewErr(http.StatusNotFound, "NOT_FOUND", "Attempt tidak ditemukan")
		}
		return nil, err
	}
	qs, err := loadVersionQuestions(ctx, tx, e.QuestionSetVersionID)
	if err != nil {
		return nil, err
	}
	pq, err := assembleQuestions(ctx, tx, &a, e, qs)
	if err != nil {
		return nil, err
	}
	ac := e.antiCheat()
	return &startPackage{
		Name: e.Name, SubjectName: e.SubjectName, Questions: pq,
		ExplainVisible: false,
		Rules: examRulesView{
			AntiCheatEnabled: ac.Enabled, ToleranceSeconds: ac.ToleranceSeconds,
			PenaltyPoints: ac.PenaltyPoints, MaxPenalty: ac.MaxPenalty,
			FlagThreshold: ac.FlagThreshold, AutoSubmit: ac.AutoSubmit,
			CameraEnabled: ac.CameraEnabled, CameraRequired: ac.CameraMode == "wajib",
			SnapshotMinS: ac.SnapshotMinS, SnapshotMaxS: ac.SnapshotMaxS,
		},
		RequireAll: e.RequireAllAnswered, FreeNavigation: e.FreeNavigation,
	}, nil
}

// jsonRaw marhsal util: any → []byte aman nil.
func jsonRaw(v any) []byte {
	if v == nil {
		return []byte(`{}`)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return []byte(`{}`)
	}
	return b
}

// ---------------------------------------------------------------------------
// Cookie & device token (FR-4.5: identitas perangkat pengerjaan)
// ---------------------------------------------------------------------------

const (
	deviceCookieName = "fdev"
	deviceCookieTTL  = 24 * time.Hour
)

// newBoundDeviceToken membuat rahasia perangkat yang terikat pada attempt dan
// SID. Cookie masuk tidak pernah dipakai sebagai sumber token baru.
func newBoundDeviceToken(attemptID, studentID string) (string, error) {
	if !uuidRe.MatchString(attemptID) || !uuidRe.MatchString(studentID) {
		return "", httpx.NewErr(http.StatusBadRequest, "BAD_REQUEST", "Binding perangkat tidak valid")
	}
	nonce, err := newUUID()
	if err != nil {
		return "", err
	}
	return attemptID + "." + studentID + "." + nonce, nil
}

func parseDeviceTokenBinding(token string) (attemptID, studentID, nonce string, ok bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || !uuidRe.MatchString(parts[0]) || !uuidRe.MatchString(parts[1]) || !uuidRe.MatchString(parts[2]) {
		return "", "", "", false
	}
	return parts[0], parts[1], parts[2], true
}

func validDeviceTokenForAttempt(token, attemptID, studentID string) bool {
	boundAttempt, boundStudent, _, ok := parseDeviceTokenBinding(token)
	return ok && boundAttempt == attemptID && boundStudent == studentID
}

// setDeviceCookie menetapkan faktor tambahan, bukan identitas pengganti JWT.
// Secure selalu aktif; pada development HTTP cookie cukup tidak tersimpan dan
// otorisasi tetap berjalan melalui SID pada JWT.
func setDeviceCookie(w http.ResponseWriter, token string, deadline *time.Time, now time.Time) {
	expires := now.Add(deviceCookieTTL)
	if deadline != nil && deadline.Before(expires) {
		expires = *deadline
	}
	if !expires.After(now) {
		expires = now.Add(time.Minute)
	}
	maxAge := int(expires.Sub(now) / time.Second)
	if maxAge < 1 {
		maxAge = 1
	}
	http.SetCookie(w, &http.Cookie{
		Name:     deviceCookieName,
		Value:    token,
		Path:     "/api/v1",
		Expires:  expires,
		MaxAge:   maxAge,
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

// ensureDeviceCookie merawat binding pada resume. Token legacy/tidak terikat
// dirotasi di DB; cookie asing dari request tidak pernah dipercaya.
func ensureDeviceCookie(tx pgx.Tx, tenantID string, a *attemptRecord, r *http.Request, w http.ResponseWriter, deviceInfo map[string]any) error {
	sid := ctxinfo.StudentID(r.Context())
	if sid == "" || a.StudentID != sid {
		return httpx.NewErr(http.StatusNotFound, "NOT_FOUND", "Attempt tidak ditemukan")
	}
	tok := a.DeviceToken
	if !validDeviceTokenForAttempt(tok, a.ID, sid) {
		var err error
		tok, err = newBoundDeviceToken(a.ID, sid)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(r.Context(), `
			UPDATE attempts SET device_token=$2
			WHERE id=$1 AND student_id=$3 AND tenant_id=$4`,
			a.ID, tok, sid, tenantID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return httpx.NewErr(http.StatusNotFound, "NOT_FOUND", "Attempt tidak ditemukan")
		}
		a.DeviceToken = tok
	}
	setDeviceCookie(w, tok, a.DeadlineAt, nowTS())
	if len(deviceInfo) > 0 {
		if _, err := tx.Exec(r.Context(), `
			UPDATE attempts SET device_info=$2
			WHERE id=$1 AND student_id=$3 AND tenant_id=$4 AND device_info='{}'::jsonb`,
			a.ID, jsonRaw(deviceInfo), sid, tenantID); err != nil {
			return err
		}
	}
	return nil
}

// newUUID v4 acak.
func newUUID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return formatUUID(b), nil
}

func formatUUID(b []byte) string {
	const hex = "0123456789abcdef"
	out := make([]byte, 0, 36)
	for i, v := range b {
		if i == 4 || i == 6 || i == 8 || i == 10 {
			out = append(out, '-')
		}
		out = append(out, hex[v>>4], hex[v&0x0f])
	}
	return string(out)
}

// ---------------------------------------------------------------------------
// lockAttemptPackage — simpan urutan soal/opsi terekam di attempts.package_json
// (AC-6: urutan stabil sepanjang pengerjaan, seed attempt id).
// ---------------------------------------------------------------------------

func lockAttemptPackage(ctx context.Context, tx pgx.Tx, e *examRecord, attemptID string) error {
	qs, err := loadVersionQuestions(ctx, tx, e.QuestionSetVersionID)
	if err != nil {
		return err
	}
	pkg := attemptPackage{Order: make([]string, 0, len(qs)), OptionsOrder: map[string][]string{}}
	for _, q := range qs {
		pkg.Order = append(pkg.Order, q.ID)
		if e.ShuffleOptions && (q.Type == "mcq" || q.Type == "mcq_complex") {
			var opts []struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(q.Options, &opts); err == nil && len(opts) > 1 {
				ids := make([]string, 0, len(opts))
				for _, o := range opts {
					ids = append(ids, o.ID)
				}
				ids = stableShuffle(ids, attemptID+q.ID)
				pkg.OptionsOrder[q.ID] = ids
			}
		}
	}
	if e.ShuffleQuestions {
		pkg.Order = stableShuffle(pkg.Order, attemptID)
	}
	raw, _ := json.Marshal(pkg)
	_, err = tx.Exec(ctx, `UPDATE attempts SET package_json=$2 WHERE id=$1`, attemptID, raw)
	return err
}
