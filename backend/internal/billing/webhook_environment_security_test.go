package billing

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/app"
	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/config"
	"flowcbt/backend/internal/ctxinfo"

	"github.com/go-chi/chi/v5"
)

func TestPublicWebhooksWithoutKeysFailClosedInEveryEnvironment(t *testing.T) {
	for _, env := range []string{"development", "test", "staging", "production", "prod", "", "unknown"} {
		t.Run(fmt.Sprintf("env=%q", env), func(t *testing.T) {
			t.Setenv("MAYAR_WEBHOOK_SECRET", "")
			t.Setenv("MIDTRANS_SERVER_KEY", "")
			m := Init(app.New(&config.Config{Env: env}, nil))

			mayarReq := httptest.NewRequest(http.MethodPost, "/webhooks/payment/mayar",
				strings.NewReader(`{"order_id":"order-1","status":"PENDING"}`))
			mayarRR := httptest.NewRecorder()
			m.webhookMayar(mayarRR, mayarReq)
			if mayarRR.Code != http.StatusServiceUnavailable || !strings.Contains(mayarRR.Body.String(), "WEBHOOK_NOT_CONFIGURED") {
				t.Errorf("Mayar tanpa secret harus 503 sebelum DB: code=%d body=%s", mayarRR.Code, mayarRR.Body.String())
			}

			midtransReq := httptest.NewRequest(http.MethodPost, "/webhooks/payment/midtrans", strings.NewReader(`{}`))
			midtransRR := httptest.NewRecorder()
			m.webhookMidtrans(midtransRR, midtransReq)
			if midtransRR.Code != http.StatusServiceUnavailable || !strings.Contains(midtransRR.Body.String(), "WEBHOOK_NOT_CONFIGURED") {
				t.Errorf("Midtrans tanpa key harus 503 sebelum DB: code=%d body=%s", midtransRR.Code, midtransRR.Body.String())
			}
		})
	}
}

func TestProtectedEnvironmentsRejectEmptyMayarSignature(t *testing.T) {
	t.Setenv("MAYAR_WEBHOOK_SECRET", mayarTestSecret)
	for _, env := range []string{"development", "test", "staging", "production"} {
		t.Run(env, func(t *testing.T) {
			m := Init(app.New(&config.Config{Env: env}, nil))
			req := httptest.NewRequest(http.MethodPost, "/webhooks/payment/mayar",
				strings.NewReader(`{"order_id":"order-1","status":"PENDING"}`))
			rr := httptest.NewRecorder()
			m.webhookMayar(rr, req)
			if rr.Code != http.StatusUnauthorized || !strings.Contains(rr.Body.String(), "SIGNATURE_INVALID") {
				t.Fatalf("signature kosong harus 401 sebelum DB: code=%d body=%s", rr.Code, rr.Body.String())
			}
		})
	}
}

func TestMidtransRejectsEmptyAndWrongSignatureBeforeDB(t *testing.T) {
	const serverKey = "unit-test-only-midtrans-server-key"
	t.Setenv("MIDTRANS_SERVER_KEY", serverKey)
	for _, env := range []string{"development", "test", "staging", "production"} {
		for _, tc := range []struct {
			name      string
			signature string
		}{
			{name: "kosong"},
			{name: "salah", signature: "0000"},
		} {
			t.Run(env+"/"+tc.name, func(t *testing.T) {
				m := Init(app.New(&config.Config{Env: env}, nil))
				body := fmt.Sprintf(`{"order_id":"order-1","status_code":"200","gross_amount":"40000.00","transaction_status":"settlement","signature_key":%q}`, tc.signature)
				req := httptest.NewRequest(http.MethodPost, "/webhooks/payment/midtrans", strings.NewReader(body))
				rr := httptest.NewRecorder()
				m.webhookMidtrans(rr, req)
				if rr.Code != http.StatusUnauthorized || !strings.Contains(rr.Body.String(), "SIGNATURE_INVALID") {
					t.Fatalf("signature invalid harus 401 sebelum DB: code=%d body=%s", rr.Code, rr.Body.String())
				}
			})
		}
	}
}

func TestIsExplicitDevelopmentEnv(t *testing.T) {
	for _, env := range []string{"development", "dev", "local", " DEV "} {
		if !isExplicitDevelopmentEnv(env) {
			t.Errorf("development eksplisit %q harus diterima", env)
		}
	}
	for _, env := range []string{"", "test", "testing", "staging", "stage", "production", "prod", "unknown", "productionx"} {
		if isExplicitDevelopmentEnv(env) {
			t.Errorf("environment terproteksi/invalid %q tidak boleh membuka simulasi", env)
		}
	}
}

func TestSimulatePayDisabledOutsideExplicitDevelopment(t *testing.T) {
	const jwtSecret = "unit-test-simulate-jwt-secret"
	claims := &auth.Claims{UserID: "owner-1", TenantID: "tenant-1", Role: "owner", Typ: "staff"}
	for _, env := range []string{"test", "staging", "production", "prod", "", "unknown"} {
		t.Run(fmt.Sprintf("env=%q", env), func(t *testing.T) {
			m := Init(app.New(&config.Config{Env: env, JWTSecret: jwtSecret}, nil))

			// Defense-in-depth pada handler walaupun route tidak di-mount.
			directReq := httptest.NewRequest(http.MethodPost, "/billing/simulate-pay", strings.NewReader(`{"order_id":"order-1"}`)).
				WithContext(ctxinfo.WithClaims(context.Background(), claims))
			directRR := httptest.NewRecorder()
			m.simulatePay(directRR, directReq)
			if directRR.Code != http.StatusForbidden || !strings.Contains(directRR.Body.String(), "SIMULATE_PAY_DISABLED") {
				t.Errorf("handler simulasi harus fail-closed: code=%d body=%s", directRR.Code, directRR.Body.String())
			}

			token, err := auth.SignAccessToken(jwtSecret, claims, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			router := chi.NewRouter()
			m.Routes(router)
			req := httptest.NewRequest(http.MethodPost, "/billing/simulate-pay", strings.NewReader(`{"order_id":"order-1"}`))
			req.Header.Set("Authorization", "Bearer "+token)
			rr := httptest.NewRecorder()
			router.ServeHTTP(rr, req)
			if rr.Code != http.StatusNotFound {
				t.Errorf("route simulasi harus absent di environment ini: code=%d body=%s", rr.Code, rr.Body.String())
			}
		})
	}
}

func TestSimulatePayDevelopmentRetainsOwnerAndStaffGuard(t *testing.T) {
	m := Init(app.New(&config.Config{Env: "development"}, nil))
	tests := []struct {
		name     string
		claims   *auth.Claims
		wantCode int
	}{
		{name: "tanpa claims", wantCode: http.StatusUnauthorized},
		{name: "teacher bukan owner", claims: &auth.Claims{UserID: "teacher-1", TenantID: "tenant-1", Role: "teacher", Typ: "staff"}, wantCode: http.StatusForbidden},
		{name: "owner bukan staff", claims: &auth.Claims{UserID: "owner-1", TenantID: "tenant-1", Role: "owner", Typ: "student"}, wantCode: http.StatusForbidden},
		{name: "superadmin bukan owner", claims: &auth.Claims{UserID: "admin-1", TenantID: "tenant-1", Role: "superadmin", Typ: "staff"}, wantCode: http.StatusForbidden},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/billing/simulate-pay", strings.NewReader(`{"order_id":"order-1"}`))
			if tc.claims != nil {
				req = req.WithContext(ctxinfo.WithClaims(context.Background(), tc.claims))
			}
			rr := httptest.NewRecorder()
			m.simulatePay(rr, req)
			if rr.Code != tc.wantCode {
				t.Fatalf("guard owner/staff berubah: code=%d, mau %d; body=%s", rr.Code, tc.wantCode, rr.Body.String())
			}
		})
	}
}
