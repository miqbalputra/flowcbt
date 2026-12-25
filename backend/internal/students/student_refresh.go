package students

import (
	"context"
	"errors"
	"net/http"
	"time"

	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/httpmw"
	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
)

type studentRefreshResult struct {
	response         map[string]any
	apiErr           *httpx.APIError
	invalidateUserID string
}

func studentRefreshTokenInvalidError() *httpx.APIError {
	return httpx.NewErr(http.StatusUnauthorized, "TOKEN_INVALID", "Refresh token tidak valid atau kedaluwarsa")
}

func studentRefreshReuseError() *httpx.APIError {
	return httpx.NewErr(http.StatusUnauthorized, "TOKEN_REUSE_DETECTED", "Refresh token sudah digunakan; seluruh sesi siswa pada tenant dicabut")
}

// studentRefreshTx menjalankan read-lock, guarded revoke, family revoke bila
// reuse, INSERT RETURNING id, dan signing dalam SATU transaksi Admin. apiErr
// yang disertai invalidateUserID sengaja dikembalikan sebagai result nil error
// agar outer transaction COMMIT revokasi family sebelum response error dikirim.
func (m *Module) studentRefreshTx(ctx context.Context, exec studentSessionTokenExecer, rawToken, ua string) (studentRefreshResult, error) {
	var result studentRefreshResult
	if exec == nil || rawToken == "" {
		result.apiErr = studentRefreshTokenInvalidError()
		return result, nil
	}
	hash := auth.SHA256Hex(rawToken)
	// Read subjek tanpa lock hanya untuk menentukan row student yang harus
	// dikunci pertama. Token sendiri diverifikasi ulang setelah student lock.
	var userID, tenantID string
	err := exec.QueryRow(ctx, `
		SELECT user_id::text, COALESCE(tenant_id::text,'')
		FROM refresh_tokens WHERE token_hash=$1 AND typ='student'`, hash).Scan(&userID, &tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		result.apiErr = studentRefreshTokenInvalidError()
		return result, nil
	}
	if err != nil {
		return result, err
	}
	if userID == "" || tenantID == "" {
		result.apiErr = studentRefreshTokenInvalidError()
		return result, nil
	}
	if err := lockStudentForIssue(ctx, exec, userID, tenantID); err != nil {
		var apiErr *httpx.APIError
		if !errors.As(err, &apiErr) {
			return result, err
		}
		if revokeErr := revokeStudentRefreshTokens(ctx, exec, userID, tenantID); revokeErr != nil {
			return result, revokeErr
		}
		result.invalidateUserID = userID
		switch apiErr.Code {
		case "TENANT_SUSPENDED", "TENANT_NOT_FOUND", "TENANT_STATUS_INVALID":
			// Pertahankan error status tenant yang eksplisit; revokasi family
			// tetap commit tetapi tidak ada INSERT session pengganti.
			result.apiErr = apiErr
		default:
			result.apiErr = studentRefreshTokenInvalidError()
		}
		return result, nil
	}

	var (
		tokenID            int64
		tokenUserID, sid   string
		tokenTenantID      string
		revoked, unexpired bool
	)
	err = exec.QueryRow(ctx, `
		SELECT rt.id, rt.user_id::text, COALESCE(rt.sid, rt.user_id::text),
		       COALESCE(rt.tenant_id::text,''), rt.revoked, rt.expires_at > now()
		FROM refresh_tokens rt
		WHERE rt.token_hash=$1 AND rt.typ='student'
		FOR UPDATE`, hash).Scan(&tokenID, &tokenUserID, &sid, &tokenTenantID, &revoked, &unexpired)
	if errors.Is(err, pgx.ErrNoRows) {
		result.apiErr = studentRefreshTokenInvalidError()
		return result, nil
	}
	if err != nil {
		return result, err
	}
	if tokenUserID != userID || tokenTenantID != tenantID || sid != userID {
		result.apiErr = studentRefreshTokenInvalidError()
		return result, nil
	}

	// Family adalah seluruh token student pada user+tenant karena kebijakan
	// single-session memang hanya mengizinkan satu generasi aktif per family.
	revokeFamily := func() error {
		if err := revokeStudentRefreshTokens(ctx, exec, userID, tenantID); err != nil {
			return err
		}
		result.invalidateUserID = userID
		return nil
	}
	if revoked {
		if err := revokeFamily(); err != nil {
			return result, err
		}
		result.apiErr = studentRefreshReuseError()
		return result, nil
	}
	if !unexpired {
		result.apiErr = studentRefreshTokenInvalidError()
		return result, nil
	}
	tag, err := exec.Exec(ctx, `
		UPDATE refresh_tokens SET revoked=true
		WHERE id=$1 AND token_hash=$2 AND typ='student' AND revoked=false AND expires_at>now()`,
		tokenID, hash)
	if err != nil {
		return result, err
	}
	if tag.RowsAffected() != 1 {
		if err := revokeFamily(); err != nil {
			return result, err
		}
		result.apiErr = studentRefreshReuseError()
		return result, nil
	}

	raw, err := auth.RandomToken(32)
	if err != nil {
		return result, err
	}
	exp := time.Now().Add(m.a.Cfg.RefreshTokenTTL)
	claims := &auth.Claims{UserID: userID, TenantID: tenantID, Role: "student", Typ: "student", SID: userID}
	// tenant+student sudah dikunci sebelum refresh token; jangan kembali ke
	// lockStudentForIssue setelah token agar lock order tetap satu arah.
	access, err := m.insertStudentSessionTx(ctx, exec, claims, ua, raw, exp)
	if err != nil {
		return result, err
	}
	result.invalidateUserID = userID
	result.response = map[string]any{
		"access_token": access, "refresh_token": raw, "expires_at": exp, "token_type": "Bearer",
	}
	return result, nil
}

// refreshStudentSession adalah wrapper transaksional yang juga dipakai handler
// HTTP. Invalidasi dilakukan hanya setelah WithAdminTx berhasil COMMIT.
func (m *Module) refreshStudentSession(ctx context.Context, rawToken, ua string) (studentRefreshResult, error) {
	var result studentRefreshResult
	err := m.a.DB.WithAdminTx(ctx, func(tx pgx.Tx) error {
		var err error
		result, err = m.studentRefreshTx(ctx, tx, rawToken, ua)
		return err
	})
	if err == nil && result.invalidateUserID != "" {
		httpmw.InvalidateCurrentStatus(ctx, result.invalidateUserID, "student")
	}
	return result, err
}
