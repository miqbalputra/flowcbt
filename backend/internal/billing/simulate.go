package billing

// simulate.go — penandaan pembayaran manual khusus development eksplisit.
// Endpoint ini dibatasi owner dan tenant serta memakai transaksi applyPurchase
// yang sama dengan webhook terverifikasi. Ini bukan webhook publik tanpa signature.

import (
	"net/http"
	"strings"

	"flowcbt/backend/internal/config"
	"flowcbt/backend/internal/ctxinfo"
	"flowcbt/backend/internal/httpx"
)

// isExplicitDevelopmentEnv fail-closed untuk nilai kosong, invalid, test,
// staging, dan production. Normalisasi terpusat dipakai agar alias tidak
// membuka mode tanpa signature di environment terproteksi.
func isExplicitDevelopmentEnv(env string) bool {
	canonical, err := config.NormalizeEnvironment(env)
	return err == nil && canonical == config.EnvironmentDevelopment
}

// simulatePay — POST /billing/simulate-pay {order_id} (owner, development).
func (m *Module) simulatePay(w http.ResponseWriter, r *http.Request) {
	// Defense-in-depth: route juga hanya di-mount pada development eksplisit.
	// Guard ini menjaga handler tetap aman bila dipasang langsung pada router lain.
	if m.a == nil || m.a.Cfg == nil || !isExplicitDevelopmentEnv(m.a.Cfg.Env) {
		httpx.Error(w, httpx.NewErr(http.StatusForbidden, "SIMULATE_PAY_DISABLED", "Simulasi pembayaran tidak aktif pada environment ini"))
		return
	}
	c := ctxinfo.Claims(r.Context())
	if c == nil || c.TenantID == "" {
		httpx.Error(w, httpx.NewErr(http.StatusUnauthorized, "UNAUTHORIZED", "Tidak terautentikasi"))
		return
	}
	if c.Role != "owner" || c.Typ != "staff" {
		httpx.Error(w, httpx.ErrForbidden)
		return
	}
	var req struct {
		OrderID string `json:"order_id" validate:"required"`
	}
	if err := httpx.Decode(r, &req); err != nil {
		httpx.Error(w, err)
		return
	}
	if err := m.a.V.Struct(req); err != nil {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "VALIDATION", "order_id wajib diisi"))
		return
	}
	if err := m.applyPurchaseForTenant(r.Context(), strings.TrimSpace(req.OrderID), c.TenantID); err != nil {
		httpx.Error(w, err)
		return
	}
	httpx.OK(w, map[string]any{"data": map[string]any{
		"order_id": strings.TrimSpace(req.OrderID),
		"status":   "paid",
	}})
}
