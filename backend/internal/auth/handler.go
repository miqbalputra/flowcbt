package auth

import (
	"net/http"
	"strings"

	"flowcbt/backend/internal/httpx"

	"github.com/go-chi/chi/v5"
)

// Routes mendaftarkan endpoint publik auth (base /api/v1).
func (s *Service) Routes(r chi.Router) {
	r.Route("/auth", func(r chi.Router) {
		r.Post("/register", s.handleRegister)
		r.Post("/verify-email", s.handleVerifyEmail)
		r.Post("/login", s.handleLogin)
		r.Post("/refresh", s.handleRefresh)
		r.Post("/logout", s.handleLogout)
		r.Post("/forgot-password", s.handleForgot)
		r.Post("/reset-password", s.handleReset)
		r.Post("/google", s.handleGoogle)
		r.Post("/accept-invite", s.handleAcceptInvite)
		r.With(httpx.AuthN()).Get("/me", s.handleMe)
	})
	r.Route("/student/auth", func(r chi.Router) {
		r.Post("/login", s.handleStudentLogin)
		r.Post("/guest", s.handleGuestLogin)
	})
}

func (s *Service) handleRegister(w http.ResponseWriter, r *http.Request) {
	var in RegisterInput
	if err := httpx.ValidateJSON(r, &in); err != nil {
		httpx.WriteError(w, err)
		return
	}
	out, err := s.Register(r.Context(), in, httpx.ClientIP(r), r.UserAgent())
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, out)
}

func (s *Service) handleVerifyEmail(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token string `json:"token"`
	}
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, err)
		return
	}
	if err := s.VerifyEmail(r.Context(), in.Token); err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// refreshCookieName: refresh token disimpan sebagai cookie httpOnly (tidak bisa
// dibaca JavaScript → aman dari XSS), tidak lagi di localStorage.
const refreshCookieName = "flowcbt_refresh"

func (s *Service) setRefreshCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{
		Name: refreshCookieName, Value: token, Path: "/api/v1/auth",
		HttpOnly: true, SameSite: http.SameSiteStrictMode,
		Secure: s.Cfg.Env != "dev", // HTTPS di staging/production
		MaxAge: int(s.Cfg.JWTRefreshTTL.Seconds()),
	})
	// marker non-httpOnly agar klien tahu ada sesi refresh tanpa bisa membacanya
	http.SetCookie(w, &http.Cookie{
		Name: "flowcbt_sess", Value: "1", Path: "/",
		SameSite: http.SameSiteStrictMode, Secure: s.Cfg.Env != "dev",
		MaxAge: int(s.Cfg.JWTRefreshTTL.Seconds()),
	})
}

func clearRefreshCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: refreshCookieName, Value: "", Path: "/api/v1/auth",
		HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1,
	})
	http.SetCookie(w, &http.Cookie{
		Name: "flowcbt_sess", Value: "", Path: "/", SameSite: http.SameSiteStrictMode, MaxAge: -1,
	})
}

// refreshTokenFrom: utamakan cookie httpOnly; fallback ke body JSON agar klien lama
// yang masih menyimpan refresh token di localStorage tetap bisa migrasi.
func refreshTokenFrom(r *http.Request, bodyToken string) string {
	if c, err := r.Cookie(refreshCookieName); err == nil && c.Value != "" {
		return c.Value
	}
	return bodyToken
}

func (s *Service) handleLogin(w http.ResponseWriter, r *http.Request) {
	var in LoginInput
	if err := httpx.ValidateJSON(r, &in); err != nil {
		httpx.WriteError(w, err)
		return
	}
	pair, user, err := s.Login(r.Context(), in, httpx.ClientIP(r), r.UserAgent())
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	s.setRefreshCookie(w, pair.RefreshToken)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"tokens": pair, "user": user})
}

func (s *Service) handleRefresh(w http.ResponseWriter, r *http.Request) {
	var in struct {
		RefreshToken string `json:"refresh_token"`
	}
	_ = httpx.DecodeJSON(r, &in) // body opsional bila token dari cookie
	raw := refreshTokenFrom(r, in.RefreshToken)
	if raw == "" {
		clearRefreshCookie(w)
		httpx.WriteError(w, httpx.Unauthorized("refresh token tidak ditemukan"))
		return
	}
	device := ""
	if c, err := r.Cookie("flowcbt_device"); err == nil {
		device = c.Value
	}
	pair, err := s.RefreshWithDevice(r.Context(), raw, device)
	if err != nil {
		clearRefreshCookie(w)
		httpx.WriteError(w, err)
		return
	}
	s.setRefreshCookie(w, pair.RefreshToken)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"tokens": pair})
}

func (s *Service) handleLogout(w http.ResponseWriter, r *http.Request) {
	var in struct {
		RefreshToken string `json:"refresh_token"`
	}
	_ = httpx.DecodeJSON(r, &in)
	_ = s.Logout(r.Context(), refreshTokenFrom(r, in.RefreshToken))
	clearRefreshCookie(w)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) handleForgot(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Email string `json:"email"`
	}
	_ = httpx.DecodeJSON(r, &in)
	_ = s.ForgotPassword(r.Context(), in.Email)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) handleReset(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token    string `json:"token"`
		Password string `json:"password"`
	}
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, err)
		return
	}
	if err := s.ResetPassword(r.Context(), in.Token, in.Password); err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) handleGoogle(w http.ResponseWriter, r *http.Request) {
	var in struct {
		IDToken string `json:"id_token"`
	}
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, err)
		return
	}
	pair, user, err := s.LoginGoogle(r.Context(), in.IDToken, httpx.ClientIP(r), r.UserAgent())
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	s.setRefreshCookie(w, pair.RefreshToken)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"tokens": pair, "user": user})
}

func (s *Service) handleAcceptInvite(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token    string `json:"token"`
		Name     string `json:"name"`
		Password string `json:"password"`
	}
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, err)
		return
	}
	out, err := s.AcceptInvite(r.Context(), in.Token, in.Name, in.Password)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (s *Service) handleMe(w http.ResponseWriter, r *http.Request) {
	claims := httpx.ClaimsFrom(r.Context())
	if claims == nil || claims.Role == "student" {
		httpx.WriteError(w, httpx.Forbidden("khusus user"))
		return
	}
	out, err := s.Me(r.Context(), claims.Sub)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (s *Service) handleStudentLogin(w http.ResponseWriter, r *http.Request) {
	var in StudentLoginInput
	if err := httpx.ValidateJSON(r, &in); err != nil {
		httpx.WriteError(w, err)
		return
	}
	pair, stu, err := s.StudentLogin(r.Context(), in, httpx.ClientIP(r), r.UserAgent())
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	s.setRefreshCookie(w, pair.RefreshToken)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"tokens": pair, "student": stu})
}

func (s *Service) handleGuestLogin(w http.ResponseWriter, r *http.Request) {
	var in GuestLoginInput
	if err := httpx.ValidateJSON(r, &in); err != nil {
		httpx.WriteError(w, err)
		return
	}
	dev := ""
	if c, err := r.Cookie("flowcbt_device"); err == nil {
		dev = c.Value
	}
	pair, stu, err, device := s.GuestLogin(r.Context(), in, httpx.ClientIP(r), r.UserAgent(), dev)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: "flowcbt_device", Value: device, Path: "/", HttpOnly: true,
		SameSite: http.SameSiteLaxMode, Secure: s.Cfg.Env != "dev", MaxAge: 60 * 60 * 24 * 365,
	})
	s.setRefreshCookie(w, pair.RefreshToken)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"tokens": pair, "student": stu})
}

var _ = strings.TrimSpace

// --- Kelola guru (owner-only): undang guru & atur penugasan kelas ---

func (s *Service) handleListTeachers(w http.ResponseWriter, r *http.Request) {
	tid := httpx.TenantIDFrom(r.Context())
	out, err := s.ListTeachers(r.Context(), tid)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (s *Service) handleInviteTeacher(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Email    string   `json:"email" validate:"required,email"`
		Role     string   `json:"role"`
		ClassIDs []string `json:"class_ids"`
	}
	if err := httpx.ValidateJSON(r, &in); err != nil {
		httpx.WriteError(w, err)
		return
	}
	if in.Role == "" {
		in.Role = "teacher"
	}
	tid := httpx.TenantIDFrom(r.Context())
	if err := s.InviteTeacher(r.Context(), tid, httpx.ActorIDFrom(r.Context()), in.Email, in.Role, in.ClassIDs); err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) handleSetTeacherClasses(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ClassIDs []string `json:"class_ids"`
	}
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, err)
		return
	}
	tid := httpx.TenantIDFrom(r.Context())
	uid := chi.URLParam(r, "id")
	if err := s.SetTeacherClasses(r.Context(), tid, httpx.ActorIDFrom(r.Context()), uid, in.ClassIDs); err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) handleDisableTeacher(w http.ResponseWriter, r *http.Request) {
	tid := httpx.TenantIDFrom(r.Context())
	uid := chi.URLParam(r, "id")
	if err := s.DisableUser(r.Context(), tid, httpx.ActorIDFrom(r.Context()), uid); err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// Handler ekspor untuk dipasang di server (owner-only via RequireRole di server).
func (s *Service) ListTeachersHandler() http.HandlerFunc        { return s.handleListTeachers }
func (s *Service) InviteTeacherHandler() http.HandlerFunc       { return s.handleInviteTeacher }
func (s *Service) SetTeacherClassesHandler() http.HandlerFunc   { return s.handleSetTeacherClasses }
func (s *Service) DisableTeacherHandler() http.HandlerFunc      { return s.handleDisableTeacher }
