// handlers_submit.go — submit attempt idempoten + penilaian otomatis (M8,
// AC-4; FR-8.1/8.2 via internal/grading), pelaporan pelanggaran anti-cheat
// (AC-8, FR-5.8), dan snapshot proktor (multipart, disk lokal).
package exams

import (
	"bytes"
	"context"
	"net/http"
	"time"

	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
)

// submitResult hasil submit (ditegaskan kembali saat submit ulang/idempoten).
// Score dan FinalScore sengaja omitempty: bila rilis nilai dimatikan, field
// tersebut tidak boleh muncul sama sekali (bukan hanya bernilai null).
type submitResult struct {
	AttemptID         string    `json:"attempt_id"`
	Status            string    `json:"status"`
	Score             *float64  `json:"score,omitempty"`
	FinalScore        *float64  `json:"final_score,omitempty"`
	FinalScorePending bool      `json:"final_score_pending"`
	ShowScore         bool      `json:"show_score"`
	Code              string    `json:"code,omitempty"` // SCORE_HIDDEN bila belum rilis
	SubmittedAt       time.Time `json:"submitted_at"`
}

// attemptAcceptsMutations membatasi seluruh penulisan jawaban/flag/violation
// pada state yang memang masih dapat disinkronkan. submitted dan graded adalah
// state final; pending_sync hanya state transisi yang masih mempunyai gate
// grace tersendiri di handlers_sync.go.
func attemptAcceptsMutations(status string) bool {
	return status == "in_progress" || status == "pending_sync"
}

// attemptFinalizedStatus berarti submit diterima/difinalisasi, bukan seluruh
// status terminal. expired dan disqualified tetap terminal tetapi bukan hasil
// submit yang diterima sehingga tidak boleh diperlakukan sama oleh replay/skor.
func attemptFinalizedStatus(status string) bool {
	return status == "submitted" || status == "graded"
}

func attemptDeadlineRequiredError() error {
	return httpx.NewErr(http.StatusConflict, "ATTEMPT_DEADLINE_REQUIRED",
		"Attempt aktif tidak memiliki deadline server; hubungi pengawas untuk remediation manual")
}

// requireAttemptDeadline fail closed dan tidak pernah menebak/meng-backfill
// deadline dari client_ts, started_at, atau waktu server saat ini.
func requireAttemptDeadline(a *attemptRecord) error {
	if a == nil || a.DeadlineAt == nil {
		return attemptDeadlineRequiredError()
	}
	return nil
}

// ---------------------------------------------------------------------------
// POST /student/attempts/{attemptID}/submit {client_event_id, client_elapsed_ms}
// ---------------------------------------------------------------------------

func (m *Module) submitAttempt(w http.ResponseWriter, r *http.Request) {
	tenantID, okT := m.tenant(w, r)
	if !okT {
		return
	}
	attemptID, err := urlUUID(r, "attemptID")
	if err != nil {
		httpx.Error(w, err)
		return
	}
	if !m.a.RL.Allow("submit:%s:"+attemptID, 12) {
		httpx.Error(w, httpx.ErrRateLimited)
		return
	}
	var req submitReq
	if !m.decode(w, r, &req) {
		return
	}
	ctx := r.Context()

	var res submitResult
	err = m.a.DB.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		// WithTenant dapat mengulang callback setelah serialization failure.
		// Jangan biarkan hasil attempt transaksi yang di-rollback bocor ke retry.
		res = submitResult{}
		a, err := loadAttemptOwnedForUpdate(ctx, tx, r, attemptID)
		if err != nil {
			return err
		}
		// Termasuk replay: attempt aktif dengan deadline NULL tidak boleh ACK.
		if attemptAcceptsMutations(a.Status) {
			if err := requireAttemptDeadline(a); err != nil {
				return err
			}
		}
		e, err := loadExam(ctx, tx, a.ExamID)
		if err != nil {
			return err
		}
		now := nowTS()

		// (i) Idempoten berdasarkan (attempt_id, client_event_id). Event jenis
		// lain dengan ID yang sama bukan replay submit dan tidak boleh dianggap
		// sebagai konfirmasi finalisasi.
		existing, err := findSyncEvent(ctx, tx, attemptID, req.ClientEventID)
		if err != nil {
			return err
		}
		if existing != nil {
			res, err = replayedSubmitResult(ctx, tx, a, e, now, req, existing)
			return err
		}

		// (ii) Validasi status & waktu. Submit baru pada attempt yang sudah
		// final tetap mengembalikan hasil tersimpan, tanpa menulis event/skor lagi.
		if !attemptAcceptsMutations(a.Status) {
			if attemptFinalizedStatus(a.Status) {
				res, err = storedSubmitResult(ctx, tx, a, e, now)
				return err
			}
			return httpx.NewErr(http.StatusConflict, "ATTEMPT_NOT_ACTIVE",
				"Attempt tidak dapat disubmit (status: "+a.Status+")")
		}
		late, err := submissionTiming(a, e, e.antiCheat(), now)
		if err != nil {
			return err
		}

		payload := directSubmitPayload(req, late)
		clientHash, err := directSubmitClientHash(req)
		if err != nil {
			return httpx.NewErr(http.StatusBadRequest, "BAD_REQUEST", "Payload submit tidak valid")
		}
		inserted, err := insertSubmitEvent(ctx, tx, tenantID, a.ID, req.ClientEventID, "submit", payload, clientHash)
		if err != nil {
			return err
		}
		if !inserted {
			// Melindungi replay yang datang bersamaan setelah pemeriksaan awal.
			existing, err = findSyncEvent(ctx, tx, attemptID, req.ClientEventID)
			if err != nil {
				return err
			}
			if existing != nil {
				res, err = replayedSubmitResult(ctx, tx, a, e, now, req, existing)
				return err
			}
			return httpx.NewErr(http.StatusConflict, "EVENT_ID_REUSED", "Client event ID sudah dipakai")
		}
		res, err = finalizeAttempt(ctx, tx, tenantID, a, e, now)
		if err != nil {
			return err
		}
		// Jangan menimpa SCORE_HIDDEN bila nilai memang belum dirilis.
		if late && res.Code == "" {
			res.Code = "SUBMITTED_LATE"
		}
		return nil
	})
	if err != nil {
		httpx.Error(w, err)
		return
	}
	httpx.OK(w, map[string]any{"data": res})
}

// submissionTiming adalah satu-satunya pemeriksaan waktu untuk submit langsung
// dan submitFromQueue. now selalu waktu server; client_ts/client_elapsed hanya
// dicatat sebagai bukti dan tidak dapat memperpanjang deadline.
// Grace menandai submit terlambat tetapi tetap menerimanya; hard_close menolak
// setelah batas toleransi yang sama seperti jalur langsung sebelumnya.
func submissionTiming(a *attemptRecord, e *examRecord, ac AntiCheat, now time.Time) (late bool, err error) {
	if err := requireAttemptDeadline(a); err != nil {
		return false, err
	}
	if a.StartedAt != nil && now.Before(*a.StartedAt) {
		return false, httpx.NewErr(http.StatusBadRequest, "BAD_REQUEST", "Waktu submit tidak valid")
	}
	if dl := toleranceDeadline(a, e, ac); dl != nil && now.After(*dl) {
		if e.TimeStyle == "hard_close" {
			return false, httpx.NewErr(http.StatusGone, "ATTEMPT_EXPIRED",
				"Waktu pengerjaan telah berakhir (taat batas ketat)")
		}
		return true, nil
	}
	return false, nil
}

// directSubmitPayload adalah envelope persist untuk endpoint direct. Marker
// dan hasil waktu server tidak masuk fingerprint; elapsed request tetap payload
// final dan dibandingkan ketat saat replay.
func directSubmitPayload(req submitReq, late bool) map[string]any {
	payload := map[string]any{
		"client_elapsed_ms": req.ClientElapsedMS,
		"late":              late,
		"envelope":          "direct",
	}
	if late {
		payload["auto_submit"] = true
	}
	return payload
}

// directSubmitSyncEvent adalah proyeksi kanonik request submit langsung. Seq
// dan client_ts tidak ada pada kontrak direct sehingga tetap bernilai nol.
func directSubmitSyncEvent(req submitReq) syncEventReq {
	return syncEventReq{
		ClientEventID:   req.ClientEventID,
		Type:            "submit",
		ClientElapsedMS: req.ClientElapsedMS,
	}
}

const directSubmitHashDomain = "flowcbt/direct-submit/v1"

// directSubmitClientHash memakai domain terpisah dari envelope sync. Hash direct
// baru tidak pernah diterima sebagai hash queue, dan sebaliknya.
func directSubmitClientHash(req submitReq) ([]byte, error) {
	return syncEventClientHashForDomain(directSubmitSyncEvent(req), directSubmitHashDomain)
}

func validateDirectSubmitReplay(req submitReq, event *syncEventRecord) error {
	if event == nil || event.Type != "submit" || event.ClientTS != nil {
		return errSyncEventIDReused
	}
	stored, fields, err := parseSyncStoredPayload(event.Payload)
	if err != nil {
		return err
	}
	// Marker queue dan field yang hanya dihasilkan envelope sync tidak boleh
	// ditafsirkan ulang sebagai request direct, walaupun type dan elapsed sama.
	if stored.FromQueue || stored.Envelope == "sync" ||
		(stored.Envelope != "" && stored.Envelope != "direct") {
		return errSyncEventIDReused
	}
	if _, exists := fields["from_queue"]; exists {
		return errSyncEventIDReused
	}
	if _, exists := fields["payload_client_elapsed_ms"]; exists {
		return errSyncEventIDReused
	}
	// Elapsed adalah payload final pada kontrak direct, bukan metadata transport;
	// nilai tersimpan dan retry harus sama untuk hash baru maupun legacy.
	if stored.ClientElapsedMS != req.ClientElapsedMS {
		return errSyncEventIDReused
	}

	if stored.Envelope == "direct" {
		expected, err := directSubmitClientHash(req)
		if err != nil {
			return err
		}
		if len(event.ClientHash) != len(expected) || !bytes.Equal(event.ClientHash, expected) {
			return errSyncEventIDReused
		}
		return nil
	}

	// Kompatibilitas direct lama hanya untuk payload yang membuktikan route-nya.
	// attempt_final/legacy tanpa late atau marker adalah ambigu dan fail-closed.
	if !legacyDirectSubmitRecord(event, stored, fields) {
		return errSyncEventIDReused
	}
	if len(event.ClientHash) > 0 {
		legacyExpected, err := syncEventClientHash(directSubmitSyncEvent(req))
		if err != nil {
			return err
		}
		if len(event.ClientHash) != len(legacyExpected) || !bytes.Equal(event.ClientHash, legacyExpected) {
			return errSyncEventIDReused
		}
	}
	// Seq generated server pada direct legacy bukan input klien dan diabaikan.
	return nil
}

// replayedSubmitResult memvalidasi envelope direct sebelum mengembalikan hasil
// tersimpan. Rejection tetap rejection; attempt_final dari envelope sync legacy
// ditangani pada route sync oleh appendFinalSubmitReplay, bukan diproyeksikan sebagai direct.
func replayedSubmitResult(ctx context.Context, tx pgx.Tx, a *attemptRecord, e *examRecord,
	now time.Time, req submitReq, event *syncEventRecord) (submitResult, error) {
	if err := validateDirectSubmitReplay(req, event); err != nil {
		return submitResult{}, httpx.NewErr(http.StatusConflict, "EVENT_ID_REUSED",
			"Client event ID sudah dipakai untuk payload submit yang berbeda")
	}
	if reason := syncRejectionReason(event.Payload); reason != "" {
		if reason == "attempt_final" && attemptFinalizedStatus(a.Status) {
			return storedSubmitResult(ctx, tx, a, e, now)
		}
		switch reason {
		case "attempt_deadline_required":
			return submitResult{}, attemptDeadlineRequiredError()
		case "attempt_expired", "late_after_deadline":
			return submitResult{}, httpx.NewErr(http.StatusGone, "ATTEMPT_EXPIRED", "Waktu pengerjaan telah berakhir")
		case "invalid_submit_time":
			return submitResult{}, httpx.NewErr(http.StatusBadRequest, "BAD_REQUEST", "Waktu submit tidak valid")
		default:
			return submitResult{}, httpx.NewErr(http.StatusConflict, "ATTEMPT_NOT_ACTIVE", "Submit sebelumnya ditolak: "+reason)
		}
	}
	return storedSubmitResult(ctx, tx, a, e, now)
}

// storedSubmitResult bangun respons dari keadaan attempt tersimpan (idempoten).
func storedSubmitResult(ctx context.Context, tx pgx.Tx, a *attemptRecord, e *examRecord, now time.Time) (submitResult, error) {
	pending := false
	if attemptFinalizedStatus(a.Status) {
		// Uraian menunggu guru → final_score_pending (FR-8.2).
		pending = hasUngradedEssay(ctx, tx, a.ID)
	}
	return buildSubmitResult(a, e, now, pending), nil
}

// buildSubmitResult memusatkan kebijakan rilis nilai untuk submit baru maupun
// replay. Jangan menambahkan assignment Score/FinalScore di luar helper ini
// pada DTO yang dikembalikan ke siswa.
func buildSubmitResult(a *attemptRecord, e *examRecord, now time.Time, pendingManual bool) submitResult {
	res := submitResult{
		AttemptID:         a.ID,
		Status:            a.Status,
		FinalScorePending: pendingManual,
		ShowScore:         e.ScoreReleased,
	}
	if a.SubmittedAt != nil {
		res.SubmittedAt = *a.SubmittedAt
	} else {
		res.SubmittedAt = now
	}
	if e.ScoreReleased && attemptFinalizedStatus(a.Status) {
		score := a.Score
		final := a.FinalScore
		res.Score = &score
		res.FinalScore = &final
	} else if !e.ScoreReleased {
		res.Code = "SCORE_HIDDEN"
	}
	return res
}

// insertSubmitEvent catat event submit/auto_submit idempoten (AC-3). clientHash
// nil hanya untuk event auto_submit internal/legacy yang bukan retry request klien.
func insertSubmitEvent(ctx context.Context, tx pgx.Tx, tenantID, attemptID,
	clientEventID, typ string, payload map[string]any, clientHash []byte) (bool, error) {
	tag, err := tx.Exec(ctx, `
		INSERT INTO attempt_events(tenant_id, attempt_id, client_event_id, type, payload, seq, client_hash)
		VALUES ($1,$2,$3,$4,$5,
			COALESCE((SELECT MAX(seq)+1 FROM attempt_events WHERE attempt_id=$2),1),$6)
		ON CONFLICT (attempt_id, client_event_id) DO NOTHING`,
		tenantID, attemptID, clientEventID, typ, jsonRaw(payload), clientHash)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// finalizeAttempt mengunci status submitted, menjalankan penilaian otomatis,
// dan menetapkan status akhir & skor final (dipakai submit, force-submit,
// auto-submit). UPDATE bersyarat tetap menjadi garis pertahanan terakhir bila
// dua jalur finalisasi berlomba.
func finalizeAttempt(ctx context.Context, tx pgx.Tx, tenantID string,
	a *attemptRecord, e *examRecord, now time.Time) (submitResult, error) {
	if a == nil {
		return submitResult{}, attemptDeadlineRequiredError()
	}
	if attemptAcceptsMutations(a.Status) {
		if err := requireAttemptDeadline(a); err != nil {
			return submitResult{}, err
		}
	}
	// (1) Kunci status submitted (submitted_at server time).
	tag, err := tx.Exec(ctx, `
		UPDATE attempts SET status='submitted', submitted_at=$2 WHERE id=$1
		AND status IN ('in_progress','pending_sync') AND deadline_at IS NOT NULL`, a.ID, now)
	if err != nil {
		return submitResult{}, err
	}
	if tag.RowsAffected() == 0 {
		// Attempt sudah difinalisasi jalur lain (double submit / race
		// dengan force-submit atau auto-submit). JANGAN regrade — skor &
		// penalti dijamin tidak dihitung dobel (idempoten): muat ulang
		// keadaan ter-stored dan bangun respons darinya.
		fresh, rerr := loadAttemptForUpdate(ctx, tx, a.ID)
		if rerr != nil {
			return submitResult{}, rerr
		}
		if attemptAcceptsMutations(fresh.Status) {
			if err := requireAttemptDeadline(fresh); err != nil {
				return submitResult{}, err
			}
			return submitResult{}, httpx.NewErr(http.StatusConflict, "ATTEMPT_NOT_ACTIVE", "Attempt berubah sebelum finalisasi; ulangi request")
		}
		*a = *fresh // sinkronkan record in-memory pemanggil
		return storedSubmitResult(ctx, tx, fresh, e, now)
	}
	a.Status = "submitted"
	a.SubmittedAt = &now

	// (2) Penilaian otomatis (WAJIB via internal/grading).
	pendingManual, err := gradeAttempt(ctx, tx, a, e, tenantID, false)
	if err != nil {
		return submitResult{}, err
	}
	a.PendingManual = pendingManual
	return buildSubmitResult(a, e, now, pendingManual), nil
}
