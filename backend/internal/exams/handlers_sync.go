// handlers_sync.go — POST /student/attempts/{attemptID}/answers:sync (PRD M7,
// AC-2/AC-3/AC-5): antrean jawaban offline sinkron idempoten via
// client_event_id; last-write-wins per soal berdasar seq; event setelah
// deadline+toleransi ditolak (AC-5) tapi tetap tercatat.
package exams

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
)

func (m *Module) syncAnswers(w http.ResponseWriter, r *http.Request) {
	tenantID, okT := m.tenant(w, r)
	if !okT {
		return
	}
	attemptID, err := urlUUID(r, "attemptID")
	if err != nil {
		httpx.Error(w, err)
		return
	}
	if !m.a.RL.Allow("sync:%s:"+attemptID, 90) {
		httpx.Error(w, httpx.ErrRateLimited)
		return
	}
	var req syncReq
	if !m.decode(w, r, &req) {
		return
	}
	ctx := r.Context()

	// resp sengaja dideklarasikan di luar tetapi SELALU diinisialisasi ulang
	// di awal callback. WithTenant mengulang callback pada serialization
	// failure/deadlock; ACK dari transaksi yang di-rollback tidak boleh bocor.
	var resp syncResp
	err = m.a.DB.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		resp = newSyncResp(nowTS())

		// Kunci baris selama batch diproses. Ini membuat pemeriksaan status,
		// insert event, dan efek samping menjadi satu urutan terhadap submit.
		a, err := loadAttemptOwnedForUpdate(ctx, tx, r, attemptID)
		if err != nil {
			return err
		}
		e, err := loadExam(ctx, tx, a.ExamID)
		if err != nil {
			return err
		}
		ac := e.antiCheat()
		// Ambil waktu setelah row lock diperoleh agar wait transaksi lain tidak
		// membuat keputusan deadline memakai timestamp yang basi.
		now := nowTS()
		resp.ServerTime = now
		resp.Status = a.Status

		for i := range req.Events {
			ev := syncEventFromBatch(req, i)
			if err := m.processSyncEvent(ctx, tx, tenantID, a, e, ac, ev, now, &resp); err != nil {
				return err
			}
		}
		// Pertahankan sinyal flagged untuk attempt yang masih aktif, tetapi
		// status final selalu menjadi sumber kebenaran respons.
		if resp.Status == "" || attemptFinalizedStatus(a.Status) || a.Status == "expired" || a.Status == "disqualified" {
			resp.Status = a.Status
		}
		return nil
	})
	if err != nil {
		httpx.Error(w, err)
		return
	}
	httpx.OK(w, map[string]any{"data": resp})
}

func newSyncResp(now time.Time) syncResp {
	return syncResp{Acked: []string{}, Rejected: []syncReject{}, ServerTime: now}
}

// syncEventFromBatch mengembalikan envelope event persis seperti dipersist
// klien. syncReq.ClientElapsedMS adalah metadata transport saat flush: nilainya
// boleh berubah antar retry, tetapi tidak boleh disalin ke payload final atau
// mengubah client_hash. Elapsed per event di dalam envelope tetap diverifikasi.
func syncEventFromBatch(req syncReq, index int) syncEventReq {
	return req.Events[index]
}

var errSyncEventIDReused = errors.New("client event id reused with different content")

// syncEventRecord adalah bukti event yang sudah pernah diterima. client_hash
// mengikat replay pada seluruh input klien; payload/seq/client_ts tetap dibaca
// untuk memvalidasi baris legacy yang belum mempunyai hash.
type syncEventRecord struct {
	Type       string
	Payload    json.RawMessage
	Seq        int64
	ClientTS   *time.Time
	ClientHash []byte
}

func findSyncEvent(ctx context.Context, tx pgx.Tx, attemptID, clientEventID string) (*syncEventRecord, error) {
	var rec syncEventRecord
	err := tx.QueryRow(ctx, `
		SELECT type, payload, seq, client_ts, client_hash FROM attempt_events
		WHERE attempt_id=$1 AND client_event_id=$2`, attemptID, clientEventID).
		Scan(&rec.Type, &rec.Payload, &rec.Seq, &rec.ClientTS, &rec.ClientHash)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &rec, nil
}

// syncPayloadFingerprint hanya memuat input yang benar-benar dipakai backend.
// Field server seperti late/rejected/from_queue sengaja tidak termasuk agar
// retry tidak berubah hanya karena waktu server atau hasil finalisasi berubah.
type syncPayloadFingerprint struct {
	HasAnswer       bool            `json:"has_answer"`
	Answer          json.RawMessage `json:"answer,omitempty"`
	Flag            *bool           `json:"flag,omitempty"`
	QuestionID      string          `json:"question_id,omitempty"`
	ViolationType   string          `json:"violation_type,omitempty"`
	StartedAt       string          `json:"started_at,omitempty"`
	DurationMS      int             `json:"duration_ms,omitempty"`
	ClientElapsedMS int64           `json:"client_elapsed_ms,omitempty"`
}

type syncEventFingerprint struct {
	Domain          string                 `json:"domain"`
	Type            string                 `json:"type"`
	QuestionID      string                 `json:"question_id,omitempty"`
	Payload         syncPayloadFingerprint `json:"payload"`
	ClientTS        int64                  `json:"client_ts"`
	ClientElapsedMS int64                  `json:"client_elapsed_ms"`
	Seq             int64                  `json:"seq"`
}

// canonicalSyncJSON membuat key order objek tidak mengubah fingerprint, sementara
// json.Number mempertahankan presisi angka besar. Answer null tetap berbeda dari
// answer yang tidak dikirim melalui HasAnswer.
func canonicalSyncJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return raw
	}
	canonical, err := json.Marshal(value)
	if err != nil {
		return raw
	}
	return canonical
}

func syncEventClientHash(ev syncEventReq) ([]byte, error) {
	return syncEventClientHashForDomain(ev, "flowcbt/attempt-event/v1")
}

// syncEventClientHashForDomain memisahkan fingerprint queue dan direct. Domain
// queue dipertahankan agar hash yang sudah tersimpan tetap dapat diverifikasi.
func syncEventClientHashForDomain(ev syncEventReq, domain string) ([]byte, error) {
	payload := syncPayloadFingerprint{
		HasAnswer:       len(ev.Payload.Answer) > 0,
		Answer:          canonicalSyncJSON(ev.Payload.Answer),
		Flag:            ev.Payload.Flag,
		QuestionID:      ev.Payload.QuestionID,
		ViolationType:   ev.Payload.VType,
		StartedAt:       ev.Payload.StartedAt,
		DurationMS:      ev.Payload.DurMS,
		ClientElapsedMS: ev.Payload.ClientElapsedMS,
	}
	raw, err := json.Marshal(syncEventFingerprint{
		Domain:          domain,
		Type:            ev.Type,
		QuestionID:      ev.QuestionID,
		Payload:         payload,
		ClientTS:        ev.ClientTS,
		ClientElapsedMS: ev.ClientElapsedMS,
		Seq:             ev.Seq,
	})
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	return sum[:], nil
}

func validateSyncEventReplay(ev syncEventReq, existing *syncEventRecord) error {
	if existing == nil {
		return nil
	}
	if existing.Type != ev.Type {
		return errSyncEventIDReused
	}
	if err := validateSyncEventEnvelope(ev, existing); err != nil {
		return err
	}
	expected, err := syncEventClientHash(ev)
	if err != nil {
		return err
	}
	if len(existing.ClientHash) > 0 {
		if len(existing.ClientHash) != sha256.Size || !bytes.Equal(existing.ClientHash, expected) {
			return errSyncEventIDReused
		}
		return nil
	}

	// Baris sebelum migrasi 0013 tidak mempunyai hash. Rekonstruksi hanya field
	// klien yang memang pernah disimpan; field server dan marker rejection diabaikan.
	legacy, err := legacySyncEventFromRecord(existing)
	if err != nil {
		return err
	}
	legacyHash, err := syncEventClientHash(legacy)
	if err != nil {
		return err
	}
	if !bytes.Equal(expected, legacyHash) {
		return errSyncEventIDReused
	}
	return nil
}

func syncRejectionReason(payload json.RawMessage) string {
	if len(payload) == 0 {
		return ""
	}
	var p struct {
		Rejected bool   `json:"rejected"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal(payload, &p); err != nil || !p.Rejected {
		return ""
	}
	return p.Reason
}

type syncStoredPayload struct {
	Envelope               string `json:"envelope"`
	Flag                   *bool  `json:"flag"`
	QuestionID             string `json:"question_id"`
	PayloadQuestionID      string `json:"payload_question_id"`
	ViolationType          string `json:"violation_type"`
	StartedAt              string `json:"started_at"`
	DurationMS             int    `json:"duration_ms"`
	ClientElapsedMS        int64  `json:"client_elapsed_ms"`
	PayloadClientElapsedMS int64  `json:"payload_client_elapsed_ms"`
	FromQueue              bool   `json:"from_queue"`
}

func parseSyncStoredPayload(raw json.RawMessage) (syncStoredPayload, map[string]json.RawMessage, error) {
	var stored syncStoredPayload
	fields := map[string]json.RawMessage{}
	if len(raw) == 0 {
		return stored, fields, nil
	}
	if err := json.Unmarshal(raw, &stored); err != nil {
		return stored, nil, err
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return stored, nil, err
	}
	if fields == nil {
		fields = map[string]json.RawMessage{}
	}
	return stored, fields, nil
}

// legacyDirectSubmitRecord mengenali bukti direct lama yang tidak ambigu:
// submitAttempt selalu menulis late boolean, sedangkan event queue mempunyai
// from_queue/payload_client_elapsed_ms atau client_ts. Payload legacy yang
// ambigu tidak ditebak sebagai direct.
func legacyDirectSubmitRecord(rec *syncEventRecord, stored syncStoredPayload, fields map[string]json.RawMessage) bool {
	if rec == nil || rec.Type != "submit" || rec.ClientTS != nil || stored.Envelope != "" || stored.FromQueue {
		return false
	}
	if _, exists := fields["from_queue"]; exists {
		return false
	}
	if _, exists := fields["payload_client_elapsed_ms"]; exists {
		return false
	}
	rawLate, exists := fields["late"]
	if !exists {
		return false
	}
	var late any
	if err := json.Unmarshal(rawLate, &late); err != nil {
		return false
	}
	_, ok := late.(bool)
	return ok
}

// validateSyncEventEnvelope mencegah event direct di-ACK melalui endpoint sync.
// Marker baru eksplisit; direct legacy hanya ditolak bila bukti lamanya jelas.
func validateSyncEventEnvelope(ev syncEventReq, existing *syncEventRecord) error {
	if existing == nil || ev.Type != "submit" || existing.Type != "submit" {
		return nil
	}
	stored, fields, err := parseSyncStoredPayload(existing.Payload)
	if err != nil {
		return err
	}
	if stored.Envelope != "" && stored.Envelope != "sync" {
		return errSyncEventIDReused
	}
	if legacyDirectSubmitRecord(existing, stored, fields) {
		return errSyncEventIDReused
	}
	return nil
}

// legacySyncEventFromRecord memproyeksikan format payload lama kembali ke input
// klien. Khusus submit queue, client_elapsed_ms lama dapat menimpa elapsed
// top-level; kami memakai nilai yang benar-benar tersimpan dan fail closed bila
// input baru tidak dapat dibuktikan sama.
func legacySyncEventFromRecord(rec *syncEventRecord) (syncEventReq, error) {
	stored, fields, err := parseSyncStoredPayload(rec.Payload)
	if err != nil {
		return syncEventReq{}, err
	}
	ev := syncEventReq{Type: rec.Type, Seq: rec.Seq}
	if rec.ClientTS != nil {
		ev.ClientTS = rec.ClientTS.UnixMilli()
	}
	if answer, ok := fields["answer"]; ok {
		ev.Payload.Answer = answer
	}
	ev.Payload.Flag = stored.Flag
	ev.QuestionID = stored.QuestionID
	ev.Payload.QuestionID = stored.PayloadQuestionID
	ev.Payload.VType = stored.ViolationType
	ev.Payload.StartedAt = stored.StartedAt
	ev.Payload.DurMS = stored.DurationMS
	if rec.Type == "submit" || rec.Type == "auto_submit" {
		ev.Payload.ClientElapsedMS = stored.ClientElapsedMS
		return ev, nil
	}
	ev.ClientElapsedMS = stored.ClientElapsedMS
	ev.Payload.ClientElapsedMS = stored.PayloadClientElapsedMS
	return ev, nil
}

// syncEventQuestionID memakai precedence yang sama dengan applyAnswerEvent dan
// applyFlagEvent: question_id top-level lebih dulu, lalu payload.question_id.
func syncEventQuestionID(ev syncEventReq) string {
	if ev.QuestionID != "" {
		return ev.QuestionID
	}
	return ev.Payload.QuestionID
}

// syncEventValidationReason menolak no-op yang sebelumnya dapat di-claim/ACK.
// Validasi per type dilakukan sebelum lookup replay maupun INSERT attempt_events.
func syncEventValidationReason(ev syncEventReq) string {
	switch ev.Type {
	case "answer", "flag":
		questionID := syncEventQuestionID(ev)
		if strings.TrimSpace(questionID) == "" {
			return "QUESTION_ID_REQUIRED"
		}
		if !uuidRe.MatchString(questionID) {
			return "QUESTION_ID_INVALID"
		}
	}
	if ev.Type == "flag" && ev.Payload.Flag == nil {
		return "FLAG_REQUIRED"
	}
	return ""
}

func syncEventValidationError(reason string) error {
	return httpx.NewErr(http.StatusBadRequest, reason, "Field wajib event sync tidak valid: "+reason)
}

// processSyncEvent memproses satu event dengan urutan validasi → replay → gate → claim →
// efek. Urutan ini penting: event lama tetap ACK setelah attempt final, sementara
// event baru tidak pernah mencapai applyAnswerEvent/applyFlagEvent/violationCore.
func (m *Module) processSyncEvent(ctx context.Context, tx pgx.Tx, tenantID string,
	a *attemptRecord, e *examRecord, ac AntiCheat, ev syncEventReq, now time.Time, resp *syncResp) error {
	if a == nil {
		return attemptDeadlineRequiredError()
	}
	if reason := syncEventValidationReason(ev); reason != "" {
		// Rejection definitif per event; jangan lookup/INSERT/ACK agar ID invalid
		// tidak pernah di-claim dan klien tidak mengulang seluruh batch.
		resp.Rejected = append(resp.Rejected, syncReject{ClientEventID: ev.ClientEventID, Reason: reason})
		return nil
	}
	if attemptAcceptsMutations(a.Status) {
		if err := requireAttemptDeadline(a); err != nil {
			if ev.Type == "submit" {
				return err
			}
			// Answer/flag/violation/nav aktif tanpa deadline ditolak per event,
			// termasuk replay legacy, sebelum lookup maupun ACK.
			resp.Rejected = append(resp.Rejected, syncReject{ClientEventID: ev.ClientEventID, Reason: "attempt_deadline_required"})
			return nil
		}
	}
	existing, err := findSyncEvent(ctx, tx, a.ID, ev.ClientEventID)
	if err != nil {
		return err
	}
	if existing != nil {
		if ev.Type == "submit" && attemptFinalizedStatus(a.Status) {
			appendFinalSubmitReplay(resp, ev, existing, a.Status)
		} else {
			appendSyncReplay(resp, ev, existing)
		}
		return nil
	}
	// Submit yang retry setelah finalisasi jalur lain tetap merupakan replay
	// sukses. Catat bukti event tanpa regrade/upsert jawaban, bukan dead-letter
	// attempt_final yang membuat antrean klien retry tanpa akhir.
	if ev.Type == "submit" && attemptFinalizedStatus(a.Status) {
		return recordFinalSubmitReplay(ctx, tx, tenantID, a, ev, resp)
	}

	if reason := syncEventGate(a, e, ac, ev, now); reason != "" {
		return recordSyncRejection(ctx, tx, tenantID, a.ID, ev, reason, resp)
	}

	if ev.Type == "submit" {
		sub, err := submitFromQueue(ctx, tx, tenantID, a, e, ev, now)
		if err != nil {
			// Sama seperti submit langsung: deadline/hard_close dan waktu
			// tidak valid adalah error request, bukan ACK palsu.
			return err
		}
		if sub {
			resp.Acked = append(resp.Acked, ev.ClientEventID)
			resp.Status = a.Status
			return nil
		}
		// False dapat berarti replay yang menang race atau attempt sudah
		// difinalisasi jalur lain. Jangan pernah meng-upsert efek kembali.
		existing, err = findSyncEvent(ctx, tx, a.ID, ev.ClientEventID)
		if err != nil {
			return err
		}
		if existing != nil {
			if attemptFinalizedStatus(a.Status) {
				appendFinalSubmitReplay(resp, ev, existing, a.Status)
			} else {
				appendSyncReplay(resp, ev, existing)
			}
			return nil
		}
		if attemptFinalizedStatus(a.Status) {
			return recordFinalSubmitReplay(ctx, tx, tenantID, a, ev, resp)
		}
		return recordSyncRejection(ctx, tx, tenantID, a.ID, ev, "attempt_final", resp)
	}

	inserted, err := insertSyncEvent(ctx, tx, tenantID, a.ID, ev, nil)
	if err != nil {
		return err
	}
	if !inserted {
		existing, err = findSyncEvent(ctx, tx, a.ID, ev.ClientEventID)
		if err != nil {
			return err
		}
		if existing != nil {
			appendSyncReplay(resp, ev, existing)
			return nil
		}
		return httpx.NewErr(http.StatusConflict, "EVENT_ID_REUSED", "Client event ID sudah dipakai")
	}
	resp.Acked = append(resp.Acked, ev.ClientEventID)

	switch ev.Type {
	case "answer":
		return applyAnswerEvent(ctx, tx, tenantID, a.ID, ev)
	case "flag":
		return applyFlagEvent(ctx, tx, tenantID, a.ID, ev)
	case "nav":
		// Navigasi hanya jejak append-only; tidak mengubah jawaban/skor.
		return nil
	case "violation":
		vr, err := m.applySyncViolation(ctx, tx, tenantID, a, e, ev, now)
		if err != nil {
			return err
		}
		if attemptFinalizedStatus(a.Status) || a.Status == "disqualified" {
			resp.Status = a.Status
		} else if vr != nil && vr.Violations >= ac.FlagThreshold {
			resp.Status = "flagged"
		}
		return nil
	default:
		// Validator menolak tipe tak dikenal sebelum transaksi. Pertahankan
		// fail-closed bila helper ini dipanggil langsung oleh kode lain.
		return httpx.NewErr(http.StatusBadRequest, "VALIDATION", "Tipe event sync tidak didukung")
	}
}

func rejectSyncReplay(resp *syncResp, ev syncEventReq) {
	// Rejection per event supaya klien men-dead-letter ID yang bermasalah tanpa
	// mengulang seluruh batch dan tanpa pernah meng-ACK payload baru yang hilang.
	resp.Rejected = append(resp.Rejected, syncReject{ClientEventID: ev.ClientEventID, Reason: "EVENT_ID_REUSED"})
}

// appendSyncReplay meng-ACK hanya replay yang identik, tanpa efek kedua.
// Perbedaan type/payload/seq/waktu adalah EVENT_ID_REUSED, bukan replay sah.
func appendSyncReplay(resp *syncResp, ev syncEventReq, existing *syncEventRecord) {
	if err := validateSyncEventReplay(ev, existing); err != nil {
		rejectSyncReplay(resp, ev)
		return
	}
	if reason := syncRejectionReason(existing.Payload); reason != "" {
		resp.Rejected = append(resp.Rejected, syncReject{ClientEventID: ev.ClientEventID, Reason: reason})
		return
	}
	resp.Acked = append(resp.Acked, ev.ClientEventID)
}

// appendFinalSubmitReplay mempertahankan rejection lain, tetapi rejection legacy
// attempt_final pada attempt submitted/graded diperbaiki menjadi replay sukses.
func appendFinalSubmitReplay(resp *syncResp, ev syncEventReq, existing *syncEventRecord, finalStatus string) {
	if reason := syncRejectionReason(existing.Payload); reason != "" && reason != "attempt_final" {
		appendSyncReplay(resp, ev, existing)
		return
	}
	if err := validateSyncEventReplay(ev, existing); err != nil {
		rejectSyncReplay(resp, ev)
		return
	}
	resp.Acked = append(resp.Acked, ev.ClientEventID)
	resp.Status = finalStatus
}

// recordFinalSubmitReplay mencatat submit yang baru terlihat setelah attempt
// difinalisasi jalur lain. Ini hanya append attempt_events; tidak ada UPDATE
// attempt, grade ulang, atau upsert answer/flag/violation setelah final.
func recordFinalSubmitReplay(ctx context.Context, tx pgx.Tx, tenantID string,
	a *attemptRecord, ev syncEventReq, resp *syncResp) error {
	if !attemptFinalizedStatus(a.Status) {
		return httpx.NewErr(http.StatusConflict, "ATTEMPT_NOT_ACTIVE", "Attempt belum mempunyai hasil final tersimpan")
	}
	inserted, err := insertSyncEvent(ctx, tx, tenantID, a.ID, ev,
		map[string]any{"from_queue": true, "replayed_final": true})
	if err != nil {
		return err
	}
	if !inserted {
		existing, err := findSyncEvent(ctx, tx, a.ID, ev.ClientEventID)
		if err != nil {
			return err
		}
		if existing != nil {
			appendFinalSubmitReplay(resp, ev, existing, a.Status)
			return nil
		}
		return httpx.NewErr(http.StatusConflict, "EVENT_ID_REUSED", "Client event ID sudah dipakai")
	}
	resp.Acked = append(resp.Acked, ev.ClientEventID)
	resp.Status = a.Status
	return nil
}

func recordSyncRejection(ctx context.Context, tx pgx.Tx, tenantID, attemptID string,
	ev syncEventReq, reason string, resp *syncResp) error {
	// Catat bukti penolakan sebagai event append-only. Tidak ada query ke
	// attempt_answers atau attempt_violations pada jalur ini.
	inserted, err := insertSyncEvent(ctx, tx, tenantID, attemptID, ev,
		map[string]any{"rejected": true, "reason": reason})
	if err != nil {
		return err
	}
	if !inserted {
		existing, err := findSyncEvent(ctx, tx, attemptID, ev.ClientEventID)
		if err != nil {
			return err
		}
		if existing != nil {
			appendSyncReplay(resp, ev, existing)
			return nil
		}
		return httpx.NewErr(http.StatusConflict, "EVENT_ID_REUSED", "Client event ID sudah dipakai")
	}
	resp.Rejected = append(resp.Rejected, syncReject{ClientEventID: ev.ClientEventID, Reason: reason})
	return nil
}

// syncEventGate adalah state machine eksplisit untuk sync:
//   - submitted/graded/disqualified: final; hanya replay yang sudah tercatat.
//   - expired/not_started/status tak dikenal: tidak ada mutasi baru.
//   - in_progress: mutasi hanya sampai batas waktu server/toleransi.
//   - pending_sync: antrean lama boleh dikuras selama grace, tetapi submit
//     memakai submissionTiming yang sama dengan submit langsung.
func syncEventGate(a *attemptRecord, e *examRecord, ac AntiCheat, ev syncEventReq, now time.Time) string {
	switch {
	case attemptFinalizedStatus(a.Status) || a.Status == "disqualified":
		return "attempt_final"
	case a.Status == "expired":
		return "attempt_expired"
	case !attemptAcceptsMutations(a.Status):
		return "attempt_not_active"
	}
	if a.DeadlineAt == nil {
		return "attempt_deadline_required"
	}

	// Submit tidak boleh ditolak hanya karena status pending_sync; keputusan
	// grace/hard_close didelegasikan ke submissionTiming agar kedua jalur sama.
	if ev.Type == "submit" {
		return ""
	}
	if a.Status == "pending_sync" && !pendingSyncGraceOpen(a, e, ac, now) {
		return "late_after_deadline"
	}

	switch ev.Type {
	case "answer", "flag":
		return syncAnswerDeadlineReason(a, e, ac, ev, now)
	case "violation":
		// Bukti pelanggaran tetap dapat masuk selama grace, tetapi tidak
		// boleh terus mengubah penalti setelah jendela server berakhir.
		if dl := toleranceDeadline(a, e, ac); dl != nil && now.After(*dl) {
			return "late_after_deadline"
		}
	case "nav":
		// Append-only dan tidak mengubah jawaban/penalti.
		return ""
	}
	return ""
}

// pendingSyncGraceOpen membatasi pengurasan antrean pada status transisi
// pending_sync. Setelah batas ini, hanya replay dan keputusan submit yang
// masih diproses; answer/flag/violation baru ditolak.
func pendingSyncGraceOpen(a *attemptRecord, e *examRecord, ac AntiCheat, now time.Time) bool {
	if a.Status != "pending_sync" {
		return true
	}
	if a.DeadlineAt == nil {
		return false
	}
	dl := toleranceDeadline(a, e, ac)
	return dl != nil && !now.After(*dl)
}

// syncAnswerDeadlineReason memakai dua lapis validasi. Waktu server selalu
// menjadi batas luar; client_ts/elapsed hanya bukti bahwa event memang dibuat
// dalam grace ketika server sudah melewati deadline attempt. Dengan demikian
// client_ts yang dipalsu tidak dapat memperpanjang penerimaan setelah grace.
func syncAnswerDeadlineReason(a *attemptRecord, e *examRecord, ac AntiCheat, ev syncEventReq, now time.Time) string {
	if a.DeadlineAt == nil {
		return "attempt_deadline_required"
	}
	dl := toleranceDeadline(a, e, ac)
	if dl == nil {
		return "attempt_deadline_required"
	}
	if now.After(*dl) {
		return "late_after_deadline"
	}
	// Selama server masih sebelum deadline attempt, clock klien yang maju
	// tidak boleh menjadi satu-satunya alasan menolak event.
	if now.Before(*a.DeadlineAt) {
		return ""
	}
	eventAt, ok := syncEventTime(a, ev)
	if !ok || eventAt.After(*dl) {
		return "late_after_deadline"
	}
	return ""
}

const maxSyncClientElapsedMS int64 = 604800000 // 7 hari; di atas batas exam+extend

// syncEventTime memilih elapsed monotonic per event bila tersedia, kemudian
// client_ts sebagai bukti pendukung untuk klien lama. Elapsed batch sengaja
// tidak dipakai di sini karena itu waktu flush, bukan waktu jawab.
func syncEventTime(a *attemptRecord, ev syncEventReq) (time.Time, bool) {
	elapsed := ev.ClientElapsedMS
	if elapsed == 0 {
		elapsed = ev.Payload.ClientElapsedMS
	}
	// Jangan pernah mengkonversi input negatif/overflow menjadi duration.
	if elapsed < 0 || elapsed > maxSyncClientElapsedMS {
		return time.Time{}, false
	}
	if a.StartedAt != nil && elapsed > 0 {
		return a.StartedAt.Add(time.Duration(elapsed) * time.Millisecond), true
	}
	if ev.ClientTS > 0 {
		return time.UnixMilli(ev.ClientTS), true
	}
	return time.Time{}, false
}

// toleranceDeadline batas penerimaan jawaban: deadline + toleransi
// (10% durasi ujian, min 30 detik — PRD §10.4/AC-2). Nil berarti data attempt
// invalid untuk mutasi; caller wajib fail closed, bukan meng-backfill deadline.
func toleranceDeadline(a *attemptRecord, e *examRecord, ac AntiCheat) *time.Time {
	if a.DeadlineAt == nil {
		return nil
	}
	grace := time.Duration(ac.ToleranceSeconds) * time.Second
	replay := time.Duration(e.DurationMinutes) * time.Minute / 10
	if replay < 30*time.Second {
		replay = 30 * time.Second
	}
	d := a.DeadlineAt.Add(grace).Add(replay)
	return &d
}

// insertSyncEvent INSERT attempt_events idempoten; return false bila duplikat
// (client_event_id sudah ada untuk attempt ini → replay tanpa efek, AC-3;
// sejak migrasi 0005 uniknya berscope per attempt, bukan global).
func insertSyncEvent(ctx context.Context, tx pgx.Tx, tenantID, attemptID string,
	ev syncEventReq, extraPayload map[string]any) (bool, error) {
	if reason := syncEventValidationReason(ev); reason != "" {
		return false, syncEventValidationError(reason)
	}
	clientHash, err := syncEventClientHash(ev)
	if err != nil {
		return false, httpx.NewErr(http.StatusBadRequest, "BAD_REQUEST", "Payload event sync tidak valid")
	}
	payload := map[string]any{}
	if len(ev.Payload.Answer) > 0 {
		payload["answer"] = ev.Payload.Answer
	}
	if ev.Payload.Flag != nil {
		payload["flag"] = *ev.Payload.Flag
	}
	if ev.QuestionID != "" {
		payload["question_id"] = ev.QuestionID
	}
	if ev.Payload.QuestionID != "" {
		payload["payload_question_id"] = ev.Payload.QuestionID
	}
	if ev.Payload.VType != "" {
		payload["violation_type"] = ev.Payload.VType
	}
	if ev.Payload.StartedAt != "" {
		payload["started_at"] = ev.Payload.StartedAt
	}
	if ev.Payload.DurMS != 0 {
		payload["duration_ms"] = ev.Payload.DurMS
	}
	if ev.ClientElapsedMS != 0 {
		payload["client_elapsed_ms"] = ev.ClientElapsedMS
	}
	if ev.Payload.ClientElapsedMS != 0 {
		payload["payload_client_elapsed_ms"] = ev.Payload.ClientElapsedMS
	}
	for k, v := range extraPayload {
		payload[k] = v
	}
	// Marker server ini bukan input fingerprint. Marker ini membedakan replay
	// sync dari kontrak direct dan ditetapkan setelah extraPayload agar tidak dapat
	// ditimpa oleh pemanggil.
	payload["envelope"] = "sync"
	var clientTS *time.Time
	if ev.ClientTS > 0 {
		t := time.UnixMilli(ev.ClientTS)
		clientTS = &t
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO attempt_events(tenant_id, attempt_id, client_event_id, type, payload, client_ts, seq, client_hash)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
		ON CONFLICT (attempt_id, client_event_id) DO NOTHING`,
		tenantID, attemptID, ev.ClientEventID, ev.Type, jsonRaw(payload), clientTS, ev.Seq, clientHash)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// requireMutableAttempt dipakai setelah SQL bersyarat tidak mengubah baris.
// Seq yang lebih tua memang boleh menjadi no-op; status final tidak boleh
// dilaporkan sebagai ACK palsu.
func requireMutableAttempt(ctx context.Context, tx pgx.Tx, attemptID string) error {
	var status string
	var deadline *time.Time
	err := tx.QueryRow(ctx, `
		SELECT status, deadline_at FROM attempts WHERE id=$1`, attemptID).
		Scan(&status, &deadline)
	if err == pgx.ErrNoRows {
		return httpx.NewErr(http.StatusConflict, "ATTEMPT_NOT_ACTIVE", "Attempt tidak ditemukan atau sudah tidak aktif")
	}
	if err != nil {
		return err
	}
	if !attemptAcceptsMutations(status) {
		return httpx.NewErr(http.StatusConflict, "ATTEMPT_NOT_ACTIVE", "Attempt sudah final atau tidak aktif")
	}
	if deadline == nil {
		return attemptDeadlineRequiredError()
	}
	return nil
}

// applyAnswerEvent simpan jawaban (last-write-wins per soal via seq, AC-3).
// Predikat status pada INSERT dan UPDATE adalah garis pertahanan kedua selain
// gate dan row lock, sehingga helper ini tidak dapat meng-upsert attempt final.
func applyAnswerEvent(ctx context.Context, tx pgx.Tx, tenantID, attemptID string, ev syncEventReq) error {
	if reason := syncEventValidationReason(ev); reason != "" {
		return syncEventValidationError(reason)
	}
	var answer any
	if len(ev.Payload.Answer) > 0 {
		answer = ev.Payload.Answer
	} else {
		answer = json.RawMessage(`{}`)
	}
	flag := false
	if ev.Payload.Flag != nil {
		flag = *ev.Payload.Flag
	}
	qid := syncEventQuestionID(ev)
	tag, err := tx.Exec(ctx, `
		INSERT INTO attempt_answers(tenant_id, attempt_id, question_id, answer, flag_ragu, seq, updated_at)
		SELECT $1,$2,$3,$4,$5,$6,now()
		WHERE EXISTS (SELECT 1 FROM attempts a WHERE a.id=$2
			AND a.status IN ('in_progress','pending_sync') AND a.deadline_at IS NOT NULL)
		ON CONFLICT (attempt_id, question_id) DO UPDATE
			SET answer=EXCLUDED.answer, flag_ragu=EXCLUDED.flag_ragu,
				seq=EXCLUDED.seq, updated_at=now()
			WHERE EXCLUDED.seq >= attempt_answers.seq
				AND EXISTS (SELECT 1 FROM attempts a WHERE a.id=$2
					AND a.status IN ('in_progress','pending_sync') AND a.deadline_at IS NOT NULL)`,
		tenantID, attemptID, qid, answer, flag, ev.Seq)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return requireMutableAttempt(ctx, tx, attemptID)
	}
	return nil
}

// applyFlagEvent tandai/batalkan tanda ragu per soal dengan predikat status
// yang sama. Seq mencegah event lama menimpa flag yang lebih baru.
func applyFlagEvent(ctx context.Context, tx pgx.Tx, tenantID, attemptID string, ev syncEventReq) error {
	if reason := syncEventValidationReason(ev); reason != "" {
		return syncEventValidationError(reason)
	}
	qid := syncEventQuestionID(ev)
	flag := *ev.Payload.Flag
	tag, err := tx.Exec(ctx, `
		INSERT INTO attempt_answers(tenant_id, attempt_id, question_id, answer, flag_ragu, seq, updated_at)
		SELECT $1,$2,$3,'null',$4,$5,now()
		WHERE EXISTS (SELECT 1 FROM attempts a WHERE a.id=$2
			AND a.status IN ('in_progress','pending_sync') AND a.deadline_at IS NOT NULL)
		ON CONFLICT (attempt_id, question_id) DO UPDATE
			SET flag_ragu=EXCLUDED.flag_ragu, seq=EXCLUDED.seq, updated_at=now()
			WHERE EXCLUDED.seq >= attempt_answers.seq
				AND EXISTS (SELECT 1 FROM attempts a WHERE a.id=$2
					AND a.status IN ('in_progress','pending_sync') AND a.deadline_at IS NOT NULL)`,
		tenantID, attemptID, qid, flag, ev.Seq)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return requireMutableAttempt(ctx, tx, attemptID)
	}
	return nil
}

// applySyncViolation memakai violationCore yang juga dipakai jalur online;
// core memeriksa state/deadline database dan mempersist penalti+status dalam tx.
// Error auto-submit diteruskan agar transaksi tidak meng-ACK event yang gagal.
func (m *Module) applySyncViolation(ctx context.Context, tx pgx.Tx, tenantID string,
	a *attemptRecord, e *examRecord, ev syncEventReq, now time.Time) (*violationResp, error) {
	vt := ev.Payload.VType
	if vt == "" {
		vt = "focus_lost"
	}
	if vt != "tab_hidden" && vt != "blur" && vt != "fullscreen_exit" && vt != "camera_off" &&
		vt != "no_face" && vt != "multi_face" {
		vt = "focus_lost"
	}
	req := violationReq{
		ClientEventID: ev.ClientEventID,
		Type:          vt,
		StartedAt:     ev.Payload.StartedAt,
		DurationMS:    ev.Payload.DurMS,
	}
	vr, err := violationCore(ctx, tx, tenantID, a, e, req)
	if err != nil {
		return nil, err
	}
	if vr != nil && vr.ShouldAutoSubmit && vr.AttemptActive {
		if _, err := finalizeAttempt(ctx, tx, tenantID, a, e, now); err != nil {
			return nil, err
		}
		// gradeAttempt dapat memilih submitted atau graded; jangan menimpa
		// status tersebut dengan assignment submitted secara buta.
		fresh, err := loadAttemptForUpdate(ctx, tx, a.ID)
		if err != nil {
			return nil, err
		}
		*a = *fresh
	}
	return vr, nil
}

// submitFromQueue finalisasi attempt dari event submit antrean offline (AC-4).
// Return true bila event baru diterima dan finalisasi diproses saat ini.
func submitFromQueue(ctx context.Context, tx pgx.Tx, tenantID string,
	a *attemptRecord, e *examRecord, ev syncEventReq, now time.Time) (bool, error) {
	if !attemptAcceptsMutations(a.Status) {
		return false, nil // sudah final (idempoten)
	}
	// Pemeriksaan ini sengaja sama persis dengan submitAttempt. client_ts
	// tidak digunakan sebagai otoritas deadline.
	late, err := submissionTiming(a, e, e.antiCheat(), now)
	if err != nil {
		return false, err
	}
	// insertSyncEvent sudah menyimpan kedua elapsed dan client_ts pada field
	// khusus. Jangan timpa client_elapsed_ms dengan payload elapsed seperti
	// implementasi lama; keduanya harus tetap dapat dibandingkan saat replay.
	payload := map[string]any{"from_queue": true, "late": late}
	if late {
		payload["auto_submit"] = true
	}
	// Gunakan claim sync agar seq/client_ts event klien tetap tersimpan
	// persis seperti jalur queue lama, dan event hanya di-claim satu kali.
	queueEvent := ev
	queueEvent.Type = "submit"
	inserted, err := insertSyncEvent(ctx, tx, tenantID, a.ID, queueEvent, payload)
	if err != nil {
		return false, err
	}
	if !inserted {
		return false, nil
	}
	res, err := finalizeAttempt(ctx, tx, tenantID, a, e, now)
	if err != nil {
		return false, err
	}
	// finalizeAttempt/gradeAttempt menentukan submitted vs graded. Jangan
	// menimpanya dengan submitted seperti implementasi lama.
	a.Status = res.Status
	if !res.SubmittedAt.IsZero() {
		submittedAt := res.SubmittedAt
		a.SubmittedAt = &submittedAt
	}
	return true, nil
}
