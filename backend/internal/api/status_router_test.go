package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/app"
	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/config"
)

func newStatusTestRouter() http.Handler {
	cfg := &config.Config{
		Env: "test", JWTSecret: "api-status-test-secret",
		CORSAllowedOrigins: []string{"*"},
	}
	// DB nil disengaja: route publik harus tetap berjalan, sedangkan route
	// proteksi wajib fail-closed dan bukan panic/fail-open.
	return NewRouter(app.New(cfg, nil))
}

func TestNewRouterPublicAuthAndWebhookDoNotRecurseIntoStatusChecker(t *testing.T) {
	router := newStatusTestRouter()
	tests := []struct {
		name     string
		method   string
		path     string
		body     string
		wantHTTP int
		wantCode string
	}{
		{name: "staff login validation", method: http.MethodPost, path: "/api/v1/auth/login", body: `{"email":"invalid","password":""}`, wantHTTP: http.StatusBadRequest, wantCode: "VALIDATION"},
		{name: "staff refresh required", method: http.MethodPost, path: "/api/v1/auth/refresh", body: `{}`, wantHTTP: http.StatusBadRequest, wantCode: "REFRESH_REQUIRED"},
		{name: "student refresh validation", method: http.MethodPost, path: "/api/v1/student/auth/refresh", body: `{}`, wantHTTP: http.StatusBadRequest, wantCode: "VALIDATION"},
		{name: "2FA login validation", method: http.MethodPost, path: "/api/v1/auth/2fa/login", body: `{}`, wantHTTP: http.StatusBadRequest, wantCode: "VALIDATION"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			rr := httptest.NewRecorder()
			router.ServeHTTP(rr, req)
			if rr.Code != tc.wantHTTP || !strings.Contains(rr.Body.String(), tc.wantCode) {
				t.Fatalf("route publik terkena checker/DB: code=%d body=%s", rr.Code, rr.Body.String())
			}
			if strings.Contains(rr.Body.String(), "STATUS_CHECK") {
				t.Fatalf("route publik tidak boleh rekursif ke status checker: %s", rr.Body.String())
			}
		})
	}

	t.Run("Midtrans configuration error tetap milik webhook", func(t *testing.T) {
		t.Setenv("MIDTRANS_SERVER_KEY", "")
		req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/payment/midtrans", strings.NewReader(`{}`))
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
		if rr.Code != http.StatusServiceUnavailable || !strings.Contains(rr.Body.String(), "WEBHOOK_NOT_CONFIGURED") {
			t.Fatalf("webhook publik harus mencapai handler-nya: %d %s", rr.Code, rr.Body.String())
		}
		if strings.Contains(rr.Body.String(), "STATUS_CHECK") {
			t.Fatalf("webhook tidak boleh rekursif ke status checker: %s", rr.Body.String())
		}
	})

	t.Run("health dan livez tetap tanpa DB", func(t *testing.T) {
		for _, path := range []string{"/healthz", "/livez"} {
			rr := httptest.NewRecorder()
			router.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
			if rr.Code != http.StatusOK {
				t.Fatalf("%s harus 200, dapat %d", path, rr.Code)
			}
			if rr.Header().Get("X-Request-Id") == "" {
				t.Fatalf("%s harus mengembalikan X-Request-Id", path)
			}
		}
	})
}

func TestNewRouterProtectedRouteFailClosedAndRejectsPre2FA(t *testing.T) {
	router := newStatusTestRouter()
	const secret = "api-status-test-secret"

	t.Run("DB unavailable", func(t *testing.T) {
		claims := &auth.Claims{UserID: "user-1", TenantID: "tenant-1", Role: "owner", Typ: "staff"}
		token, err := auth.SignAccessToken(secret, claims, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
		if rr.Code != http.StatusServiceUnavailable || !strings.Contains(rr.Body.String(), "STATUS_CHECK_UNAVAILABLE") {
			t.Fatalf("route proteksi harus fail-closed: %d %s", rr.Code, rr.Body.String())
		}
	})

	t.Run("pre2fa rejected before unavailable DB", func(t *testing.T) {
		claims := &auth.Claims{UserID: "user-1", TenantID: "tenant-1", Role: "owner", Typ: "pre2fa"}
		token, err := auth.SignAccessToken(secret, claims, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
		if rr.Code != http.StatusUnauthorized || strings.Contains(rr.Body.String(), "STATUS_CHECK") {
			t.Fatalf("pre2fa harus 401 sebelum checker: %d %s", rr.Code, rr.Body.String())
		}
	})

	t.Run("wrong role rejected before unavailable DB", func(t *testing.T) {
		claims := &auth.Claims{UserID: "student-1", TenantID: "tenant-1", Role: "student", Typ: "student", SID: "student-1"}
		token, err := auth.SignAccessToken(secret, claims, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
		if rr.Code != http.StatusForbidden || strings.Contains(rr.Body.String(), "STATUS_CHECK") {
			t.Fatalf("role salah harus 403 sebelum checker: %d %s", rr.Code, rr.Body.String())
		}
	})
}
