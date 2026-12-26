// handlers_device.go — kesiapan perangkat APK Android FlowCBT.
// Hanya menyimpan status boolean/alasan; tidak menyimpan koordinat GPS, daftar
// aplikasi, atau data pribadi lain. Keputusan siap/tidak dihitung server.
package exams

import (
	"context"
	"net/http"
	"strings"
	"time"

	"flowcbt/backend/internal/ctxinfo"
	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
)

const (
	androidClientUAMarker   = "FlowCBTAndroid/"
	androidReadinessMaxAge  = time.Hour
	deviceReadinessMaxAppKV = 64
)

type deviceReadinessRequest struct {
	AppVersion         string `json:"app_version"`
	UsageAccess        bool   `json:"usage_access"`
	DndAccess          bool   `json:"dnd_access"`
	LocationPermission bool   `json:"location_permission"`
	GpsEnabled         bool   `json:"gps_enabled"`
	BluetoothEnabled   bool   `json:"bluetooth_enabled"`
	AutoRotateEnabled  bool   `json:"auto_rotate_enabled"`
	SilentOrVibrate    bool   `json:"silent_or_vibrate"`
	RootDetected       bool   `json:"root_detected"`
	MockLocation       bool   `json:"mock_location"`
}

// ready menentuk status wajib versi server (bukan percaya flag klien):
// Usage Access, DND, izin Lokasi, GPS aktif, dan tidak terdeteksi root.
func (d deviceReadinessRequest) ready() bool {
	return d.UsageAccess &&
		d.DndAccess &&
		d.LocationPermission &&
		d.GpsEnabled &&
		!d.RootDetected
}

type deviceReadinessResult struct {
	Ready     bool      `json:"ready"`
	CheckedAt time.Time `json:"checked_at"`
}

func isFlowCBTAndroidRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.Header.Get("X-FlowCBT-Client"))), "android/") {
		return true
	}
	return strings.Contains(r.UserAgent(), androidClientUAMarker)
}

func isMobileBrowserRequest(r *http.Request) bool {
	if r == nil || isFlowCBTAndroidRequest(r) {
		return false
	}
	ua := strings.ToLower(r.UserAgent())
	for _, marker := range []string{"android", "iphone", "ipad", "ipod", "mobile", "windows phone", "opera mini"} {
		if strings.Contains(ua, marker) {
			return true
		}
	}
	return false
}

// ensureAndroidDeviceGate menegakkan kebijakan ujian yang mewajibkan APK pada
// peserta mobile. Browser desktop tetap diizinkan (kebijakan "mobile wajib APK").
func ensureAndroidDeviceGate(ctx context.Context, tx pgx.Tx, ac AntiCheat, sid string, r *http.Request) error {
	if !ac.RequireAndroidApp {
		return nil
	}
	if isFlowCBTAndroidRequest(r) {
		var ready bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM student_device_checks
				WHERE student_id=$1 AND ready=true
				  AND checked_at > now() - make_interval(secs => $2)
			)`, sid, int(androidReadinessMaxAge/time.Second)).Scan(&ready); err != nil {
			return err
		}
		if !ready {
			return httpx.NewErr(http.StatusForbidden, "DEVICE_NOT_READY",
				"Periksa dan lengkapi Status Perangkat di aplikasi Android Nilayku, lalu coba mulai ujian lagi.")
		}
		return nil
	}
	if isMobileBrowserRequest(r) {
		return httpx.NewErr(http.StatusForbidden, "ANDROID_APP_REQUIRED",
			"Ujian ini wajib dibuka melalui aplikasi Android Nilayku. Unduh aplikasi terlebih dahulu lalu masuk dari aplikasi.")
	}
	return nil
}

// reportDeviceReadiness POST /student/device-readiness
func (m *Module) reportDeviceReadiness(w http.ResponseWriter, r *http.Request) {
	tenantID, okT := m.tenant(w, r)
	if !okT {
		return
	}
	sid := ctxinfo.StudentID(r.Context())
	if sid == "" {
		httpx.Error(w, httpx.ErrUnauthorized)
		return
	}
	if !isFlowCBTAndroidRequest(r) {
		httpx.Error(w, httpx.NewErr(http.StatusForbidden, "ANDROID_APP_REQUIRED",
			"Laporan kesiapan perangkat hanya diterima dari aplikasi Android Nilayku."))
		return
	}
	var req deviceReadinessRequest
	if !m.decode(w, r, &req) {
		return
	}
	req.AppVersion = strings.TrimSpace(req.AppVersion)
	if len(req.AppVersion) > deviceReadinessMaxAppKV {
		httpx.Error(w, &httpx.APIError{Status: http.StatusBadRequest, Code: "VALIDATION",
			Message: "Versi aplikasi terlalu panjang"})
		return
	}
	if req.AppVersion == "" {
		req.AppVersion = "unknown"
	}
	ready := req.ready()
	var checkedAt time.Time
	err := m.a.DB.WithTenant(r.Context(), tenantID, func(tx pgx.Tx) error {
		return tx.QueryRow(r.Context(), `
			INSERT INTO student_device_checks(
				tenant_id, student_id, usage_access, dnd_access, location_permission,
				gps_enabled, bluetooth_enabled, auto_rotate_enabled, silent_or_vibrate,
				root_detected, mock_location, ready, app_version
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
			RETURNING checked_at`,
			tenantID, sid, req.UsageAccess, req.DndAccess, req.LocationPermission,
			req.GpsEnabled, req.BluetoothEnabled, req.AutoRotateEnabled, req.SilentOrVibrate,
			req.RootDetected, req.MockLocation, ready, req.AppVersion).Scan(&checkedAt)
	})
	if err != nil {
		httpx.Error(w, err)
		return
	}
	ok(w, deviceReadinessResult{Ready: ready, CheckedAt: checkedAt})
}
