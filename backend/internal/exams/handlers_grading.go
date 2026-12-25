// handlers_grading.go — mesin penilaian attempt (WAJIB lewat internal/grading),
// pelaporan pelanggaran anti-cheat (AC-8), dan snapshot proktor.
package exams

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"flowcbt/backend/internal/grading"
	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
)

// ---------------------------------------------------------------------------
// gradeAttempt — nilai semua soal attempt & simpan skor (PRD FR-8.1/8.2).
// Pending manual (uraian) → attemptsstatus tetap 'submitted'; semua otomatis
// → 'graded'. Return: pendingManual.
// ---------------------------------------------------------------------------

func gradeAttempt(ctx context.Context, tx pgx.Tx, a *attemptRecord, e *examRecord, tenantID string, preserveManual bool) (bool, error) {
	qs, err := loadVersionQuestions(ctx, tx, e.QuestionSetVersionID)
	if err != nil {
		return false, err
	}

	// Jawaban tersimpan (qid → raw JSON).
	ansBy := map[string]json.RawMessage{}
	// Skor manual yang dipertahankan (re-grade tidak boleh menghapus
	// koreksi guru — FR-8.3/8.4).
	manualScore := map[string]float64{}
	if preserveManual {
		mrows, err := tx.Query(ctx, `
			SELECT question_id::text, score FROM attempt_answers
			WHERE attempt_id=$1 AND graded_by='manual'`, a.ID)
		if err != nil {
			return false, err
		}
		for mrows.Next() {
			var qid string
			var sc float64
			if err := mrows.Scan(&qid, &sc); err != nil {
				mrows.Close()
				return false, err
			}
			manualScore[qid] = sc
		}
		if err := mrows.Err(); err != nil {
			mrows.Close()
			return false, err
		}
		mrows.Close()
	}
	ansRows, err := tx.Query(ctx, `
		SELECT question_id::text, answer FROM attempt_answers WHERE attempt_id=$1`, a.ID)
	if err != nil {
		return false, err
	}
	for ansRows.Next() {
		var qid string
		var ans json.RawMessage
		if err := ansRows.Scan(&qid, &ans); err != nil {
			ansRows.Close()
			return false, err
		}
		ansBy[qid] = ans
	}
	if err := ansRows.Err(); err != nil {
		ansRows.Close()
		return false, err
	}
	ansRows.Close()

	var totalScore, maxScore float64
	pendingManual := false
	for _, q := range qs {
		maxScore += q.Points
		// Skor manual tersimpan → pertahankan (jangan tertimpa re-grade).
		if ms, ok := manualScore[q.ID]; ok {
			totalScore += ms
			continue
		}
		var raw any
		if b, ok := ansBy[q.ID]; ok && len(b) > 0 && string(b) != "null" {
			raw = b
		}
		// Penilaian WAJIB lewat paket grading (CONVENTIONS.md).
		res := grading.Grade(&grading.Question{
			ID:          q.ID,
			Type:        q.Type,
			Points:      q.Points,
			ScoringMode: q.ScoringMode,
			AnswerKey:   q.AnswerKey,
			Options:     q.Options,
		}, raw)

		if res.Status == grading.StatusPendingManual {
			// Uraian: menunggu penilaian guru → placeholder skor 0 dengan
			// graded_by='auto' (bukan 'manual', agar bisa dibedakan dari
			// koreksi guru — FR-8.1/8.2).
			pendingManual = true
			if err := upsertGradedAnswer(ctx, tx, a.ID, tenantID, q.ID,
				ansBy, 0, nil, "auto", q.Points); err != nil {
				return false, err
			}
			continue
		}
		totalScore += res.Score
		correct := res.Correct
		if err := upsertGradedAnswer(ctx, tx, a.ID, tenantID, q.ID,
			ansBy, res.Score, &correct, "auto", q.Points); err != nil {
			return false, err
		}
	}

	final := gradingFinal(totalScore, maxScore, a.PenaltyPoints)
	newStatus := "graded"
	if pendingManual {
		newStatus = "submitted"
	}
	if _, err := tx.Exec(ctx, `
		UPDATE attempts SET score=$2, max_score=$3, final_score=$4, status=$5
		WHERE id=$1`, a.ID, totalScore, maxScore, final, newStatus); err != nil {
		return false, err
	}
	a.Score = totalScore
	a.MaxScore = maxScore
	a.FinalScore = final
	a.Status = newStatus
	return pendingManual, nil
}

// upsertGradedAnswer simpan hasil penilaian per soal. Soal tak dijawab tetap
// miliki baris dengan skor 0 (agar analisis butir lengkap).
func upsertGradedAnswer(ctx context.Context, tx pgx.Tx, attemptID, tenantID, questionID string,
	ansBy map[string]json.RawMessage, score float64, correct *bool, gradedBy string, maxPoints float64) error {
	answer := ansBy[questionID]
	if len(answer) == 0 {
		answer = json.RawMessage(`{}`)
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO attempt_answers(tenant_id, attempt_id, question_id, answer, is_correct, score, graded_by, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,now())
		ON CONFLICT (attempt_id, question_id) DO UPDATE
			SET is_correct=EXCLUDED.is_correct, score=EXCLUDED.score,
				graded_by=EXCLUDED.graded_by, updated_at=now()`,
		tenantID, attemptID, questionID, answer, correct, score, gradedBy)
	return err
}

// tenantIDOf dihapus — tenant dioper eksplisit ke gradeAttempt & upsertGradedAnswer.

// ---------------------------------------------------------------------------
// POST /student/attempts/{attemptID}/violations {client_event_id, type, ...}
// AC-8 & FR-5.8
// ---------------------------------------------------------------------------

func (m *Module) reportViolation(w http.ResponseWriter, r *http.Request) {
	tenantID, okT := m.tenant(w, r)
	if !okT {
		return
	}
	attemptID, err := urlUUID(r, "attemptID")
	if err != nil {
		httpx.Error(w, err)
		return
	}
	if !m.a.RL.Allow("viol:%s:"+attemptID, 30) {
		httpx.Error(w, httpx.ErrRateLimited)
		return
	}
	var req violationReq
	if !m.decode(w, r, &req) {
		return
	}
	ctx := r.Context()

	var resp *violationResp
	err = m.a.DB.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		// Reset pada retry agar response transaksi rollback tidak bocor.
		resp = nil
		a, err := loadAttemptOwnedForUpdate(ctx, tx, r, attemptID)
		if err != nil {
			return err
		}
		e, err := loadExam(ctx, tx, a.ExamID)
		if err != nil {
			return err
		}
		var coreErr error
		resp, coreErr = violationCore(ctx, tx, tenantID, a, e, req)
		return coreErr
	})
	if err != nil {
		httpx.Error(w, err)
		return
	}
	if resp == nil {
		httpx.Error(w, httpx.NewErr(http.StatusInternalServerError, "INTERNAL", "Status pelanggaran tidak tersedia"))
		return
	}

	// Auto-submit bila threshold tercapai (AC-8) — tx terpisah kecil.
	if resp.ShouldAutoSubmit && resp.AttemptActive {
		err = m.a.DB.WithTenant(r.Context(), tenantID, func(tx pgx.Tx) error {
			a, err := loadAttemptForUpdate(r.Context(), tx, attemptID)
			if err != nil {
				return err
			}
			if a.Status != "in_progress" && a.Status != "pending_sync" {
				return nil
			}
			e, err := loadExam(r.Context(), tx, a.ExamID)
			if err != nil {
				return err
			}
			autoID := "auto-submit-" + a.ID
			if _, err := insertSubmitEvent(r.Context(), tx, tenantID, a.ID, autoID,
				"auto_submit", map[string]any{"trigger": "anti_cheat"}, nil); err != nil {
				return err
			}
			if _, err := finalizeAttempt(r.Context(), tx, tenantID, a, e, nowTS()); err != nil {
				return err
			}
			return nil
		})
		if err != nil {
			httpx.Error(w, err)
			return
		}
	}
	httpx.OK(w, map[string]any{"data": resp})
}

// cheatingStatusForTotal menghitung transisi satu arah. Disqualified adalah
// keputusan terminal staf dan tidak pernah ditimpa oleh hitungan otomatis.
func cheatingStatusForTotal(current string, total int, ac AntiCheat) string {
	if current == "disqualified" {
		return current
	}
	if current == "" {
		current = "none"
	}
	threshold := ac.FlagThreshold
	if threshold <= 0 {
		threshold = 1
	}
	switch {
	case total >= threshold:
		return "flagged"
	case total >= 1 && current == "none":
		return "warned"
	default:
		return current
	}
}

// violationState menghitung total dan mempersist transisi status dalam tx yang
// sama untuk jalur online maupun offline. Attempt final/anti-cheat mati hanya
// dibaca; tidak ada efek samping pada jalur tersebut.
func violationState(ctx context.Context, tx pgx.Tx, a *attemptRecord, ac AntiCheat, resp *violationResp) error {
	if attemptAcceptsMutations(a.Status) && ac.Enabled {
		if err := requireAttemptDeadline(a); err != nil {
			return err
		}
	}
	var total int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(1) FROM attempt_violations WHERE attempt_id=$1 AND cancelled=false`, a.ID).
		Scan(&total); err != nil {
		return err
	}
	nextStatus := cheatingStatusForTotal(a.CheatingStatus, total, ac)
	if attemptAcceptsMutations(a.Status) && ac.Enabled && nextStatus != a.CheatingStatus {
		tag, err := tx.Exec(ctx, `
			UPDATE attempts SET cheating_status=$2
			WHERE id=$1 AND status IN ('in_progress','pending_sync') AND deadline_at IS NOT NULL`,
			a.ID, nextStatus)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			if err := requireMutableAttempt(ctx, tx, a.ID); err != nil {
				return err
			}
			return httpx.NewErr(http.StatusConflict, "CHEATING_STATUS_CONFLICT", "Status kecurangan berubah bersamaan; ulangi request")
		}
		a.CheatingStatus = nextStatus
	}
	threshold := ac.FlagThreshold
	if threshold <= 0 {
		threshold = 1
	}
	autoAt := ac.AutoSubmitAt
	if autoAt <= 0 {
		autoAt = threshold
	}
	resp.Violations = total
	resp.TotalPenalty = a.PenaltyPoints
	resp.CheatingStatus = a.CheatingStatus
	resp.ShouldAutoSubmit = ac.Enabled && ac.AutoSubmit && total >= autoAt && attemptAcceptsMutations(a.Status)
	resp.AttemptActive = attemptAcceptsMutations(a.Status)
	if total >= threshold {
		resp.WarnLeft = 0
	} else {
		resp.WarnLeft = threshold - total
	}
	return nil
}

// ---------------------------------------------------------------------------
// POST /student/attempts/{attemptID}/snapshots — multipart "photo" (FR-5.8)
// ---------------------------------------------------------------------------

const (
	snapshotMaxBytes               = 5 << 20 // 5 MB per foto
	snapshotMultipartOverheadBytes = 1 << 20 // boundary/field lain
	snapshotMaxBodyBytes           = snapshotMaxBytes + snapshotMultipartOverheadBytes
	snapshotFormMemoryBytes        = 1 << 20 // sisanya memakai temp file
)

// prepareSnapshotMultipart memasang MaxBytesReader SEBELUM ParseMultipartForm.
// Cleanup dikembalikan ke handler agar temp file tetap ada selama FormFile
// dibaca, lalu selalu dihapus dengan MultipartForm.RemoveAll (termasuk error).
func prepareSnapshotMultipart(w http.ResponseWriter, r *http.Request) (func(), error) {
	r.Body = http.MaxBytesReader(w, r.Body, snapshotMaxBodyBytes)
	cleanup := func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}
	if err := r.ParseMultipartForm(snapshotFormMemoryBytes); err != nil {
		cleanup()
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) || strings.Contains(err.Error(), "request body too large") {
			return cleanup, httpx.NewErr(http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "Total body unggahan melebihi batas")
		}
		return cleanup, httpx.NewErr(http.StatusBadRequest, "BAD_REQUEST", "Form unggahan tidak valid")
	}
	return cleanup, nil
}

// readSnapshotPhoto membatasi foto berdasarkan isi aktual, bukan hanya
// header.Size yang dapat bernilai -1 atau tidak dapat dipercaya.
func readSnapshotPhoto(r *http.Request) ([]byte, error) {
	file, header, err := r.FormFile("photo")
	if err != nil {
		return nil, httpx.NewErr(http.StatusBadRequest, "BAD_REQUEST", "Berkas photo wajib ada")
	}
	defer file.Close()
	if header.Size > snapshotMaxBytes {
		return nil, httpx.NewErr(http.StatusRequestEntityTooLarge, "SNAPSHOT_TOO_LARGE", "Foto melebihi 5 MB")
	}
	buf, err := io.ReadAll(io.LimitReader(file, snapshotMaxBytes+1))
	if err != nil {
		return nil, httpx.NewErr(http.StatusBadRequest, "BAD_REQUEST", "Gagal membaca foto")
	}
	if int64(len(buf)) > snapshotMaxBytes {
		return nil, httpx.NewErr(http.StatusRequestEntityTooLarge, "SNAPSHOT_TOO_LARGE", "Foto melebihi 5 MB")
	}
	return buf, nil
}

// snapshotObjectKey membentuk path dari konfigurasi, bukan dari working
// directory atau path hardcoded.
func snapshotObjectKey(uploadDir, tenantID, examID, attemptID, snapID, ext string) string {
	return filepath.Join(uploadDir, tenantID, "exam-snapshots", examID, attemptID, snapID+ext)
}

// ensureSnapshotStudentAccess menerapkan gate list/detail/start pada media.
// Pemanggil wajib menjalankannya sebelum newUUID/MkdirAll/WriteFile.
func ensureSnapshotStudentAccess(ctx context.Context, tx pgx.Tx, e *examRecord, a *attemptRecord) error {
	var isGuest bool
	var classID *string
	if err := tx.QueryRow(ctx, `
		SELECT is_guest, class_id::text FROM students
		WHERE id=$1 AND status='active'`, a.StudentID).
		Scan(&isGuest, &classID); err != nil {
		if err == pgx.ErrNoRows {
			return httpx.NewErr(http.StatusForbidden, "FORBIDDEN", "Peserta tidak aktif")
		}
		return err
	}
	return ensureStudentExamLoginAndAssignment(ctx, tx, e, a.StudentID, classID, isGuest)
}

func (m *Module) uploadSnapshot(w http.ResponseWriter, r *http.Request) {
	tenantID, okT := m.tenant(w, r)
	if !okT {
		return
	}
	attemptID, err := urlUUID(r, "attemptID")
	if err != nil {
		httpx.Error(w, err)
		return
	}
	if !m.a.RL.Allow("snap:%s:"+attemptID, 15) {
		httpx.Error(w, httpx.ErrRateLimited)
		return
	}
	cleanup, err := prepareSnapshotMultipart(w, r)
	defer cleanup()
	if err != nil {
		httpx.Error(w, err)
		return
	}
	buf, err := readSnapshotPhoto(r)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	ext := snapshotExt(buf)
	if ext == "" {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "BAD_REQUEST", "Format foto harus JPEG/PNG"))
		return
	}
	trigger := r.FormValue("trigger")
	if trigger == "" {
		trigger = "manual"
	}

	// Enkripsi at-rest bila key dikonfigurasi (FR-6.3/audit P2 #3):
	// materi ujian menulis file, foto wajah siswa tak boleh terbaca
	// oleh siapa pun yang memegang akses disk tanpa kunci.
	if key := m.a.Cfg.SnapshotEncryptionKey; key != "" {
		enc, err := encryptSnapshot(key, buf)
		if err != nil {
			httpx.Error(w, httpx.NewErr(http.StatusInternalServerError, "SNAPSHOT_ENCRYPT", "Gagal mengenkripsi foto"))
			return
		}
		buf = enc
	}
	var snapID string
	var url string
	var writtenObjectKey string
	ctx := r.Context()
	// Bila transaksi gagal/retry, jangan tinggalkan file orphan dari callback
	// yang di-rollback. File yang berhasil di-commit tetap dipertahankan.
	defer func() {
		if err != nil && writtenObjectKey != "" {
			_ = os.Remove(writtenObjectKey)
		}
	}()
	err = m.a.DB.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		if writtenObjectKey != "" {
			_ = os.Remove(writtenObjectKey)
			writtenObjectKey = ""
		}
		a, err := loadAttemptOwnedForUpdate(ctx, tx, r, attemptID)
		if err != nil {
			return err
		}
		e, err := loadExam(ctx, tx, a.ExamID)
		if err != nil {
			return err
		}
		// Media mengikuti kontrak list/detail/start dan berhenti sebelum file dibuat.
		if err := ensureSnapshotStudentAccess(ctx, tx, e, a); err != nil {
			return err
		}
		snapID, err = newUUID()
		if err != nil {
			return err
		}
		// Simpan ke disk lokal di bawah UPLOAD_DIR yang dikonfigurasi.
		objectKey := snapshotObjectKey(m.a.Cfg.UploadDir, tenantID, a.ExamID, a.ID, snapID, ext)
		writtenObjectKey = objectKey
		if err := os.MkdirAll(filepath.Dir(objectKey), 0o755); err != nil {
			return err
		}
		// 0o600: hanya pemilik proses yang boleh membaca foto siswa.
		if err := os.WriteFile(objectKey, buf, 0o600); err != nil {
			return err
		}
		flags := map[string]any{"taken_at_client": r.FormValue("taken_at"), "trigger": trigger}
		expires := e.CloseAt.Add(30 * 24 * time.Hour)
		if err := tx.QueryRow(ctx, `
			INSERT INTO proctor_snapshots(tenant_id, attempt_id, object_key, taken_at, flags, expires_at)
			VALUES ($1,$2,$3,now(),$4,$5) RETURNING id::text`,
			tenantID, a.ID, objectKey, jsonRaw(flags), expires).Scan(&snapID); err != nil {
			_ = os.Remove(objectKey)
			writtenObjectKey = ""
			return err
		}
		url = snapshotURL(e.ID, a.ID, snapID)
		return nil
	})
	if err != nil {
		httpx.Error(w, err)
		return
	}
	httpx.Created(w, map[string]any{"data": map[string]any{"id": snapID, "url": url}})
}

// snapshotExt sniff magic bytes → ekstensi; ” bila bukan gambar valid.
func snapshotExt(b []byte) string {
	if len(b) > 3 && b[0] == 0xFF && b[1] == 0xD8 && b[2] == 0xFF {
		return ".jpg"
	}
	if len(b) > 8 && string(b[1:4]) == "PNG" {
		return ".png"
	}
	return ""
}

// ---------------------------------------------------------------------------
// GET /exams/{examID}/snapshots/{attemptID}/{snapID} — unduh foto (staf).
// ---------------------------------------------------------------------------

func (m *Module) serveSnapshot(w http.ResponseWriter, r *http.Request) {
	tenantID, okT := m.tenant(w, r)
	if !okT {
		return
	}
	examID, err := urlUUID(r, "examID")
	if err != nil {
		httpx.Error(w, err)
		return
	}
	attemptID, err := urlUUID(r, "attemptID")
	if err != nil {
		httpx.Error(w, err)
		return
	}
	snapID, err := urlUUID(r, "snapID")
	if err != nil {
		httpx.Error(w, err)
		return
	}
	var objectKey string
	err = m.a.DB.WithTenant(r.Context(), tenantID, func(tx pgx.Tx) error {
		var aExam string
		if err := tx.QueryRow(r.Context(), `
			SELECT ps.object_key, a.exam_id::text
			FROM proctor_snapshots ps
			JOIN attempts a ON a.id = ps.attempt_id
			WHERE ps.id=$1 AND ps.attempt_id=$2`, snapID, attemptID).Scan(&objectKey, &aExam); err != nil {
			if err == pgx.ErrNoRows {
				return httpx.NewErr(http.StatusNotFound, "NOT_FOUND", "Snapshot tidak ditemukan")
			}
			return err
		}
		if aExam != examID {
			return httpx.NewErr(http.StatusNotFound, "NOT_FOUND", "Snapshot tidak ditemukan")
		}
		return nil
	})
	if err != nil {
		httpx.Error(w, err)
		return
	}
	b, err := os.ReadFile(objectKey)
	if err != nil {
		httpx.Error(w, httpx.NewErr(http.StatusNotFound, "NOT_FOUND", "Berkas tidak tersedia"))
		return
	}
	// File lama (pra-enkripsi) tetap terbaca — passthrough legacy.
	b, err = decryptSnapshotIfEncrypted(m.a.Cfg.SnapshotEncryptionKey, b)
	if err != nil {
		httpx.Error(w, httpx.NewErr(http.StatusInternalServerError, "SNAPSHOT_DECRYPT", "Foto tidak dapat didekripsi — cek SNAPSHOT_ENCRYPTION_KEY"))
		return
	}
	ctype := "image/jpeg"
	if filepath.Ext(objectKey) == ".png" {
		ctype = "image/png"
	}
	w.Header().Set("Content-Type", ctype)
	_, _ = w.Write(b)
}
