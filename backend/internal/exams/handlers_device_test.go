package exams

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDeviceReadinessRequiresMandatoryChecks(t *testing.T) {
	base := deviceReadinessRequest{
		UsageAccess:        true,
		DndAccess:          true,
		LocationPermission: true,
		GpsEnabled:         true,
		RootDetected:       false,
	}
	if !base.ready() {
		t.Fatal("semua syarat wajib terpenuhi harus ready")
	}
	cases := []struct {
		name string
		mut  func(*deviceReadinessRequest)
	}{
		{"usage_access", func(d *deviceReadinessRequest) { d.UsageAccess = false }},
		{"dnd_access", func(d *deviceReadinessRequest) { d.DndAccess = false }},
		{"location_permission", func(d *deviceReadinessRequest) { d.LocationPermission = false }},
		{"gps_enabled", func(d *deviceReadinessRequest) { d.GpsEnabled = false }},
		{"root_detected", func(d *deviceReadinessRequest) { d.RootDetected = true }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := base
			tc.mut(&d)
			if d.ready() {
				t.Fatalf("%s false harus membuat perangkat belum siap", tc.name)
			}
		})
	}
	// Status warning tidak menghalangi kesiapan default.
	warnOnly := base
	warnOnly.BluetoothEnabled = false
	warnOnly.AutoRotateEnabled = false
	warnOnly.SilentOrVibrate = false
	warnOnly.MockLocation = true
	if !warnOnly.ready() {
		t.Fatal("status warning tidak boleh memblokir kesiapan default")
	}
}

func TestAndroidClientAndMobileBrowserDetection(t *testing.T) {
	appReq := httptest.NewRequest(http.MethodPost, "/api/v1/student/device-readiness", nil)
	appReq.Header.Set("User-Agent", "Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 Chrome/120.0 Mobile Safari/537.36 FlowCBTAndroid/1.0.0")
	if !isFlowCBTAndroidRequest(appReq) {
		t.Fatal("UA FlowCBTAndroid harus terdeteksi sebagai aplikasi Android")
	}
	if isMobileBrowserRequest(appReq) {
		t.Fatal("aplikasi Android tidak boleh dianggap browser mobile")
	}

	headerReq := httptest.NewRequest(http.MethodPost, "/api/v1/student/exams/1/start", nil)
	headerReq.Header.Set("X-FlowCBT-Client", "android/1.0.0")
	if !isFlowCBTAndroidRequest(headerReq) {
		t.Fatal("header X-FlowCBT-Client android harus dikenali")
	}

	mobileReq := httptest.NewRequest(http.MethodPost, "/api/v1/student/exams/1/start", nil)
	mobileReq.Header.Set("User-Agent", "Mozilla/5.0 (Linux; Android 14; SM-A145) AppleWebKit/537.36 Chrome/120.0 Mobile Safari/537.36")
	if isFlowCBTAndroidRequest(mobileReq) {
		t.Fatal("browser mobile biasa bukan aplikasi Android Nilayku")
	}
	if !isMobileBrowserRequest(mobileReq) {
		t.Fatal("browser Android harus terdeteksi mobile")
	}

	desktopReq := httptest.NewRequest(http.MethodPost, "/api/v1/student/exams/1/start", nil)
	desktopReq.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 Chrome/120.0 Safari/537.36")
	if isMobileBrowserRequest(desktopReq) {
		t.Fatal("browser desktop tidak boleh dianggap mobile")
	}
}
