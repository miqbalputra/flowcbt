//go:build postgresql_integration

package db

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/config"
	"flowcbt/backend/internal/testutil"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func t8SuperConnection(t *testing.T, ctx context.Context, s *followupPostgresScenario) *pgx.Conn {
	t.Helper()
	conn := s.superConnect(ctx, t)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func t8SetupInitialized(t *testing.T, ctx context.Context, s *followupPostgresScenario) *pgx.Conn {
	t.Helper()
	conn := t8SuperConnection(t, ctx, s)
	statements := []string{
		`CREATE TABLE public.schema_migrations (name TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT now())`,
		`INSERT INTO public.schema_migrations(name) VALUES ('0001.sql')`,
		`CREATE TABLE public.tenants (id INT)`,
		`CREATE TABLE public.app_settings (secret TEXT NOT NULL, other TEXT)`,
		`INSERT INTO public.app_settings(secret, other) VALUES ('t8-secret', 'x')`,
		fmt.Sprintf(`GRANT SELECT ON TABLE public.schema_migrations TO %s`, quotePostgresIdentifier(s.adminRole)),
	}
	for _, statement := range statements {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := applyAppRoleGrants(ctx, conn, s.appRole); err != nil {
		t.Fatal(err)
	}
	if err := verifyAppRoleGrants(ctx, conn, s.appRole); err != nil {
		t.Fatalf("fixture initialized baseline tidak aman: %v", err)
	}
	return conn
}

func t8AssertForbiddenDDLAbsent(t *testing.T, ctx context.Context, conn *pgx.Conn, wantSchemaMigrations bool) {
	t.Helper()
	var schemaExists, forbiddenExists bool
	if err := conn.QueryRow(ctx, `SELECT to_regclass('public.schema_migrations') IS NOT NULL, to_regclass('public.t8_forbidden_ddl') IS NOT NULL`).Scan(&schemaExists, &forbiddenExists); err != nil {
		t.Fatal(err)
	}
	if schemaExists != wantSchemaMigrations || forbiddenExists {
		t.Fatalf("DDL berubah setelah preflight gagal: schema_migrations=%v want=%v forbidden=%v", schemaExists, wantSchemaMigrations, forbiddenExists)
	}
	if wantSchemaMigrations {
		var rows int
		if err := conn.QueryRow(ctx, `SELECT count(*) FROM public.schema_migrations`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		if rows != 1 {
			t.Fatalf("schema_migrations berubah setelah preflight gagal: rows=%d, want 1", rows)
		}
	}
}

func TestPostgresT8Integration(t *testing.T) {
	adminURL := strings.TrimSpace(os.Getenv("FLOWCBT_TEST_POSTGRES_ADMIN_URL"))
	if adminURL == "" {
		t.Fatal("FLOWCBT_TEST_POSTGRES_ADMIN_URL wajib untuk seluruh scenario T8; SKIP tidak diizinkan")
	}
	if err := testutil.RequireDisposablePostgres(adminURL); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	t.Run("fresh_then_noop_preserves_connection_and_rotation_disconnects", func(t *testing.T) {
		s := newFollowupPostgresScenario(t, adminURL)
		files := map[string]string{"0001.sql": `CREATE TABLE public.tenants (id INT)`}
		hooks := s.hooks()
		before, after := 0, 0
		actualBefore, actualAfter := hooks.before, hooks.after
		hooks.before = func(ctx context.Context, conn migrationConn) error { before++; return actualBefore(ctx, conn) }
		hooks.after = func(ctx context.Context, conn migrationConn) error { after++; return actualAfter(ctx, conn) }
		if err := migrateWithConnManaged(ctx, s.adminConnect(ctx, t), files, nil, hooks, s.verifyNoop); err != nil {
			t.Fatalf("fresh bootstrap tanpa sesi/signale privilege: %v", err)
		}
		if before != 1 || after != 1 || !s.canLogin(ctx, t, s.appRole) {
			t.Fatalf("fresh before/after/login=%d/%d/%v", before, after, s.canLogin(ctx, t, s.appRole))
		}

		connected, err := ConnectWithPoolConfig(ctx, s.adminURL, s.appURL, config.DefaultDBPoolConfig())
		if err != nil {
			t.Fatalf("kontrol Admin/App endpoint identik ditolak: %v", err)
		}
		appConn, err := connected.App.Acquire(ctx)
		if err != nil {
			connected.Close()
			t.Fatal(err)
		}
		var searchPath string
		if err := appConn.QueryRow(ctx, `SHOW search_path`).Scan(&searchPath); err != nil {
			appConn.Release()
			connected.Close()
			t.Fatal(err)
		}
		appConn.Release()
		connected.Close()
		if searchPath != "public" {
			t.Fatalf("search_path koneksi diterima=%q, want public", searchPath)
		}

		continuous, err := pgx.Connect(ctx, s.appURL)
		if err != nil {
			t.Fatal(err)
		}
		defer continuous.Close(context.Background())
		hashBefore := s.passwordHash(ctx, t)
		noopHooks := s.hooks()
		before, after = 0, 0
		actualBefore, actualAfter = noopHooks.before, noopHooks.after
		noopHooks.before = func(ctx context.Context, conn migrationConn) error { before++; return actualBefore(ctx, conn) }
		noopHooks.after = func(ctx context.Context, conn migrationConn) error { after++; return actualAfter(ctx, conn) }
		if err := migrateWithConnManaged(ctx, s.adminConnect(ctx, t), files, nil, noopHooks, s.verifyNoop); err != nil {
			t.Fatalf("no-op kedua: %v", err)
		}
		if before != 0 || after != 0 {
			t.Fatalf("no-op memicu containment/finish: before=%d after=%d", before, after)
		}
		if err := continuous.QueryRow(ctx, `SELECT 1`).Scan(new(int)); err != nil {
			t.Fatalf("no-op memutus koneksi App existing: %v", err)
		}
		if !s.canLogin(ctx, t, s.appRole) || hashBefore != s.passwordHash(ctx, t) {
			t.Fatal("no-op mengubah LOGIN/password")
		}

		// Rotasi eksplisit memakai jalur containment yang sama tetapi kali ini
		// admin diberi privilege signal yang terbukti pada PostgreSQL 16.
		super := t8SuperConnection(t, ctx, s)
		if _, err := super.Exec(ctx, fmt.Sprintf(`GRANT pg_signal_backend TO %s WITH INHERIT TRUE, SET FALSE`, quotePostgresIdentifier(s.adminRole))); err != nil {
			t.Fatal(err)
		}
		newPassword := followupRandomSuffix(t) + followupRandomSuffix(t)
		s.cfg.password = newPassword
		s.cfg.app.password = newPassword
		rotationHooks := s.hooks()
		before, after = 0, 0
		actualBefore, actualAfter = rotationHooks.before, rotationHooks.after
		rotationHooks.before = func(ctx context.Context, conn migrationConn) error { before++; return actualBefore(ctx, conn) }
		rotationHooks.after = func(ctx context.Context, conn migrationConn) error { after++; return actualAfter(ctx, conn) }
		if err := runMigrationWithConn(ctx, s.adminConnect(ctx, t), files, nil, rotationHooks, migrationRunOptions{inspectPending: true, requireNoPending: true, skipSchema: true}); err != nil {
			t.Fatalf("rotasi eksplisit dengan signal privilege: %v", err)
		}
		if before != 1 || after != 1 {
			t.Fatalf("rotasi before/after=%d/%d, want 1/1", before, after)
		}
		if err := continuous.QueryRow(ctx, `SELECT 1`).Scan(new(int)); err == nil {
			t.Fatal("rotasi eksplisit tidak memutus sesi App lama")
		}
		oldLogin, oldErr := pgx.Connect(ctx, s.appURL)
		if oldErr == nil {
			oldLogin.Close(context.Background())
			t.Fatal("password lama masih dapat login setelah rotasi")
		}
		newURL := followupURLForDatabase(s.baseURL, s.database, s.appRole, newPassword)
		newLogin, err := pgx.Connect(ctx, newURL)
		if err != nil {
			t.Fatalf("password baru tidak dapat login setelah finish: %v", err)
		}
		newLogin.Close(context.Background())
	})

	t.Run("pending_without_signal_privilege_fails_before_ddl", func(t *testing.T) {
		s := newFollowupPostgresScenario(t, adminURL)
		s.provisionApp(ctx, t)
		super := t8SetupInitialized(t, ctx, s)
		oldApp, err := pgx.Connect(ctx, s.appURL)
		if err != nil {
			t.Fatal(err)
		}
		defer oldApp.Close(context.Background())
		hashBefore := s.passwordHash(ctx, t)
		files := map[string]string{
			"0001.sql": `SELECT 1`,
			"0002.sql": `CREATE TABLE public.t8_forbidden_ddl (id INT)`,
		}
		hooks := s.hooks()
		before, after := 0, 0
		actualBefore, actualAfter := hooks.before, hooks.after
		hooks.before = func(ctx context.Context, conn migrationConn) error { before++; return actualBefore(ctx, conn) }
		hooks.after = func(ctx context.Context, conn migrationConn) error { after++; return actualAfter(ctx, conn) }
		err = migrateWithConnManaged(ctx, s.adminConnect(ctx, t), files, nil, hooks, s.verifyNoop)
		if err == nil || !strings.Contains(err.Error(), "pg_signal_backend") || !strings.Contains(err.Error(), "NOLOGIN") {
			t.Fatalf("admin tanpa privilege terminasi harus gagal jelas: %v", err)
		}
		if before != 1 || after != 0 || s.canLogin(ctx, t, s.appRole) || hashBefore != s.passwordHash(ctx, t) {
			t.Fatalf("failure terminasi mengubah finish/login/password: before=%d after=%d", before, after)
		}
		t8AssertForbiddenDDLAbsent(t, ctx, super, true)
	})

	t.Run("pending_signal_terminates_old_session_then_dangerous_acl_stops_ddl", func(t *testing.T) {
		s := newFollowupPostgresScenario(t, adminURL)
		s.provisionApp(ctx, t)
		super := t8SuperConnection(t, ctx, s)
		appSQL := quotePostgresIdentifier(s.appRole)
		statements := []string{
			`CREATE TABLE public.app_settings (secret TEXT NOT NULL, other TEXT)`,
			`INSERT INTO public.app_settings(secret, other) VALUES ('t8-secret', 'x')`,
			`CREATE SCHEMA shadow`,
			`CREATE TABLE shadow.shadow_secrets (secret TEXT)`,
			`CREATE SEQUENCE shadow.shadow_seq`,
			fmt.Sprintf(`GRANT CREATE ON DATABASE %s TO %s`, quotePostgresIdentifier(s.database), appSQL),
			`GRANT SELECT (secret) ON TABLE public.app_settings TO PUBLIC`,
			`GRANT USAGE ON SCHEMA shadow TO PUBLIC`,
			`GRANT SELECT ON TABLE shadow.shadow_secrets TO PUBLIC`,
			`GRANT USAGE ON SEQUENCE shadow.shadow_seq TO PUBLIC`,
			fmt.Sprintf(`GRANT pg_signal_backend TO %s WITH INHERIT TRUE, SET FALSE`, quotePostgresIdentifier(s.adminRole)),
		}
		for _, statement := range statements {
			if _, err := super.Exec(ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		oldApp, err := pgx.Connect(ctx, s.appURL)
		if err != nil {
			t.Fatal(err)
		}
		defer oldApp.Close(context.Background())
		var secret string
		if err := oldApp.QueryRow(ctx, `SELECT secret FROM public.app_settings`).Scan(&secret); err != nil {
			t.Fatalf("sesi lama harus membuktikan exposure sebelum containment: %v", err)
		}
		hashBefore := s.passwordHash(ctx, t)
		hooks := s.hooks()
		before, after := 0, 0
		actualBefore, actualAfter := hooks.before, hooks.after
		hooks.before = func(ctx context.Context, conn migrationConn) error { before++; return actualBefore(ctx, conn) }
		hooks.after = func(ctx context.Context, conn migrationConn) error { after++; return actualAfter(ctx, conn) }
		err = migrateWithConnManaged(ctx, s.adminConnect(ctx, t), map[string]string{"0001.sql": `CREATE TABLE public.t8_forbidden_ddl (id INT)`}, nil, hooks, s.verifyNoop)
		if err == nil || !strings.Contains(err.Error(), "preflight effective ACL") {
			t.Fatalf("ACL berbahaya harus gagal setelah terminasi dan sebelum DDL: %v", err)
		}
		for _, want := range []string{
			"database " + s.database + ":CREATE",
			"public.app_settings:SELECT:COLUMN",
			"schema shadow:USAGE",
			"shadow.shadow_secrets:SELECT",
			"shadow.shadow_seq:USAGE",
		} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error ACL %q tidak memuat %q", err, want)
			}
		}
		if before != 1 || after != 0 || s.canLogin(ctx, t, s.appRole) || hashBefore != s.passwordHash(ctx, t) {
			t.Fatalf("failure ACL mengubah finish/login/password: before=%d after=%d", before, after)
		}
		if err := oldApp.QueryRow(ctx, `SELECT 1`).Scan(new(int)); err == nil {
			t.Fatal("sesi App lama masih dapat query setelah terminasi terverifikasi")
		}
		var backends int
		if err := super.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE usename=$1`, s.appRole).Scan(&backends); err != nil {
			t.Fatal(err)
		}
		if backends != 0 {
			t.Fatalf("backend App tersisa=%d setelah terminasi dilaporkan sukses", backends)
		}
		t8AssertForbiddenDDLAbsent(t, ctx, super, false)

		// Guard tidak boleh berpura-pura memperbaiki exposure. Semua grant
		// berbahaya tetap ada dan membutuhkan remediasi manual.
		var columnAccess, databaseCreate, schemaUsage bool
		if err := super.QueryRow(ctx, `SELECT
			has_column_privilege($1::name, 'public.app_settings'::text, 'secret'::text, 'SELECT'),
			has_database_privilege($1::name, current_database(), 'CREATE'),
			has_schema_privilege($1::name, 'shadow'::name, 'USAGE')`, s.appRole).Scan(&columnAccess, &databaseCreate, &schemaUsage); err != nil {
			t.Fatal(err)
		}
		if !columnAccess || !databaseCreate || !schemaUsage {
			t.Fatalf("grant PUBLIC/delegated dihapus diam-diam: column=%v database=%v schema=%v", columnAccess, databaseCreate, schemaUsage)
		}
	})

	t.Run("rolcreatedb_and_create_database_are_rejected", func(t *testing.T) {
		s := newFollowupPostgresScenario(t, adminURL)
		s.provisionApp(ctx, t)
		super := t8SuperConnection(t, ctx, s)
		if _, err := super.Exec(ctx, fmt.Sprintf(`ALTER ROLE %s WITH CREATEDB`, quotePostgresIdentifier(s.appRole))); err != nil {
			t.Fatal(err)
		}
		if err := verifyNamedAppRole(ctx, super, s.appRole); err == nil || !strings.Contains(err.Error(), "NOCREATEDB") {
			t.Fatalf("rolcreatedb tidak ditolak role guard: %v", err)
		}
		candidate, err := ConnectWithPoolConfig(ctx, s.adminURL, s.appURL, config.DefaultDBPoolConfig())
		if candidate != nil {
			candidate.Close()
			t.Fatal("pool app CREATEDB diterima")
		}
		if err == nil || !strings.Contains(err.Error(), "NOCREATEDB") {
			t.Fatalf("ConnectWithPoolConfig tidak menolak CREATEDB: %v", err)
		}
		if _, err := super.Exec(ctx, fmt.Sprintf(`ALTER ROLE %s WITH NOCREATEDB`, quotePostgresIdentifier(s.appRole))); err != nil {
			t.Fatal(err)
		}
		app, err := pgx.Connect(ctx, s.appURL)
		if err != nil {
			t.Fatal(err)
		}
		forbiddenDatabase := s.database + "_createdb"
		_, createErr := app.Exec(ctx, fmt.Sprintf(`CREATE DATABASE %s`, quotePostgresIdentifier(forbiddenDatabase)))
		app.Close(context.Background())
		if createErr == nil {
			_, _ = super.Exec(context.Background(), fmt.Sprintf(`DROP DATABASE IF EXISTS %s`, quotePostgresIdentifier(forbiddenDatabase)))
			t.Fatal("CREATE DATABASE berhasil untuk app NOCREATEDB")
		}
		var pgErr *pgconn.PgError
		if !errors.As(createErr, &pgErr) || pgErr.Code != "42501" {
			t.Fatalf("CREATE DATABASE error=%v, want SQLSTATE 42501", createErr)
		}
		var exists bool
		if err := super.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_database WHERE datname=$1)`, forbiddenDatabase).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if exists {
			t.Fatal("database terlarang tetap dibuat")
		}
	})
}
