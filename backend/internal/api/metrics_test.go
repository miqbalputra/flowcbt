package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"flowcbt/backend/internal/app"
	"flowcbt/backend/internal/config"
)

func TestMetricsEndpointRequiresConfiguredToken(t *testing.T) {
	t.Run("tidak dipasang tanpa token", func(t *testing.T) {
		cfg := &config.Config{Env: "test", JWTSecret: "metrics-test", CORSAllowedOrigins: []string{"*"}}
		router := NewRouter(app.New(cfg, nil))
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if rr.Code != http.StatusNotFound {
			t.Fatalf("tanpa METRICS_TOKEN /metrics harus 404, dapat %d", rr.Code)
		}
	})

	cfg := &config.Config{
		Env: "test", JWTSecret: "metrics-test", CORSAllowedOrigins: []string{"*"},
		MetricsToken: "scrape-secret",
	}
	router := NewRouter(app.New(cfg, nil))

	// Hasilkan satu permintaan sukses dan satu gagal sebelum scrape.
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/healthz", nil))
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/tidak-ada", nil))

	t.Run("tanpa token ditolak", func(t *testing.T) {
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("tanpa token harus 401, dapat %d", rr.Code)
		}
	})

	t.Run("token salah ditolak", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		req.Header.Set("Authorization", "Bearer salah")
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("token salah harus 401, dapat %d", rr.Code)
		}
	})

	t.Run("token benar mengembalikan format Prometheus", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		req.Header.Set("Authorization", "Bearer scrape-secret")
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
		}
		body, _ := io.ReadAll(rr.Body)
		text := string(body)
		for _, want := range []string{
			"# TYPE flowcbt_http_requests_total counter",
			`flowcbt_http_requests_total{method="GET",route="/healthz",status="200"} 1`,
			`flowcbt_http_requests_total{method="GET",route="unmatched",status="404"} 1`,
			"flowcbt_http_request_duration_seconds_bucket",
			"flowcbt_http_request_duration_seconds_count",
			"flowcbt_http_requests_in_flight",
		} {
			if !strings.Contains(text, want) {
				t.Fatalf("keluaran metrik tidak memuat %q:\n%s", want, text)
			}
		}
		if rr.Header().Get("Content-Type") != "text/plain; version=0.0.4; charset=utf-8" {
			t.Fatalf("content-type salah: %q", rr.Header().Get("Content-Type"))
		}
	})
}
