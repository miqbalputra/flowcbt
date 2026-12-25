package users

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/ctxinfo"
	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
	"github.com/skip2/go-qrcode"
)

// ---------- 2FA TOTP (RFC 6238) untuk akun staf ----------
// Alur: POST /auth/2fa/setup → pindai QR / masukkan secret → POST /auth/2fa/confirm
// dengan kode 6 digit → aktif + 10 kode cadangan (ditampilkan sekali, disimpan
// sebagai hash SHA256). Login dengan 2FA: POST /auth/login mengembalikan
// {requires_2fa, pre2fa_token}; lalu POST /auth/2fa/login {pre2fa_token, code}.

const pre2faTTL = 5 * time.Minute

func pre2FAPasswordBinding(passwordHash string) string {
	return auth.SHA256Hex(passwordHash)
}

func validPre2FAPasswordBinding(c *auth.Claims, currentPasswordHash string) bool {
	return c != nil && c.Typ == "pre2fa" && c.SID != "" &&
		subtle.ConstantTimeCompare([]byte(c.SID), []byte(pre2FAPasswordBinding(currentPasswordHash))) == 1
}

// requireActiveStaff menegakkan status akun pada seluruh endpoint pengelolaan
// 2FA, bukan hanya saat login.
func (m *Module) requireActiveStaff(w http.ResponseWriter, r *http.Request) bool {
	c := ctxinfo.Claims(r.Context())
	if c == nil {
		httpx.Error(w, httpx.ErrUnauthorized)
		return false
	}
	if c.Typ != "staff" {
		httpx.Error(w, httpx.ErrForbidden)
		return false
	}
	switch c.Role {
	case "owner", "teacher", "superadmin":
	default:
		httpx.Error(w, httpx.ErrForbidden)
		return false
	}
	var status string
	err := m.a.DB.Admin.QueryRow(r.Context(), `SELECT status FROM users WHERE id=$1`, c.UserID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.Error(w, httpx.ErrUnauthorized)
		return false
	}
	if err != nil {
		httpx.Error(w, err)
		return false
	}
	if apiErr := accountStatusError(status); apiErr != nil {
		httpx.Error(w, apiErr)
		return false
	}
	return true
}

func (m *Module) twofaStatus(w http.ResponseWriter, r *http.Request) {
	if !m.requireActiveStaff(w, r) {
		return
	}
	c := ctxinfo.Claims(r.Context())
	var enabled bool
	var confirmedAt *time.Time
	var n int
	err := m.a.DB.Admin.QueryRow(r.Context(),
		`SELECT totp_enabled, totp_confirmed_at, COALESCE(array_length(totp_backup_hashes,1),0)
		 FROM users WHERE id=$1`, c.UserID).Scan(&enabled, &confirmedAt, &n)
	if err != nil {
		httpx.Error(w, httpx.ErrNotFound)
		return
	}
	httpx.OK(w, map[string]any{"enabled": enabled, "confirmed_at": confirmedAt, "backup_codes_left": n})
}

// setup: buat (atau pakai lagi) secret pending + QR. Bila 2FA sudah aktif → 409.
func (m *Module) twofaSetup(w http.ResponseWriter, r *http.Request) {
	if !m.requireActiveStaff(w, r) {
		return
	}
	c := ctxinfo.Claims(r.Context())
	var email string
	var enabled bool
	var secret *string
	err := m.a.DB.Admin.QueryRow(r.Context(),
		`SELECT email, totp_enabled, totp_secret FROM users WHERE id=$1`, c.UserID).
		Scan(&email, &enabled, &secret)
	if err != nil {
		httpx.Error(w, httpx.ErrNotFound)
		return
	}
	if enabled {
		httpx.Error(w, httpx.NewErr(http.StatusConflict, "TOTP_ALREADY_ENABLED", "2FA sudah aktif. Nonaktifkan lebih dulu untuk mengatur ulang."))
		return
	}
	if secret == nil || *secret == "" {
		s, err := auth.NewTOTPSecret()
		if err != nil {
			httpx.Error(w, err)
			return
		}
		if _, err := m.a.DB.Admin.Exec(r.Context(),
			`UPDATE users SET totp_secret=$1, totp_enabled=false, totp_confirmed_at=NULL,
			 totp_confirm_key_hash=NULL, totp_confirm_request_hash=NULL, totp_confirm_secret_hash=NULL
			 WHERE id=$2`, s, c.UserID); err != nil {
			httpx.Error(w, err)
			return
		}
		secret = &s
	}
	uri := auth.TOTPProvisioningURI("FlowCBT", email, *secret)
	png, err := qrcode.Encode(uri, qrcode.Medium, 220)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	httpx.OK(w, map[string]any{
		"secret":      *secret,
		"otpauth_url": uri,
		"qr_data_url": "data:image/png;base64," + base64.StdEncoding.EncodeToString(png),
	})
}

type codeReq struct {
	Code string `json:"code" validate:"required"`
}

var totpConfirmKeyPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

const totpConfirmNilUUID = "00000000-0000-0000-0000-000000000000"

func normalizeTOTPConfirmKey(value string) (string, error) {
	key := strings.ToLower(strings.TrimSpace(value))
	if !totpConfirmKeyPattern.MatchString(key) || key == totpConfirmNilUUID {
		return "", httpx.NewErr(http.StatusBadRequest, "IDEMPOTENCY_KEY_INVALID", "Idempotency-Key 2FA harus berupa UUID non-nil")
	}
	return key, nil
}

func totpConfirmKeyFromRequest(r *http.Request) (string, error) {
	values := r.Header.Values("Idempotency-Key")
	if len(values) == 0 {
		// Legacy tanpa key tetap dapat confirm sekali; replay aman memerlukan key.
		return "", nil
	}
	if len(values) != 1 {
		return "", httpx.NewErr(http.StatusBadRequest, "IDEMPOTENCY_KEY_INVALID", "Hanya satu Idempotency-Key 2FA yang diizinkan")
	}
	return normalizeTOTPConfirmKey(values[0])
}

type totpConfirmMetadata struct {
	keyHash     string
	requestHash string
	secretHash  string
}

func totpConfirmHMAC(secret, domain string, parts ...string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(domain))
	for _, part := range parts {
		_, _ = mac.Write([]byte{0})
		_, _ = mac.Write([]byte(part))
	}
	return hex.EncodeToString(mac.Sum(nil))
}

func makeTOTPConfirmMetadata(secret, userID, key, code, totpSecret string) (totpConfirmMetadata, error) {
	var metadata totpConfirmMetadata
	if key == "" {
		return metadata, nil
	}
	if len([]byte(secret)) < 32 {
		return metadata, httpx.NewErr(http.StatusServiceUnavailable, "IDEMPOTENCY_SECRET_INVALID", "Server secret untuk replay 2FA tidak cukup kuat")
	}
	metadata.keyHash = totpConfirmHMAC(secret, "flowcbt/totp-confirm-key/v1", userID, key)
	metadata.requestHash = totpConfirmHMAC(secret, "flowcbt/totp-confirm-request/v1", userID, key, totpSecret, code)
	metadata.secretHash = totpConfirmHMAC(secret, "flowcbt/totp-confirm-secret/v1", userID, totpSecret)
	return metadata, nil
}

func totpConfirmConfigInvalidError() *httpx.APIError {
	return httpx.NewErr(http.StatusServiceUnavailable, "TOTP_CONFIG_INVALID", "Konfigurasi 2FA tidak lengkap. Hubungi dukungan.")
}

func totpConfirmReplayResponse() map[string]any {
	return map[string]any{
		"enabled": true, "replay": true, "confirm_status": "already_confirmed",
		"backup_codes": []string{}, "backup_codes_status": "not_recoverable",
		"message": "2FA sudah aktif. Kode cadangan dari respons awal tidak disimpan dan tidak dapat dipulihkan; jangan retry confirm. Gunakan regenerasi secara eksplisit bila diperlukan.",
	}
}

// twofaConfirmTx mengunci users row untuk seluruh verify+UPDATE. Metadata HMAC
// membuat retry setelah commit dapat dibedakan dari confirm baru tanpa menyimpan
// plaintext backup code. Backup code sendiri tetap hanya disimpan sebagai hash.
func (m *Module) twofaConfirmTx(ctx context.Context, tx authTx, userID, key, code string) (map[string]any, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, httpx.ErrUnauthorized
	}
	code = strings.TrimSpace(code)
	var err error
	if key != "" {
		key, err = normalizeTOTPConfirmKey(key)
		if err != nil {
			return nil, err
		}
	}
	var secret, status, storedKeyHash, storedRequestHash, storedSecretHash string
	var enabled bool
	var confirmedAt *time.Time
	err = tx.QueryRow(ctx, `
		SELECT COALESCE(totp_secret,''), totp_enabled, totp_confirmed_at, status,
		       COALESCE(totp_confirm_key_hash,''), COALESCE(totp_confirm_request_hash,''),
		       COALESCE(totp_confirm_secret_hash,'')
		FROM users WHERE id=$1 FOR UPDATE`, userID).Scan(
		&secret, &enabled, &confirmedAt, &status, &storedKeyHash, &storedRequestHash, &storedSecretHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, httpx.ErrUnauthorized
	}
	if err != nil {
		return nil, err
	}
	if apiErr := accountStatusError(status); apiErr != nil {
		return nil, apiErr
	}
	if enabled && (strings.TrimSpace(secret) == "" || confirmedAt == nil) {
		return nil, totpConfirmConfigInvalidError()
	}
	metadata, err := makeTOTPConfirmMetadata(m.a.Cfg.JWTSecret, userID, key, code, secret)
	if err != nil {
		return nil, err
	}
	if enabled {
		if key == "" || !sameSecret(storedKeyHash, metadata.keyHash) || !sameSecret(storedSecretHash, metadata.secretHash) {
			return nil, httpx.NewErr(http.StatusConflict, "TOTP_ALREADY_ENABLED", "2FA sudah aktif")
		}
		if !sameSecret(storedRequestHash, metadata.requestHash) {
			return nil, httpx.NewErr(http.StatusConflict, "IDEMPOTENCY_CONFLICT", "Idempotency-Key 2FA sudah dipakai untuk request berbeda")
		}
		return totpConfirmReplayResponse(), nil
	}
	if confirmedAt != nil {
		return nil, totpConfirmConfigInvalidError()
	}
	if strings.TrimSpace(secret) == "" || !auth.VerifyTOTP(secret, code) {
		return nil, httpx.NewErr(http.StatusBadRequest, "CODE_INVALID", "Kode tidak cocok. Periksa jam perangkat Anda.")
	}
	codes, hashes, err := m.generateBackupCodes()
	if err != nil {
		return nil, err
	}
	var keyHashArg, requestHashArg, secretHashArg any
	if key != "" {
		keyHashArg, requestHashArg, secretHashArg = metadata.keyHash, metadata.requestHash, metadata.secretHash
	}
	var updatedID string
	err = tx.QueryRow(ctx, `
		UPDATE users SET totp_enabled=true, totp_confirmed_at=now(), totp_backup_hashes=$1,
			totp_confirm_key_hash=$2, totp_confirm_request_hash=$3, totp_confirm_secret_hash=$4
		WHERE id=$5 AND totp_enabled=false AND totp_secret=$6 AND status='active'
		RETURNING id`, hashes, keyHashArg, requestHashArg, secretHashArg, userID, secret).Scan(&updatedID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, httpx.NewErr(http.StatusConflict, "TOTP_CONFIRM_CONFLICT", "Konfigurasi 2FA berubah; ulangi setup")
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"enabled": true, "replay": false, "confirm_status": "confirmed",
		"backup_codes": codes, "backup_codes_status": "returned_once",
		"message": "2FA aktif. Simpan kode cadangan sekarang; kode tidak dapat dipulihkan dari server.",
	}, nil
}

// confirm: verifikasi kode pertama → aktifkan + terbitkan kode cadangan sekali.
func (m *Module) twofaConfirm(w http.ResponseWriter, r *http.Request) {
	var req codeReq
	if err := m.decodeValidated(r, &req); err != nil {
		httpx.Error(w, err)
		return
	}
	key, err := totpConfirmKeyFromRequest(r)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	if !m.requireActiveStaff(w, r) {
		return
	}
	if !m.a.RL.Allow("2fa:confirm:"+ctxinfo.UserID(r.Context()), 10) {
		httpx.Error(w, httpx.ErrRateLimited)
		return
	}
	if m.a.DB == nil || m.a.DB.Admin == nil {
		httpx.Error(w, httpx.NewErr(http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "Konfirmasi 2FA belum dapat diproses"))
		return
	}
	c := ctxinfo.Claims(r.Context())
	var response map[string]any
	if err := m.a.DB.WithAdminTx(r.Context(), func(tx pgx.Tx) error {
		var err error
		response, err = m.twofaConfirmTx(r.Context(), tx, c.UserID, key, req.Code)
		return err
	}); err != nil {
		httpx.Error(w, err)
		return
	}
	httpx.OK(w, response)
}

// disable: butuh password akun (lapis kedua saat 2FA aktif).
func (m *Module) twofaDisable(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Password string `json:"password" validate:"required"`
	}
	if err := m.decodeValidated(r, &req); err != nil {
		httpx.Error(w, err)
		return
	}
	if !m.requireActiveStaff(w, r) {
		return
	}
	if !m.a.RL.Allow("2fa:disable:"+ctxinfo.UserID(r.Context()), 5) {
		httpx.Error(w, httpx.ErrRateLimited)
		return
	}
	c := ctxinfo.Claims(r.Context())
	var hash string
	if err := m.a.DB.Admin.QueryRow(r.Context(),
		`SELECT password_hash FROM users WHERE id=$1`, c.UserID).Scan(&hash); err != nil {
		httpx.Error(w, httpx.ErrNotFound)
		return
	}
	if !auth.VerifyPassword(req.Password, hash) {
		httpx.Error(w, httpx.NewErr(http.StatusUnauthorized, "INVALID_CREDENTIALS", "Password salah"))
		return
	}
	if _, err := m.a.DB.Admin.Exec(r.Context(), `
		UPDATE users SET totp_secret=NULL, totp_enabled=false, totp_confirmed_at=NULL, totp_backup_hashes='{}',
			totp_confirm_key_hash=NULL, totp_confirm_request_hash=NULL, totp_confirm_secret_hash=NULL
		WHERE id=$1`, c.UserID); err != nil {
		httpx.Error(w, err)
		return
	}
	httpx.OK(w, map[string]string{"message": "2FA dinonaktifkan"})
}

// regenerate backup codes: butuh kode TOTP yang valid saat ini.
func (m *Module) twofaBackupRegenerate(w http.ResponseWriter, r *http.Request) {
	var req codeReq
	if err := m.decodeValidated(r, &req); err != nil {
		httpx.Error(w, err)
		return
	}
	if !m.requireActiveStaff(w, r) {
		return
	}
	if !m.a.RL.Allow("2fa:regen:"+ctxinfo.UserID(r.Context()), 5) {
		httpx.Error(w, httpx.ErrRateLimited)
		return
	}
	c := ctxinfo.Claims(r.Context())
	var secret *string
	var enabled bool
	if err := m.a.DB.Admin.QueryRow(r.Context(),
		`SELECT totp_secret, totp_enabled FROM users WHERE id=$1`, c.UserID).Scan(&secret, &enabled); err != nil {
		httpx.Error(w, httpx.ErrNotFound)
		return
	}
	if !enabled || secret == nil || !auth.VerifyTOTP(*secret, req.Code) {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "CODE_INVALID", "2FA tidak aktif atau kode tidak cocok"))
		return
	}
	codes, hashes, err := m.generateBackupCodes()
	if err != nil {
		httpx.Error(w, err)
		return
	}
	if _, err := m.a.DB.Admin.Exec(r.Context(),
		`UPDATE users SET totp_backup_hashes=$1 WHERE id=$2`, hashes, c.UserID); err != nil {
		httpx.Error(w, err)
		return
	}
	httpx.OK(w, map[string]any{"backup_codes": codes})
}

func (m *Module) generateBackupCodes() ([]string, []string, error) {
	codes := make([]string, 0, 10)
	hashes := make([]string, 0, 10)
	for i := 0; i < 10; i++ {
		c, err := auth.NewBackupCode()
		if err != nil {
			return nil, nil, err
		}
		codes = append(codes, c)
		hashes = append(hashes, auth.SHA256Hex(strings.ToUpper(c)))
	}
	return codes, hashes, nil
}

// login2FA: tahap kedua login — tukar pre2fa_token + kode TOTP/cadangan
// menjadi sesi penuh.
func (m *Module) login2FA(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Pre2FAToken string `json:"pre2fa_token" validate:"required"`
		Code        string `json:"code" validate:"required"`
	}
	if err := m.decodeValidated(r, &req); err != nil {
		httpx.Error(w, err)
		return
	}
	ip := httpx.ClientIP(r)
	if !m.a.RL.Allow("2fa:login:"+ip, 20) {
		httpx.Error(w, httpx.ErrRateLimited)
		return
	}
	claims, err := auth.VerifyAccessToken(m.a.Cfg.JWTSecret, req.Pre2FAToken)
	if err != nil || claims == nil || claims.Typ != "pre2fa" {
		httpx.Error(w, httpx.NewErr(http.StatusUnauthorized, "TOKEN_INVALID", "Sesi 2FA tidak valid atau kedaluwarsa. Ulangi login."))
		return
	}
	if !m.a.RL.Allow("2fa:login:acct:"+claims.UserID, 10) {
		httpx.Error(w, httpx.ErrRateLimited)
		return
	}
	var (
		id, tenantID, role, status, email, passwordHash string
		enabled                                         bool
		secret                                          *string
		backupHashes                                    []string
		lockedUntil, confirmedAt                        *time.Time
	)
	err = m.a.DB.Admin.QueryRow(r.Context(), `
		SELECT id, COALESCE(tenant_id::text,''), role, status, email, password_hash,
		       totp_enabled, totp_secret, totp_confirmed_at, failed_locked_until, totp_backup_hashes
		FROM users WHERE id=$1`, claims.UserID).
		Scan(&id, &tenantID, &role, &status, &email, &passwordHash, &enabled, &secret, &confirmedAt, &lockedUntil, &backupHashes)
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.Error(w, httpx.NewErr(http.StatusUnauthorized, "TOKEN_INVALID", "Akun tidak ditemukan"))
		return
	}
	if err != nil {
		httpx.Error(w, err)
		return
	}
	if apiErr := accountStatusError(status); apiErr != nil {
		httpx.Error(w, apiErr)
		return
	}
	// SID pada pre2fa berisi hash dari password_hash saat login tahap pertama.
	// Reset/ubah password otomatis membuat token pra-2FA lama tidak dapat dipakai.
	if !validPre2FAPasswordBinding(claims, passwordHash) {
		httpx.Error(w, httpx.NewErr(http.StatusUnauthorized, "TOKEN_INVALID", "Sesi 2FA berubah. Ulangi login."))
		return
	}
	if lockedUntil != nil && lockedUntil.After(time.Now()) {
		httpx.Error(w, httpx.NewErr(http.StatusLocked, "ACCOUNT_LOCKED", "Akun terkunci sementara. Coba lagi nanti."))
		return
	}
	if !enabled || secret == nil || strings.TrimSpace(*secret) == "" || confirmedAt == nil {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "TOTP_NOT_ENABLED", "2FA tidak aktif atau konfigurasinya tidak lengkap"))
		return
	}
	code := strings.ToUpper(strings.TrimSpace(req.Code))
	ok := auth.VerifyTOTP(*secret, code)
	if !ok && len(code) == 9 && code[4] == '-' {
		// Kode cadangan dikonsumsi dengan UPDATE ber-Guard ANY. Dua request
		// konkuren tidak boleh sama-sama berhasil memakai kode yang sama.
		h := auth.SHA256Hex(code)
		for _, bh := range backupHashes {
			if subtle.ConstantTimeCompare([]byte(bh), []byte(h)) != 1 {
				continue
			}
			tag, execErr := m.a.DB.Admin.Exec(r.Context(), `
				UPDATE users SET totp_backup_hashes=array_remove(totp_backup_hashes, $2)
				WHERE id=$1 AND $2=ANY(totp_backup_hashes)`, id, h)
			if execErr != nil {
				httpx.Error(w, execErr)
				return
			}
			ok = tag.RowsAffected() == 1
			break
		}
	}
	if !ok {
		httpx.Error(w, httpx.NewErr(http.StatusUnauthorized, "CODE_INVALID", "Kode tidak cocok"))
		return
	}
	if _, err := m.a.DB.Admin.Exec(r.Context(), `UPDATE users SET failed_attempts=0, failed_locked_until=NULL WHERE id=$1`, id); err != nil {
		httpx.Error(w, err)
		return
	}

	full := &auth.Claims{UserID: id, TenantID: tenantID, Role: role, Typ: "staff"}
	expected := staffIssueExpectation{
		Purpose: staffIssuePre2FA, PasswordHash: passwordHash, Role: role, TenantID: tenantID,
		Pre2FASID: claims.SID, TOTPSecret: *secret,
	}
	resp, err := m.issueTokens(r.Context(), id, r.Header.Get("User-Agent"), full, expected)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	if rt, ok2 := resp["refresh_token"].(string); ok2 && rt != "" {
		m.setRTCookie(w, rt, m.a.Cfg.RefreshTokenTTL)
	}
	delete(resp, "refresh_token")
	resp["refresh_in_cookie"] = true
	resp["user"] = map[string]any{"id": id, "name": email2name(email), "email": email, "role": role, "tenant_id": tenantID}
	httpx.OK(w, resp)
}
