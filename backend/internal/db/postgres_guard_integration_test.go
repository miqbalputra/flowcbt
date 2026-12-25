//go:build postgresql_integration

package db

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/config"
	"flowcbt/backend/internal/testutil"

	"github.com/jackc/pgx/v5"
)

// TestPostgresRoleGuardAndRLSIntegration memerlukan disposable PostgreSQL
// dengan admin SUPERUSER. Jangan arahkan ke production atau cluster bersama:
// test membuat/menghapus database dan role unik serta mengubah atribut role itu.
func TestPostgresRoleGuardAndRLSIntegration(t *testing.T) {
	adminURL := strings.TrimSpace(os.Getenv("FLOWCBT_TEST_POSTGRES_ADMIN_URL"))
	if adminURL == "" {
		t.Skip("set FLOWCBT_TEST_POSTGRES_ADMIN_URL ke disposable PostgreSQL untuk integration test")
	}
	if err := testutil.RequireDisposablePostgres(adminURL); err != nil {
		t.Fatal(err)
	}
	baseURL, err := url.Parse(adminURL)
	if err != nil || baseURL.Hostname() == "" || (baseURL.Scheme != "postgres" && baseURL.Scheme != "postgresql") {
		t.Fatalf("FLOWCBT_TEST_POSTGRES_ADMIN_URL harus berupa PostgreSQL URL absolut: %v", err)
	}
	suffix := integrationRandomSuffix(t)
	databaseName := "flowcbt_guard_" + suffix
	roleName := "flowcbt_app_" + suffix
	password := integrationRandomSuffix(t) + integrationRandomSuffix(t)
	adminTempURL := integrationURLForDatabase(baseURL, databaseName, "", "")
	appURL := integrationURLForDatabase(baseURL, databaseName, roleName, password)

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		t.Fatalf("connect admin integration: %v", err)
	}
	_, err = admin.Exec(ctx, fmt.Sprintf(`CREATE DATABASE %s`, quotePostgresIdentifier(databaseName)))
	admin.Close(context.Background())
	if err != nil {
		t.Fatalf("create temporary database: %v", err)
	}

	var adminTemp *pgx.Conn
	var connected *DB
	defer func() {
		if connected != nil {
			connected.Close()
		}
		if adminTemp != nil {
			_ = adminTemp.Close(context.Background())
		}
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cleanupCancel()
		cleanup, cleanupErr := pgx.Connect(cleanupCtx, adminURL)
		if cleanupErr != nil {
			t.Errorf("connect cleanup: %v", cleanupErr)
			return
		}
		defer cleanup.Close(context.Background())
		_, _ = cleanup.Exec(cleanupCtx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, databaseName)
		if _, err := cleanup.Exec(cleanupCtx, fmt.Sprintf(`DROP DATABASE IF EXISTS %s`, quotePostgresIdentifier(databaseName))); err != nil {
			t.Errorf("drop temporary database: %v", err)
		}
		if _, err := cleanup.Exec(cleanupCtx, fmt.Sprintf(`DROP ROLE IF EXISTS %s`, quotePostgresIdentifier(roleName))); err != nil {
			t.Errorf("drop temporary role: %v", err)
		}
	}()

	adminCfg, err := pgx.ParseConfig(adminTempURL)
	if err != nil {
		t.Fatal(err)
	}
	adminCfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	adminTemp, err = pgx.ConnectConfig(ctx, adminCfg)
	if err != nil {
		t.Fatalf("connect temporary database: %v", err)
	}
	if _, err := adminTemp.Exec(ctx, `CREATE TABLE public.schema_migrations (name TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT now())`); err != nil {
		t.Fatal(err)
	}

	adminIdentity, err := parsePostgresDSNIdentity(adminTempURL)
	if err != nil {
		t.Fatal(err)
	}
	appIdentity, err := parsePostgresDSNIdentity(appURL)
	if err != nil {
		t.Fatal(err)
	}
	bootstrapCfg := appBootstrapConfig{admin: adminIdentity, app: appIdentity, role: roleName, password: password}
	if err := bootstrapAppRole(ctx, adminTemp, bootstrapCfg); err != nil {
		t.Fatalf("bootstrap role integration: %v", err)
	}
	if err := finishAppRoleBootstrap(ctx, adminTemp, bootstrapCfg); err != nil {
		t.Fatalf("finish bootstrap integration: %v", err)
	}

	roleSQL := quotePostgresIdentifier(roleName)
	// Gunakan relasi allowlist agar fixture tetap valid di bawah guard effective
	// ACL. Policy RLS dan assertion isolasi dua tenant tidak dikurangi.
	statements := []string{
		`CREATE TABLE public.tenants (tenant_id UUID NOT NULL, value TEXT NOT NULL)`,
		`ALTER TABLE public.tenants ENABLE ROW LEVEL SECURITY`,
		`CREATE POLICY tenant_isolation ON public.tenants USING (tenant_id::text = current_setting('app.tenant_id', true)) WITH CHECK (tenant_id::text = current_setting('app.tenant_id', true))`,
		fmt.Sprintf(`GRANT SELECT ON public.tenants TO %s`, roleSQL),
	}
	for _, statement := range statements {
		if _, err := adminTemp.Exec(ctx, statement); err != nil {
			t.Fatalf("siapkan RLS probe: %v", err)
		}
	}
	tenantA := "11111111-1111-1111-1111-111111111111"
	tenantB := "22222222-2222-2222-2222-222222222222"
	if _, err := adminTemp.Exec(ctx, `INSERT INTO public.tenants(tenant_id, value) VALUES ($1, 'a'), ($2, 'b')`, tenantA, tenantB); err != nil {
		t.Fatal(err)
	}

	connected, err = ConnectWithPoolConfig(ctx, adminTempURL, appURL, config.DefaultDBPoolConfig())
	if err != nil {
		t.Fatalf("safe app role ditolak ConnectWithPoolConfig: %v", err)
	}
	var visible int
	if err := connected.WithTenant(ctx, tenantA, func(tx pgx.Tx) error {
		// Sengaja memakai ctx asli, bukan derived context di dalam WithTenant.
		return tx.QueryRow(ctx, `SELECT count(*) FROM public.tenants`).Scan(&visible)
	}); err != nil {
		t.Fatalf("query RLS integration: %v", err)
	}
	if visible != 1 {
		t.Fatalf("RLS harus menyaring dua baris menjadi satu, got %d", visible)
	}
	connected.Close()
	connected = nil

	expectConnectError := func(want string) {
		t.Helper()
		candidate, connectErr := ConnectWithPoolConfig(ctx, adminTempURL, appURL, config.DefaultDBPoolConfig())
		if candidate != nil {
			candidate.Close()
			t.Fatalf("role tidak aman diterima; ingin error %q", want)
		}
		if connectErr == nil || !strings.Contains(connectErr.Error(), want) {
			t.Fatalf("error guard harus memuat %q, got %v", want, connectErr)
		}
	}
	if _, err := adminTemp.Exec(ctx, fmt.Sprintf(`ALTER ROLE %s WITH SUPERUSER`, roleSQL)); err != nil {
		t.Fatal(err)
	}
	expectConnectError("SUPERUSER")
	if _, err := adminTemp.Exec(ctx, fmt.Sprintf(`ALTER ROLE %s WITH NOSUPERUSER BYPASSRLS`, roleSQL)); err != nil {
		t.Fatal(err)
	}
	expectConnectError("BYPASSRLS")
	if _, err := adminTemp.Exec(ctx, fmt.Sprintf(`ALTER ROLE %s WITH NOBYPASSRLS`, roleSQL)); err != nil {
		t.Fatal(err)
	}
	if _, err := adminTemp.Exec(ctx, `CREATE TABLE public.app_owned_probe (id INT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := adminTemp.Exec(ctx, fmt.Sprintf(`ALTER TABLE public.app_owned_probe OWNER TO %s`, roleSQL)); err != nil {
		t.Fatal(err)
	}
	expectConnectError("owner tabel")
}

func integrationRandomSuffix(t *testing.T) string {
	t.Helper()
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(raw[:])
}

func integrationURLForDatabase(base *url.URL, database, username, password string) string {
	clone := *base
	clone.Path = "/" + database
	clone.RawPath = ""
	if username != "" {
		clone.User = url.UserPassword(username, password)
	}
	return clone.String()
}
