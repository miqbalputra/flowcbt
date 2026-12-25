package main

import (
	"context"
	"log/slog"
	"testing"

	"flowcbt/backend/internal/config"
)

func TestWorkerMigrateWithAppURLUsesExplicitConfigDSN(t *testing.T) {
	original := migrateWorkerWithAppURL
	t.Cleanup(func() { migrateWorkerWithAppURL = original })
	const adminDSN = "postgres://admin_user:admin-secret@db:5432/flowcbt"
	const appDSN = "postgres://flowcbt_app:app-secret@db:5432/flowcbt"
	type call struct {
		admin, app  string
		files       map[string]string
		logger      *slog.Logger
		hasDeadline bool
		count       int
	}
	var got call
	migrateWorkerWithAppURL = func(ctx context.Context, adminURL, appURL string, files map[string]string, logger *slog.Logger) error {
		_, got.hasDeadline = ctx.Deadline()
		got.admin, got.app, got.files, got.logger = adminURL, appURL, files, logger
		got.count++
		return nil
	}
	if err := migrateWorker(&config.Config{DatabaseURL: adminDSN, DatabaseAppURL: appDSN}); err != nil {
		t.Fatalf("migrateWorker: %v", err)
	}
	if got.count != 1 || got.admin != adminDSN || got.app != appDSN {
		t.Fatalf("DSN migrasi = count %d admin %q app %q", got.count, got.admin, got.app)
	}
	if !got.hasDeadline || got.logger == nil || got.files["0001_init.up.sql"] == "" {
		t.Fatalf("konteks/logger/migrasi tidak diteruskan lengkap: %+v", got)
	}
}
