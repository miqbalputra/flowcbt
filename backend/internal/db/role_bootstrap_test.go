package db

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type bootstrapRowFunc func(dest ...any) error

func (f bootstrapRowFunc) Scan(dest ...any) error { return f(dest...) }

func bootstrapValuesRow(values ...any) pgx.Row {
	return bootstrapRowFunc(func(dest ...any) error {
		if len(dest) != len(values) {
			return fmt.Errorf("scan width %d, want %d", len(dest), len(values))
		}
		for i, value := range values {
			switch v := value.(type) {
			case string:
				*(dest[i].(*string)) = v
			case bool:
				*(dest[i].(*bool)) = v
			case int64:
				*(dest[i].(*int64)) = v
			default:
				return fmt.Errorf("unsupported stub value %T", value)
			}
		}
		return nil
	})
}

type bootstrapConnStub struct {
	execs      []string
	queries    []string
	operations []string

	adminCurrent    string
	adminSession    string
	adminSuper      bool
	adminCreate     bool
	adminOption     bool
	roleExists      bool
	safety          appRoleSafety
	tables          map[string]bool
	relationKinds   map[string]string
	sequences       map[string]string
	sequenceLookups map[string]int

	migrationAccessible           bool
	settingsAccessible            bool
	pushAccessible                bool
	studentImportDeleteAccessible bool
	effectiveACLViolations        string
	membership                    roleMembershipNode
	canLogin                      bool
	passwordLiteral               string

	backendCounts        []int64
	backendCountDefault  int64
	backendCountErr      error
	terminateSignaled    int64
	terminateAllSignaled bool
	terminateErr         error
	terminateCalls       int
}

func (c *bootstrapConnStub) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	c.execs = append(c.execs, sql)
	c.operations = append(c.operations, "exec:"+sql)
	if strings.HasPrefix(sql, "CREATE ROLE ") {
		c.roleExists = true
	}
	if strings.HasPrefix(sql, "GRANT ") && strings.Contains(sql, " WITH ADMIN TRUE") {
		c.adminOption = true
	}
	if strings.HasPrefix(sql, "ALTER ROLE ") {
		switch {
		case strings.Contains(sql, " NOLOGIN"):
			c.canLogin = false
		case strings.Contains(sql, " LOGIN"):
			c.canLogin = true
		}
	}
	return pgconn.CommandTag{}, nil
}

func (c *bootstrapConnStub) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, sql)
	c.operations = append(c.operations, "query:"+sql)
	switch sql {
	case bootstrapAdminVerificationSQL:
		return bootstrapValuesRow(c.adminCurrent, c.adminSession, c.adminSuper, c.adminCreate)
	case bootstrapAdminOptionSQL:
		return bootstrapValuesRow(c.adminOption)
	case `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`:
		return bootstrapValuesRow(c.roleExists)
	case namedAppRoleSafetySQL:
		return namedRoleStubRow(c.safety)
	case roleMembershipNodeSQL:
		return membershipNodeStubRow(c.membership)
	case `SELECT to_regclass($1::text) IS NOT NULL`:
		name, _ := args[0].(string)
		return bootstrapValuesRow(c.tables[name])
	case appSequenceRelationSQL:
		name, _ := args[0].(string)
		relkind := c.relationKinds[name]
		if relkind == "" && c.tables[name] {
			relkind = "r"
		}
		if relkind != "r" && relkind != "p" {
			relkind = ""
		}
		return bootstrapValuesRow(relkind)
	case `SELECT COALESCE(pg_get_serial_sequence($1::text, 'id'), '')`:
		name, _ := args[0].(string)
		if c.sequenceLookups == nil {
			c.sequenceLookups = map[string]int{}
		}
		c.sequenceLookups[name]++
		return bootstrapValuesRow(c.sequences[name])
	case appBackendCountSQL:
		if c.backendCountErr != nil {
			return bootstrapRowFunc(func(...any) error { return c.backendCountErr })
		}
		if len(c.backendCounts) == 0 {
			return bootstrapValuesRow(c.backendCountDefault)
		}
		count := c.backendCounts[0]
		c.backendCounts = c.backendCounts[1:]
		return bootstrapValuesRow(count)
	case terminateAppBackendsSQL:
		c.terminateCalls++
		if c.terminateErr != nil {
			return bootstrapRowFunc(func(...any) error { return c.terminateErr })
		}
		return bootstrapValuesRow(c.terminateSignaled, c.terminateAllSignaled)
	case verifyAppRoleGrantsSQL:
		return bootstrapValuesRow(c.migrationAccessible, c.settingsAccessible, c.pushAccessible, c.studentImportDeleteAccessible)
	case appRoleEffectiveACLSQL:
		return bootstrapValuesRow(c.effectiveACLViolations)
	case `SELECT quote_literal($1::text)`:
		if c.passwordLiteral != "" {
			return bootstrapValuesRow(c.passwordLiteral)
		}
		password, _ := args[0].(string)
		return bootstrapValuesRow("'" + strings.ReplaceAll(password, "'", "''") + "'")
	case appRoleLoginStateSQL:
		return bootstrapValuesRow(c.canLogin)
	default:
		return bootstrapRowFunc(func(...any) error { return fmt.Errorf("unexpected query: %s", sql) })
	}
}

func (c *bootstrapConnStub) Begin(context.Context) (pgx.Tx, error) {
	return nil, errors.New("Begin tidak dipakai stub bootstrap")
}

func (c *bootstrapConnStub) Close(context.Context) error { return nil }

func bootstrapExecIndex(execs []string, fragments ...string) int {
	for i, sql := range execs {
		matches := true
		for _, fragment := range fragments {
			if !strings.Contains(sql, fragment) {
				matches = false
				break
			}
		}
		if matches {
			return i
		}
	}
	return -1
}

func TestParseAppBootstrapConfig(t *testing.T) {
	t.Setenv("PGPASSWORD", "")
	admin := "postgres://flowcbt:admin-secret@db:5432/flowcbt?sslmode=require"
	app := "postgres://flowcbt_app:app-secret-123@db:5432/flowcbt?sslmode=require"
	cfg, err := parseAppBootstrapConfig(admin, app)
	if err != nil {
		t.Fatalf("konfigurasi bootstrap valid ditolak: %v", err)
	}
	if cfg.role != ApplicationRoleName || cfg.password != "app-secret-123" || cfg.admin.user != "flowcbt" {
		t.Fatalf("hasil parsing tidak sesuai: %+v", cfg)
	}

	for _, tc := range []struct {
		name string
		app  string
	}{
		{"same admin role", "postgres://flowcbt:app-secret-123@db:5432/flowcbt?sslmode=require"},
		{"different host", "postgres://flowcbt_app:app-secret-123@other:5432/flowcbt?sslmode=require"},
		{"host case alias", "postgres://flowcbt_app:app-secret-123@DB:5432/flowcbt?sslmode=require"},
		{"host trailing dot alias", "postgres://flowcbt_app:app-secret-123@db.:5432/flowcbt?sslmode=require"},
		{"different port", "postgres://flowcbt_app:app-secret-123@db:5433/flowcbt?sslmode=require"},
		{"different database", "postgres://flowcbt_app:app-secret-123@db:5432/other?sslmode=require"},
		{"wrong app role", "postgres://other_app:app-secret-123@db:5432/flowcbt?sslmode=require"},
		{"missing secret", "postgres://flowcbt_app@db:5432/flowcbt?sslmode=require"},
		{"legacy public secret", "postgres://flowcbt_app:app_user_dev@db:5432/flowcbt?sslmode=require"},
		{"short secret", "postgres://flowcbt_app:short@db:5432/flowcbt?sslmode=require"},
		{"repeated secret", "postgres://flowcbt_app:aaaaaaaaaaaaaa@db:5432/flowcbt?sslmode=require"},
		{"edge whitespace", "postgres://flowcbt_app:%20app-secret-123@db:5432/flowcbt?sslmode=require"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseAppBootstrapConfig(admin, tc.app); err == nil {
				t.Fatal("konfigurasi bootstrap tidak aman harus ditolak")
			}
		})
	}
}

func TestValidateBootstrapAdmin(t *testing.T) {
	if err := validateBootstrapAdmin("flowcbt", "flowcbt", "flowcbt", true, false); err != nil {
		t.Fatal(err)
	}
	if err := validateBootstrapAdmin("flowcbt", "flowcbt", "flowcbt", false, true); err != nil {
		t.Fatal(err)
	}
	if err := validateBootstrapAdmin("flowcbt", "flowcbt", "flowcbt", false, false); err == nil || !strings.Contains(err.Error(), "CREATEROLE") {
		t.Fatalf("admin tanpa hak role harus ditolak: %v", err)
	}
	if err := validateBootstrapAdmin("flowcbt", ApplicationRoleName, ApplicationRoleName, true, true); err == nil || !strings.Contains(err.Error(), "admin DSN") {
		t.Fatalf("SET ROLE/admin mismatch harus ditolak: %v", err)
	}
}

func TestBootstrapAppRoleCreatesNoLoginWithoutPassword(t *testing.T) {
	conn := &bootstrapConnStub{adminCurrent: "flowcbt", adminSession: "flowcbt", adminSuper: true}
	cfg := appBootstrapConfig{admin: postgresDSNIdentity{user: "flowcbt"}, role: ApplicationRoleName, password: "app-secret-123"}
	if err := bootstrapAppRole(context.Background(), conn, cfg); err != nil {
		t.Fatal(err)
	}
	if len(conn.execs) != 1 {
		t.Fatalf("role baru harus mempunyai satu CREATE ROLE: %v", conn.execs)
	}
	create := conn.execs[0]
	for _, wanted := range []string{`CREATE ROLE "flowcbt_app"`, "NOLOGIN", "NOSUPERUSER", "NOCREATEDB", "NOCREATEROLE", "NOBYPASSRLS"} {
		if !strings.Contains(create, wanted) {
			t.Errorf("CREATE ROLE tidak memuat %s: %s", wanted, create)
		}
	}
	if strings.Contains(create, "PASSWORD") {
		t.Fatal("bootstrap awal tidak boleh menanam password pada migration/role DDL")
	}
}

func TestNonSuperuserFreshBootstrapAdminOption(t *testing.T) {
	for _, tc := range []struct {
		name          string
		automatic     bool
		expectedExecs int
	}{
		{"automatic admin option", true, 1},
		{"explicit fallback grant", false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := &bootstrapConnStub{
				adminCurrent: "flowcbt", adminSession: "flowcbt", adminCreate: true,
				adminOption: tc.automatic,
			}
			cfg := appBootstrapConfig{admin: postgresDSNIdentity{user: "flowcbt"}, role: ApplicationRoleName, password: "app-secret-123"}
			if err := bootstrapAppRole(context.Background(), conn, cfg); err != nil {
				t.Fatal(err)
			}
			if len(conn.execs) != tc.expectedExecs {
				t.Fatalf("jumlah statement = %d, want %d: %v", len(conn.execs), tc.expectedExecs, conn.execs)
			}
			if !strings.HasPrefix(conn.execs[0], "CREATE ROLE ") || !strings.Contains(conn.execs[0], "NOLOGIN") {
				t.Fatalf("fresh role harus dibuat NOLOGIN: %v", conn.execs)
			}
			grant := bootstrapExecIndex(conn.execs, "GRANT ", " WITH ADMIN TRUE, INHERIT FALSE, SET FALSE")
			if tc.automatic && grant >= 0 {
				t.Fatal("GRANT fallback tidak boleh dijalankan bila admin option otomatis sudah ada")
			}
			if !tc.automatic && grant != 1 {
				t.Fatalf("fallback GRANT eksplisit tidak dijalankan dengan benar: %v", conn.execs)
			}
			for _, sql := range conn.execs {
				if strings.HasPrefix(sql, "ALTER ROLE ") {
					t.Fatalf("fresh bootstrap tidak memerlukan ALTER: %s", sql)
				}
			}
		})
	}
}

func TestExistingRoleWithoutAdminOptionFailsBeforeContainment(t *testing.T) {
	conn := &bootstrapConnStub{
		adminCurrent: "flowcbt", adminSession: "flowcbt", adminCreate: true,
		roleExists: true, canLogin: true,
	}
	cfg := appBootstrapConfig{admin: postgresDSNIdentity{user: "flowcbt"}, role: ApplicationRoleName, password: "app-secret-123"}
	hooks := migrationConnHooks{
		before: func(ctx context.Context, conn migrationConn) error { return bootstrapAppRole(ctx, conn, cfg) },
		after:  func(ctx context.Context, conn migrationConn) error { return finishAppRoleBootstrap(ctx, conn, cfg) },
	}
	err := migrateWithConnHooks(context.Background(), conn, map[string]string{"001.sql": "SELECT 1"}, nil, hooks)
	if err == nil || !strings.Contains(err.Error(), "ADMIN OPTION") {
		t.Fatalf("existing role tanpa ADMIN OPTION harus gagal jelas: %v", err)
	}
	if !conn.canLogin {
		t.Fatal("preflight tanpa ADMIN OPTION tidak boleh melakukan containment ALTER")
	}
	for _, sql := range conn.execs {
		if strings.HasPrefix(sql, "ALTER ROLE ") || strings.HasPrefix(sql, "REVOKE ") || strings.Contains(sql, "CREATE TABLE IF NOT EXISTS schema_migrations") {
			t.Fatalf("containment/DDL berjalan sebelum preflight ADMIN OPTION lulus: %s", sql)
		}
	}
}

func TestNonSuperuserExistingSafeRoleUsesMinimalAlter(t *testing.T) {
	conn := &bootstrapConnStub{
		adminCurrent: "flowcbt", adminSession: "flowcbt", adminCreate: true, adminOption: true,
		roleExists: true, canLogin: true,
	}
	cfg := appBootstrapConfig{admin: postgresDSNIdentity{user: "flowcbt"}, role: ApplicationRoleName, password: "app-secret-123"}
	if err := bootstrapAppRole(context.Background(), conn, cfg); err != nil {
		t.Fatal(err)
	}
	if conn.canLogin || len(conn.execs) == 0 || conn.execs[0] != `ALTER ROLE "flowcbt_app" WITH NOLOGIN` {
		t.Fatalf("containment non-superuser harus hanya NOLOGIN: canLogin=%v execs=%v", conn.canLogin, conn.execs)
	}
	if err := finishAppRoleBootstrap(context.Background(), conn, cfg); err != nil {
		t.Fatal(err)
	}
	alter := conn.execs[len(conn.execs)-1]
	if !strings.HasPrefix(alter, `ALTER ROLE "flowcbt_app" WITH LOGIN PASSWORD `) {
		t.Fatalf("finish non-superuser harus hanya LOGIN+PASSWORD: %s", alter)
	}
	for _, sql := range conn.execs {
		if !strings.HasPrefix(sql, "ALTER ROLE ") {
			continue
		}
		for _, forbidden := range []string{"NOSUPERUSER", "NOCREATEDB", "NOCREATEROLE", "NOREPLICATION", "NOBYPASSRLS"} {
			if strings.Contains(sql, forbidden) {
				t.Errorf("ALTER non-superuser mengulang %s: %s", forbidden, sql)
			}
		}
	}
}

func TestExistingRoleContainmentPrecedesDDLAndFinishRestoresLogin(t *testing.T) {
	conn := &bootstrapConnStub{
		adminCurrent: "flowcbt", adminSession: "flowcbt", adminSuper: true,
		roleExists: true, canLogin: true,
	}
	cfg := appBootstrapConfig{
		admin: postgresDSNIdentity{user: "flowcbt"},
		role:  ApplicationRoleName, password: "app-secret-123",
	}
	if err := bootstrapAppRole(context.Background(), conn, cfg); err != nil {
		t.Fatal(err)
	}
	if conn.canLogin {
		t.Fatal("role existing harus NOLOGIN selama migrasi")
	}
	conn.execs = append(conn.execs, "-- DDL --")
	if err := finishAppRoleBootstrap(context.Background(), conn, cfg); err != nil {
		t.Fatal(err)
	}
	if !conn.canLogin {
		t.Fatal("login harus dipulihkan setelah grant/verify sukses")
	}

	nologin := bootstrapExecIndex(conn.execs, "ALTER ROLE", "NOLOGIN")
	reset := bootstrapExecIndex(conn.execs, "REVOKE ALL PRIVILEGES ON ALL TABLES")
	ddl := bootstrapExecIndex(conn.execs, "-- DDL --")
	grant := bootstrapExecIndex(conn.execs, "GRANT USAGE ON SCHEMA public")
	login := bootstrapExecIndex(conn.execs, "ALTER ROLE", " WITH LOGIN ", "PASSWORD")
	if !(nologin >= 0 && nologin < reset && reset < ddl && ddl < grant && grant < login) {
		t.Fatalf("urutan containment/DDL/grant/login salah: nologin=%d reset=%d ddl=%d grant=%d login=%d; execs=%v", nologin, reset, ddl, grant, login, conn.execs)
	}
	for _, sql := range conn.execs[:ddl] {
		if strings.Contains(sql, "PASSWORD") || strings.Contains(sql, " WITH LOGIN ") {
			t.Fatalf("credential baru aktif sebelum DDL selesai: %s", sql)
		}
	}
	for _, sql := range conn.execs {
		if !strings.HasPrefix(sql, "ALTER ROLE ") {
			continue
		}
		for _, forbidden := range []string{"NOSUPERUSER", "NOCREATEDB", "NOCREATEROLE", "NOREPLICATION", "NOBYPASSRLS"} {
			if strings.Contains(sql, forbidden) {
				t.Errorf("ALTER tidak boleh mengulang atribut %s: %s", forbidden, sql)
			}
		}
	}
}

func TestMigrationFailureLeavesExistingRoleContained(t *testing.T) {
	conn := &bootstrapConnStub{
		adminCurrent: "flowcbt", adminSession: "flowcbt", adminSuper: true,
		roleExists: true, canLogin: true,
	}
	cfg := appBootstrapConfig{
		admin: postgresDSNIdentity{user: "flowcbt"},
		role:  ApplicationRoleName, password: "app-secret-123",
	}
	hooks := migrationConnHooks{
		before: func(ctx context.Context, conn migrationConn) error {
			return bootstrapAppRole(ctx, conn, cfg)
		},
		after: func(ctx context.Context, conn migrationConn) error {
			return finishAppRoleBootstrap(ctx, conn, cfg)
		},
	}
	// Stub sengaja tidak mengenal query schema_migrations berikutnya, sehingga
	// migrasi gagal setelah containment dan sebelum after hook/finish.
	err := migrateWithConnHooks(context.Background(), conn, map[string]string{"001.sql": "SELECT 1"}, nil, hooks)
	if err == nil {
		t.Fatal("skenario failure harus mengembalikan error")
	}
	if conn.canLogin {
		t.Fatal("kegagalan migrasi mengaktifkan kembali credential lama")
	}
	lock := bootstrapExecIndex(conn.execs, migrationLockSQL)
	nologin := bootstrapExecIndex(conn.execs, "ALTER ROLE", "NOLOGIN")
	reset := bootstrapExecIndex(conn.execs, "REVOKE ALL PRIVILEGES ON ALL TABLES")
	create := bootstrapExecIndex(conn.execs, "CREATE TABLE IF NOT EXISTS schema_migrations")
	unlock := bootstrapExecIndex(conn.execs, migrationUnlockSQL)
	if !(lock == 0 && lock < nologin && nologin < reset && reset < create && create < unlock) {
		t.Fatalf("containment tidak terjadi di bawah lock sebelum DDL: %v", conn.execs)
	}
	if bootstrapExecIndex(conn.execs, " WITH LOGIN ", "PASSWORD") >= 0 {
		t.Fatal("finish tidak boleh mengaktifkan login setelah migrasi gagal")
	}
	for _, query := range conn.queries {
		if query == `SELECT quote_literal($1::text)` {
			t.Fatal("rotasi password tidak boleh terjadi setelah migrasi gagal")
		}
	}
}

func TestBootstrapRefusesToContainAdminDSN(t *testing.T) {
	conn := &bootstrapConnStub{roleExists: true, canLogin: true}
	cfg := appBootstrapConfig{admin: postgresDSNIdentity{user: "flowcbt"}, role: "flowcbt"}
	if err := bootstrapAppRole(context.Background(), conn, cfg); err == nil || !strings.Contains(err.Error(), "admin DSN") {
		t.Fatalf("target admin DSN harus ditolak: %v", err)
	}
	if !conn.canLogin || len(conn.execs) != 0 {
		t.Fatalf("admin DSN tidak boleh di-lock out/diubah: canLogin=%v execs=%v", conn.canLogin, conn.execs)
	}
}

func TestUnsafeExistingRoleFailsManualWithoutAlter(t *testing.T) {
	conn := &bootstrapConnStub{
		adminCurrent: "flowcbt", adminSession: "flowcbt", adminCreate: true, adminOption: true,
		roleExists: true, canLogin: true, safety: appRoleSafety{createrole: true},
	}
	cfg := appBootstrapConfig{admin: postgresDSNIdentity{user: "flowcbt"}, role: ApplicationRoleName}
	err := bootstrapAppRole(context.Background(), conn, cfg)
	if err == nil || !strings.Contains(err.Error(), "NOCREATEROLE") || !strings.Contains(err.Error(), "manual") {
		t.Fatalf("role berbahaya harus gagal dengan instruksi manual: %v", err)
	}
	if !conn.canLogin || len(conn.execs) != 0 {
		t.Fatalf("role berbahaya tidak boleh diubah diam-diam: canLogin=%v execs=%v", conn.canLogin, conn.execs)
	}
}

func TestFinishFailureDoesNotRestoreLogin(t *testing.T) {
	conn := &bootstrapConnStub{canLogin: false, migrationAccessible: true}
	cfg := appBootstrapConfig{role: ApplicationRoleName, password: "app-secret-123"}
	if err := finishAppRoleBootstrap(context.Background(), conn, cfg); err == nil {
		t.Fatal("verifikasi hak yang gagal harus menghentikan finish")
	}
	if conn.canLogin || bootstrapExecIndex(conn.execs, " WITH LOGIN ", "PASSWORD") >= 0 {
		t.Fatal("login/password tidak boleh dipulihkan sebelum grant/verify sukses")
	}
}

func TestMigrationBootstrapAndGrantsStayInsideAdvisoryLock(t *testing.T) {
	conn := &fakeMigrationConn{}
	beforeCallCount := -1
	afterCallCount := -1
	hooks := migrationConnHooks{
		before: func(_ context.Context, _ migrationConn) error {
			beforeCallCount = len(conn.calls)
			if beforeCallCount == 0 || conn.calls[beforeCallCount-1].sql != migrationLockSQL {
				t.Error("bootstrap harus berjalan setelah advisory lock")
			}
			return nil
		},
		after: func(_ context.Context, _ migrationConn) error {
			afterCallCount = len(conn.calls)
			if afterCallCount == 0 || conn.calls[afterCallCount-1].kind != "commit" {
				t.Error("grant/verify harus berjalan setelah migrasi commit")
			}
			return nil
		},
	}
	if err := migrateWithConnHooks(context.Background(), conn, map[string]string{"001.sql": "SELECT 1"}, nil, hooks); err != nil {
		t.Fatal(err)
	}
	createIndex := findMigrationCall(conn.calls, "exec", "CREATE TABLE IF NOT EXISTS schema_migrations (\n\t\tname TEXT PRIMARY KEY,\n\t\tapplied_at TIMESTAMPTZ NOT NULL DEFAULT now()\n\t)")
	unlockIndex := findMigrationCall(conn.calls, "exec", migrationUnlockSQL)
	if beforeCallCount < 0 || createIndex < beforeCallCount || afterCallCount <= createIndex || unlockIndex < afterCallCount {
		t.Fatalf("urutan lock->bootstrap->migrate->grant->unlock salah: before=%d create=%d after=%d unlock=%d", beforeCallCount, createIndex, afterCallCount, unlockIndex)
	}
}

func TestApplyAppRoleGrantsUsesExplicitAllowlist(t *testing.T) {
	conn := &bootstrapConnStub{
		tables: map[string]bool{
			"public.tenants":                    true,
			"public.exam_create_idempotency":    true,
			"public.student_import_idempotency": true,
			"public.refresh_tokens":             true,
		},
		sequences: map[string]string{"public.refresh_tokens": "public.refresh_tokens_id_seq"},
	}
	if err := applyAppRoleGrants(context.Background(), conn, ApplicationRoleName); err != nil {
		t.Fatal(err)
	}
	if got := conn.sequenceLookups["public.refresh_tokens"]; got != 1 {
		t.Fatalf("sequence valid harus tetap diperiksa sekali, got %d", got)
	}
	joined := strings.Join(conn.execs, "\n")
	for _, wanted := range []string{
		"REVOKE ALL PRIVILEGES ON ALL TABLES",
		"ALTER DEFAULT PRIVILEGES IN SCHEMA public REVOKE ALL PRIVILEGES ON TABLES",
		`GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE public."tenants"`,
		`GRANT SELECT, INSERT, UPDATE ON TABLE public."exam_create_idempotency"`,
		`GRANT SELECT, INSERT, UPDATE ON TABLE public."student_import_idempotency"`,
		"GRANT USAGE, SELECT ON SEQUENCE public.refresh_tokens_id_seq",
	} {
		if !strings.Contains(joined, wanted) {
			t.Errorf("grant/reset tidak memuat %q", wanted)
		}
	}
	for _, forbidden := range []string{
		"schema_migrations", "app_settings", "push_subscriptions",
		"DELETE ON TABLE public.\"exam_create_idempotency\"",
		"DELETE ON TABLE public.\"student_import_idempotency\"",
	} {
		if strings.Contains(joined, forbidden) {
			t.Errorf("hak terlarang diberikan: %s", forbidden)
		}
	}
}

func TestGrantSequencesSkipsAbsentOrNonTableRelations(t *testing.T) {
	for _, tc := range []struct {
		name          string
		tables        map[string]bool
		relationKinds map[string]string
	}{
		{
			name:   "absent table",
			tables: map[string]bool{"public.tenants": true},
		},
		{
			name:          "view is not a sequence table",
			tables:        map[string]bool{"public.refresh_tokens": true},
			relationKinds: map[string]string{"public.refresh_tokens": "v"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := &bootstrapConnStub{
				tables: tc.tables, relationKinds: tc.relationKinds,
				// Nilai palsu ini memastikan grant tidak boleh terjadi tanpa precheck.
				sequences: map[string]string{"public.refresh_tokens": "public.should_not_be_used_seq"},
			}
			if err := grantAppRolePrivileges(context.Background(), conn, ApplicationRoleName); err != nil {
				t.Fatal(err)
			}
			if len(conn.sequenceLookups) != 0 {
				t.Fatalf("pg_get_serial_sequence dipanggil untuk relasi absent/non-tabel: %v", conn.sequenceLookups)
			}
			if strings.Contains(strings.Join(conn.execs, "\n"), "GRANT USAGE, SELECT ON SEQUENCE") {
				t.Fatal("sequence grant tidak boleh diberikan untuk relasi absent/non-tabel")
			}
		})
	}
}

func TestGrantSequencesSkipsExistingTableWithoutSequence(t *testing.T) {
	conn := &bootstrapConnStub{tables: map[string]bool{"public.refresh_tokens": true}}
	if err := grantAppRolePrivileges(context.Background(), conn, ApplicationRoleName); err != nil {
		t.Fatal(err)
	}
	if got := conn.sequenceLookups["public.refresh_tokens"]; got != 1 {
		t.Fatalf("tabel hadir harus diperiksa sequencenya sekali, got %d", got)
	}
	if strings.Contains(strings.Join(conn.execs, "\n"), "GRANT USAGE, SELECT ON SEQUENCE") {
		t.Fatal("tabel tanpa sequence harus di-skip tanpa GRANT sequence")
	}
}

func TestFinishAppRoleBootstrapRotatesSecretAfterVerification(t *testing.T) {
	conn := &bootstrapConnStub{canLogin: false}
	cfg := appBootstrapConfig{role: ApplicationRoleName, password: "app-secret-'123"}
	if err := finishAppRoleBootstrap(context.Background(), conn, cfg); err != nil {
		t.Fatal(err)
	}
	if len(conn.execs) == 0 {
		t.Fatal("tidak ada ALTER ROLE")
	}
	alter := conn.execs[len(conn.execs)-1]
	for _, wanted := range []string{"ALTER ROLE", " WITH LOGIN PASSWORD ", "PASSWORD 'app-secret-''123'"} {
		if !strings.Contains(alter, wanted) {
			t.Errorf("ALTER ROLE tidak memuat %q", wanted)
		}
	}
	for _, forbidden := range []string{"NOSUPERUSER", "NOCREATEDB", "NOCREATEROLE", "NOREPLICATION", "NOBYPASSRLS"} {
		if strings.Contains(alter, forbidden) {
			t.Errorf("finish ALTER tidak boleh mengulang atribut %s", forbidden)
		}
	}
	quoteIndex := -1
	for i, query := range conn.queries {
		if query == `SELECT quote_literal($1::text)` {
			quoteIndex = i
		}
	}
	if quoteIndex < 0 {
		t.Fatal("password harus di-quote oleh PostgreSQL quote_literal")
	}
}

func TestVerifyAppRoleGrantsRejectsSensitiveAccess(t *testing.T) {
	for _, tc := range []struct {
		name      string
		migration bool
		settings  bool
		push      bool
		want      string
	}{
		{"safe", false, false, false, ""},
		{"migration table", true, false, false, "schema_migrations"},
		{"global settings", false, true, false, "app_settings"},
		{"push subscriptions", false, false, true, "push_subscriptions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := &bootstrapConnStub{migrationAccessible: tc.migration, settingsAccessible: tc.settings, pushAccessible: tc.push}
			err := verifyAppRoleGrants(context.Background(), conn, ApplicationRoleName)
			if tc.want == "" && err != nil {
				t.Fatal(err)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("error harus memuat %s, got %v", tc.want, err)
			}
		})
	}
}

func TestPushSubscriptionsModuleRemainsAdminOnly(t *testing.T) {
	source, err := os.ReadFile("../push/push.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(source)
	if !strings.Contains(text, "DB.Admin") {
		t.Fatal("modul push diharapkan memakai DB.Admin")
	}
	for _, forbidden := range []string{"DB.App", "WithTenant"} {
		if strings.Contains(text, forbidden) {
			t.Errorf("modul push memakai pool tenant %s; klasifikasi admin-only harus direview", forbidden)
		}
	}
	if _, exposed := appTablePrivileges["push_subscriptions"]; exposed {
		t.Fatal("push_subscriptions tidak boleh masuk allowlist app selama modul memakai Admin")
	}
}

func TestMigrationRoleSQLAndTableAllowlist(t *testing.T) {
	files := EmbeddedMigrations()
	createTable := regexp.MustCompile(`(?im)^\s*CREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?([a-z_][a-z0-9_]*)`)
	adminOnly := adminOnlyAppTables
	for name, sql := range files {
		upper := strings.ToUpper(stripMigrationLineComments(sql))
		if name == "0001_init.up.sql" || name == "0006_exam_cards.up.sql" {
			for _, forbidden := range []string{"CREATE ROLE", "APP_USER_DEV", "GRANT ", "REVOKE ", "ALTER DEFAULT PRIVILEGES"} {
				if strings.Contains(upper, forbidden) {
					t.Errorf("%s masih memuat SQL role/hak lama %s", name, forbidden)
				}
			}
		}
		if name != "0011_exam_create_idempotency.up.sql" && strings.Contains(upper, "FLOWCBT_APP") {
			t.Errorf("%s masih mempunyai dependensi role langsung; gunakan bootstrap/grant terpusat", name)
		}
		for _, match := range createTable.FindAllStringSubmatch(sql, -1) {
			table := match[1]
			if _, allowed := appTablePrivileges[table]; !allowed && !adminOnly[table] {
				t.Errorf("tabel %s dari %s belum diklasifikasikan pada appTablePrivileges/admin-only", table, name)
			}
		}
	}
	for _, forbidden := range []string{"schema_migrations", "app_settings", "push_subscriptions"} {
		if _, ok := appTablePrivileges[forbidden]; ok {
			t.Errorf("tabel sensitif %s tidak boleh ada pada allowlist app", forbidden)
		}
	}
	for table := range adminOnlyAppTables {
		if !strings.Contains(verifyAppRoleGrantsSQL, "public."+table) {
			t.Errorf("tabel admin-only %s belum diverifikasi pada verifyAppRoleGrantsSQL", table)
		}
	}
}

func stripMigrationLineComments(sql string) string {
	lines := strings.Split(sql, "\n")
	out := lines[:0]
	for _, line := range lines {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

func TestStudentImportIdempotencyPrivilegeClassification(t *testing.T) {
	const table = "student_import_idempotency"
	if got := appTablePrivileges[table]; got != "SELECT, INSERT, UPDATE" {
		t.Fatalf("privilege app harus least-privilege SELECT/INSERT/UPDATE, got %q", got)
	}
	if adminOnlyAppTables[table] {
		t.Fatal("tabel perlu diakses handler app; hanya DELETE yang admin-only")
	}
	if !strings.Contains(verifyAppRoleGrantsSQL, "public."+table) || !strings.Contains(verifyAppRoleGrantsSQL, "'DELETE'") {
		t.Fatal("DELETE admin-only belum diverifikasi pada bootstrap")
	}
	migration, ok := EmbeddedMigrations()["0016_student_import_idempotency.up.sql"]
	if !ok {
		t.Fatal("migration 0016 tidak ter-embed")
	}
	upper := strings.ToUpper(stripMigrationLineComments(migration))
	for _, forbidden := range []string{"FLOWCBT_APP", "GRANT ", "REVOKE "} {
		if strings.Contains(upper, forbidden) {
			t.Errorf("migration tidak boleh mengubah hak role langsung: %s", forbidden)
		}
	}
}

func TestVerifyAppRoleGrantsRejectsStudentImportDelete(t *testing.T) {
	conn := &bootstrapConnStub{studentImportDeleteAccessible: true}
	err := verifyAppRoleGrants(context.Background(), conn, ApplicationRoleName)
	if err == nil || !strings.Contains(err.Error(), "student_import_idempotency") || !strings.Contains(err.Error(), "DELETE") {
		t.Fatalf("DELETE app pada tabel respons terenkripsi harus ditolak: %v", err)
	}
}
