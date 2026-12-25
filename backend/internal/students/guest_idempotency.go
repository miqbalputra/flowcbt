package students

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"flowcbt/backend/internal/examaccess"
	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
)

const (
	guestIdempotencyDomain = "flowcbt/guest-idempotency/v1"
	nilUUID                = "00000000-0000-0000-0000-000000000000"
)

type guestEnrollmentRequest struct {
	Key        string
	ExamCode   string
	Token      string
	Name       string
	Gender     string
	ClassLabel string
}

type guestReplayRecord struct {
	enrollment  guestEnrollment
	requestHash []byte
	isGuest     bool
	status      string
	merged      bool
	participant bool
}

func normalizeGuestClassLabel(value string) string {
	value = strings.TrimSpace(value)
	if len([]rune(value)) > 120 {
		value = string([]rune(value)[:120])
	}
	return value
}

// Idempotency-Key adalah bearer secret untuk replay, bukan autentikasi akun.
// Client wajib memakai UUID random berentropy tinggi dan TLS; key tidak boleh
// dicatat di log. fdev atau UUID client tidak pernah menjadi pengganti secret ini.
func normalizeGuestIdempotencyKey(value string) (string, error) {
	key := strings.ToLower(strings.TrimSpace(value))
	if !uuidRe.MatchString(key) || key == nilUUID {
		return "", httpx.NewErr(http.StatusBadRequest, "IDEMPOTENCY_KEY_INVALID", "Idempotency-Key harus berupa UUID non-nil")
	}
	return key, nil
}

func guestIdempotencyConflict() *httpx.APIError {
	return httpx.NewErr(http.StatusConflict, "IDEMPOTENCY_CONFLICT", "Idempotency-Key sudah dipakai untuk payload identitas yang berbeda")
}

func guestRequestHash(req guestEnrollmentRequest, examID string) ([]byte, error) {
	// Token adalah kredensial yang divalidasi ulang oleh
	// validateGuestEnrollmentTx, bukan bagian dari identitas replay. Rotasi
	// token yang valid tidak boleh mengubah guest; token invalid tetap ditolak.
	payload, err := json.Marshal(struct {
		Domain     string `json:"domain"`
		ExamID     string `json:"exam_id"`
		ExamCode   string `json:"exam_code"`
		Name       string `json:"name"`
		Gender     string `json:"gender"`
		ClassLabel string `json:"class_label"`
	}{
		Domain:   guestIdempotencyDomain,
		ExamID:   strings.ToLower(strings.TrimSpace(examID)),
		ExamCode: strings.ToLower(strings.TrimSpace(req.ExamCode)),
		Name:     strings.TrimSpace(req.Name),
		Gender:   strings.ToUpper(strings.TrimSpace(req.Gender)),
		// Fingerprint memakai raw trimmed label penuh. Pemotongan 120 rune
		// hanya untuk response; perbedaan setelah rune ke-120 tetap conflict.
		ClassLabel: strings.TrimSpace(req.ClassLabel),
	})
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(payload)
	return digest[:], nil
}

// deriveGuestStudentID membuat UUIDv8 kustom dari HMAC-SHA256 server. UUID
// client tidak pernah dibaca. Lookup replay berdasarkan key dilakukan sebelum
// derivasi sehingga rotasi secret tidak mengubah identitas yang sudah ada.
func deriveGuestStudentID(secret, examID, key string) (string, error) {
	if len([]byte(secret)) < 32 {
		return "", httpx.NewErr(http.StatusServiceUnavailable, "IDEMPOTENCY_SECRET_INVALID", "Server secret untuk idempotensi tamu tidak cukup kuat")
	}
	key, err := normalizeGuestIdempotencyKey(key)
	if err != nil {
		return "", err
	}
	examID = strings.ToLower(strings.TrimSpace(examID))
	if examID == "" {
		return "", errors.New("exam ID wajib ada untuk identitas tamu deterministik")
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(guestIdempotencyDomain + "\x00" + examID + "\x00" + key))
	digest := mac.Sum(nil)
	var id [16]byte
	copy(id[:], digest[:16])
	id[6] = (id[6] & 0x0f) | 0x80 // custom UUID version 8
	id[8] = (id[8] & 0x3f) | 0x80 // RFC 4122 variant
	encoded := hex.EncodeToString(id[:])
	return encoded[0:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:32], nil
}

func guestStudentCode(studentID string) string {
	// Pertahankan seluruh 128 bit UUID. Truncation 48 bit sebelumnya membuat
	// birthday collision pada UNIQUE global student_code terlalu mudah dan
	// dapat menghasilkan 409 palsu untuk key yang berbeda.
	compact := strings.ToUpper(strings.ReplaceAll(studentID, "-", ""))
	return "G-" + compact
}

// lockGuestReplayRecord mengunci baris student berdasarkan tenant+exam+key,
// bukan UUID client, exam code yang dapat sama lintas tenant, atau conflict INSERT.
func lockGuestReplayRecord(ctx context.Context, tx pgx.Tx, key, tenantID, examID string) (guestReplayRecord, bool, error) {
	var record guestReplayRecord
	err := tx.QueryRow(ctx, `
		SELECT s.id::text, s.tenant_id::text, COALESCE(s.guest_exam_id::text,''),
		       s.name, s.gender, s.is_guest, s.status,
		       (s.merged_into_id IS NOT NULL), s.guest_request_hash, s.guest_class_label
		FROM students s
		WHERE s.guest_idempotency_key=$1 AND s.tenant_id=$2 AND s.guest_exam_id=$3
		FOR UPDATE OF s`, key, tenantID, examID).Scan(
		&record.enrollment.StudentID, &record.enrollment.TenantID, &record.enrollment.ExamID,
		&record.enrollment.Name, &record.enrollment.Gender,
		&record.isGuest, &record.status, &record.merged,
		&record.requestHash, &record.enrollment.ClassLabel,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return record, false, nil
	}
	if err != nil {
		return record, false, err
	}
	// Lock participant secara terpisah; EXISTS tidak menahan DELETE konkuren.
	var participantTenantID string
	err = tx.QueryRow(ctx, `
		SELECT tenant_id::text FROM exam_participants
		WHERE exam_id=$1 AND student_id=$2 AND tenant_id=$3
		FOR UPDATE`, examID, record.enrollment.StudentID, record.enrollment.TenantID).Scan(&participantTenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		record.participant = false
		return record, true, nil
	}
	if err != nil {
		return record, false, err
	}
	record.participant = participantTenantID == record.enrollment.TenantID
	return record, true, nil
}

func verifyGuestReplay(record guestReplayRecord, req guestEnrollmentRequest, exam guestExamAuthorization, expectedHash []byte) error {
	classLabel := normalizeGuestClassLabel(req.ClassLabel)
	if !record.isGuest || len(record.requestHash) != sha256.Size ||
		subtle.ConstantTimeCompare(record.requestHash, expectedHash) != 1 ||
		record.enrollment.Name != strings.TrimSpace(req.Name) ||
		record.enrollment.Gender != strings.ToUpper(strings.TrimSpace(req.Gender)) ||
		record.enrollment.ClassLabel != classLabel {
		return guestIdempotencyConflict()
	}
	// Hash yang sama tetap tidak cukup bila tenant tidak cocok. Participant
	// dan direct assignment diverifikasi oleh examaccess pada helper berikutnya.
	if record.enrollment.TenantID != exam.TenantID || record.enrollment.ExamID != exam.ExamID {
		return guestIdempotencyConflict()
	}
	if record.status != "active" || record.merged {
		return httpx.NewErr(http.StatusForbidden, "STUDENT_INACTIVE", "Identitas tamu tidak aktif")
	}
	return nil
}

// verifyExistingGuestReplayTx memakai gate otoritatif yang sama dengan
// detail/start/media. LOCK SHARE menahan perubahan assignment sampai transaksi
// replay selesai; participant row sendiri sudah di-FOR UPDATE oleh lookup.
func verifyExistingGuestReplayTx(ctx context.Context, tx pgx.Tx, record guestReplayRecord, req guestEnrollmentRequest, exam guestExamAuthorization, expectedHash []byte) error {
	if err := verifyGuestReplay(record, req, exam, expectedHash); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE exam_assignments IN SHARE MODE`); err != nil {
		return err
	}
	return examaccess.EnsureStudentExam(ctx, tx,
		examaccess.Exam{ID: exam.ExamID, LoginMode: exam.LoginMode},
		examaccess.Student{ID: record.enrollment.StudentID, IsGuest: true})
}

// createIdempotentGuestEnrollmentTx menjaga validasi tenant/exam/assignment
// pada setiap retry. Participant hanya dibuat setelah INSERT student benar-benar
// mengembalikan UUID server. Conflict selalu diselesaikan dengan SELECT key dan
// verifikasi payload/tenant/participant, bukan dengan mempercayai UUID conflict.
func createIdempotentGuestEnrollmentTx(ctx context.Context, tx pgx.Tx, secret string, req guestEnrollmentRequest) (guestEnrollment, error) {
	var enrollment guestEnrollment
	key, err := normalizeGuestIdempotencyKey(req.Key)
	if err != nil {
		return enrollment, err
	}
	req.Key = key
	exam, err := validateGuestEnrollmentTx(ctx, tx, req.ExamCode, req.Token)
	if err != nil {
		return enrollment, err
	}
	expectedHash, err := guestRequestHash(req, exam.ExamID)
	if err != nil {
		return enrollment, err
	}

	record, found, err := lockGuestReplayRecord(ctx, tx, key, exam.TenantID, exam.ExamID)
	if err != nil {
		return enrollment, err
	}
	if found {
		if err := verifyExistingGuestReplayTx(ctx, tx, record, req, exam, expectedHash); err != nil {
			return enrollment, err
		}
		record.enrollment.Replayed = true
		return record.enrollment, nil
	}
	if exam.TenantStatus == "read_only" {
		return enrollment, guestEnrollmentReadOnlyError()
	}
	// Blanket restricted gate hanya untuk identitas baru. Existing guest yang
	// mempunyai direct assignment telah kembali lebih dulu melalui gate di atas.
	if err := ensureGuestAssignmentOpen(ctx, tx, exam.ExamID); err != nil {
		return enrollment, err
	}

	studentID, err := deriveGuestStudentID(secret, exam.ExamID, key)
	if err != nil {
		return enrollment, err
	}
	var insertedID string
	err = tx.QueryRow(ctx, `
		INSERT INTO students(
			id, tenant_id, student_code, name, gender, is_guest, status,
			guest_exam_id, guest_idempotency_key, guest_request_hash, guest_class_label
		) VALUES ($1,$2,$3,$4,$5,true,'active',$6,$7,$8,$9)
		ON CONFLICT DO NOTHING
		RETURNING id::text`,
		studentID, exam.TenantID, guestStudentCode(studentID), strings.TrimSpace(req.Name),
		strings.ToUpper(strings.TrimSpace(req.Gender)), exam.ExamID, key, expectedHash, normalizeGuestClassLabel(req.ClassLabel),
	).Scan(&insertedID)
	inserted := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return enrollment, err
	}
	if inserted {
		if insertedID != studentID {
			return enrollment, guestIdempotencyConflict()
		}
		tag, execErr := tx.Exec(ctx, `
			INSERT INTO exam_participants(tenant_id, exam_id, student_id)
			VALUES ($1,$2,$3)
			ON CONFLICT (exam_id,student_id) DO NOTHING`, exam.TenantID, exam.ExamID, studentID)
		if execErr != nil {
			return enrollment, execErr
		}
		if tag.RowsAffected() != 1 {
			return enrollment, guestIdempotencyConflict()
		}
	}

	// Baik INSERT baru maupun ON CONFLICT wajib melewati verifikasi row terkunci.
	record, found, err = lockGuestReplayRecord(ctx, tx, key, exam.TenantID, exam.ExamID)
	if err != nil {
		return enrollment, err
	}
	if !found {
		return enrollment, guestIdempotencyConflict()
	}
	if err := verifyExistingGuestReplayTx(ctx, tx, record, req, exam, expectedHash); err != nil {
		return enrollment, err
	}
	record.enrollment.Replayed = !inserted
	return record.enrollment, nil
}

func (m *Module) createIdempotentGuestStudent(ctx context.Context, req guestEnrollmentRequest) (guestEnrollment, error) {
	var enrollment guestEnrollment
	if m.a == nil || m.a.DB == nil {
		return enrollment, errors.New("database guest idempotency tidak tersedia")
	}
	secret := ""
	if m.a.Cfg != nil {
		secret = m.a.Cfg.JWTSecret
	}
	err := m.a.DB.WithAdminTx(ctx, func(tx pgx.Tx) error {
		var err error
		enrollment, err = createIdempotentGuestEnrollmentTx(ctx, tx, secret, req)
		return err
	})
	return enrollment, err
}
