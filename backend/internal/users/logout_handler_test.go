package users

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/app"
	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/config"
	"flowcbt/backend/internal/httpmw"

	"github.com/go-chi/chi/v5"
)

func TestStaffLogoutRouteAllowsExpiredAccessButRequiresCSRF(t *testing.T) {
	const secret = "staff-logout-route-test"
	m := Init(app.New(&config.Config{JWTSecret: secret}, nil))
	router := chi.NewRouter()
	m.Routes(router)
	claims := &auth.Claims{UserID: "user-1", TenantID: "tenant-1", Role: "owner", Typ: "staff"}
	expired, err := auth.SignAccessToken(secret, claims, -time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("expired access tanpa CSRF tidak mencapai handler", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
		req.Header.Set("Authorization", "Bearer "+expired)
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
		if rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "LOGOUT_CSRF_REQUIRED") {
			t.Fatalf("logout harus public+CSRF, bukan 401 RequireAuth: %d %s", rr.Code, rr.Body.String())
		}
	})

	t.Run("expired access mencapai handler dan cookie dipertahankan saat DB unavailable", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
		req.Header.Set("Authorization", "Bearer "+expired)
		req.Header.Set(httpmw.LogoutCSRFHeader, httpmw.LogoutCSRFValue)
		req.AddCookie(&http.Cookie{Name: "flowcbt_rt", Value: "cookie-must-survive"})
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
		if rr.Code != http.StatusServiceUnavailable || !strings.Contains(rr.Body.String(), "DATABASE_UNAVAILABLE") {
			t.Fatalf("expired access harus mencapai handler credential, bukan 401 RequireAuth: %d %s", rr.Code, rr.Body.String())
		}
		for _, cookie := range rr.Result().Cookies() {
			if cookie.Name == "flowcbt_rt" && cookie.MaxAge < 0 {
				t.Fatalf("cookie dibuang sebelum retry aman: %#v", rr.Result().Cookies())
			}
		}
	})

	t.Run("missing credential tetap explicit dan cookie kosong dibersihkan", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
		req.Header.Set(httpmw.LogoutCSRFHeader, httpmw.LogoutCSRFValue)
		req.AddCookie(&http.Cookie{Name: "flowcbt_rt", Value: ""})
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
		if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "LOGOUT_CREDENTIAL_REQUIRED") {
			t.Fatalf("missing credential harus 400: %d %s", rr.Code, rr.Body.String())
		}
		found := false
		for _, cookie := range rr.Result().Cookies() {
			if cookie.Name == "flowcbt_rt" && cookie.MaxAge < 0 && !cookie.Expires.IsZero() {
				found = true
			}
		}
		if !found {
			t.Fatalf("cookie kosong tidak dibersihkan: %#v", rr.Result().Cookies())
		}
	})
}
