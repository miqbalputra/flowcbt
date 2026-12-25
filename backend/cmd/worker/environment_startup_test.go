package main

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"testing"

	"flowcbt/backend/internal/config"
	"flowcbt/backend/internal/db"
)

func unsetWorkerAppEnvironment(t *testing.T) {
	t.Helper()
	old, present := os.LookupEnv("APP_ENV")
	if err := os.Unsetenv("APP_ENV"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if present {
			_ = os.Setenv("APP_ENV", old)
		} else {
			_ = os.Unsetenv("APP_ENV")
		}
	})
}

func TestRunWorkerUnsetEnvironmentStopsBeforeMigrationAndConnect(t *testing.T) {
	unsetWorkerAppEnvironment(t)
	t.Setenv("WORKER_RUN_MIGRATIONS", "true")
	originalMigrate := migrateWorkerWithAppURL
	originalConnect := connectWorkerDB
	t.Cleanup(func() {
		migrateWorkerWithAppURL = originalMigrate
		connectWorkerDB = originalConnect
	})
	migrationCalled, connectCalled := false, false
	migrateWorkerWithAppURL = func(context.Context, string, string, map[string]string, *slog.Logger) error {
		migrationCalled = true
		return nil
	}
	connectWorkerDB = func(context.Context, string, string, config.DBPoolConfig) (*db.DB, error) {
		connectCalled = true
		return nil, nil
	}

	err := runWorker()
	if err == nil || !strings.Contains(err.Error(), "APP_ENV") {
		t.Fatalf("worker unset harus gagal pada FailFast: %v", err)
	}
	if migrationCalled || connectCalled {
		t.Fatalf("unset mencapai migrasi/koneksi: migration=%v connect=%v", migrationCalled, connectCalled)
	}
}

func TestWorkerEnvironmentHelperFailsClosedOnlyWhenUnset(t *testing.T) {
	unsetWorkerAppEnvironment(t)
	if !isProductionEnvironment(nil) {
		t.Fatal("APP_ENV unset tidak boleh mengaktifkan log-only development")
	}
	for _, environment := range []string{config.EnvironmentDevelopment, config.EnvironmentTest} {
		t.Setenv("APP_ENV", environment)
		if isProductionEnvironment(nil) {
			t.Errorf("environment eksplisit %s salah dianggap production", environment)
		}
	}
}
