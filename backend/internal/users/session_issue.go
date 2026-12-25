package users

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"
	"time"

	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type staffIssuePurpose uint8

const (
	staffIssuePassword staffIssuePurpose = iota
	staffIssueRefresh
	staffIssuePre2FA
)

// staffIssueExpectation adalah kredensial yang benar-benar diverifikasi sebelum
// handler memulai transaksi issuance. issueTx wajib membuktikan semuanya masih
// berlaku setelah acquire row lock, bukan mempercayai read sebelumnya.
type staffIssueExpectation struct {
	Purpose          staffIssuePurpose
	PasswordHash     string
	Role             string
	TenantID         string
	Pre2FASID        string
	TOTPSecret       string
	RefreshTokenID   int64
	RefreshTokenHash string
}

type staffSessionTokenExecer interface {
	Exec(ctx context.Context, sql string, args ...any) (commandTag pgconn.CommandTag, err error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type staffCurrentUser struct {
	passwordHash string
	status       string
	role         string
	tenantID     string
	totpEnabled  bool
	totpSecret   string
	confirmedAt  *time.Time
}

func staffCredentialsChangedError() *httpx.APIError {
	return httpx.NewErr(http.StatusUnauthorized, "CREDENTIALS_CHANGED", "Kredensial akun berubah; ulangi login")
}

func staffTokenInvalidError() *httpx.APIError {
	return httpx.NewErr(http.StatusUnauthorized, "TOKEN_INVALID", "Sesi atau refresh token tidak valid; ulangi login")
}

func sameSecret(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func lockTenantForStaffIssue(ctx context.Context, exec staffSessionTokenExecer, tenantID string) error {
	if strings.TrimSpace(tenantID) == "" {
		return httpx.NewErr(http.StatusForbidden, "TENANT_NOT_FOUND", "Tenant sesi staf tidak ditemukan")
	}
	var status string
	err := exec.QueryRow(ctx, `SELECT status FROM tenants WHERE id=$1 FOR SHARE`, tenantID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return httpx.NewErr(http.StatusForbidden, "TENANT_NOT_FOUND", "Tenant sesi staf tidak ditemukan")
	}
	if err != nil {
		return err
	}
	switch status {
	case "active", "read_only":
		return nil
	case "suspended":
		return httpx.NewErr(http.StatusForbidden, "TENANT_SUSPENDED", "Tenant ditangguhkan; sesi staf tidak dapat diterbitkan")
	default:
		return httpx.NewErr(http.StatusForbidden, "TENANT_STATUS_INVALID", "Status tenant tidak valid")
	}
}

// lockAndValidateStaffIssue mengunci tenant SHARE lalu users row sampai
// transaksi outer commit/rollback. SHARE memblokir UPDATE status/suspend tetapi
// tetap kompatibel antar issuance dan FK; UPDATE password/reset/2FA pada user
// yang sama terserialisasi dengan revoke+INSERT session.
func lockAndValidateStaffIssue(ctx context.Context, exec staffSessionTokenExecer, userID string, claims *auth.Claims, expected staffIssueExpectation) error {
	if exec == nil || strings.TrimSpace(userID) == "" || claims == nil || claims.Typ != "staff" ||
		claims.UserID != userID || expected.PasswordHash == "" || expected.Role == "" ||
		claims.Role != expected.Role || claims.TenantID != expected.TenantID {
		return staffCredentialsChangedError()
	}
	if (expected.RefreshTokenID == 0) != (expected.RefreshTokenHash == "") {
		return staffTokenInvalidError()
	}
	if expected.TenantID == "" && expected.Role != "superadmin" {
		return staffCredentialsChangedError()
	}
	// Superadmin platform tanpa tenant melewati lock tenant; semua role lain
	// wajib mempunyai tenant yang masih ada dan berstatus active/read_only.
	if expected.TenantID != "" {
		if err := lockTenantForStaffIssue(ctx, exec, expected.TenantID); err != nil {
			return err
		}
	}

	var current staffCurrentUser
	err := exec.QueryRow(ctx, `
		SELECT password_hash, status, role, COALESCE(tenant_id::text,''),
		       totp_enabled, COALESCE(totp_secret,''), totp_confirmed_at
		FROM users WHERE id=$1 FOR UPDATE`, userID).Scan(
		&current.passwordHash, &current.status, &current.role, &current.tenantID,
		&current.totpEnabled, &current.totpSecret, &current.confirmedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return staffCredentialsChangedError()
	}
	if err != nil {
		return err
	}
	if !sameSecret(current.passwordHash, expected.PasswordHash) ||
		current.role != expected.Role || current.tenantID != expected.TenantID {
		return staffCredentialsChangedError()
	}
	if apiErr := accountStatusError(current.status); apiErr != nil {
		return apiErr
	}

	switch expected.Purpose {
	case staffIssuePassword:
		// Jika 2FA diaktifkan setelah read login, jangan turunkan sesi penuh
		// hanya dari password yang sudah diverifikasi sebelum race.
		if current.totpEnabled {
			return httpx.NewErr(http.StatusForbidden, "TOTP_REQUIRED", "2FA baru diaktifkan; ulangi login")
		}
	case staffIssueRefresh:
		// Refresh sudah merupakan sesi penuh. Password hash tetap divalidasi
		// agar reset/ubah password tidak dapat diikuti issuance kredensial lama.
	case staffIssuePre2FA:
		if expected.Pre2FASID == "" || !current.totpEnabled || current.confirmedAt == nil ||
			strings.TrimSpace(current.totpSecret) == "" || !sameSecret(current.totpSecret, expected.TOTPSecret) {
			return staffTokenInvalidError()
		}
		pre := &auth.Claims{Typ: "pre2fa", SID: expected.Pre2FASID}
		if !validPre2FAPasswordBinding(pre, current.passwordHash) {
			return staffTokenInvalidError()
		}
	default:
		return staffCredentialsChangedError()
	}
	return nil
}

// lockStaffRefreshToken dipanggil SETELAH user lock. Reset juga mengunci user
// sebelum revoke refresh_tokens, sehingga lock order konsisten user -> token.
func lockStaffRefreshToken(ctx context.Context, exec staffSessionTokenExecer, userID string, expected staffIssueExpectation) error {
	if expected.RefreshTokenID == 0 {
		return nil
	}
	var tokenUserID string
	var revoked, unexpired bool
	err := exec.QueryRow(ctx, `
		SELECT user_id::text, revoked, expires_at > now() FROM refresh_tokens
		WHERE id=$1 AND token_hash=$2 AND typ='staff' FOR UPDATE`,
		expected.RefreshTokenID, expected.RefreshTokenHash).Scan(&tokenUserID, &revoked, &unexpired)
	if errors.Is(err, pgx.ErrNoRows) {
		return staffTokenInvalidError()
	}
	if err != nil {
		return err
	}
	if tokenUserID != userID || revoked || !unexpired {
		return staffTokenInvalidError()
	}
	tag, err := exec.Exec(ctx, `
		UPDATE refresh_tokens SET revoked=true
		WHERE id=$1 AND token_hash=$2 AND typ='staff' AND revoked=false AND expires_at>now()`,
		expected.RefreshTokenID, expected.RefreshTokenHash)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return staffTokenInvalidError()
	}
	return nil
}
