package config

import (
	"net/url"
	"strings"
	"testing"
)

func TestNormalizeEnvironmentAllowlist(t *testing.T) {
	valid := map[string]string{
		" development ": EnvironmentDevelopment,
		"DEV":           EnvironmentDevelopment,
		"local":         EnvironmentDevelopment,
		" Test ":        EnvironmentTest,
		"TESTING":       EnvironmentTest,
		"stage":         EnvironmentStaging,
		" StAgIng ":     EnvironmentStaging,
		"prod":          EnvironmentProduction,
		" Production ":  EnvironmentProduction,
		"PRODUCTION":    EnvironmentProduction,
	}
	for raw, want := range valid {
		got, err := NormalizeEnvironment(raw)
		if err != nil || got != want {
			t.Errorf("NormalizeEnvironment(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{"", "   ", "prodish", "production ev", "unknown"} {
		if _, err := NormalizeEnvironment(raw); err == nil {
			t.Errorf("unknown environment %q harus error", raw)
		}
	}
}

func TestLoadPreservesInvalidEnvironmentForFailFast(t *testing.T) {
	t.Setenv("APP_ENV", " PrOd ")
	cfg := Load()
	if cfg.Env != EnvironmentProduction || !cfg.IsProduction() {
		t.Fatalf("alias production tidak dinormalisasi: %+v", cfg.Env)
	}
	for _, raw := range []string{"", "   ", "unknown"} {
		t.Setenv("APP_ENV", raw)
		cfg = Load()
		if err := cfg.FailFast(); err == nil || !strings.Contains(err.Error(), "APP_ENV") {
			t.Errorf("APP_ENV=%q harus gagal jelas, got %v", raw, err)
		}
	}
}

func TestProductionAliasesCannotBypassFailFast(t *testing.T) {
	for _, raw := range []string{"prod", "Production", " production ", "PRODUCTION"} {
		cfg := hardenedValidProductionConfig()
		cfg.Env = raw
		cfg.JWTSecret = "short"
		if err := cfg.FailFast(); err == nil || !strings.Contains(err.Error(), "JWT_SECRET") {
			t.Errorf("environment %q melewati guard: %v", raw, err)
		}
		if cfg.Env != EnvironmentProduction || !cfg.IsProduction() {
			t.Errorf("environment %q tidak dinormalisasi: %q", raw, cfg.Env)
		}
	}
}

func TestFailFastRejectsWeakSecrets(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{"jwt default", func(c *Config) { c.JWTSecret = defaultJWTSecret }, "JWT_SECRET"},
		{"jwt short", func(c *Config) { c.JWTSecret = "12345678901234567890123456789012"[:31] }, "JWT_SECRET"},
		{"jwt repeated", func(c *Config) { c.JWTSecret = strings.Repeat("x", 32) }, "JWT_SECRET"},
		{"seed default", func(c *Config) { c.SeedSuperAdminPass = defaultSeedPass }, "SEED_SUPERADMIN_PASS"},
		{"seed short", func(c *Config) { c.SeedSuperAdminPass = "Short1!" }, "SEED_SUPERADMIN_PASS"},
		{"seed common", func(c *Config) { c.SeedSuperAdminPass = "password1234" }, "SEED_SUPERADMIN_PASS"},
		{"seed password variant", func(c *Config) { c.SeedSuperAdminPass = "WeakPassword123" }, "SEED_SUPERADMIN_PASS"},
		{"seed admin variant", func(c *Config) { c.SeedSuperAdminPass = "Admin@12345678" }, "SEED_SUPERADMIN_PASS"},
		{"seed repeated", func(c *Config) { c.SeedSuperAdminPass = strings.Repeat("a", 14) }, "SEED_SUPERADMIN_PASS"},
		{"seed repeated pattern", func(c *Config) { c.SeedSuperAdminPass = "abcdabcdabcdabcd" }, "SEED_SUPERADMIN_PASS"},
		{"seed one class", func(c *Config) { c.SeedSuperAdminPass = "abcdefghijklmn" }, "SEED_SUPERADMIN_PASS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := hardenedValidProductionConfig()
			tc.mutate(&cfg)
			if err := cfg.FailFast(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("harus menolak dengan error %s, got %v", tc.want, err)
			}
		})
	}

	cfg := hardenedValidProductionConfig()
	cfg.SeedSuperAdminPass = "correct horse battery staple"
	if err := cfg.FailFast(); err != nil {
		t.Fatalf("passphrase panjang seharusnya diterima: %v", err)
	}
}

func TestFailFastParsesDSNAndRejectsDefaultCredentials(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{"admin default with query", func(c *Config) {
			c.DatabaseURL = "postgres://flowcbt:flowcbt_dev@127.0.0.1:5433/flowcbt?sslmode=require&application_name=other"
		}, "DATABASE_URL"},
		{"app default different host", func(c *Config) {
			c.DatabaseAppURL = "postgres://flowcbt_app:app_user_dev@production.example:5432/other?sslmode=require"
		}, "DATABASE_APP_URL"},
		{"default password different user", func(c *Config) { c.DatabaseURL = "postgres://other:flowcbt_dev@db/flowcbt" }, "DATABASE_URL"},
		{"malformed", func(c *Config) { c.DatabaseURL = "://bad" }, "DATABASE_URL"},
		{"keyword DSN", func(c *Config) { c.DatabaseURL = "host=db user=flowcbt password=secret dbname=flowcbt" }, "DATABASE_URL"},
		{"missing database", func(c *Config) { c.DatabaseURL = "postgres://flowcbt:secret@db" }, "DATABASE_URL"},
		{"empty username", func(c *Config) { c.DatabaseURL = "postgres://:secret@db/flowcbt" }, "DATABASE_URL"},
		{"empty password", func(c *Config) { c.DatabaseAppURL = "postgres://flowcbt_app@db/flowcbt" }, "DATABASE_APP_URL"},
		{"blank password", func(c *Config) { c.DatabaseAppURL = "postgres://flowcbt_app:%20@db/flowcbt" }, "DATABASE_APP_URL"},
		{"bad port", func(c *Config) { c.DatabaseURL = "postgres://flowcbt:secret@db:bad/flowcbt" }, "DATABASE_URL"},
		{"fragment", func(c *Config) { c.DatabaseURL = "postgres://flowcbt:secret@db/flowcbt#fragment" }, "DATABASE_URL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := hardenedValidProductionConfig()
			tc.mutate(&cfg)
			if err := cfg.FailFast(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("DSN invalid harus menolak dengan %s, got %v", tc.want, err)
			}
		})
	}
}

func TestConfigFailFastValidatesHTTPSDirectly(t *testing.T) {
	for _, raw := range []string{
		"", "http://cbt.example.id", "ftp://cbt.example.id", "https://",
		"https://user:pass@cbt.example.id", "https://cbt.example.id?next=/login",
		"https://cbt.example.id#fragment", " https://cbt.example.id", "https://cbt.example.id:bad",
	} {
		cfg := hardenedValidProductionConfig()
		cfg.PublicBaseURL = raw
		if err := cfg.FailFast(); err == nil || !strings.Contains(err.Error(), "PUBLIC_BASE_URL") {
			t.Errorf("PUBLIC_BASE_URL=%q harus ditolak langsung oleh Config.FailFast: %v", raw, err)
		}
	}
	cfg := hardenedValidProductionConfig()
	cfg.PublicBaseURL = "HTTPS://cbt.example.id:8443/school"
	if err := cfg.FailFast(); err != nil {
		t.Fatalf("HTTPS valid ditolak: %v", err)
	}
}

func TestDevelopmentAppDefaultHasNoPublicPassword(t *testing.T) {
	t.Setenv("DATABASE_APP_URL", "")
	cfg := Load()
	u, err := url.Parse(cfg.DatabaseAppURL)
	if err != nil {
		t.Fatal(err)
	}
	if _, present := u.User.Password(); present {
		t.Fatalf("default development app DSN masih memuat password: %s", u.Redacted())
	}
}
