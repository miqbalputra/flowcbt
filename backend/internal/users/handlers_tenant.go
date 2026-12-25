package users

import (
	"net/http"
	"os"
	"path/filepath"
	"time"

	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/ctxinfo"
	"flowcbt/backend/internal/httpx"
)

// tenantRetention mengembalikan status hak akses & jadwal retensi tenant.
func (m *Module) tenantRetention(w http.ResponseWriter, r *http.Request) {
	tenantID := ctxinfo.TenantID(r.Context())
	if tenantID == "" {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "NO_TENANT", "Akun tanpa tenant"))
		return
	}
	var status string
	var trialEnds, rightsEnds, retStarted, retDelete *time.Time
	var subEnds *time.Time
	err := m.a.DB.Admin.QueryRow(r.Context(), `
		SELECT t.status, t.trial_ends_at, t.rights_ends_at, t.retention_started_at, t.retention_delete_at,
		       (SELECT MAX(s.ends_at) FROM subscriptions s
		        WHERE s.tenant_id=t.id AND s.status='active' AND (s.ends_at IS NULL OR s.ends_at > now()))
		FROM tenants t WHERE t.id=$1`, tenantID).
		Scan(&status, &trialEnds, &rightsEnds, &retStarted, &retDelete, &subEnds)
	if err != nil {
		httpx.Error(w, httpx.ErrNotFound)
		return
	}
	daysLeft := -1
	if retDelete != nil {
		daysLeft = int(time.Until(*retDelete).Hours() / 24)
	}
	httpx.OK(w, map[string]any{"data": map[string]any{
		"tenant_status":        status,
		"trial_ends_at":        trialEnds,
		"subscription_ends_at": subEnds,
		"rights_ends_at":       rightsEnds,
		"retention_started_at": retStarted,
		"retention_delete_at":  retDelete,
		"retention_days_left":  daysLeft,
	}})
}

// deleteTenant menghapus permanen seluruh data lembaga (cascade) setelah
// password owner diverifikasi. File media tenant ikut dibersihkan.
func (m *Module) deleteTenant(w http.ResponseWriter, r *http.Request) {
	c := ctxinfo.Claims(r.Context())
	if c.Role != "owner" && c.Role != "superadmin" {
		httpx.Error(w, httpx.NewErr(http.StatusForbidden, "FORBIDDEN", "Hanya pemilik lembaga yang dapat menghapus data"))
		return
	}
	var req struct {
		Password string `json:"password" validate:"required"`
	}
	if err := m.decodeValidated(r, &req); err != nil {
		httpx.Error(w, err)
		return
	}
	if !m.a.RL.Allow("tenant:delete:"+c.UserID, 3) {
		httpx.Error(w, httpx.ErrRateLimited)
		return
	}
	var hash, tenantID string
	if err := m.a.DB.Admin.QueryRow(r.Context(),
		`SELECT password_hash, COALESCE(tenant_id::text,'') FROM users WHERE id=$1`, c.UserID).
		Scan(&hash, &tenantID); err != nil {
		httpx.Error(w, httpx.ErrNotFound)
		return
	}
	if !auth.VerifyPassword(req.Password, hash) {
		httpx.Error(w, httpx.NewErr(http.StatusUnauthorized, "INVALID_CREDENTIALS", "Password salah"))
		return
	}
	if tenantID == "" {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "NO_TENANT", "Akun tanpa tenant"))
		return
	}
	tag, err := m.a.DB.Admin.Exec(r.Context(), `DELETE FROM tenants WHERE id=$1`, tenantID)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	if tag.RowsAffected() == 0 {
		httpx.Error(w, httpx.ErrNotFound)
		return
	}
	// bersihkan berkas media tenant di disk (best-effort)
	if dir := filepath.Join(m.a.Cfg.UploadDir, tenantID); dir != "" {
		_ = os.RemoveAll(dir)
	}
	httpx.OK(w, map[string]string{"message": "Data lembaga dihapus permanen"})
}
