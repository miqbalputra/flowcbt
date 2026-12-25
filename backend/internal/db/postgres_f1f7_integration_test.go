//go:build postgresql_integration

package db

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/config"
	"flowcbt/backend/internal/testutil"

	"github.com/jackc/pgx/v5"
)

func TestPostgresF1F7Integration(t *testing.T) {
	adminURL := strings.TrimSpace(os.Getenv("FLOWCBT_TEST_POSTGRES_ADMIN_URL"))
	if adminURL == "" {
		t.Fatal("FLOWCBT_TEST_POSTGRES_ADMIN_URL wajib untuk scenario F1-F7; SKIP tidak diizinkan")
	}
	if err := testutil.RequireDisposablePostgres(adminURL); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	connectMustFail := func(t *testing.T, s *followupPostgresScenario, want string) {
		t.Helper()
		candidate, err := ConnectWithPoolConfig(ctx, s.adminURL, s.appURL, config.DefaultDBPoolConfig())
		if candidate != nil {
			candidate.Close()
			t.Fatalf("pool berbahaya diterima; ingin error %q", want)
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("error ConnectWithPoolConfig = %v, want memuat %q", err, want)
		}
	}

	t.Run("F4_invalid_files_are_atomic_and_same_name_can_be_fixed", func(t *testing.T) {
		s := newFollowupPostgresScenario(t, adminURL)
		initial := map[string]string{"0001.sql": `CREATE TABLE public.tenants (id INT)`}
		first := s.adminConnect(ctx, t)
		if err := migrateWithConnManaged(ctx, first, initial, nil, s.hooks(), s.verifyNoop); err != nil {
			t.Fatalf("migrasi awal: %v", err)
		}
		hashBefore := s.passwordHash(ctx, t)
		check := s.superConnect(ctx, t)
		defer check.Close(context.Background())
		aclBefore := ""
		if err := check.QueryRow(ctx, `SELECT COALESCE(relacl::text, '') FROM pg_class WHERE oid='public.tenants'::regclass`).Scan(&aclBefore); err != nil {
			t.Fatal(err)
		}
		assertUnchanged := func() {
			t.Helper()
			if !s.canLogin(ctx, t, s.appRole) || hashBefore != s.passwordHash(ctx, t) {
				t.Fatal("invalid migration mengubah LOGIN/password")
			}
			var acl, rows string
			if err := check.QueryRow(ctx, `SELECT COALESCE(relacl::text, '') FROM pg_class WHERE oid='public.tenants'::regclass`).Scan(&acl); err != nil {
				t.Fatal(err)
			}
			if err := check.QueryRow(ctx, `SELECT count(*)::text FROM schema_migrations`).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			if acl != aclBefore || rows != "1" {
				t.Fatalf("invalid migration mengubah grant/schema_migrations: acl=%q rows=%q", acl, rows)
			}
		}
		for _, files := range []map[string]string{
			{},
			{"0002.sql": ""},
			{"0002.sql": " ; -- comment\n /* nested /* comment */ */ ;"},
		} {
			conn := s.adminConnect(ctx, t)
			before, after := 0, 0
			hooks := s.hooks()
			actualBefore, actualAfter := hooks.before, hooks.after
			hooks.before = func(ctx context.Context, conn migrationConn) error { before++; return actualBefore(ctx, conn) }
			hooks.after = func(ctx context.Context, conn migrationConn) error { after++; return actualAfter(ctx, conn) }
			if err := migrateWithConnManaged(ctx, conn, files, nil, hooks, s.verifyNoop); err == nil {
				t.Fatalf("invalid files diterima: %v", files)
			}
			if before != 0 || after != 0 {
				t.Fatalf("invalid files memicu containment/finish: before=%d after=%d", before, after)
			}
			assertUnchanged()
		}

		fixed := s.adminConnect(ctx, t)
		if err := migrateWithConnManaged(ctx, fixed, map[string]string{"0002.sql": `CREATE TABLE public.fixed_migration (id INT)`}, nil, s.hooks(), s.verifyNoop); err != nil {
			t.Fatalf("file yang diperbaiki dengan nama sama tidak dijalankan: %v", err)
		}
		var tableExists, migrationExists bool
		if err := check.QueryRow(ctx, `SELECT to_regclass('public.fixed_migration') IS NOT NULL`).Scan(&tableExists); err != nil {
			t.Fatal(err)
		}
		if err := check.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE name='0002.sql')`).Scan(&migrationExists); err != nil {
			t.Fatal(err)
		}
		if !tableExists || !migrationExists {
			t.Fatalf("fixed migration tidak benar-benar dieksekusi/dicatat: table=%v row=%v", tableExists, migrationExists)
		}
	})

	t.Run("F5_column_public_acl_blocks_connect_and_noop_without_silent_repair", func(t *testing.T) {
		s := newFollowupPostgresScenario(t, adminURL)
		s.provisionApp(ctx, t)
		conn := s.superConnect(ctx, t)
		defer conn.Close(context.Background())
		statements := []string{
			`CREATE TABLE public.schema_migrations (name TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT now())`,
			`INSERT INTO schema_migrations(name) VALUES ('0001.sql')`,
			`CREATE TABLE public.app_settings (secret TEXT NOT NULL, other TEXT)`,
			`INSERT INTO public.app_settings(secret, other) VALUES ('do-not-read', 'x')`,
			`CREATE TABLE public.tenants (id INT)`,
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
			t.Fatalf("fixture baseline tidak aman: %v", err)
		}
		safe, err := ConnectWithPoolConfig(ctx, s.adminURL, s.appURL, config.DefaultDBPoolConfig())
		if err != nil {
			t.Fatalf("kontrol ACL aman ditolak: %v", err)
		}
		safe.Close()
		hashBefore := s.passwordHash(ctx, t)

		if _, err := conn.Exec(ctx, `GRANT SELECT (secret) ON TABLE public.app_settings TO PUBLIC`); err != nil {
			t.Fatal(err)
		}
		var tableSelect, anyColumn, columnSelect bool
		if err := conn.QueryRow(ctx, `SELECT
			has_table_privilege($1::name, 'public.app_settings'::text, 'SELECT'),
			has_any_column_privilege($1::name, 'public.app_settings'::regclass, 'SELECT'),
			has_column_privilege($1::name, 'public.app_settings'::text, 'secret'::text, 'SELECT')`, s.appRole).Scan(&tableSelect, &anyColumn, &columnSelect); err != nil {
			t.Fatal(err)
		}
		if tableSelect || !anyColumn || !columnSelect {
			t.Fatalf("karakterisasi F5 tidak sesuai: table=%v anyColumn=%v column=%v", tableSelect, anyColumn, columnSelect)
		}
		if err := verifyAppRoleEffectiveACLs(ctx, conn, s.appRole); err == nil || !strings.Contains(err.Error(), "public.app_settings:SELECT:COLUMN") {
			t.Fatalf("column PUBLIC grant tidak terdeteksi: %v", err)
		}
		connectMustFail(t, s, "public.app_settings:SELECT:COLUMN")

		noop := s.adminConnect(ctx, t)
		before, after := 0, 0
		hooks := s.hooks()
		actualBefore, actualAfter := hooks.before, hooks.after
		hooks.before = func(ctx context.Context, conn migrationConn) error { before++; return actualBefore(ctx, conn) }
		hooks.after = func(ctx context.Context, conn migrationConn) error { after++; return actualAfter(ctx, conn) }
		err = migrateWithConnManaged(ctx, noop, map[string]string{"0001.sql": "SELECT 1"}, nil, hooks, s.verifyNoop)
		if err == nil || !strings.Contains(err.Error(), "public.app_settings:SELECT:COLUMN") {
			t.Fatalf("no-op harus gagal pada column ACL: %v", err)
		}
		if before != 0 || after != 0 || hashBefore != s.passwordHash(ctx, t) || !s.canLogin(ctx, t, s.appRole) {
			t.Fatalf("no-op mengubah containment/password: before=%d after=%d", before, after)
		}
		if err := conn.QueryRow(ctx, `SELECT has_column_privilege($1::name, 'public.app_settings'::text, 'secret'::text, 'SELECT')`, s.appRole).Scan(&columnSelect); err != nil {
			t.Fatal(err)
		}
		if !columnSelect {
			t.Fatal("no-op diam-diam menghapus column grant; verifikasi harus read-only")
		}

		// Buktikan exposure sebelum remediasi, tanpa mencetak nilai secret.
		direct, err := pgx.Connect(ctx, s.appURL)
		if err != nil {
			t.Fatal(err)
		}
		var secret string
		if err := direct.QueryRow(ctx, `SELECT secret FROM public.app_settings`).Scan(&secret); err != nil {
			direct.Close(context.Background())
			t.Fatalf("fixture PUBLIC column seharusnya dapat dibaca sebelum revoke: %v", err)
		}
		direct.Close(context.Background())

		if _, err := conn.Exec(ctx, `REVOKE SELECT (secret) ON TABLE public.app_settings FROM PUBLIC`); err != nil {
			t.Fatal(err)
		}
		direct, err = pgx.Connect(ctx, s.appURL)
		if err != nil {
			t.Fatal(err)
		}
		defer direct.Close(context.Background())
		if err := direct.QueryRow(ctx, `SELECT secret FROM public.app_settings`).Scan(&secret); err == nil {
			t.Fatal("secret masih dapat dibaca setelah revoke manual")
		}

		// Control table-level tetap ditolak dan tidak boleh hilang oleh column audit.
		if _, err := conn.Exec(ctx, `GRANT SELECT ON TABLE public.app_settings TO PUBLIC`); err != nil {
			t.Fatal(err)
		}
		if err := verifyAppRoleEffectiveACLs(ctx, conn, s.appRole); err == nil || !strings.Contains(err.Error(), "public.app_settings:SELECT") {
			t.Fatalf("table-level control tidak ditolak: %v", err)
		}
		connectMustFail(t, s, "app_settings")
		if _, err := conn.Exec(ctx, `REVOKE SELECT ON TABLE public.app_settings FROM PUBLIC`); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, `GRANT INSERT (secret), UPDATE (secret), REFERENCES (secret) ON TABLE public.app_settings TO PUBLIC`); err != nil {
			t.Fatal(err)
		}
		err = verifyAppRoleEffectiveACLs(ctx, conn, s.appRole)
		if err == nil {
			t.Fatal("column INSERT/UPDATE/REFERENCES harus ditolak")
		}
		for _, want := range []string{"public.app_settings:INSERT:COLUMN", "public.app_settings:UPDATE:COLUMN", "public.app_settings:REFERENCES:COLUMN"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error column ACL %q tidak memuat %q", err, want)
			}
		}
		connectMustFail(t, s, ":COLUMN")
		if _, err := conn.Exec(ctx, `REVOKE INSERT (secret), UPDATE (secret), REFERENCES (secret) ON TABLE public.app_settings FROM PUBLIC`); err != nil {
			t.Fatal(err)
		}
		safe, err = ConnectWithPoolConfig(ctx, s.adminURL, s.appURL, config.DefaultDBPoolConfig())
		if err != nil {
			t.Fatalf("kontrol aman setelah remediasi ditolak: %v", err)
		}
		safe.Close()
	})

	t.Run("F6_non_public_schema_relation_sequence_and_database_create", func(t *testing.T) {
		s := newFollowupPostgresScenario(t, adminURL)
		s.provisionApp(ctx, t)
		conn := s.superConnect(ctx, t)
		defer conn.Close(context.Background())
		statements := []string{
			`CREATE SCHEMA shadow`,
			`CREATE TABLE shadow.tenants (id INT, secret TEXT)`,
			`CREATE TABLE shadow.column_secrets (secret TEXT)`,
			`CREATE SEQUENCE shadow.shadow_seq`,
			`GRANT USAGE ON SCHEMA shadow TO PUBLIC`,
			`GRANT CREATE ON SCHEMA shadow TO ` + quotePostgresIdentifier(s.appRole),
			`GRANT SELECT ON TABLE shadow.tenants TO PUBLIC`,
			`GRANT SELECT (secret) ON TABLE shadow.column_secrets TO PUBLIC`,
			`GRANT USAGE ON SEQUENCE shadow.shadow_seq TO PUBLIC`,
			fmt.Sprintf(`GRANT CREATE ON DATABASE %s TO %s`, quotePostgresIdentifier(s.database), quotePostgresIdentifier(s.appRole)),
		}
		for _, statement := range statements {
			if _, err := conn.Exec(ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		if err := verifyNamedAppRole(ctx, conn, s.appRole); err != nil {
			t.Fatalf("fixture non-owner seharusnya lolos role guard: %v", err)
		}
		err := verifyAppRoleEffectiveACLs(ctx, conn, s.appRole)
		if err == nil {
			t.Fatal("ACL non-public/database CREATE harus ditolak")
		}
		for _, want := range []string{"schema shadow:USAGE", "schema shadow:CREATE", "shadow.tenants:SELECT", "shadow.column_secrets:SELECT:COLUMN", "shadow.shadow_seq:USAGE", "database " + s.database + ":CREATE"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error ACL %q tidak memuat %q", err, want)
			}
		}
		connectMustFail(t, s, "guard effective ACL app")
		override, err := ConnectWithPoolConfig(ctx, s.adminURL, s.appURL+"&search_path=shadow", config.DefaultDBPoolConfig())
		if override != nil {
			override.Close()
			t.Fatal("query search_path override diterima")
		}
		if err == nil || !strings.Contains(err.Error(), "search_path") {
			t.Fatalf("query search_path harus ditolak parser: %v", err)
		}

		if _, err := conn.Exec(ctx, fmt.Sprintf(`REVOKE CREATE ON DATABASE %s FROM %s`, quotePostgresIdentifier(s.database), quotePostgresIdentifier(s.appRole))); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, `DROP SCHEMA shadow CASCADE`); err != nil {
			t.Fatal(err)
		}
		safe, err := ConnectWithPoolConfig(ctx, s.adminURL, s.appURL, config.DefaultDBPoolConfig())
		if err != nil {
			t.Fatalf("kontrol aman setelah drop schema/revoke database: %v", err)
		}
		safe.Close()
	})

	t.Run("F6_user_schema_ownership_and_shadow_search_path", func(t *testing.T) {
		s := newFollowupPostgresScenario(t, adminURL)
		s.provisionApp(ctx, t)
		conn := s.superConnect(ctx, t)
		defer conn.Close(context.Background())
		appSQL := quotePostgresIdentifier(s.appRole)
		statements := []string{
			`CREATE TABLE public.tenants (id INT)`,
			fmt.Sprintf(`CREATE SCHEMA %s AUTHORIZATION %s`, appSQL, appSQL),
			fmt.Sprintf(`CREATE TABLE %s.tenants (id INT)`, appSQL),
			fmt.Sprintf(`ALTER TABLE %s.tenants OWNER TO %s`, appSQL, appSQL),
			fmt.Sprintf(`CREATE SEQUENCE %s.shadow_seq`, appSQL),
			fmt.Sprintf(`ALTER SEQUENCE %s.shadow_seq OWNER TO %s`, appSQL, appSQL),
		}
		for _, statement := range statements {
			if _, err := conn.Exec(ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		direct, err := pgx.Connect(ctx, s.appURL)
		if err != nil {
			t.Fatal(err)
		}
		var schemas []string
		if err := direct.QueryRow(ctx, `SELECT current_schemas(false)`).Scan(&schemas); err != nil {
			direct.Close(context.Background())
			t.Fatal(err)
		}
		direct.Close(context.Background())
		if len(schemas) == 0 || schemas[0] != s.appRole {
			t.Fatalf("fixture shadow $user tidak mendahului public: %v", schemas)
		}
		if err := verifyNamedAppRole(ctx, conn, s.appRole); err == nil || !strings.Contains(err.Error(), "owner schema") {
			t.Fatalf("ownership schema $user tidak ditolak: %v", err)
		}
		connectMustFail(t, s, "owner schema")

		if _, err := conn.Exec(ctx, fmt.Sprintf(`ALTER SCHEMA %s OWNER TO %s`, appSQL, quotePostgresIdentifier(s.adminRole))); err != nil {
			t.Fatal(err)
		}
		if err := verifyNamedAppRole(ctx, conn, s.appRole); err == nil || !strings.Contains(err.Error(), "owner tabel") {
			t.Fatalf("ownership relasi non-public tidak ditolak: %v", err)
		}
		connectMustFail(t, s, "owner tabel")

		if _, err := conn.Exec(ctx, fmt.Sprintf(`DROP SCHEMA %s CASCADE`, appSQL)); err != nil {
			t.Fatal(err)
		}
		safe, err := ConnectWithPoolConfig(ctx, s.adminURL, s.appURL, config.DefaultDBPoolConfig())
		if err != nil {
			t.Fatalf("kontrol aman setelah drop shadow: %v", err)
		}
		defer safe.Close()
		appConn, err := safe.App.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer appConn.Release()
		var searchPath string
		if err := appConn.QueryRow(ctx, `SHOW search_path`).Scan(&searchPath); err != nil {
			t.Fatal(err)
		}
		if searchPath != "public" {
			t.Fatalf("search_path efektif = %q, want public", searchPath)
		}
	})

	t.Run("F7_noinherit_set_parent_is_rejected_by_connect", func(t *testing.T) {
		s := newFollowupPostgresScenario(t, adminURL)
		s.provisionApp(ctx, t)
		parent := "flowcbt_f1f7_parent_" + followupRandomSuffix(t)
		s.addRole(ctx, t, parent, `NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS`)
		conn := s.superConnect(ctx, t)
		defer conn.Close(context.Background())
		statements := []string{
			`CREATE TABLE public.tenants (id INT)`,
			fmt.Sprintf(`GRANT SELECT, TRUNCATE ON public.tenants TO %s`, quotePostgresIdentifier(parent)),
			fmt.Sprintf(`GRANT %s TO %s WITH ADMIN FALSE, INHERIT FALSE, SET TRUE`, quotePostgresIdentifier(parent), quotePostgresIdentifier(s.appRole)),
		}
		for _, statement := range statements {
			if _, err := conn.Exec(ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		connectMustFail(t, s, "NOINHERIT+SET")
	})
}
