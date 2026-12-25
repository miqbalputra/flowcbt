package main

import (
	"context"
	"log/slog"
	"testing"

	"flowcbt/backend/internal/config"
)

func TestSeedMigrateWithAppURLUsesExplicitConfigDSN(t *testing.T) {
	original := migrateSeedWithAppURL
	t.Cleanup(func() { migrateSeedWithAppURL = original })
	const adminDSN = "postgres://admin_user:admin-secret@db:5432/flowcbt"
	const appDSN = "postgres://flowcbt_app:app-secret@db:5432/flowcbt"
	type call struct {
		admin, app string
		files      map[string]string
		logger     *slog.Logger
		count      int
	}
	var got call
	migrateSeedWithAppURL = func(_ context.Context, adminURL, appURL string, files map[string]string, logger *slog.Logger) error {
		got.admin, got.app, got.files, got.logger = adminURL, appURL, files, logger
		got.count++
		return nil
	}
	if err := migrateSeed(context.Background(), &config.Config{DatabaseURL: adminDSN, DatabaseAppURL: appDSN}); err != nil {
		t.Fatalf("migrateSeed: %v", err)
	}
	if got.count != 1 || got.admin != adminDSN || got.app != appDSN {
		t.Fatalf("DSN migrasi = count %d admin %q app %q", got.count, got.admin, got.app)
	}
	if got.logger == nil || got.files["0001_init.up.sql"] == "" {
		t.Fatalf("logger/migrasi tidak diteruskan lengkap: %+v", got)
	}
}
