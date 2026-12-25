//go:build postgresql_integration

package db

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/testutil"

	"github.com/jackc/pgx/v5"
)

type createroleScenario struct {
	superURL      string
	baseURL       *url.URL
	adminRole     string
	appRole       string
	database      string
	adminPassword string
	appPassword   string
	adminURL      string
	appURL        string
	cfg           appBootstrapConfig
}

type createroleRoleState struct {
	superuser   bool
	bypassRLS   bool
	createdb    bool
	createrole  bool
	replication bool
	canLogin    bool
	inherit     bool
}

func TestPostgresNonSuperuserBootstrapIntegration(t *testing.T) {
	adminURL := strings.TrimSpace(os.Getenv("FLOWCBT_TEST_POSTGRES_ADMIN_URL"))
	if adminURL == "" {
		t.Skip("set FLOWCBT_TEST_POSTGRES_ADMIN_URL ke disposable PostgreSQL superuser untuk provisioning non-superuser")
	}
	if err := testutil.RequireDisposablePostgres(adminURL); err != nil {
		t.Fatal(err)
	}
	baseURL, err := url.Parse(adminURL)
	if err != nil || baseURL.Hostname() == "" {
		t.Fatalf("admin URL integration tidak valid: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	t.Run("fresh_and_rerun", func(t *testing.T) {
		s := newCreateroleScenario(t, adminURL, baseURL)
		files := map[string]string{"0001_createrole_probe.up.sql": "CREATE TABLE public.createrole_probe (id INT)"}
		run := func() error {
			conn := s.adminConnect(ctx, t)
			return migrateWithConnHooks(ctx, conn, files, nil, s.hooks())
		}
		if err := run(); err != nil {
			t.Fatalf("fresh non-superuser bootstrap: %v", err)
		}
		s.assertRole(ctx, t, true, nil)
		s.assertAdminOption(ctx, t)
		s.assertMigrationRows(ctx, t, 1)
		if err := run(); err != nil {
			t.Fatalf("rerun non-superuser bootstrap: %v", err)
		}
		s.assertRole(ctx, t, true, nil)
		s.assertMigrationRows(ctx, t, 1)
	})

	t.Run("two_migrators", func(t *testing.T) {
		s := newCreateroleScenario(t, adminURL, baseURL)
		files := map[string]string{"0001_createrole_probe.up.sql": "CREATE TABLE public.createrole_probe (id INT)"}
		connections := []*pgx.Conn{s.adminConnect(ctx, t), s.adminConnect(ctx, t)}
		errs := make(chan error, 2)
		for _, conn := range connections {
			go func(conn *pgx.Conn) {
				errs <- migrateWithConnHooks(ctx, conn, files, nil, s.hooks())
			}(conn)
		}
		for i := 0; i < 2; i++ {
			if err := <-errs; err != nil {
				t.Errorf("concurrent migrator: %v", err)
			}
		}
		if t.Failed() {
			return
		}
		s.assertRole(ctx, t, true, nil)
		s.assertMigrationRows(ctx, t, 1)
	})

	t.Run("existing_acl_requires_manual_remediation_then_safe_role", func(t *testing.T) {
		s := newCreateroleScenario(t, adminURL, baseURL)
		s.provisionApp(ctx, t, "NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT", true)
		s.prepareLegacyTable(ctx, t)
		conn := s.adminConnect(ctx, t)
		err := migrateWithConnHooks(ctx, conn, map[string]string{}, nil, s.hooks())
		if err == nil || !strings.Contains(err.Error(), "preflight effective ACL") || !strings.Contains(err.Error(), "public.legacy_probe") {
			t.Fatalf("ACL non-allowlist harus gagal sebelum reset/DDL: %v", err)
		}
		s.assertNoSchemaMigrations(ctx, t)
		s.assertRole(ctx, t, false, nil)
		s.assertLegacyAccess(ctx, t, true) // tidak boleh di-revoke diam-diam

		// Remediasi manual membuat role benar-benar aman; kontrol sukses tetap diuji.
		s.revokeLegacyTable(ctx, t)
		conn = s.adminConnect(ctx, t)
		if err := migrateWithConnHooks(ctx, conn, map[string]string{}, nil, s.hooks()); err != nil {
			t.Fatalf("existing safe role setelah remediasi manual: %v", err)
		}
		inherit := false
		s.assertRole(ctx, t, true, &inherit)
		s.assertLegacyAccess(ctx, t, false)
	})

	t.Run("existing_without_admin_option", func(t *testing.T) {
		s := newCreateroleScenario(t, adminURL, baseURL)
		s.provisionApp(ctx, t, "NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS", false)
		conn := s.adminConnect(ctx, t)
		err := migrateWithConnHooks(ctx, conn, map[string]string{}, nil, s.hooks())
		if err == nil || !strings.Contains(err.Error(), "ADMIN OPTION") {
			t.Fatalf("existing role tanpa ADMIN OPTION harus gagal jelas: %v", err)
		}
		s.assertNoSchemaMigrations(ctx, t)
		s.assertRole(ctx, t, true, nil)
	})

	t.Run("existing_dangerous_role", func(t *testing.T) {
		s := newCreateroleScenario(t, adminURL, baseURL)
		s.provisionApp(ctx, t, "NOSUPERUSER NOCREATEDB CREATEROLE NOREPLICATION NOBYPASSRLS", true)
		conn := s.adminConnect(ctx, t)
		err := migrateWithConnHooks(ctx, conn, map[string]string{}, nil, s.hooks())
		if err == nil || !strings.Contains(err.Error(), "NOCREATEROLE") || !strings.Contains(err.Error(), "manual") {
			t.Fatalf("dangerous role harus gagal dengan instruksi manual: %v", err)
		}
		s.assertNoSchemaMigrations(ctx, t)
		state := s.roleState(ctx, t)
		if !state.createrole || !state.canLogin {
			t.Fatalf("dangerous role tidak boleh diturunkan/di-contain diam-diam: %+v", state)
		}
	})

	t.Run("containment_failure_stays_nologin", func(t *testing.T) {
		s := newCreateroleScenario(t, adminURL, baseURL)
		s.provisionApp(ctx, t, "NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS", true)
		s.prepareLegacyTable(ctx, t)
		// Bersihkan ACL fixture secara manual agar kasus ini benar-benar mencapai
		// SQL invalid, bukan berhenti pada preflight ACL yang memang lebih awal.
		s.revokeLegacyTable(ctx, t)
		conn := s.adminConnect(ctx, t)
		files := map[string]string{"0001_failure.up.sql": "INVALID SQL YANG SENGAJA GAGAL"}
		if err := migrateWithConnHooks(ctx, conn, files, nil, s.hooks()); err == nil || !strings.Contains(err.Error(), "0001_failure.up.sql") {
			t.Fatalf("migrasi invalid harus gagal pada file yang diuji: %v", err)
		}
		s.assertRole(ctx, t, false, nil)
		s.assertLegacyAccess(ctx, t, false)
	})
}

func newCreateroleScenario(t *testing.T, superURL string, baseURL *url.URL) *createroleScenario {
	t.Helper()
	suffix := integrationRandomSuffix(t)
	s := &createroleScenario{
		superURL: superURL, baseURL: baseURL,
		adminRole:     "flowcbt_admin_" + suffix,
		appRole:       "flowcbt_app_" + suffix,
		database:      "flowcbt_ns_" + suffix,
		adminPassword: integrationRandomSuffix(t) + integrationRandomSuffix(t),
		appPassword:   integrationRandomSuffix(t) + integrationRandomSuffix(t),
	}
	s.adminURL = integrationURLForDatabase(baseURL, s.database, s.adminRole, s.adminPassword)
	s.appURL = integrationURLForDatabase(baseURL, s.database, s.appRole, s.appPassword)
	adminIdentity, err := parsePostgresDSNIdentity(s.adminURL)
	if err != nil {
		t.Fatal(err)
	}
	appIdentity, err := parsePostgresDSNIdentity(s.appURL)
	if err != nil {
		t.Fatal(err)
	}
	s.cfg = appBootstrapConfig{admin: adminIdentity, app: appIdentity, role: s.appRole, password: s.appPassword}
	t.Cleanup(func() { s.cleanup(t) })

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, superURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	adminSQL := quotePostgresIdentifier(s.adminRole)
	databaseSQL := quotePostgresIdentifier(s.database)
	if _, err := conn.Exec(ctx, fmt.Sprintf(`CREATE ROLE %s WITH LOGIN NOSUPERUSER NOCREATEDB CREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS PASSWORD '%s'`, adminSQL, s.adminPassword)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, fmt.Sprintf(`CREATE DATABASE %s OWNER %s`, databaseSQL, adminSQL)); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *createroleScenario) cleanup(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, s.superURL)
	if err != nil {
		t.Errorf("cleanup connect: %v", err)
		return
	}
	defer conn.Close(context.Background())
	_, _ = conn.Exec(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 OR usename = $2 OR usename = $3`, s.database, s.appRole, s.adminRole)
	if _, err := conn.Exec(ctx, fmt.Sprintf(`DROP DATABASE IF EXISTS %s`, quotePostgresIdentifier(s.database))); err != nil {
		t.Errorf("cleanup database: %v", err)
	}
	if _, err := conn.Exec(ctx, fmt.Sprintf(`DROP ROLE IF EXISTS %s`, quotePostgresIdentifier(s.appRole))); err != nil {
		t.Errorf("cleanup app role: %v", err)
	}
	if _, err := conn.Exec(ctx, fmt.Sprintf(`DROP ROLE IF EXISTS %s`, quotePostgresIdentifier(s.adminRole))); err != nil {
		t.Errorf("cleanup admin role: %v", err)
	}
}

func (s *createroleScenario) adminConnect(ctx context.Context, t *testing.T) *pgx.Conn {
	t.Helper()
	cfg, err := pgx.ParseConfig(s.adminURL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

func (s *createroleScenario) superConnect(ctx context.Context, t *testing.T) *pgx.Conn {
	t.Helper()
	dsn := integrationURLForDatabase(s.baseURL, s.database, "", "")
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

func (s *createroleScenario) hooks() migrationConnHooks {
	return migrationConnHooks{
		before: func(ctx context.Context, conn migrationConn) error { return bootstrapAppRole(ctx, conn, s.cfg) },
		after:  func(ctx context.Context, conn migrationConn) error { return finishAppRoleBootstrap(ctx, conn, s.cfg) },
	}
}

func (s *createroleScenario) provisionApp(ctx context.Context, t *testing.T, attributes string, grantAdmin bool) {
	t.Helper()
	conn, err := pgx.Connect(ctx, s.superURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	statement := fmt.Sprintf(`CREATE ROLE %s WITH LOGIN %s PASSWORD '%s'`, quotePostgresIdentifier(s.appRole), attributes, s.appPassword)
	if _, err := conn.Exec(ctx, statement); err != nil {
		t.Fatal(err)
	}
	if grantAdmin {
		if _, err := conn.Exec(ctx, bootstrapGrantAdminOptionSQL(s.cfg)); err != nil {
			t.Fatal(err)
		}
	}
}

func (s *createroleScenario) prepareLegacyTable(ctx context.Context, t *testing.T) {
	t.Helper()
	conn := s.adminConnect(ctx, t)
	defer conn.Close(context.Background())
	if _, err := conn.Exec(ctx, `CREATE TABLE public.legacy_probe (id INT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, fmt.Sprintf(`GRANT ALL PRIVILEGES ON TABLE public.legacy_probe TO %s`, quotePostgresIdentifier(s.appRole))); err != nil {
		t.Fatal(err)
	}
}

func (s *createroleScenario) roleState(ctx context.Context, t *testing.T) createroleRoleState {
	t.Helper()
	conn := s.superConnect(ctx, t)
	defer conn.Close(context.Background())
	var state createroleRoleState
	if err := conn.QueryRow(ctx, `SELECT rolsuper, rolbypassrls, rolcreatedb, rolcreaterole, rolreplication, rolcanlogin, rolinherit FROM pg_roles WHERE rolname = $1`, s.appRole).Scan(
		&state.superuser, &state.bypassRLS, &state.createdb, &state.createrole, &state.replication, &state.canLogin, &state.inherit,
	); err != nil {
		t.Fatal(err)
	}
	return state
}

func (s *createroleScenario) assertRole(ctx context.Context, t *testing.T, wantLogin bool, wantInherit *bool) {
	t.Helper()
	state := s.roleState(ctx, t)
	if state.superuser || state.bypassRLS || state.createdb || state.createrole || state.replication {
		t.Fatalf("app role mempunyai atribut berbahaya: %+v", state)
	}
	if state.canLogin != wantLogin {
		t.Fatalf("rolcanlogin = %v, want %v", state.canLogin, wantLogin)
	}
	if wantInherit != nil && state.inherit != *wantInherit {
		t.Fatalf("rolinherit berubah: got %v, want %v", state.inherit, *wantInherit)
	}
	conn := s.superConnect(ctx, t)
	defer conn.Close(context.Background())
	if err := verifyNamedAppRole(ctx, conn, s.appRole); err != nil {
		t.Fatalf("guard role/membership/ownership setelah bootstrap: %v", err)
	}
}

func (s *createroleScenario) assertAdminOption(ctx context.Context, t *testing.T) {
	t.Helper()
	conn := s.adminConnect(ctx, t)
	defer conn.Close(context.Background())
	allowed, err := hasBootstrapAdminOption(ctx, conn, s.appRole)
	if err != nil || !allowed {
		t.Fatalf("creator harus mempunyai ADMIN OPTION: allowed=%v err=%v", allowed, err)
	}
}

func (s *createroleScenario) assertMigrationRows(ctx context.Context, t *testing.T, want int) {
	t.Helper()
	conn := s.superConnect(ctx, t)
	defer conn.Close(context.Background())
	var rows, distinct int
	if err := conn.QueryRow(ctx, `SELECT count(*), count(DISTINCT name) FROM schema_migrations`).Scan(&rows, &distinct); err != nil {
		t.Fatal(err)
	}
	if rows != want || distinct != want {
		t.Fatalf("schema_migrations rows/distinct = %d/%d, want %d", rows, distinct, want)
	}
}

func (s *createroleScenario) assertNoSchemaMigrations(ctx context.Context, t *testing.T) {
	t.Helper()
	conn := s.superConnect(ctx, t)
	defer conn.Close(context.Background())
	var exists bool
	if err := conn.QueryRow(ctx, `SELECT to_regclass('public.schema_migrations') IS NOT NULL`).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Fatal("DDL schema_migrations berjalan sebelum preflight gagal")
	}
}

func (s *createroleScenario) revokeLegacyTable(ctx context.Context, t *testing.T) {
	t.Helper()
	conn := s.adminConnect(ctx, t)
	defer conn.Close(context.Background())
	if _, err := conn.Exec(ctx, fmt.Sprintf(`REVOKE ALL PRIVILEGES ON TABLE public.legacy_probe FROM %s`, quotePostgresIdentifier(s.appRole))); err != nil {
		t.Fatal(err)
	}
}

func (s *createroleScenario) assertLegacyAccess(ctx context.Context, t *testing.T, want bool) {
	t.Helper()
	conn := s.superConnect(ctx, t)
	defer conn.Close(context.Background())
	var allowed bool
	if err := conn.QueryRow(ctx, `SELECT has_table_privilege($1::name, 'public.legacy_probe'::text, 'SELECT')`, s.appRole).Scan(&allowed); err != nil {
		t.Fatal(err)
	}
	if allowed != want {
		t.Fatalf("hak SELECT legacy table=%v, want %v", allowed, want)
	}
}
