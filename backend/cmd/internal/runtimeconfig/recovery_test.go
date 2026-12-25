package runtimeconfig

import (
	"strings"
	"testing"

	"flowcbt/backend/internal/config"
)

const runtimeTestSnapshotKey = "4e110c0c1f102b67356bbc2dfe22e5af14b0950437248b1b76fcb8ed035b0b18"

func validRuntimeProductionConfig() *config.Config {
	return &config.Config{
		Env:                   config.EnvironmentProduction,
		PublicBaseURL:         "https://cbt.example.id",
		JWTSecret:             "jwt-test-secret-0123456789abcdef-0123456789abcdef",
		SeedSuperAdminPass:    "correct horse battery staple",
		DatabaseURL:           "postgres://runtime_admin:runtime-admin-pass@127.0.0.1:5432/flowcbt",
		DatabaseAppURL:        "postgres://runtime_app:runtime-app-pass@127.0.0.1:5432/flowcbt",
		SnapshotEncryptionKey: runtimeTestSnapshotKey,
	}
}

func TestValidateHTTPSBaseURL(t *testing.T) {
	valid := []string{
		"https://cbt.example.id",
		"HTTPS://cbt.example.id/",
		"https://cbt.example.id:8443/school",
	}
	for _, raw := range valid {
		if err := ValidateHTTPSBaseURL(raw); err != nil {
			t.Errorf("URL valid ditolak %q: %v", raw, err)
		}
	}

	invalid := []string{
		"",
		"http://cbt.example.id",
		"ftp://cbt.example.id",
		"//cbt.example.id",
		"https://",
		"https://user:pass@cbt.example.id",
		"https://cbt.example.id?next=/login",
		"https://cbt.example.id#fragment",
		" https://cbt.example.id",
		"https://cbt.example.id/a b",
		"https://cbt.example.id:0",
		"https://cbt.example.id:65536",
		"https://cbt.example.id:bad",
	}
	for _, raw := range invalid {
		if err := ValidateHTTPSBaseURL(raw); err == nil {
			t.Errorf("URL invalid diterima %q", raw)
		}
	}
}

func TestFailFastIncludesRecoveryAndInternalValidation(t *testing.T) {
	cfg := validRuntimeProductionConfig()
	cfg.PublicBaseURL = "http://cbt.example.id"
	if err := FailFast(cfg); err == nil || !strings.Contains(err.Error(), "PUBLIC_BASE_URL") {
		t.Fatalf("guard recovery tidak dijalankan oleh FailFast: %v", err)
	}
	cfg.PublicBaseURL = "https://cbt.example.id"
	if err := FailFast(cfg); err != nil {
		t.Fatalf("konfigurasi production valid ditolak: %v", err)
	}
	if err := FailFast(&config.Config{Env: config.EnvironmentDevelopment}); err != nil {
		t.Fatalf("development harus tetap kompatibel: %v", err)
	}
	if err := FailFast(&config.Config{Env: config.EnvironmentStaging}); err != nil {
		t.Fatalf("staging mengikuti semantic non-production owner: %v", err)
	}
}

func TestFailFastProductionAliasesCannotBypassValidation(t *testing.T) {
	for _, env := range []string{"production", " PROD ", "PrOd", "production\n"} {
		t.Run(strings.ReplaceAll(env, "\n", "\\n"), func(t *testing.T) {
			cfg := validRuntimeProductionConfig()
			cfg.Env = env
			cfg.PublicBaseURL = "http://cbt.example.id"
			if err := FailFast(cfg); err == nil || !strings.Contains(err.Error(), "PUBLIC_BASE_URL") {
				t.Fatalf("alias %q melewati validasi HTTPS: %v", env, err)
			}

			cfg = validRuntimeProductionConfig()
			cfg.Env = env
			cfg.JWTSecret = "dev-secret-change-me-in-production"
			if err := FailFast(cfg); err == nil || !strings.Contains(err.Error(), "JWT_SECRET") {
				t.Fatalf("alias %q melewati validasi secret owner: %v", env, err)
			}
			if cfg.Env != config.EnvironmentProduction {
				t.Fatalf("Env caller tidak dikanonikkan: %q", cfg.Env)
			}
		})
	}
}

func TestValidateProductionRecoveryUsesNormalizedEnvironment(t *testing.T) {
	for _, env := range []string{"development", "dev", "test", "testing", "staging", "stage"} {
		if err := ValidateProductionRecovery(&config.Config{Env: env, PublicBaseURL: "http://localhost:5173"}); err != nil {
			t.Errorf("environment %q seharusnya tetap kompatibel: %v", env, err)
		}
	}
	for _, env := range []string{"", "unknown", "productionish"} {
		if err := ValidateProductionRecovery(&config.Config{Env: env, PublicBaseURL: "https://cbt.example.id"}); err == nil {
			t.Errorf("environment invalid %q harus ditolak", env)
		}
	}
	for _, env := range []string{"production", "prod", " PRODUCTION "} {
		for _, raw := range []string{"", "http://cbt.example.id", "not-a-url"} {
			err := ValidateProductionRecovery(&config.Config{Env: env, PublicBaseURL: raw})
			if err == nil || !strings.Contains(err.Error(), "PUBLIC_BASE_URL") {
				t.Errorf("production %q dengan URL %q harus ditolak, got %v", env, raw, err)
			}
		}
		if err := ValidateProductionRecovery(&config.Config{Env: env, PublicBaseURL: "https://cbt.example.id"}); err != nil {
			t.Fatalf("HTTPS production %q ditolak: %v", env, err)
		}
	}
}

func TestEnvironmentSemanticFailClosed(t *testing.T) {
	if got := NormalizeEnvironment(" stage "); got != config.EnvironmentStaging {
		t.Fatalf("staging canonical = %q", got)
	}
	if got := NormalizeEnvironment("not-allowed"); got != "unknown" {
		t.Fatalf("unknown canonical = %q", got)
	}
	if !IsProductionEnvironment(" PROD ") || !IsProductionEnvironment("not-allowed") {
		t.Fatal("production alias/unknown harus fail-closed pada guard worker")
	}
	if IsProductionEnvironment("staging") || IsProductionEnvironment("development") {
		t.Fatal("environment non-production tidak boleh dianggap production")
	}
}
