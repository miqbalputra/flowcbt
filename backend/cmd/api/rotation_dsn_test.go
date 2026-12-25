package main

import (
	"context"
	"strings"
	"testing"

	"flowcbt/backend/internal/config"
)

func TestAPIRotateAppRoleCredentialsUsesExplicitConfigDSN(t *testing.T) {
	original := rotateAppRoleCredentialsWithDSN
	t.Cleanup(func() { rotateAppRoleCredentialsWithDSN = original })
	const adminDSN = "postgres://admin_user:new-admin-secret@db:5432/flowcbt"
	const appDSN = "postgres://flowcbt_app:new-app-secret@db:5432/flowcbt"
	calls := 0
	rotateAppRoleCredentialsWithDSN = func(ctx context.Context, adminURL, appURL string) error {
		calls++
		if _, ok := ctx.Deadline(); !ok {
			t.Error("rotasi harus mempunyai deadline")
		}
		if adminURL != adminDSN || appURL != appDSN {
			t.Errorf("DSN rotasi admin=%q app=%q", adminURL, appURL)
		}
		return nil
	}
	if err := rotateAppRoleCredentials(&config.Config{DatabaseURL: adminDSN, DatabaseAppURL: appDSN}); err != nil {
		t.Fatalf("rotateAppRoleCredentials: %v", err)
	}
	if calls != 1 {
		t.Fatalf("jumlah panggilan rotasi=%d, want 1", calls)
	}
}

func TestRunWithOptionsRejectsCombinedMaintenanceModes(t *testing.T) {
	err := runWithOptions(true, true)
	if err == nil || !strings.Contains(err.Error(), "tidak boleh dipakai bersamaan") {
		t.Fatalf("kombinasi mode maintenance harus ditolak sebelum membaca config/DB, got %v", err)
	}
}
