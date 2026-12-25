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
	"sync/atomic"
	"testing"
	"time"

	"flowcbt/backend/internal/config"
	"flowcbt/backend/internal/testutil"

	"github.com/jackc/pgx/v5"
)

type followupPostgresScenario struct {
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
	extraRoles    []string
}

func followupRandomSuffix(t *testing.T) string {
	t.Helper()
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(raw[:])
}

func followupURLForDatabase(base *url.URL, database, username, password string) string {
	clone := *base
	clone.Path = "/" + database
	clone.RawPath = ""
	if username != "" {
		clone.User = url.UserPassword(username, password)
	}
	return clone.String()
}

func newFollowupPostgresScenario(t *testing.T, superURL string) *followupPostgresScenario {
	t.Helper()
	baseURL, err := url.Parse(superURL)
	if err != nil || baseURL.Hostname() == "" {
		t.Fatalf("admin URL integration tidak valid: %v", err)
	}
	suffix := followupRandomSuffix(t)
	s := &followupPostgresScenario{
		superURL: superURL, baseURL: baseURL,
		adminRole:     "flowcbt_followup_admin_" + suffix,
		appRole:       "flowcbt_followup_app_" + suffix,
		database:      "flowcbt_followup_" + suffix,
		adminPassword: followupRandomSuffix(t) + followupRandomSuffix(t),
		appPassword:   followupRandomSuffix(t) + followupRandomSuffix(t),
	}
	s.adminURL = followupURLForDatabase(baseURL, s.database, s.adminRole, s.adminPassword)
	s.appURL = followupURLForDatabase(baseURL, s.database, s.appRole, s.appPassword)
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
	if _, err := conn.Exec(ctx, fmt.Sprintf(`CREATE ROLE %s WITH LOGIN NOSUPERUSER NOCREATEDB CREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS PASSWORD '%s'`, quotePostgresIdentifier(s.adminRole), s.adminPassword)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, fmt.Sprintf(`CREATE DATABASE %s OWNER %s`, quotePostgresIdentifier(s.database), quotePostgresIdentifier(s.adminRole))); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *followupPostgresScenario) cleanup(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, s.superURL)
	if err != nil {
		t.Errorf("cleanup connect: %v", err)
		return
	}
	defer conn.Close(context.Background())
	roles := append([]string{s.appRole, s.adminRole}, s.extraRoles...)
	for _, role := range roles {
		_, _ = conn.Exec(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 OR usename = $2`, s.database, role)
	}
	if _, err := conn.Exec(ctx, fmt.Sprintf(`DROP DATABASE IF EXISTS %s`, quotePostgresIdentifier(s.database))); err != nil {
		t.Errorf("cleanup database: %v", err)
	}
	// Drop member app lebih dahulu agar edge membership tidak menghalangi parent.
	for _, role := range append([]string{s.appRole}, append(s.extraRoles, s.adminRole)...) {
		if _, err := conn.Exec(ctx, fmt.Sprintf(`DROP ROLE IF EXISTS %s`, quotePostgresIdentifier(role))); err != nil {
			t.Errorf("cleanup role %s: %v", role, err)
		}
	}
}

func (s *followupPostgresScenario) adminConnect(ctx context.Context, t *testing.T) *pgx.Conn {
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

func (s *followupPostgresScenario) superConnect(ctx context.Context, t *testing.T) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(ctx, followupURLForDatabase(s.baseURL, s.database, "", ""))
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

func (s *followupPostgresScenario) hooks() migrationConnHooks {
	return migrationConnHooks{
		before: func(ctx context.Context, conn migrationConn) error { return bootstrapAppRole(ctx, conn, s.cfg) },
		after:  func(ctx context.Context, conn migrationConn) error { return finishAppRoleBootstrap(ctx, conn, s.cfg) },
	}
}

func (s *followupPostgresScenario) verifyNoop(ctx context.Context, conn migrationConn) error {
	return verifyNoopAppMigration(ctx, conn, s.cfg)
}

func (s *followupPostgresScenario) provisionApp(ctx context.Context, t *testing.T) {
	t.Helper()
	conn := s.superConnect(ctx, t)
	defer conn.Close(context.Background())
	if _, err := conn.Exec(ctx, fmt.Sprintf(`CREATE ROLE %s WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD '%s'`, quotePostgresIdentifier(s.appRole), s.appPassword)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, bootstrapGrantAdminOptionSQL(s.cfg)); err != nil {
		t.Fatal(err)
	}
}

func (s *followupPostgresScenario) addRole(ctx context.Context, t *testing.T, role, attributes string) {
	t.Helper()
	s.extraRoles = append(s.extraRoles, role)
	conn := s.superConnect(ctx, t)
	defer conn.Close(context.Background())
	if _, err := conn.Exec(ctx, fmt.Sprintf(`CREATE ROLE %s WITH %s`, quotePostgresIdentifier(role), attributes)); err != nil {
		t.Fatal(err)
	}
}

func (s *followupPostgresScenario) passwordHash(ctx context.Context, t *testing.T) string {
	t.Helper()
	conn := s.superConnect(ctx, t)
	defer conn.Close(context.Background())
	var hash string
	if err := conn.QueryRow(ctx, `SELECT rolpassword::text FROM pg_authid WHERE rolname = $1`, s.appRole).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	return hash
}

func (s *followupPostgresScenario) canLogin(ctx context.Context, t *testing.T, role string) bool {
	t.Helper()
	conn := s.superConnect(ctx, t)
	defer conn.Close(context.Background())
	var allowed bool
	if err := conn.QueryRow(ctx, `SELECT rolcanlogin FROM pg_roles WHERE rolname = $1`, role).Scan(&allowed); err != nil {
		t.Fatal(err)
	}
	return allowed
}

func TestPostgresFollowupNoopAndACLIntegration(t *testing.T) {
	adminURL := strings.TrimSpace(os.Getenv("FLOWCBT_TEST_POSTGRES_ADMIN_URL"))
	if adminURL == "" {
		t.Skip("set FLOWCBT_TEST_POSTGRES_ADMIN_URL ke disposable PostgreSQL")
	}
	if err := testutil.RequireDisposablePostgres(adminURL); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	t.Run("second_migrator_noop_preserves_continuous_connection", func(t *testing.T) {
		s := newFollowupPostgresScenario(t, adminURL)
		files := map[string]string{"0001_followup.up.sql": `CREATE TABLE public.tenants (id INT)`}
		first := s.adminConnect(ctx, t)
		if err := migrateWithConnManaged(ctx, first, files, nil, s.hooks(), s.verifyNoop); err != nil {
			t.Fatalf("migrasi awal: %v", err)
		}
		if !s.canLogin(ctx, t, s.appRole) {
			t.Fatal("migrasi awal harus mengaktifkan LOGIN")
		}
		hashBefore := s.passwordHash(ctx, t)
		continuous, err := pgx.Connect(ctx, s.appURL)
		if err != nil {
			t.Fatalf("connect kontinu app: %v", err)
		}
		defer continuous.Close(context.Background())
		if _, err := continuous.Exec(ctx, `SELECT 1`); err != nil {
			t.Fatal(err)
		}

		second := s.adminConnect(ctx, t)
		hooks := s.hooks()
		var before, after atomic.Int32
		actualBefore, actualAfter := hooks.before, hooks.after
		hooks.before = func(ctx context.Context, conn migrationConn) error {
			before.Add(1)
			return actualBefore(ctx, conn)
		}
		hooks.after = func(ctx context.Context, conn migrationConn) error {
			after.Add(1)
			return actualAfter(ctx, conn)
		}
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		verify := func(ctx context.Context, conn migrationConn) error {
			entered <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
			return s.verifyNoop(ctx, conn)
		}
		done := make(chan error, 1)
		go func() { done <- migrateWithConnManaged(ctx, second, files, nil, hooks, verify) }()
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			close(release)
			t.Fatal("migrator kedua tidak mencapai verifier no-op")
		}
		// Verifier sengaja ditahan di bawah advisory lock. Koneksi yang sudah ada
		// harus tetap dapat dipakai selama migrator kedua berjalan.
		if _, err := continuous.Exec(ctx, `SELECT 1`); err != nil {
			close(release)
			<-done
			t.Fatalf("koneksi kontinu terganggu selama no-op: %v", err)
		}
		close(release)
		if err := <-done; err != nil {
			t.Fatalf("migrator kedua no-op: %v", err)
		}
		if before.Load() != 0 || after.Load() != 0 {
			t.Fatalf("no-op menjalankan containment/finish: before=%d after=%d", before.Load(), after.Load())
		}
		if !s.canLogin(ctx, t, s.appRole) {
			t.Fatal("no-op mengubah role menjadi NOLOGIN")
		}
		if hashBefore != s.passwordHash(ctx, t) {
			t.Fatal("no-op merotasi password meskipun secret DSN tidak berubah")
		}
		if _, err := continuous.Exec(ctx, `SELECT 1`); err != nil {
			t.Fatalf("koneksi kontinu setelah no-op: %v", err)
		}
	})

	t.Run("changed_secret_noop_errors_without_touching_existing_connection", func(t *testing.T) {
		s := newFollowupPostgresScenario(t, adminURL)
		files := map[string]string{"0001_followup.up.sql": `CREATE TABLE public.tenants (id INT)`}
		first := s.adminConnect(ctx, t)
		if err := migrateWithConnManaged(ctx, first, files, nil, s.hooks(), s.verifyNoop); err != nil {
			t.Fatalf("migrasi awal: %v", err)
		}
		hashBefore := s.passwordHash(ctx, t)
		wrongPassword := "wrong-" + s.appPassword
		wrongURL := followupURLForDatabase(s.baseURL, s.database, s.appRole, wrongPassword)
		probe, probeErr := pgx.Connect(ctx, wrongURL)
		if probeErr == nil {
			probe.Close(context.Background())
			t.Skip("cluster disposable memakai trust authentication; test secret berubah memerlukan SCRAM/password authentication")
		}
		if !strings.Contains(probeErr.Error(), "28P01") {
			t.Fatalf("probe password salah menghasilkan error tak terduga: %v", probeErr)
		}
		continuous, err := pgx.Connect(ctx, s.appURL)
		if err != nil {
			t.Fatal(err)
		}
		defer continuous.Close(context.Background())

		wrongCfg := s.cfg
		wrongCfg.password = wrongPassword
		wrongCfg.app.password = wrongPassword
		wrongEffective, err := config.ParseEffectivePostgresConfig(wrongURL)
		if err != nil {
			t.Fatal(err)
		}
		wrongCfg.app.effective = wrongEffective
		second := s.adminConnect(ctx, t)
		hooks := s.hooks()
		var before, after atomic.Int32
		actualBefore, actualAfter := hooks.before, hooks.after
		hooks.before = func(ctx context.Context, conn migrationConn) error {
			before.Add(1)
			return actualBefore(ctx, conn)
		}
		hooks.after = func(ctx context.Context, conn migrationConn) error {
			after.Add(1)
			return actualAfter(ctx, conn)
		}
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		verify := func(ctx context.Context, conn migrationConn) error {
			entered <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
			return verifyNoopAppMigration(ctx, conn, wrongCfg)
		}
		done := make(chan error, 1)
		go func() { done <- migrateWithConnManaged(ctx, second, files, nil, hooks, verify) }()
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			close(release)
			t.Fatal("no-op secret berubah tidak mencapai verifier")
		}
		if _, err := continuous.Exec(ctx, `SELECT 1`); err != nil {
			close(release)
			<-done
			t.Fatalf("koneksi existing terganggu sebelum autentikasi secret salah: %v", err)
		}
		close(release)
		err = <-done
		if err == nil || !strings.Contains(err.Error(), "RotateAppRoleCredentials") || !strings.Contains(err.Error(), "28P01") {
			t.Fatalf("secret berubah harus error dan meminta maintenance eksplisit: %v", err)
		}
		if before.Load() != 0 || after.Load() != 0 {
			t.Fatalf("secret berubah memicu containment/finish: before=%d after=%d", before.Load(), after.Load())
		}
		if !s.canLogin(ctx, t, s.appRole) || hashBefore != s.passwordHash(ctx, t) {
			t.Fatal("no-op secret berubah mengubah LOGIN/password")
		}
		if _, err := continuous.Exec(ctx, `SELECT 1`); err != nil {
			t.Fatalf("koneksi existing setelah no-op gagal: %v", err)
		}
	})

	t.Run("noop_verifies_effective_grants_without_repairing_them", func(t *testing.T) {
		s := newFollowupPostgresScenario(t, adminURL)
		files := map[string]string{"0001_followup.up.sql": `CREATE TABLE public.tenants (id INT)`}
		first := s.adminConnect(ctx, t)
		if err := migrateWithConnManaged(ctx, first, files, nil, s.hooks(), s.verifyNoop); err != nil {
			t.Fatalf("migrasi awal: %v", err)
		}
		hashBefore := s.passwordHash(ctx, t)
		setup := s.superConnect(ctx, t)
		if _, err := setup.Exec(ctx, `GRANT TRUNCATE ON public.tenants TO PUBLIC`); err != nil {
			setup.Close(context.Background())
			t.Fatal(err)
		}
		setup.Close(context.Background())

		second := s.adminConnect(ctx, t)
		hooks := s.hooks()
		var before, after atomic.Int32
		actualBefore, actualAfter := hooks.before, hooks.after
		hooks.before = func(ctx context.Context, conn migrationConn) error {
			before.Add(1)
			return actualBefore(ctx, conn)
		}
		hooks.after = func(ctx context.Context, conn migrationConn) error {
			after.Add(1)
			return actualAfter(ctx, conn)
		}
		err := migrateWithConnManaged(ctx, second, files, nil, hooks, s.verifyNoop)
		if err == nil || !strings.Contains(err.Error(), "effective grant") || !strings.Contains(err.Error(), "tenants:TRUNCATE") {
			t.Fatalf("no-op harus menolak effective grant luas: %v", err)
		}
		if before.Load() != 0 || after.Load() != 0 {
			t.Fatalf("audit no-op memicu containment/finish: before=%d after=%d", before.Load(), after.Load())
		}
		if !s.canLogin(ctx, t, s.appRole) || hashBefore != s.passwordHash(ctx, t) {
			t.Fatal("audit no-op mengubah LOGIN/password")
		}
		check := s.superConnect(ctx, t)
		defer check.Close(context.Background())
		var stillGranted bool
		if err := check.QueryRow(ctx, `SELECT has_table_privilege($1::name, 'public.tenants'::text, 'TRUNCATE')`, s.appRole).Scan(&stillGranted); err != nil {
			t.Fatal(err)
		}
		if !stillGranted {
			t.Fatal("no-op diam-diam merevisi ACL; verifikasi harus read-only")
		}
	})

	t.Run("fresh_empty_files_fail_closed", func(t *testing.T) {
		s := newFollowupPostgresScenario(t, adminURL)
		conn := s.adminConnect(ctx, t)
		err := migrateWithConnManaged(ctx, conn, map[string]string{}, nil, s.hooks(), s.verifyNoop)
		if err == nil || !strings.Contains(err.Error(), "fail-safe") {
			t.Fatalf("fresh schema_migrations absent dengan files kosong harus gagal: %v", err)
		}
		check := s.superConnect(ctx, t)
		defer check.Close(context.Background())
		var roleExists, schemaExists bool
		if err := check.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname=$1)`, s.appRole).Scan(&roleExists); err != nil {
			t.Fatal(err)
		}
		if err := check.QueryRow(ctx, `SELECT to_regclass('public.schema_migrations') IS NOT NULL`).Scan(&schemaExists); err != nil {
			t.Fatal(err)
		}
		if roleExists || schemaExists {
			t.Fatalf("fresh kosong melakukan bootstrap/DDL: role=%v schema=%v", roleExists, schemaExists)
		}
	})

	t.Run("migration_failure_stays_nologin", func(t *testing.T) {
		s := newFollowupPostgresScenario(t, adminURL)
		conn := s.adminConnect(ctx, t)
		files := map[string]string{"0001_invalid.up.sql": `INVALID SQL FOLLOWUP`}
		if err := migrateWithConnManaged(ctx, conn, files, nil, s.hooks(), s.verifyNoop); err == nil {
			t.Fatal("migrasi invalid harus gagal")
		}
		if s.canLogin(ctx, t, s.appRole) {
			t.Fatal("kegagalan migrasi membuka LOGIN")
		}
	})

	t.Run("parent_truncate_inherit_is_rejected_by_membership_and_acl", func(t *testing.T) {
		s := newFollowupPostgresScenario(t, adminURL)
		s.provisionApp(ctx, t)
		parent := "flowcbt_followup_parent_" + followupRandomSuffix(t)
		s.addRole(ctx, t, parent, `NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS`)
		conn := s.superConnect(ctx, t)
		defer conn.Close(context.Background())
		statements := []string{
			`CREATE TABLE public.tenants (id INT)`,
			fmt.Sprintf(`GRANT SELECT, INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER ON public.tenants TO %s`, quotePostgresIdentifier(parent)),
			fmt.Sprintf(`GRANT %s TO %s WITH ADMIN FALSE, INHERIT TRUE, SET FALSE`, quotePostgresIdentifier(parent), quotePostgresIdentifier(s.appRole)),
		}
		for _, statement := range statements {
			if _, err := conn.Exec(ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		if err := verifyNamedAppRole(ctx, conn, s.appRole); err == nil || !strings.Contains(err.Error(), "parent membership") {
			t.Fatalf("parent TRUNCATE harus ditolak membership guard: %v", err)
		}
		if err := verifyAppRoleEffectiveACLs(ctx, conn, s.appRole); err == nil || !strings.Contains(err.Error(), "tenants:TRUNCATE") {
			t.Fatalf("effective TRUNCATE dari parent harus terlihat pada audit ACL: %v", err)
		}
	})

	t.Run("parent_broad_dml_noinherit_set_is_rejected", func(t *testing.T) {
		s := newFollowupPostgresScenario(t, adminURL)
		s.provisionApp(ctx, t)
		parent := "flowcbt_followup_parent_" + followupRandomSuffix(t)
		s.addRole(ctx, t, parent, `NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS`)
		conn := s.superConnect(ctx, t)
		defer conn.Close(context.Background())
		statements := []string{
			`CREATE TABLE public.tenants (id INT)`,
			fmt.Sprintf(`GRANT SELECT, INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER ON public.tenants TO %s`, quotePostgresIdentifier(parent)),
			fmt.Sprintf(`GRANT %s TO %s WITH ADMIN FALSE, INHERIT FALSE, SET TRUE`, quotePostgresIdentifier(parent), quotePostgresIdentifier(s.appRole)),
		}
		for _, statement := range statements {
			if _, err := conn.Exec(ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		var inherit, set bool
		if err := conn.QueryRow(ctx, `SELECT m.inherit_option, m.set_option FROM pg_auth_members m JOIN pg_roles parent ON parent.oid=m.roleid JOIN pg_roles app ON app.oid=m.member WHERE parent.rolname=$1 AND app.rolname=$2`, parent, s.appRole).Scan(&inherit, &set); err != nil {
			t.Fatal(err)
		}
		if inherit || !set {
			t.Fatalf("fixture NOINHERIT+SET tidak terpasang: inherit=%v set=%v", inherit, set)
		}
		app, err := pgx.Connect(ctx, s.appURL)
		if err != nil {
			t.Fatal(err)
		}
		defer app.Close(context.Background())
		if _, err := app.Exec(ctx, fmt.Sprintf(`SET ROLE %s`, quotePostgresIdentifier(parent))); err != nil {
			t.Fatalf("fixture SET ROLE parent harus mungkin sebelum guard: %v", err)
		}
		var truncateAllowed bool
		if err := app.QueryRow(ctx, `SELECT has_table_privilege(current_user, 'public.tenants'::text, 'TRUNCATE')`).Scan(&truncateAllowed); err != nil {
			t.Fatal(err)
		}
		if !truncateAllowed {
			t.Fatal("fixture parent tidak benar-benar memberi TRUNCATE melalui SET ROLE")
		}
		if _, err := app.Exec(ctx, `RESET ROLE`); err != nil {
			t.Fatal(err)
		}
		if err := verifyNamedAppRole(ctx, conn, s.appRole); err == nil || !strings.Contains(err.Error(), "NOINHERIT+SET") {
			t.Fatalf("broad-DML NOINHERIT+SET harus ditolak: %v", err)
		}
	})

	t.Run("public_and_non_allowlist_acl_are_rejected", func(t *testing.T) {
		s := newFollowupPostgresScenario(t, adminURL)
		s.provisionApp(ctx, t)
		conn := s.superConnect(ctx, t)
		defer conn.Close(context.Background())
		statements := []string{
			`CREATE TABLE public.tenants (id INT)`,
			`CREATE TABLE public.unlisted_acl_probe (id INT)`,
			`CREATE TABLE public.refresh_tokens (id SERIAL)`,
			fmt.Sprintf(`GRANT TRUNCATE ON public.tenants TO %s`, quotePostgresIdentifier(s.appRole)),
			`GRANT REFERENCES, TRIGGER ON public.unlisted_acl_probe TO PUBLIC`,
			`GRANT UPDATE ON SEQUENCE public.refresh_tokens_id_seq TO PUBLIC`,
			`GRANT CREATE ON SCHEMA public TO PUBLIC`,
		}
		for _, statement := range statements {
			if _, err := conn.Exec(ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		if err := verifyNamedAppRole(ctx, conn, s.appRole); err != nil {
			t.Fatalf("fixture PUBLIC ACL seharusnya tidak mengubah atribut role: %v", err)
		}
		err := verifyAppRoleEffectiveACLs(ctx, conn, s.appRole)
		if err == nil {
			t.Fatal("effective/PUBLIC ACL luas harus ditolak")
		}
		for _, wanted := range []string{"tenants:TRUNCATE", "unlisted_acl_probe:REFERENCES", "unlisted_acl_probe:TRIGGER", "refresh_tokens_id_seq:UPDATE", "schema public:CREATE"} {
			if !strings.Contains(err.Error(), wanted) {
				t.Errorf("error ACL %q tidak memuat %q", err, wanted)
			}
		}
	})

	t.Run("dedicated_backup_bypassrls_is_not_changed_by_app_guard", func(t *testing.T) {
		s := newFollowupPostgresScenario(t, adminURL)
		s.provisionApp(ctx, t)
		backup := "flowcbt_followup_backup_" + followupRandomSuffix(t)
		s.addRole(ctx, t, backup, fmt.Sprintf(`LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION BYPASSRLS PASSWORD '%s'`, s.appPassword))
		conn := s.superConnect(ctx, t)
		defer conn.Close(context.Background())
		if err := applyAppRoleGrants(ctx, conn, s.appRole); err != nil {
			t.Fatal(err)
		}
		if err := verifyNamedAppRole(ctx, conn, s.appRole); err != nil {
			t.Fatal(err)
		}
		if err := verifyAppRoleEffectiveACLs(ctx, conn, s.appRole); err != nil {
			t.Fatal(err)
		}
		var appBypass, backupBypass bool
		if err := conn.QueryRow(ctx, `SELECT r.rolbypassrls FROM pg_roles r WHERE r.rolname=$1`, s.appRole).Scan(&appBypass); err != nil {
			t.Fatal(err)
		}
		if err := conn.QueryRow(ctx, `SELECT r.rolbypassrls FROM pg_roles r WHERE r.rolname=$1`, backup).Scan(&backupBypass); err != nil {
			t.Fatal(err)
		}
		if appBypass || !backupBypass {
			t.Fatalf("policy app/backup tercampur: app=%v backup=%v", appBypass, backupBypass)
		}
	})
}
