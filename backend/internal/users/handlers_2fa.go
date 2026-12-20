package users

import (
	"encoding/base64"
	"net/http"
	"strings"
	"time"

	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/ctxinfo"
	"flowcbt/backend/internal/httpx"

	"github.com/skip2/go-qrcode"
)

// ---------- 2FA TOTP (RFC 6238) untuk akun staf ----------
// Alur: POST /auth/2fa/setup → pindai QR / masukkan secret → POST /auth/2fa/confirm
// dengan kode 6 digit → aktif + 10 kode cadangan (ditampilkan sekali, disimpan
// sebagai hash SHA256). Login dengan 2FA: POST /auth/login mengembalikan
// {requires_2fa, pre2fa_token}; lalu POST /auth/2fa/login {pre2fa_token, code}.

const pre2faTTL = 5 * time.Minute

func (m *Module) twofaStatus(w http.ResponseWriter, r *http.Request) {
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
			`UPDATE users SET totp_secret=$1, totp_enabled=false, totp_confirmed_at=NULL WHERE id=$2`, s, c.UserID); err != nil {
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

// confirm: verifikasi kode pertama → aktifkan + terbitkan kode cadangan.
func (m *Module) twofaConfirm(w http.ResponseWriter, r *http.Request) {
	var req codeReq
	if err := httpx.Decode(r, &req); err != nil {
		httpx.Error(w, err)
		return
	}
	if !m.a.RL.Allow("2fa:confirm:"+ctxinfo.UserID(r.Context()), 10) {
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
	if enabled {
		httpx.Error(w, httpx.NewErr(http.StatusConflict, "TOTP_ALREADY_ENABLED", "2FA sudah aktif"))
		return
	}
	if secret == nil || !auth.VerifyTOTP(*secret, req.Code) {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "CODE_INVALID", "Kode tidak cocok. Periksa jam perangkat Anda."))
		return
	}
	codes, hashes, err := m.generateBackupCodes()
	if err != nil {
		httpx.Error(w, err)
		return
	}
	if _, err := m.a.DB.Admin.Exec(r.Context(), `
		UPDATE users SET totp_enabled=true, totp_confirmed_at=now(), totp_backup_hashes=$1 WHERE id=$2`,
		hashes, c.UserID); err != nil {
		httpx.Error(w, err)
		return
	}
	httpx.OK(w, map[string]any{
		"enabled":      true,
		"backup_codes": codes, // ditampilkan sekali — simpan di pengelola password
	})
}

// disable: butuh password akun (lapis kedua saat 2FA aktif).
func (m *Module) twofaDisable(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Password string `json:"password" validate:"required"`
	}
	if err := httpx.Decode(r, &req); err != nil {
		httpx.Error(w, err)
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
		UPDATE users SET totp_secret=NULL, totp_enabled=false, totp_confirmed_at=NULL, totp_backup_hashes='{}'
		WHERE id=$1`, c.UserID); err != nil {
		httpx.Error(w, err)
		return
	}
	httpx.OK(w, map[string]string{"message": "2FA dinonaktifkan"})
}

// regenerate backup codes: butuh kode TOTP yang valid saat ini.
func (m *Module) twofaBackupRegenerate(w http.ResponseWriter, r *http.Request) {
	var req codeReq
	if err := httpx.Decode(r, &req); err != nil {
		httpx.Error(w, err)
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
	if err := httpx.Decode(r, &req); err != nil {
		httpx.Error(w, err)
		return
	}
	ip := httpx.ClientIP(r)
	if !m.a.RL.Allow("2fa:login:"+ip, 20) {
		httpx.Error(w, httpx.ErrRateLimited)
		return
	}
	claims, err := auth.VerifyAccessToken(m.a.Cfg.JWTSecret, req.Pre2FAToken)
	if err != nil || claims.Typ != "pre2fa" {
		httpx.Error(w, httpx.NewErr(http.StatusUnauthorized, "TOKEN_INVALID", "Sesi 2FA tidak valid atau kedaluwarsa. Ulangi login."))
		return
	}
	if !m.a.RL.Allow("2fa:login:acct:"+claims.UserID, 10) {
		httpx.Error(w, httpx.ErrRateLimited)
		return
	}
	var (
		id, tenantID, role, status, email string
		enabled                           bool
		secret                            *string
		backupHashes                      []string
		lockedUntil                       *time.Time
	)
	err = m.a.DB.Admin.QueryRow(r.Context(), `
		SELECT id, COALESCE(tenant_id::text,''), role, status, email,
		       totp_enabled, totp_secret, failed_locked_until, totp_backup_hashes
		FROM users WHERE id=$1`, claims.UserID).
		Scan(&id, &tenantID, &role, &status, &email, &enabled, &secret, &lockedUntil, &backupHashes)
	if err != nil {
		httpx.Error(w, httpx.NewErr(http.StatusUnauthorized, "TOKEN_INVALID", "Akun tidak ditemukan"))
		return
	}
	if lockedUntil != nil && lockedUntil.After(time.Now()) {
		httpx.Error(w, httpx.NewErr(http.StatusLocked, "ACCOUNT_LOCKED", "Akun terkunci sementara. Coba lagi nanti."))
		return
	}
	if !enabled || secret == nil {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "TOTP_NOT_ENABLED", "2FA tidak aktif untuk akun ini"))
		return
	}
	code := strings.ToUpper(strings.TrimSpace(req.Code))
	ok := auth.VerifyTOTP(*secret, code)
	if !ok && len(code) == 9 && code[4] == '-' {
		// kode cadangan: cocokkan hash lalu konsumsi (sekali pakai)
		h := auth.SHA256Hex(code)
		for _, bh := range backupHashes {
			if bh == h {
				ok = true
			}
		}
		if ok {
			_, _ = m.a.DB.Admin.Exec(r.Context(),
				`UPDATE users SET totp_backup_hashes = array_remove(totp_backup_hashes, $1) WHERE id=$2`, h, id)
		}
	}
	if !ok {
		httpx.Error(w, httpx.NewErr(http.StatusUnauthorized, "CODE_INVALID", "Kode tidak cocok"))
		return
	}
	_, _ = m.a.DB.Admin.Exec(r.Context(), `UPDATE users SET failed_attempts=0, failed_locked_until=NULL WHERE id=$1`, id)

	full := &auth.Claims{UserID: id, TenantID: tenantID, Role: role, Typ: "staff"}
	resp, err := m.issueTokens(r.Context(), id, r.Header.Get("User-Agent"), full)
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
