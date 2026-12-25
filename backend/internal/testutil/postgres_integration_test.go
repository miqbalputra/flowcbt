//go:build postgresql_integration

package testutil

import (
	"strings"
	"testing"
)

func TestRequireDisposablePostgresGuard(t *testing.T) {
	const remoteDSN = "postgresql://user:pass@192.0.2.1:5432/flowcbt?sslmode=disable"

	t.Run("opt-in wajib sebelum parse/koneksi", func(t *testing.T) {
		t.Setenv(AllowDestructivePostgresEnv, "")
		err := RequireDisposablePostgres(remoteDSN)
		if err == nil || !strings.Contains(err.Error(), AllowDestructivePostgresEnv+"=true") {
			t.Fatalf("missing opt-in harus ditolak: %v", err)
		}
	})

	t.Run("non-loopback ditolak meskipun opt-in ada", func(t *testing.T) {
		t.Setenv(AllowDestructivePostgresEnv, "true")
		err := RequireDisposablePostgres(remoteDSN)
		if err == nil || !strings.Contains(err.Error(), "non-loopback") {
			t.Fatalf("remote host harus ditolak sebelum koneksi: %v", err)
		}
	})

	for _, host := range []string{"127.0.0.1", "::1", "localhost"} {
		t.Run("loopback_"+host, func(t *testing.T) {
			t.Setenv(AllowDestructivePostgresEnv, "true")
			dsn := "postgresql://user:pass@" + host + ":5432/flowcbt?sslmode=disable"
			if host == "::1" {
				dsn = "postgresql://user:pass@[::1]:5432/flowcbt?sslmode=disable"
			}
			if err := RequireDisposablePostgres(dsn); err != nil {
				t.Fatalf("loopback disposable ditolak: %v", err)
			}
		})
	}

	t.Run("DSN kosong ditolak", func(t *testing.T) {
		t.Setenv(AllowDestructivePostgresEnv, "true")
		if err := RequireDisposablePostgres(" "); err == nil {
			t.Fatal("DSN kosong harus ditolak")
		}
	})
}
