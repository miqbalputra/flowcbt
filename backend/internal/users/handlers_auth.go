package users

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"flowcbt/backend/internal/app"
	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/ctxinfo"
	"flowcbt/backend/internal/httpmw"
	"flowcbt/backend/internal/httpx"
	"flowcbt/backend/internal/mailq"

	"github.com/go-chi/chi/v5"
	"github.com/go-playground/validator/v10"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type Module struct{ a *app.App }

func Init(a *app.App) *Module { return &Module{a: a} }

// Routes dipasang di bawah /api/v1.
func (m *Module) Routes(r chi.Router) {
	r.Route("/auth", func(r chi.Router) {
		r.Post("/register", m.register)
		r.Post("/login", m.login)
		r.Post("/refresh", m.refresh)
		r.Post("/verify-email", m.verifyEmail)
		r.Post("/forgot-password", m.forgotPassword)
		r.Post("/reset-password", m.resetPassword)
		r.Post("/2fa/login", m.login2FA)
		// Logout sengaja publik: access expired tidak boleh menghalangi
		// revokasi refresh cookie/body. Handler memvalidasi CSRF+credential.
		r.Post("/logout", m.logout)

		r.Group(func(r chi.Router) {
			r.Use(httpmw.RequireAuth(m.a.Cfg.JWTSecret, "owner", "teacher", "superadmin"))
			r.Use(httpmw.RequireRole("owner", "teacher", "superadmin"))
			r.Get("/me", m.me)
			r.Put("/me", m.updateMe)
			r.Post("/change-email", m.changeEmail)

			// 2FA di-mount bersama enforcement pada login/login2FA; tidak lagi
			// menjadi handler dorman yang pura-pura melindungi akun.
			r.Get("/2fa/status", m.twofaStatus)
			r.Post("/2fa/setup", m.twofaSetup)
			r.Post("/2fa/confirm", m.twofaConfirm)
			r.Post("/2fa/disable", m.twofaDisable)
			r.Post("/2fa/backup-codes", m.twofaBackupRegenerate)
		})
	})
}

// decodeValidated selalu menjalankan validator setelah decoding JSON.
func (m *Module) decodeValidated(r *http.Request, dst any) error {
	if err := httpx.Decode(r, dst); err != nil {
		return err
	}
	if err := m.a.V.Struct(dst); err != nil {
		return &httpx.APIError{Status: http.StatusBadRequest, Code: "VALIDATION", Message: "Validasi gagal", Details: validationDetails(err)}
	}
	return nil
}

// actionURLWithContext membentuk tautan frontend bila PUBLIC_BASE_URL tersedia.
// Context kosong mempertahankan format legacy path?token=... secara exact.
func (m *Module) actionURLWithContext(path, token, contextName string) string {
	if m.a == nil || m.a.Cfg == nil {
		return ""
	}
	base := strings.TrimRight(strings.TrimSpace(m.a.Cfg.PublicBaseURL), "/")
	if base == "" {
		return ""
	}
	query := url.Values{}
	if contextName != "" {
		query.Set("context", contextName)
	}
	query.Set("token", token)
	return base + path + "?" + query.Encode()
}

// actionURL membentuk tautan frontend bila PUBLIC_BASE_URL tersedia. Token
// tetap disertakan di body email agar alur manual tetap dapat dipakai.
func (m *Module) actionURL(path, token string) string {
	return m.actionURLWithContext(path, token, "")
}

func (m *Module) actionEmailBodyWithContext(action, path, token, validity, contextName string) string {
	body := action
	if link := m.actionURLWithContext(path, token, contextName); link != "" {
		body += "\n\nBuka tautan: " + link
	}
	body += "\n\nToken: " + token + "\n" + validity
	return body
}

func (m *Module) actionEmailBody(action, path, token, validity string) string {
	return m.actionEmailBodyWithContext(action, path, token, validity, "")
}

// authTx adalah transaksi auth yang juga dapat menerima job email atomik.
type authTx interface {
	mailq.Execer
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func revokeStaffSessions(ctx context.Context, ex mailq.Execer, userID string) error {
	if ex == nil || strings.TrimSpace(userID) == "" {
		return errors.New("revokasi sesi staf memerlukan eksekutor dan user ID")
	}
	_, err := ex.Exec(ctx, `
		UPDATE refresh_tokens SET revoked=true
		WHERE user_id=$1 AND typ='staff' AND revoked=false`, userID)
	return err
}

// accountStatusError gagal tertutup untuk status apa pun selain active.
func accountStatusError(status string) *httpx.APIError {
	switch status {
	case "active":
		return nil
	case "suspended":
		return httpx.NewErr(http.StatusForbidden, "ACCOUNT_SUSPENDED", "Akun ditangguhkan. Hubungi dukungan.")
	default:
		return httpx.NewErr(http.StatusForbidden, "ACCOUNT_PENDING", "Akun belum aktif. Verifikasi email diperlukan.")
	}
}

// ---- Admin/Guru ----

type registerReq struct {
	FullName    string `json:"full_name" validate:"required,min=3"`
	Email       string `json:"email" validate:"required,email"`
	Phone       string `json:"phone"`
	Password    string `json:"password" validate:"required,min=8"`
	SchoolName  string `json:"school_name" validate:"required,min=3"`
	SchoolLevel string `json:"school_level" validate:"required"`
}

func (m *Module) register(w http.ResponseWriter, r *http.Request) {
	var req registerReq
	if err := m.decodeValidated(r, &req); err != nil {
		httpx.Error(w, err)
		return
	}
	if !m.a.RL.Allow("register:"+httpx.ClientIP(r), 6) {
		httpx.Error(w, httpx.ErrRateLimited)
		return
	}
	email := normalEmail(req.Email)
	fullName := strings.TrimSpace(req.FullName)
	schoolName := strings.TrimSpace(req.SchoolName)

	var tenantID, userID, verifyToken string
	// Tenant, user, token hash, dan job email dibuat dalam satu transaksi.
	err := m.a.DB.WithAdminTx(r.Context(), func(tx pgx.Tx) error {
		var dupe int
		if err := tx.QueryRow(r.Context(),
			`SELECT COUNT(1) FROM users WHERE lower(email)=$1`, email).Scan(&dupe); err != nil {
			return err
		}
		if dupe > 0 {
			return httpx.NewErr(http.StatusConflict, "EMAIL_TAKEN", "Email sudah terdaftar")
		}
		var dupeTenant int
		if err := tx.QueryRow(r.Context(),
			`SELECT COUNT(1) FROM tenants WHERE lower(name)=lower($1)`, schoolName).Scan(&dupeTenant); err != nil {
			return err
		}
		if dupeTenant > 0 {
			return httpx.NewErr(http.StatusConflict, "SCHOOL_TAKEN", "Nama lembaga sudah terdaftar")
		}
		hash, err := auth.HashPassword(req.Password)
		if err != nil {
			return err
		}
		verifyToken, err = auth.RandomToken(24)
		if err != nil {
			return err
		}
		err = tx.QueryRow(r.Context(), `
			INSERT INTO tenants(name, school_level, status, trial_ends_at)
			VALUES ($1,$2,'active', now() + interval '14 days')
			RETURNING id`, schoolName, req.SchoolLevel).Scan(&tenantID)
		if err != nil {
			return err
		}
		if err := tx.QueryRow(r.Context(), `
			INSERT INTO users(tenant_id, name, email, phone, password_hash, role, status, email_verify_token)
			VALUES ($1,$2,$3,$4,$5,'owner','pending_verification',$6)
			RETURNING id`,
			tenantID, fullName, email, strings.TrimSpace(req.Phone), hash, auth.SHA256Hex(verifyToken)).Scan(&userID); err != nil {
			return err
		}
		body := m.actionEmailBody("Verifikasi email untuk mengaktifkan akun FlowCBT Anda.", "/register", verifyToken,
			"Token verifikasi ini hanya boleh dipakai satu kali.")
		return mailq.Enqueue(r.Context(), tx, tenantID, email, "Verifikasi email FlowCBT", body)
	})
	if err != nil {
		httpx.Error(w, err)
		return
	}
	// Trial otomatis saat registrasi (PRD 3.1).
	_, _ = m.a.DB.Admin.Exec(r.Context(), `
		INSERT INTO subscriptions(tenant_id, plan_id, kind, starts_at, ends_at, status)
		SELECT $1, id, 'trial', now(), now() + interval '14 days', 'active'
		FROM plans WHERE code='free_trial'`, tenantID)

	resp := map[string]any{"message": "Registrasi berhasil. Silakan verifikasi email Anda.", "data": map[string]any{}}
	if m.a.Cfg.Env == "development" {
		// Kompatibilitas lokal; production tidak pernah mengembalikan token.
		resp["data"] = map[string]any{"verify_token": verifyToken}
	}
	httpx.Created(w, resp)
}

type loginReq struct {
	Email    string `json:"email" validate:"required,email"`
	Password string `json:"password" validate:"required"`
}

func (m *Module) login(w http.ResponseWriter, r *http.Request) {
	var req loginReq
	if err := m.decodeValidated(r, &req); err != nil {
		httpx.Error(w, err)
		return
	}
	ip := httpx.ClientIP(r)
	email := normalEmail(req.Email)
	if !m.a.RL.Allow("login:"+ip, 20) || !m.a.RL.Allow("login:acct:"+email, 10) {
		httpx.Error(w, httpx.ErrRateLimited)
		return
	}
	var (
		id, tenantID, hash, status, role string
		lockedUntil, totpConfirmedAt     *time.Time
		totpEnabled                      bool
		totpSecret                       *string
	)
	err := m.a.DB.Admin.QueryRow(r.Context(), `
		SELECT id, COALESCE(tenant_id::text,''), password_hash, role, status,
		       totp_enabled, totp_secret, totp_confirmed_at, failed_locked_until
		FROM users WHERE lower(email)=$1`, email).
		Scan(&id, &tenantID, &hash, &role, &status, &totpEnabled, &totpSecret, &totpConfirmedAt, &lockedUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.Error(w, httpx.NewErr(http.StatusUnauthorized, "INVALID_CREDENTIALS", "Email atau password salah"))
		return
	}
	if err != nil {
		httpx.Error(w, err)
		return
	}
	if lockedUntil != nil && lockedUntil.After(time.Now()) {
		httpx.Error(w, httpx.NewErr(http.StatusLocked, "ACCOUNT_LOCKED", "Akun terkunci sementara akibat percobaan gagal berulang. Coba lagi nanti."))
		return
	}
	if !auth.VerifyPassword(req.Password, hash) {
		_, _ = m.a.DB.Admin.Exec(r.Context(), `
			UPDATE users SET failed_attempts = failed_attempts + 1,
			failed_locked_until = CASE WHEN failed_attempts + 1 >= 10 THEN now() + interval '15 minutes' ELSE failed_locked_until END
			WHERE id=$1`, id)
		httpx.Error(w, httpx.NewErr(http.StatusUnauthorized, "INVALID_CREDENTIALS", "Email atau password salah"))
		return
	}
	// Status diperiksa setelah password agar tidak menjadi oracle enumerasi.
	if apiErr := accountStatusError(status); apiErr != nil {
		httpx.Error(w, apiErr)
		return
	}
	_, _ = m.a.DB.Admin.Exec(r.Context(), `UPDATE users SET failed_attempts=0, failed_locked_until=NULL WHERE id=$1`, id)

	if totpEnabled {
		// Enabled tanpa secret/konfirmasi adalah konfigurasi rusak: fail-closed,
		// jangan pernah turun ke sesi penuh hanya dengan password.
		if totpSecret == nil || strings.TrimSpace(*totpSecret) == "" || totpConfirmedAt == nil {
			httpx.Error(w, httpx.NewErr(http.StatusServiceUnavailable, "TOTP_CONFIG_INVALID", "Konfigurasi 2FA tidak lengkap. Hubungi dukungan."))
			return
		}
		pre := &auth.Claims{
			UserID: id, TenantID: tenantID, Role: role, Typ: "pre2fa",
			// Mengikat token pra-2FA ke versi password; reset password membuatnya invalid.
			SID: pre2FAPasswordBinding(hash),
		}
		preToken, err := auth.SignAccessToken(m.a.Cfg.JWTSecret, pre, pre2faTTL)
		if err != nil {
			httpx.Error(w, err)
			return
		}
		httpx.OK(w, map[string]any{
			"requires_2fa": true,
			"pre2fa_token": preToken,
			"expires_in":   int(pre2faTTL.Seconds()),
		})
		return
	}

	claims := &auth.Claims{UserID: id, TenantID: tenantID, Role: role, Typ: "staff"}
	expected := staffIssueExpectation{
		Purpose: staffIssuePassword, PasswordHash: hash, Role: role, TenantID: tenantID,
	}
	resp, err := m.issueTokens(r.Context(), id, r.Header.Get("User-Agent"), claims, expected)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	// Refresh token hanya hidup di cookie httpOnly.
	if rt, ok := resp["refresh_token"].(string); ok && rt != "" {
		m.setRTCookie(w, rt, m.a.Cfg.RefreshTokenTTL)
	}
	delete(resp, "refresh_token")
	resp["refresh_in_cookie"] = true
	resp["user"] = map[string]any{"id": id, "name": email2name(email), "email": email, "role": role, "tenant_id": tenantID}
	httpx.OK(w, resp)
}

type refreshReq struct {
	// Opsional: FE lama mengirim body; FE baru cukup memakai cookie httpOnly.
	RefreshToken string `json:"refresh_token"`
}

// rtCookie — cookie httpOnly pembawa refresh token staf. Path dibatasi ke
// /api/v1/auth sehingga tidak terkirim ke endpoint lain; HttpOnly menutup
// akses JS (XSS tak bisa mencuri token refresh 30-hari). Flag Secure
// otomatis bila PUBLIC_BASE_URL https:// (VPS ujicoba masih http://IP).
func (m *Module) rtCookie(name, value string, maxAge int) *http.Cookie {
	c := &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/api/v1/auth",
		MaxAge:   maxAge,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	}
	if base := m.a.Cfg.PublicBaseURL; strings.HasPrefix(strings.ToLower(base), "https://") {
		c.Secure = true
	}
	if maxAge < 0 {
		c.Expires = time.Unix(1, 0)
	}
	return c
}

// setRTCookie kirim cookie refresh baru.
func (m *Module) setRTCookie(w http.ResponseWriter, value string, ttl time.Duration) {
	http.SetCookie(w, m.rtCookie("flowcbt_rt", value, int(ttl.Seconds())))
}

// clearRTCookie hapus cookie refresh (logout).
func (m *Module) clearRTCookie(w http.ResponseWriter) {
	http.SetCookie(w, m.rtCookie("flowcbt_rt", "", -1))
}

func (m *Module) refresh(w http.ResponseWriter, r *http.Request) {
	var req refreshReq
	_ = httpx.Decode(r, &req) // body opsional (FE lama); FE baru rely cookie
	if req.RefreshToken == "" {
		if c, err := r.Cookie("flowcbt_rt"); err == nil && c.Value != "" {
			req.RefreshToken = c.Value
		}
	}
	if req.RefreshToken == "" {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "REFRESH_REQUIRED",
			"Refresh token wajib (cookie httpOnly atau body)"))
		return
	}
	if !m.a.RL.Allow("refresh:"+httpx.ClientIP(r), 5) {
		httpx.Error(w, httpx.ErrRateLimited)
		return
	}
	hash := auth.SHA256Hex(req.RefreshToken)
	ctx := r.Context()
	tx, err := m.a.DB.Admin.Begin(ctx)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	defer tx.Rollback(ctx)

	// Read awal hanya menentukan subjek. Tidak ada lock di sini; issueTx
	// mengunci user terlebih dahulu lalu token, dengan lock order yang sama
	// seperti reset password.
	var userID, tenantID, role, typ, sid, passwordHash string
	var refreshTokenID int64
	err = tx.QueryRow(ctx, `
		SELECT u.id, COALESCE(u.tenant_id::text,''), u.role, u.password_hash,
		       rt.typ, COALESCE(rt.sid,''), rt.id
		FROM refresh_tokens rt JOIN users u ON u.id = rt.user_id
		WHERE rt.token_hash=$1 AND rt.typ='staff'`, hash).
		Scan(&userID, &tenantID, &role, &passwordHash, &typ, &sid, &refreshTokenID)
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.Error(w, staffTokenInvalidError())
		return
	}
	if err != nil {
		httpx.Error(w, err)
		return
	}
	claims := &auth.Claims{UserID: userID, TenantID: tenantID, Role: role, Typ: typ, SID: sid}
	expected := staffIssueExpectation{
		Purpose: staffIssueRefresh, PasswordHash: passwordHash, Role: role, TenantID: tenantID,
		RefreshTokenID: refreshTokenID, RefreshTokenHash: hash,
	}
	resp, err := m.issueTokensTx(ctx, tx, userID, r.Header.Get("User-Agent"), claims, expected)
	if err != nil {
		// Pertahankan revokasi bila akun menjadi pending/suspended. Error lain
		// rollback seluruh guard+INSERT agar tidak ada efek parsial.
		var apiErr *httpx.APIError
		if errors.As(err, &apiErr) && (apiErr.Code == "ACCOUNT_PENDING" || apiErr.Code == "ACCOUNT_SUSPENDED") {
			if revokeErr := revokeStaffSessions(ctx, tx, userID); revokeErr != nil {
				httpx.Error(w, revokeErr)
				return
			}
			if commitErr := tx.Commit(ctx); commitErr != nil {
				httpx.Error(w, commitErr)
				return
			}
			httpmw.InvalidateCurrentStatus(ctx, userID, typ)
		}
		httpx.Error(w, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		httpx.Error(w, err)
		return
	}
	httpmw.InvalidateCurrentStatus(ctx, userID, typ)
	if rt, ok := resp["refresh_token"].(string); ok && rt != "" {
		m.setRTCookie(w, rt, m.a.Cfg.RefreshTokenTTL)
	}
	delete(resp, "refresh_token")
	resp["refresh_in_cookie"] = true
	httpx.OK(w, resp)
}

func staffLogoutAccessClaims(secret string, r *http.Request) *auth.Claims {
	header := r.Header.Get("Authorization")
	if !strings.HasPrefix(header, "Bearer ") {
		return nil
	}
	claims, err := auth.VerifyAccessToken(secret, strings.TrimPrefix(header, "Bearer "))
	if err != nil || claims == nil || claims.Typ != "staff" || claims.UserID == "" {
		return nil
	}
	switch claims.Role {
	case "owner", "teacher", "superadmin":
		return claims
	default:
		return nil
	}
}

func (m *Module) logout(w http.ResponseWriter, r *http.Request) {
	if !httpmw.ValidLogoutCSRF(r) {
		httpx.Error(w, httpmw.LogoutCSRFError())
		return
	}
	if !m.a.RL.Allow("logout:staff:"+httpx.ClientIP(r), 30) {
		httpx.Error(w, httpx.ErrRateLimited)
		return
	}
	refreshTokens, err := httpmw.RefreshTokensFromRequest(r, "flowcbt_rt")
	if err != nil {
		// Body malformed/DB error tidak boleh membuang cookie sebelum retry aman.
		httpx.Error(w, err)
		return
	}
	// Access diproses independen dari refresh; tidak ada precedence yang dapat
	// membuat credential stale menutupi body/access valid lainnya.
	accessClaims := staffLogoutAccessClaims(m.a.Cfg.JWTSecret, r)
	if len(refreshTokens) == 0 && !httpmw.HasLogoutAccessCredential(r) {
		m.clearRTCookie(w)
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "LOGOUT_CREDENTIAL_REQUIRED", "Credential logout wajib melalui cookie, body, atau Authorization"))
		return
	}
	if m.a.DB == nil || m.a.DB.Admin == nil {
		httpx.Error(w, httpx.NewErr(http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "Logout belum dapat diproses; coba lagi"))
		return
	}
	var revocations []httpmw.LogoutRevocation
	err = httpmw.RunLogoutTxWithRetry(r.Context(), m.a.DB.WithAdminTx, func(ctx context.Context, tx pgx.Tx) error {
		// Retry dapat mengulang callback; jangan bocorkan hasil percobaan
		// yang di-rollback ke invalidasi setelah commit.
		revocations = nil
		var txErr error
		revocations, txErr = httpmw.RevokeLogoutCredentialsTx(ctx, tx, "staff", refreshTokens, accessClaims)
		return txErr
	})
	if err != nil {
		httpx.Error(w, err)
		return
	}
	m.clearRTCookie(w)
	httpmw.InvalidateLogoutRevocations(r.Context(), "staff", revocations)
	// Valid, invalid, revoked, dan expired credential yang dipresentasikan
	// mendapat respons sukses yang sama sehingga bukan oracle token.
	httpx.OK(w, map[string]string{"message": "Logout berhasil"})
}

const (
	verifyEmailPurposeRegister    = "register"
	verifyEmailPurposeChangeEmail = "change-email"
	verifyEmailContextActivation  = "activation"
	verifyEmailContextChangeEmail = "change-email"
)

type verifyEmailResult struct {
	UserID           string
	Purpose          string
	Context          string
	VerifiedNewEmail bool
	AccountActivated bool
}

func verifyEmailTxAndPurpose(ctx context.Context, tx authTx, rawToken string) (verifyEmailResult, error) {
	var result verifyEmailResult
	var changeEmail bool
	// target mengunci dan menangkap purpose SEBELUM pending_new_email dibersihkan.
	// Guard token/status di UPDATE tetap dipertahankan untuk defense-in-depth.
	err := tx.QueryRow(ctx, `
		WITH target AS (
			SELECT id, (pending_new_email IS NOT NULL AND pending_new_email<>'') AS change_email
			FROM users
			WHERE email_verify_token=$1 AND status<>'suspended'
			FOR UPDATE
		), updated AS (
			UPDATE users u SET
				email=CASE WHEN pending_new_email IS NOT NULL AND pending_new_email<>''
				           THEN pending_new_email ELSE email END,
				pending_new_email=NULL,
				status='active', email_verified_at=now(), email_verify_token=NULL, updated_at=now()
			FROM target
			WHERE u.id=target.id AND u.email_verify_token=$1 AND u.status<>'suspended'
			RETURNING u.id, target.change_email
		)
		SELECT id, change_email FROM updated`, auth.SHA256Hex(rawToken)).Scan(&result.UserID, &changeEmail)
	if errors.Is(err, pgx.ErrNoRows) {
		return result, httpx.NewErr(http.StatusBadRequest, "TOKEN_INVALID", "Token verifikasi tidak valid, sudah dipakai, atau akun ditangguhkan")
	}
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return result, httpx.NewErr(http.StatusConflict, "EMAIL_TAKEN", "Email sudah dipakai akun lain")
		}
		return result, err
	}
	result.VerifiedNewEmail = changeEmail
	result.AccountActivated = !changeEmail
	if changeEmail {
		result.Purpose = verifyEmailPurposeChangeEmail
		result.Context = verifyEmailContextChangeEmail
	} else {
		result.Purpose = verifyEmailPurposeRegister
		result.Context = verifyEmailContextActivation
	}
	return result, nil
}

// verifyEmailTx mempertahankan helper lama untuk caller/test yang hanya
// membutuhkan error; handler memakai purpose eksplisit di bawah.
func verifyEmailTx(ctx context.Context, tx authTx, rawToken string) error {
	_, err := verifyEmailTxAndPurpose(ctx, tx, rawToken)
	return err
}

func verifyEmailResponse(result verifyEmailResult) map[string]any {
	message := "Email terverifikasi. Silakan login."
	if result.VerifiedNewEmail {
		message = "Email baru terverifikasi. Profil Anda dapat dimuat ulang."
	}
	return map[string]any{
		"message":            message,
		"purpose":            result.Purpose,
		"context":            result.Context,
		"verified_new_email": result.VerifiedNewEmail,
		"account_activated":  result.AccountActivated,
	}
}

func (m *Module) verifyEmail(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token string `json:"token" validate:"required"`
	}
	if err := m.decodeValidated(r, &req); err != nil {
		httpx.Error(w, err)
		return
	}
	if !m.a.RL.Allow("verify-email:"+httpx.ClientIP(r), 5) {
		httpx.Error(w, httpx.ErrRateLimited)
		return
	}
	var result verifyEmailResult
	if err := m.a.DB.WithAdminTx(r.Context(), func(tx pgx.Tx) error {
		var err error
		result, err = verifyEmailTxAndPurpose(r.Context(), tx, req.Token)
		return err
	}); err != nil {
		httpx.Error(w, err)
		return
	}
	httpx.OK(w, verifyEmailResponse(result))
}

// forgotPasswordTx menyimpan HANYA hash token dan enqueue email dalam transaksi
// yang sama. found=false berarti email tidak dikenal/suspended; handler tetap
// memberi respons generik untuk mencegah enumerasi akun.
func forgotPasswordTx(ctx context.Context, tx authTx, email, rawToken, body string) (found bool, err error) {
	var userID, tenantID string
	err = tx.QueryRow(ctx, `
		UPDATE users SET reset_token=$1, reset_token_expires_at=now()+interval '1 hour', updated_at=now()
		WHERE lower(email)=$2 AND status<>'suspended'
		RETURNING id, COALESCE(tenant_id::text,'')`, auth.SHA256Hex(rawToken), normalEmail(email)).
		Scan(&userID, &tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := mailq.Enqueue(ctx, tx, tenantID, normalEmail(email), "Reset password FlowCBT", body); err != nil {
		return false, err
	}
	return true, nil
}

func (m *Module) forgotPassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email string `json:"email" validate:"required,email"`
	}
	if err := m.decodeValidated(r, &req); err != nil {
		httpx.Error(w, err)
		return
	}
	if !m.a.RL.Allow("forgot-password:"+httpx.ClientIP(r), 5) {
		httpx.Error(w, httpx.ErrRateLimited)
		return
	}
	token, err := auth.RandomToken(24)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	email := normalEmail(req.Email)
	body := m.actionEmailBody("Gunakan token berikut untuk mengatur ulang password FlowCBT Anda.", "/reset-password", token,
		"Token berlaku 1 jam dan menjadi tidak valid setelah password diubah.")
	found := false
	if err := m.a.DB.WithAdminTx(r.Context(), func(tx pgx.Tx) error {
		var err error
		found, err = forgotPasswordTx(r.Context(), tx, email, token, body)
		return err
	}); err != nil {
		httpx.Error(w, err)
		return
	}
	resp := map[string]any{"message": "Jika email terdaftar, tautan reset password telah dikirim."}
	if m.a.Cfg.Env == "development" && found {
		resp["data"] = map[string]any{"reset_token": token}
	}
	httpx.OK(w, resp)
}

// resetPasswordTx memvalidasi hash token, mengubah password, dan mencabut
// seluruh refresh token staf dalam satu transaksi.
func resetPasswordTx(ctx context.Context, tx authTx, rawToken, newPasswordHash string) error {
	_, err := resetPasswordTxAndUser(ctx, tx, rawToken, newPasswordHash)
	return err
}

// resetPasswordTxAndUser juga mengembalikan subjek untuk invalidasi cache
// SETELAH transaksi outer berhasil commit.
func resetPasswordTxAndUser(ctx context.Context, tx authTx, rawToken, newPasswordHash string) (string, error) {
	tokenHash := auth.SHA256Hex(rawToken)
	var userID string
	// Lock eksplisit membuat reset dan issueTx terserialisasi pada users row.
	// UPDATE terguard berikutnya tetap membuktikan token belum berubah di antara
	// lock dan update dalam transaksi yang sama.
	err := tx.QueryRow(ctx, `
		SELECT id FROM users
		WHERE reset_token=$1 AND reset_token_expires_at > now()
		FOR UPDATE`, tokenHash).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", httpx.NewErr(http.StatusBadRequest, "TOKEN_INVALID", "Token reset tidak valid atau kedaluwarsa")
	}
	if err != nil {
		return "", err
	}
	var updatedID string
	err = tx.QueryRow(ctx, `
		UPDATE users SET password_hash=$1, reset_token=NULL, reset_token_expires_at=NULL,
			failed_attempts=0, failed_locked_until=NULL, updated_at=now()
		WHERE id=$2 AND reset_token=$3 AND reset_token_expires_at > now()
		RETURNING id`, newPasswordHash, userID, tokenHash).Scan(&updatedID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", httpx.NewErr(http.StatusBadRequest, "TOKEN_INVALID", "Token reset tidak valid atau kedaluwarsa")
	}
	if err != nil {
		return "", err
	}
	if err := revokeStaffSessions(ctx, tx, updatedID); err != nil {
		return "", err
	}
	return updatedID, nil
}

func (m *Module) resetPassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token       string `json:"token" validate:"required"`
		NewPassword string `json:"new_password" validate:"required,min=8"`
	}
	if err := m.decodeValidated(r, &req); err != nil {
		httpx.Error(w, err)
		return
	}
	if !m.a.RL.Allow("reset-password:"+httpx.ClientIP(r), 5) {
		httpx.Error(w, httpx.ErrRateLimited)
		return
	}
	hash, err := auth.HashPassword(req.NewPassword)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	var resetUserID string
	if err := m.a.DB.WithAdminTx(r.Context(), func(tx pgx.Tx) error {
		var err error
		resetUserID, err = resetPasswordTxAndUser(r.Context(), tx, req.Token, hash)
		return err
	}); err != nil {
		httpx.Error(w, err)
		return
	}
	httpmw.InvalidateCurrentStatus(r.Context(), resetUserID, "staff")
	m.clearRTCookie(w)
	httpx.OK(w, map[string]any{"message": "Password berhasil direset. Silakan login kembali.", "reauthentication_required": true})
}

func (m *Module) me(w http.ResponseWriter, r *http.Request) {
	c := ctxinfo.Claims(r.Context())
	if c == nil || c.Typ != "staff" {
		httpx.Error(w, httpx.ErrUnauthorized)
		return
	}
	var id, name, email, phone, role, status string
	var verifiedAt *time.Time
	var tenantName, tenantLevel, tz *string
	err := m.a.DB.Admin.QueryRow(r.Context(), `
		SELECT u.id, u.name, u.email, COALESCE(u.phone,''), u.role, u.status, u.email_verified_at,
			t.name, t.school_level, t.timezone
		FROM users u LEFT JOIN tenants t ON t.id = u.tenant_id
		WHERE u.id=$1`, c.UserID).
		Scan(&id, &name, &email, &phone, &role, &status, &verifiedAt, &tenantName, &tenantLevel, &tz)
	if err != nil {
		httpx.Error(w, httpx.ErrNotFound)
		return
	}
	if apiErr := accountStatusError(status); apiErr != nil {
		httpx.Error(w, apiErr)
		return
	}
	httpx.OK(w, map[string]any{
		"id": id, "name": name, "email": email, "phone": phone, "role": role, "status": status,
		"email_verified": verifiedAt != nil,
		"tenant":         map[string]any{"id": c.TenantID, "name": tenantName, "school_level": tenantLevel, "timezone": tz},
	})
}

func updateMeTx(ctx context.Context, tx authTx, userID, name, phone string, newPasswordHash *string) (bool, error) {
	var updatedID string
	err := tx.QueryRow(ctx, `
		UPDATE users SET name=$2, phone=$3,
			password_hash=COALESCE($4, password_hash), updated_at=now()
		WHERE id=$1 AND status='active'
		RETURNING id`, userID, name, phone, newPasswordHash).Scan(&updatedID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, httpx.NewErr(http.StatusForbidden, "ACCOUNT_NOT_ACTIVE", "Akun tidak aktif atau tidak ditemukan")
	}
	if err != nil {
		return false, err
	}
	passwordChanged := newPasswordHash != nil
	if passwordChanged {
		if err := revokeStaffSessions(ctx, tx, userID); err != nil {
			return false, err
		}
	}
	return passwordChanged, nil
}

func (m *Module) updateMe(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name     string `json:"name" validate:"required,min=2"`
		Phone    string `json:"phone"`
		Password string `json:"password" validate:"omitempty,min=8"`
	}
	if err := m.decodeValidated(r, &req); err != nil {
		httpx.Error(w, err)
		return
	}
	c := ctxinfo.Claims(r.Context())
	if c == nil || c.Typ != "staff" {
		httpx.Error(w, httpx.ErrUnauthorized)
		return
	}
	var newHash *string
	if req.Password != "" {
		hash, err := auth.HashPassword(req.Password)
		if err != nil {
			httpx.Error(w, err)
			return
		}
		newHash = &hash
	}
	passwordChanged := false
	if err := m.a.DB.WithAdminTx(r.Context(), func(tx pgx.Tx) error {
		var err error
		passwordChanged, err = updateMeTx(r.Context(), tx, c.UserID, strings.TrimSpace(req.Name), strings.TrimSpace(req.Phone), newHash)
		return err
	}); err != nil {
		httpx.Error(w, err)
		return
	}
	if passwordChanged {
		httpmw.InvalidateCurrentStatus(r.Context(), c.UserID, c.Typ)
		m.clearRTCookie(w)
	}
	httpx.OK(w, map[string]any{"message": "Profil diperbarui", "reauthentication_required": passwordChanged})
}

// changeEmailTx menyiapkan email baru dan enqueue verifikasi secara atomik.
// Email lama tetap berlaku sampai token pada email baru dikonfirmasi.
func changeEmailTx(ctx context.Context, tx authTx, userID, tenantID, newEmail, rawToken, body string) error {
	var dupe int
	if err := tx.QueryRow(ctx, `SELECT COUNT(1) FROM users WHERE lower(email)=$1 AND id<>$2`, newEmail, userID).Scan(&dupe); err != nil {
		return err
	}
	if dupe > 0 {
		return httpx.NewErr(http.StatusConflict, "EMAIL_TAKEN", "Email sudah dipakai akun lain")
	}
	var updatedID string
	err := tx.QueryRow(ctx, `
		UPDATE users SET pending_new_email=$1, email_verify_token=$2, updated_at=now()
		WHERE id=$3 AND status='active'
		RETURNING id`, newEmail, auth.SHA256Hex(rawToken), userID).Scan(&updatedID)
	if errors.Is(err, pgx.ErrNoRows) {
		return httpx.NewErr(http.StatusForbidden, "ACCOUNT_NOT_ACTIVE", "Akun tidak aktif atau tidak ditemukan")
	}
	if err != nil {
		return err
	}
	return mailq.Enqueue(ctx, tx, tenantID, newEmail, "Verifikasi email baru FlowCBT", body)
}

func (m *Module) changeEmail(w http.ResponseWriter, r *http.Request) {
	var req struct {
		NewEmail string `json:"new_email" validate:"required,email"`
	}
	if err := m.decodeValidated(r, &req); err != nil {
		httpx.Error(w, err)
		return
	}
	c := ctxinfo.Claims(r.Context())
	if c == nil || c.Typ != "staff" {
		httpx.Error(w, httpx.ErrUnauthorized)
		return
	}
	newEmail := normalEmail(req.NewEmail)
	token, err := auth.RandomToken(24)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	body := m.actionEmailBodyWithContext("Verifikasi alamat email baru untuk akun FlowCBT Anda.", "/verify-email", token,
		"Email lama tetap berlaku sampai token ini dikonfirmasi. Token hanya dapat dipakai satu kali.", "change-email")
	if err := m.a.DB.WithAdminTx(r.Context(), func(tx pgx.Tx) error {
		return changeEmailTx(r.Context(), tx, c.UserID, c.TenantID, newEmail, token, body)
	}); err != nil {
		httpx.Error(w, err)
		return
	}
	resp := map[string]string{
		"message": "Tautan verifikasi dikirim ke email baru.",
		"purpose": verifyEmailPurposeChangeEmail,
		"context": verifyEmailContextChangeEmail,
	}
	if m.a.Cfg.Env == "development" {
		resp["verify_token"] = token
	}
	httpx.OK(w, resp)
}

// ---- Helper ----

type tokenPair struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	ExpiresAt    time.Time `json:"expires_at"`
}

func (m *Module) issueTokens(ctx context.Context, userID, ua string, claims *auth.Claims, expected staffIssueExpectation) (map[string]any, error) {
	var resp map[string]any
	err := m.a.DB.WithAdminTx(ctx, func(tx pgx.Tx) error {
		var err error
		resp, err = m.issueTokensTx(ctx, tx, userID, ua, claims, expected)
		return err
	})
	if err == nil {
		httpmw.InvalidateCurrentStatus(ctx, userID, claims.Typ)
	}
	return resp, err
}

func (m *Module) issueTokensTx(ctx context.Context, tx pgx.Tx, userID, ua string, claims *auth.Claims, expected staffIssueExpectation) (map[string]any, error) {
	return m.issueTx(ctx, tx, userID, ua, claims, expected)
}

func (m *Module) issueTx(ctx context.Context, exec staffSessionTokenExecer, userID, ua string, claims *auth.Claims, expected staffIssueExpectation) (map[string]any, error) {
	// Lock dan revalidasi terjadi sebelum revoke maupun INSERT. Reset/password
	// change pada users row yang sama tidak dapat disusul issuance kredensial lama.
	if err := lockAndValidateStaffIssue(ctx, exec, userID, claims, expected); err != nil {
		return nil, err
	}
	if err := lockStaffRefreshToken(ctx, exec, userID, expected); err != nil {
		return nil, err
	}
	// 1 sesi aktif: cabut refresh token lama milik user (single-session staff).
	if err := revokeStaffSessions(ctx, exec, userID); err != nil {
		return nil, err
	}
	raw, err := auth.RandomToken(32)
	if err != nil {
		return nil, err
	}
	exp := time.Now().Add(m.a.Cfg.RefreshTokenTTL)
	var sessionID int64
	if err := exec.QueryRow(ctx, `
		INSERT INTO refresh_tokens(tenant_id, user_id, token_hash, expires_at, user_agent, typ, sid)
		VALUES (NULLIF($7,'')::uuid, $1,$2,$3,$4,$5,$6)
		RETURNING id`,
		userID, auth.SHA256Hex(raw), exp, ua, claims.Typ, claims.SID, claims.TenantID).Scan(&sessionID); err != nil {
		return nil, err
	}
	// jti=refresh_tokens.id dibuat setelah INSERT dan sebelum commit. Timestamp
	// tidak dipakai sebagai generation sehingga delay/skew DB tidak memutuskan
	// access token yang baru saja diterbitkan.
	accessStr, err := httpmw.SignSessionAccessToken(m.a.Cfg.JWTSecret, claims, m.a.Cfg.AccessTokenTTL, strconv.FormatInt(sessionID, 10))
	if err != nil {
		return nil, err
	}
	pair := tokenPair{AccessToken: accessStr, RefreshToken: raw, ExpiresAt: exp}
	return map[string]any{"access_token": pair.AccessToken, "refresh_token": pair.RefreshToken,
		"expires_at": pair.ExpiresAt, "token_type": "Bearer"}, nil
}

func normalEmail(e string) string { return strings.ToLower(strings.TrimSpace(e)) }

func email2name(e string) string {
	parts := strings.SplitN(e, "@", 2)
	return parts[0]
}

func validationDetails(err error) []map[string]string {
	out := []map[string]string{}
	if verrs, ok := err.(validator.ValidationErrors); ok {
		for _, fe := range verrs {
			out = append(out, map[string]string{"field": fe.Field(), "rule": fe.Tag()})
		}
	}
	return out
}
