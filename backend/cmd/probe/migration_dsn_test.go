package main

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"flowcbt/backend/internal/config"
)

func TestProbeMigrateWithAppURLUsesExplicitConfigDSN(t *testing.T) {
	original := migrateProbeWithAppURL
	t.Cleanup(func() { migrateProbeWithAppURL = original })
	const adminDSN = "postgres://admin_user:admin-secret@db:5432/flowcbt"
	const appDSN = "postgres://flowcbt_app:app-secret@db:5432/flowcbt"
	type call struct {
		admin, app string
		files      map[string]string
		logger     *slog.Logger
		count      int
	}
	var got call
	migrateProbeWithAppURL = func(_ context.Context, adminURL, appURL string, files map[string]string, logger *slog.Logger) error {
		got.admin, got.app, got.files, got.logger = adminURL, appURL, files, logger
		got.count++
		return nil
	}
	if err := migrateProbe(context.Background(), &config.Config{DatabaseURL: adminDSN, DatabaseAppURL: appDSN}); err != nil {
		t.Fatalf("migrateProbe: %v", err)
	}
	if got.count != 1 || got.admin != adminDSN || got.app != appDSN {
		t.Fatalf("DSN migrasi = count %d admin %q app %q", got.count, got.admin, got.app)
	}
	if got.logger == nil || got.files["0001_init.up.sql"] == "" {
		t.Fatalf("logger/migrasi tidak diteruskan lengkap: %+v", got)
	}
}

func TestProbeMigrationTimeout(t *testing.T) {
	t.Setenv("MIGRATION_TIMEOUT", "2s")
	if got := probeMigrationTimeout(); got != 2*time.Second {
		t.Fatalf("duration timeout = %s", got)
	}
	t.Setenv("MIGRATION_TIMEOUT", "3")
	if got := probeMigrationTimeout(); got != 3*time.Second {
		t.Fatalf("seconds timeout = %s", got)
	}
	t.Setenv("MIGRATION_TIMEOUT", "invalid")
	if got := probeMigrationTimeout(); got != time.Minute {
		t.Fatalf("fallback timeout = %s", got)
	}
}
