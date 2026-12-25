//go:build postgresql_integration

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/config"
	"flowcbt/backend/internal/db"
	"flowcbt/backend/internal/testutil"

	"github.com/jackc/pgx/v5"
)

func workerACLRandomSuffix(t *testing.T) string {
	t.Helper()
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(raw[:])
}

func workerACLURL(base *url.URL, database, username, password string) string {
	clone := *base
	clone.Path = "/" + database
	clone.RawPath = ""
	if username != "" {
		clone.User = url.UserPassword(username, password)
	}
	return clone.String()
}

func workerACLIdentifier(value string) string {
	return `"` + strings.ReplaceAll(value, `"`, `""`) + `"`
}

func TestWorkerMigrationDisabledACLIntegration(t *testing.T) {
	adminURL := strings.TrimSpace(os.Getenv("FLOWCBT_TEST_POSTGRES_ADMIN_URL"))
	if adminURL == "" {
		t.Fatal("FLOWCBT_TEST_POSTGRES_ADMIN_URL wajib; SKIP tidak diizinkan")
	}
	if err := testutil.RequireDisposablePostgres(adminURL); err != nil {
		t.Fatal(err)
	}
	base, err := url.Parse(adminURL)
	if err != nil || base.Hostname() == "" {
		t.Fatalf("admin URL tidak valid: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	suffix := workerACLRandomSuffix(t)
	adminRole := "flowcbt_worker_admin_" + suffix
	appRole := "flowcbt_worker_app_" + suffix
	databaseName := "flowcbt_worker_" + suffix
	adminPassword := workerACLRandomSuffix(t) + workerACLRandomSuffix(t)
	appPassword := workerACLRandomSuffix(t) + workerACLRandomSuffix(t)
	scenarioAdminURL := workerACLURL(base, databaseName, adminRole, adminPassword)
	scenarioAppURL := workerACLURL(base, databaseName, appRole, appPassword)

	provision, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		t.Fatal(err)
	}
	statements := []string{
		fmt.Sprintf(`CREATE ROLE %s WITH LOGIN NOSUPERUSER NOCREATEDB CREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS PASSWORD '%s'`, workerACLIdentifier(adminRole), adminPassword),
		fmt.Sprintf(`CREATE DATABASE %s OWNER %s`, workerACLIdentifier(databaseName), workerACLIdentifier(adminRole)),
		fmt.Sprintf(`CREATE ROLE %s WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD '%s'`, workerACLIdentifier(appRole), appPassword),
	}
	for _, statement := range statements {
		if _, err := provision.Exec(ctx, statement); err != nil {
			provision.Close(context.Background())
			t.Fatal(err)
		}
	}
	provision.Close(context.Background())
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cleanupCancel()
		conn, err := pgx.Connect(cleanupCtx, adminURL)
		if err != nil {
			t.Errorf("cleanup connect: %v", err)
			return
		}
		defer conn.Close(context.Background())
		_, _ = conn.Exec(cleanupCtx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname=$1 OR usename=$2 OR usename=$3`, databaseName, appRole, adminRole)
		_, _ = conn.Exec(cleanupCtx, fmt.Sprintf(`DROP DATABASE IF EXISTS %s`, workerACLIdentifier(databaseName)))
		_, _ = conn.Exec(cleanupCtx, fmt.Sprintf(`DROP ROLE IF EXISTS %s`, workerACLIdentifier(appRole)))
		_, _ = conn.Exec(cleanupCtx, fmt.Sprintf(`DROP ROLE IF EXISTS %s`, workerACLIdentifier(adminRole)))
	})

	setup, err := pgx.Connect(ctx, workerACLURL(base, databaseName, "", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer setup.Close(context.Background())
	for _, statement := range []string{
		`CREATE TABLE public.tenants (id INT)`,
		`CREATE TABLE public.app_settings (secret TEXT)`,
	} {
		if _, err := setup.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}

	t.Setenv("WORKER_RUN_MIGRATIONS", "false")
	originalMigrate := migrateWorkerWithAppURL
	originalConnect := connectWorkerDB
	t.Cleanup(func() {
		migrateWorkerWithAppURL = originalMigrate
		connectWorkerDB = originalConnect
	})
	migrationCalled := false
	migrateWorkerWithAppURL = func(context.Context, string, string, map[string]string, *slog.Logger) error {
		migrationCalled = true
		return fmt.Errorf("migrasi tidak boleh dipanggil saat disabled")
	}
	connectWorkerDB = db.ConnectWithPoolConfig
	cfg := &config.Config{
		Env: config.EnvironmentTest, DatabaseURL: scenarioAdminURL, DatabaseAppURL: scenarioAppURL,
		DBPool: config.DefaultDBPoolConfig(),
	}

	if _, err := setup.Exec(ctx, `GRANT TRUNCATE ON TABLE public.tenants TO PUBLIC`); err != nil {
		t.Fatal(err)
	}
	database, err := startWorkerDatabase(cfg)
	if database != nil {
		database.Close()
		t.Fatal("worker membuka pool dengan PUBLIC TRUNCATE")
	}
	if err == nil || !strings.Contains(err.Error(), "public.tenants:TRUNCATE") {
		t.Fatalf("PUBLIC TRUNCATE tidak ditolak worker: %v", err)
	}
	if migrationCalled {
		t.Fatal("WORKER_RUN_MIGRATIONS=false memanggil migrasi")
	}

	if _, err := setup.Exec(ctx, `REVOKE TRUNCATE ON TABLE public.tenants FROM PUBLIC`); err != nil {
		t.Fatal(err)
	}
	if _, err := setup.Exec(ctx, `GRANT SELECT (secret) ON TABLE public.app_settings TO PUBLIC`); err != nil {
		t.Fatal(err)
	}
	database, err = startWorkerDatabase(cfg)
	if database != nil {
		database.Close()
		t.Fatal("worker membuka pool dengan PUBLIC column grant")
	}
	if err == nil || !strings.Contains(err.Error(), "public.app_settings:SELECT:COLUMN") {
		t.Fatalf("PUBLIC column grant tidak ditolak worker: %v", err)
	}
	if migrationCalled {
		t.Fatal("migrasi dipanggil pada skenario column grant")
	}

	if _, err := setup.Exec(ctx, `REVOKE SELECT (secret) ON TABLE public.app_settings FROM PUBLIC`); err != nil {
		t.Fatal(err)
	}
	database, err = startWorkerDatabase(cfg)
	if err != nil {
		t.Fatalf("kontrol worker ACL aman ditolak: %v", err)
	}
	if database == nil {
		t.Fatal("kontrol aman tidak mengembalikan DB")
	}
	database.Close()
	if migrationCalled {
		t.Fatal("migrasi dipanggil pada kontrol aman")
	}
}
