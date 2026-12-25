package db

import (
	"context"
	"strings"
	"testing"
)

func TestEffectiveACLSQLCoversEveryPrivilegeAndNonAllowlistRelation(t *testing.T) {
	sql := appRoleEffectiveACLSQL
	for _, fragment := range []string{
		"has_table_privilege", "has_sequence_privilege", "has_schema_privilege",
		"has_any_column_privilege", "has_database_privilege", ":COLUMN",
		"'SELECT'::text", "'INSERT'::text", "'UPDATE'::text", "'DELETE'::text",
		"'TRUNCATE'::text", "'REFERENCES'::text", "'TRIGGER'::text", "'USAGE'::text",
		"c.relkind IN ('r', 'p', 'v', 'm', 'f')", "seq.relkind = 'S'",
		"n.nspname !~ '^pg_'", "n.nspname <> 'public'", "pg_depend", "ORDER BY relation_name, privilege",
	} {
		if !strings.Contains(sql, fragment) {
			t.Errorf("SQL audit tidak memuat %q", fragment)
		}
	}

	allowedStart := strings.Index(sql, "allowed_tables(schema_name, relation_name, privilege)")
	allowedEnd := strings.Index(sql, "table_privileges(privilege)")
	if allowedStart < 0 || allowedEnd <= allowedStart {
		t.Fatal("CTE allowed_tables tidak ditemukan")
	}
	allowed := sql[allowedStart:allowedEnd]
	for _, wanted := range []string{
		"('public'::text, 'tenants'::text, 'SELECT'::text)",
		"('public'::text, 'attempt_events'::text, 'INSERT'::text)",
		"('public'::text, 'student_import_idempotency'::text, 'UPDATE'::text)",
	} {
		if !strings.Contains(allowed, wanted) {
			t.Errorf("allowlist kehilangan grant %q", wanted)
		}
	}
	for _, forbidden := range []string{
		"schema_migrations", "app_settings", "push_subscriptions", "non_allowlist_relation",
		"('public'::text, 'tenants'::text, 'TRUNCATE'::text)",
		"('public'::text, 'tenants'::text, 'REFERENCES'::text)",
		"('public'::text, 'tenants'::text, 'TRIGGER'::text)",
		"('public'::text, 'student_import_idempotency'::text, 'DELETE'::text)",
	} {
		if strings.Contains(allowed, forbidden) {
			t.Errorf("allowlist efektif tidak boleh memuat %q", forbidden)
		}
	}
}

func TestVerifyAppRoleEffectiveACLRejectsViolations(t *testing.T) {
	conn := &bootstrapConnStub{effectiveACLViolations: "attempt_events:TRUNCATE, foreign_relation:REFERENCES, schema public:CREATE"}
	err := verifyAppRoleEffectiveACLs(context.Background(), conn, ApplicationRoleName)
	if err == nil {
		t.Fatal("ACL efektif/PUBLIC di luar allowlist harus ditolak")
	}
	for _, wanted := range []string{"effective/PUBLIC ACL", "attempt_events:TRUNCATE", "foreign_relation:REFERENCES", "schema public:CREATE"} {
		if !strings.Contains(err.Error(), wanted) {
			t.Errorf("error %q tidak memuat %q", err, wanted)
		}
	}

	conn.effectiveACLViolations = ""
	if err := verifyAppRoleEffectiveACLs(context.Background(), conn, ApplicationRoleName); err != nil {
		t.Fatalf("ACL kosong harus lolos: %v", err)
	}
}

func TestFinishACLFailureStaysNoLogin(t *testing.T) {
	conn := &bootstrapConnStub{
		roleExists:             true,
		canLogin:               false,
		effectiveACLViolations: "tenants:TRUNCATE",
	}
	cfg := appBootstrapConfig{role: ApplicationRoleName, password: "app-secret-123"}
	err := finishAppRoleBootstrap(context.Background(), conn, cfg)
	if err == nil || !strings.Contains(err.Error(), "tenants:TRUNCATE") {
		t.Fatalf("kegagalan audit harus menghentikan finish: %v", err)
	}
	if conn.canLogin {
		t.Fatal("kegagalan ACL tidak boleh membuka LOGIN")
	}
	for _, sql := range conn.execs {
		if strings.Contains(sql, "ALTER ROLE") && strings.Contains(sql, " LOGIN") {
			t.Fatalf("finish mengaktifkan login sebelum ACL aman: %v", conn.execs)
		}
	}
}
