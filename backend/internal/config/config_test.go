package config

import (
	"strings"
	"testing"
)

const hardenedTestSnapshotKey = "4e110c0c1f102b67356bbc2dfe22e5af14b0950437248b1b76fcb8ed035b0b18"

func hardenedValidProductionConfig() Config {
	return Config{
		Env:                   EnvironmentProduction,
		JWTSecret:             "jwt-test-secret-0123456789abcdef-0123456789abcdef",
		SeedSuperAdminPass:    "BukanDefault123!",
		DatabaseURL:           "postgres://flowcbt:admin-secret-123!@127.0.0.1:5433/flowcbt?sslmode=disable",
		DatabaseAppURL:        "postgres://flowcbt_app:app-secret-123!@127.0.0.1:5433/flowcbt?sslmode=disable",
		SnapshotEncryptionKey: hardenedTestSnapshotKey,
		PublicBaseURL:         "https://cbt.example.id",
	}
}

func TestFailFastBlocksProductionWithDefaults(t *testing.T) {
	c := &Config{
		Env:                EnvironmentProduction,
		JWTSecret:          defaultJWTSecret,
		SeedSuperAdminPass: defaultSeedPass,
		DatabaseURL:        defaultAdminDNS,
		DatabaseAppURL:     defaultAppDNS,
	}
	err := c.FailFast()
	if err == nil {
		t.Fatal("harus menolak secret default di production")
	}
	for _, want := range []string{"JWT_SECRET", "SEED_SUPERADMIN_PASS", "DATABASE_URL", "DATABASE_APP_URL", "SNAPSHOT_ENCRYPTION_KEY", "PUBLIC_BASE_URL"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("pesan tegas harus menyebut %s; dapat: %s", want, err)
		}
	}
}

func TestFailFastPassesProductionWithRealSecrets(t *testing.T) {
	c := hardenedValidProductionConfig()
	if err := c.FailFast(); err != nil {
		t.Fatalf("production dengan secret nyata harus lolos; dapat: %s", err)
	}
}

func TestFailFastRejectsBadSnapshotKey(t *testing.T) {
	base := hardenedValidProductionConfig()
	if err := base.FailFast(); err != nil {
		t.Fatalf("baseline harus lolos: %s", err)
	}
	for _, tc := range []struct{ key, want string }{
		{"", "belum diset"},
		{"abczz", "64 karakter hex"},
		{strings.Repeat("41", 31), "64 karakter hex"},
		{strings.Repeat("0", 64), "byte nol"},
		{strings.Repeat("ab", 32), "pola byte berulang"},
		{strings.Repeat("0001020304050607", 4), "pola byte berulang"},
	} {
		c := base
		c.SnapshotEncryptionKey = tc.key
		err := c.FailFast()
		if err == nil {
			t.Fatalf("key %q harus ditolak", tc.key)
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("key %q: pesan harus memuat %q; dapat: %s", tc.key, tc.want, err)
		}
	}
}

func TestFailFastSkippedInDevelopment(t *testing.T) {
	c := &Config{Env: "development"} // semua default tetap boleh untuk dev
	if err := c.FailFast(); err != nil {
		t.Fatalf("development tidak boleh divalidasi keras; dapat: %s", err)
	}
}
