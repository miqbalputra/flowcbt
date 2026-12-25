package students

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
)

type guestEnrollment struct {
	StudentID  string
	TenantID   string
	ExamID     string
	Name       string
	Gender     string
	ClassLabel string
	Replayed   bool
}

// withLegacyGuestIdentity memastikan response client tanpa Idempotency-Key
// tetap memuat identitas request, bukan zero value dari helper enrollment.
func withLegacyGuestIdentity(enrollment guestEnrollment, name, gender, classLabel string) guestEnrollment {
	enrollment.Name = name
	enrollment.Gender = gender
	enrollment.ClassLabel = classLabel
	return enrollment
}

func guestStudentResponse(enrollment guestEnrollment) map[string]any {
	return map[string]any{
		"id": enrollment.StudentID, "name": enrollment.Name,
		"class_name": enrollment.ClassLabel, "is_guest": true,
		"exam_id": enrollment.ExamID, "tenant_id": enrollment.TenantID,
	}
}

type guestExamAuthorization struct {
	ExamID           string
	TenantID         string
	LoginMode        string
	GuestNISRequired bool
	TenantStatus     string
}

func guestTokenInvalidError() *httpx.APIError {
	return httpx.NewErr(http.StatusUnauthorized, "TOKEN_INVALID", "Kode ujian/token salah atau ujian tidak sedang buka")
}

// validateGuestEnrollmentTx mengunci exam dan tenant sampai transaksi outer
// selesai. FOR SHARE (bukan KEY SHARE) memblokir UPDATE status/unpublish,
// sementara tetap kompatibel antar issuance dan dengan FK KEY SHARE refresh token.
// Status tenant dibaca SETELAH lock sehingga suspend/read_only yang commit lebih
// dulu selalu terlihat sebelum student/participant ditulis.
func validateGuestEnrollmentTx(ctx context.Context, tx pgx.Tx, examCode, token string) (guestExamAuthorization, error) {
	var exam guestExamAuthorization
	examCode = strings.TrimSpace(examCode)
	token = strings.TrimSpace(token)
	if examCode == "" || token == "" {
		return exam, guestTokenInvalidError()
	}
	err := tx.QueryRow(ctx, `
		SELECT e.id::text, e.tenant_id::text, e.login_mode, e.guest_nis_required, t.status
		FROM exams e
		JOIN tenants t ON t.id=e.tenant_id
		WHERE lower(e.exam_code)=lower($1) AND lower(e.token)=lower($2)
		  AND e.status='published' AND e.token_active AND NOT e.paused
		  AND now() >= e.open_at AND now() <= e.close_at
		ORDER BY e.created_at DESC LIMIT 1
		FOR SHARE OF e, t`, examCode, token).Scan(
		&exam.ExamID, &exam.TenantID, &exam.LoginMode, &exam.GuestNISRequired, &exam.TenantStatus,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return exam, guestTokenInvalidError()
	}
	if err != nil {
		return exam, err
	}
	switch exam.TenantStatus {
	case "active", "read_only":
		// SHARE mengizinkan replay/issuance read-only berjalan bersama session
		// lain dan kompatibel dengan FK KEY SHARE, tetapi memblokir UPDATE
		// status exam/tenant. Caller enrollment baru tetap menolak read_only.
	case "suspended":
		return exam, httpx.NewErr(http.StatusForbidden, "TENANT_SUSPENDED", "Tenant ditangguhkan; enrollment tamu ditolak")
	default:
		return exam, httpx.NewErr(http.StatusForbidden, "TENANT_STATUS_INVALID", "Status tenant tidak valid")
	}
	if exam.LoginMode == "account" {
		return exam, httpx.NewErr(http.StatusForbidden, "GUEST_NOT_ALLOWED", "Ujian ini hanya untuk siswa dengan akun")
	}
	if exam.GuestNISRequired {
		return exam, httpx.NewErr(http.StatusForbidden, "ACCOUNT_LOGIN_REQUIRED", "Ujian ini memerlukan login akun siswa; sesi tamu anonim tidak tersedia")
	}
	return exam, nil
}

func guestEnrollmentReadOnlyError() *httpx.APIError {
	return httpx.NewErr(http.StatusForbidden, "TENANT_READ_ONLY", "Tenant dalam mode baca-saja; enrollment tamu baru ditolak")
}

// createGuestEnrollmentTx memvalidasi otorisasi publik dan tenant dalam
// transaksi yang sama dengan gate assignment serta INSERT student+participant.
func createGuestEnrollmentTx(ctx context.Context, tx pgx.Tx, examCode, token, name, gender string) (guestEnrollment, error) {
	var enrollment guestEnrollment
	exam, err := validateGuestEnrollmentTx(ctx, tx, examCode, token)
	if err != nil {
		return enrollment, err
	}
	if exam.TenantStatus == "read_only" {
		return enrollment, guestEnrollmentReadOnlyError()
	}
	studentID, err := createGuestStudentTx(ctx, tx, exam.TenantID, exam.ExamID, name, gender)
	if err != nil {
		return enrollment, err
	}
	return guestEnrollment{StudentID: studentID, TenantID: exam.TenantID, ExamID: exam.ExamID, Name: name, Gender: gender}, nil
}

// createGuestStudent mempertahankan nama helper lama tetapi kini selalu
// memvalidasi exam+tenant di dalam transaksi enrollment, bukan dari prelookup.
func (m *Module) createGuestStudent(ctx context.Context, examCode, token, name, gender string) (guestEnrollment, error) {
	var enrollment guestEnrollment
	err := m.a.DB.WithAdminTx(ctx, func(tx pgx.Tx) error {
		var err error
		enrollment, err = createGuestEnrollmentTx(ctx, tx, examCode, token, name, gender)
		return err
	})
	return enrollment, err
}
