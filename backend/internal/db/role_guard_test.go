package db

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/config"

	"github.com/jackc/pgx/v5"
)

type roleRowFunc func(dest ...any) error

func (f roleRowFunc) Scan(dest ...any) error { return f(dest...) }

type roleQueryStub struct {
	sql     string
	args    []any
	row     pgx.Row
	queries []string
	handler func(string, []any) pgx.Row
}

func (q *roleQueryStub) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	q.sql = sql
	q.args = append([]any(nil), args...)
	q.queries = append(q.queries, sql)
	if q.handler != nil {
		return q.handler(sql, args)
	}
	return q.row
}

func currentRoleStubRow(current, session string, safety appRoleSafety) pgx.Row {
	return roleRowFunc(func(dest ...any) error {
		if len(dest) != 10 {
			return errors.New("unexpected current role scan width")
		}
		*(dest[0].(*string)) = current
		*(dest[1].(*string)) = session
		*(dest[2].(*bool)) = safety.superuser
		*(dest[3].(*bool)) = safety.bypassRLS
		*(dest[4].(*bool)) = safety.createdb
		*(dest[5].(*bool)) = safety.createrole
		*(dest[6].(*bool)) = safety.replication
		*(dest[7].(*bool)) = safety.ownsDatabase
		*(dest[8].(*bool)) = safety.ownsPublicSchema
		*(dest[9].(*bool)) = safety.ownsPublicTable
		return nil
	})
}

func namedRoleStubRow(safety appRoleSafety) pgx.Row {
	return roleRowFunc(func(dest ...any) error {
		if len(dest) != 8 {
			return errors.New("unexpected named role scan width")
		}
		*(dest[0].(*bool)) = safety.superuser
		*(dest[1].(*bool)) = safety.bypassRLS
		*(dest[2].(*bool)) = safety.createdb
		*(dest[3].(*bool)) = safety.createrole
		*(dest[4].(*bool)) = safety.replication
		*(dest[5].(*bool)) = safety.ownsDatabase
		*(dest[6].(*bool)) = safety.ownsPublicSchema
		*(dest[7].(*bool)) = safety.ownsPublicTable
		return nil
	})
}

func membershipNodeStubRow(node roleMembershipNode) pgx.Row {
	return roleRowFunc(func(dest ...any) error {
		if len(dest) != 9 {
			return errors.New("unexpected membership node scan width")
		}
		*(dest[0].(*bool)) = node.safety.superuser
		*(dest[1].(*bool)) = node.safety.bypassRLS
		*(dest[2].(*bool)) = node.safety.createdb
		*(dest[3].(*bool)) = node.safety.createrole
		*(dest[4].(*bool)) = node.safety.replication
		*(dest[5].(*bool)) = node.safety.ownsDatabase
		*(dest[6].(*bool)) = node.safety.ownsPublicSchema
		*(dest[7].(*bool)) = node.safety.ownsPublicTable
		*(dest[8].(*[]string)) = append([]string(nil), node.parents...)
		return nil
	})
}

func TestValidateDistinctAppDSN(t *testing.T) {
	admin := "postgres://flowcbt:admin-secret@db:5432/flowcbt?sslmode=require"
	app := "postgres://flowcbt_app:app-secret@db:5432/flowcbt?sslmode=require"
	if err := validateDistinctAppDSN(admin, app); err != nil {
		t.Fatalf("DSN dengan role berbeda harus diterima: %v", err)
	}
	for _, candidate := range []string{
		admin,
		"postgres://flowcbt:admin-secret@db:5432/flowcbt?sslmode=disable&application_name=other",
		"postgres://flowcbt:another-secret@other:5432/other?sslmode=require",
	} {
		if err := validateDistinctAppDSN(admin, candidate); err == nil || !strings.Contains(err.Error(), "role berbeda") {
			t.Errorf("role admin yang dipakai ulang harus ditolak untuk %q: %v", candidate, err)
		}
	}
	if err := validateDistinctAppDSN(admin, "://bad"); err == nil || !strings.Contains(err.Error(), "parse app DSN") {
		t.Fatalf("app DSN malformed harus error jelas: %v", err)
	}
}

func TestConnectWithPoolConfigRejectsSharedRoleBeforeDial(t *testing.T) {
	limits := config.DefaultDBPoolConfig()
	limits.ConnectTimeout = 50 * time.Millisecond
	limits.PingTimeout = 50 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	dsn := "postgres://same:secret@127.0.0.1:1/flowcbt?sslmode=disable"
	connected, err := ConnectWithPoolConfig(ctx, dsn, dsn+"&application_name=other", limits)
	if connected != nil {
		connected.Close()
		t.Fatal("pool tidak boleh dikembalikan untuk role admin/app yang sama")
	}
	if err == nil || !strings.Contains(err.Error(), "guard DSN admin/app") || !strings.Contains(err.Error(), "role berbeda") {
		t.Fatalf("penolakan harus terjadi sebelum dial dengan error jelas: %v", err)
	}
}

func TestAppRoleSafetyValidate(t *testing.T) {
	for _, tc := range []struct {
		name   string
		safety appRoleSafety
		want   string
	}{
		{"safe", appRoleSafety{}, ""},
		{"superuser", appRoleSafety{superuser: true}, "SUPERUSER"},
		{"bypass RLS", appRoleSafety{bypassRLS: true}, "BYPASSRLS"},
		{"create db", appRoleSafety{createdb: true}, "NOCREATEDB"},
		{"create role", appRoleSafety{createrole: true}, "NOCREATEROLE"},
		{"replication", appRoleSafety{replication: true}, "NOREPLICATION"},
		{"database owner", appRoleSafety{ownsDatabase: true}, "owner database"},
		{"public schema owner", appRoleSafety{ownsPublicSchema: true}, "owner schema public"},
		{"public table owner", appRoleSafety{ownsPublicTable: true}, "owner tabel"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.safety.validate(ApplicationRoleName)
			if tc.want == "" && err != nil {
				t.Fatalf("role aman ditolak: %v", err)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("error harus memuat %q, got %v", tc.want, err)
			}
		})
	}
}

func TestVerifyCurrentAppRoleChecksActualIdentityAndCatalogFlags(t *testing.T) {
	for _, tc := range []struct {
		name    string
		current string
		session string
		safety  appRoleSafety
		want    string
	}{
		{"safe", ApplicationRoleName, ApplicationRoleName, appRoleSafety{}, ""},
		{"current user mismatch", "flowcbt", "flowcbt", appRoleSafety{}, "identitas app"},
		{"session user mismatch", ApplicationRoleName, "flowcbt", appRoleSafety{}, "identitas app"},
		{"actual superuser", ApplicationRoleName, ApplicationRoleName, appRoleSafety{superuser: true}, "SUPERUSER"},
		{"actual bypass", ApplicationRoleName, ApplicationRoleName, appRoleSafety{bypassRLS: true}, "BYPASSRLS"},
		{"actual table owner", ApplicationRoleName, ApplicationRoleName, appRoleSafety{ownsPublicTable: true}, "owner tabel"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			query := &roleQueryStub{handler: func(sql string, _ []any) pgx.Row {
				switch sql {
				case currentAppRoleSafetySQL:
					return currentRoleStubRow(tc.current, tc.session, tc.safety)
				case roleMembershipNodeSQL:
					return membershipNodeStubRow(roleMembershipNode{})
				default:
					return roleRowFunc(func(...any) error { return errors.New("unexpected query") })
				}
			}}
			err := verifyCurrentAppRole(context.Background(), query, ApplicationRoleName)
			if len(query.queries) == 0 || query.queries[0] != currentAppRoleSafetySQL {
				t.Fatal("guard harus query katalog role/ownership, bukan ping")
			}
			if tc.want == "" && err != nil {
				t.Fatalf("role aman ditolak: %v", err)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("error harus memuat %q, got %v", tc.want, err)
			}
		})
	}
}

func TestVerifyNamedAppRole(t *testing.T) {
	query := &roleQueryStub{handler: func(sql string, _ []any) pgx.Row {
		switch sql {
		case namedAppRoleSafetySQL:
			return namedRoleStubRow(appRoleSafety{})
		case roleMembershipNodeSQL:
			return membershipNodeStubRow(roleMembershipNode{})
		default:
			return roleRowFunc(func(...any) error { return errors.New("unexpected query") })
		}
	}}
	if err := verifyNamedAppRole(context.Background(), query, ApplicationRoleName); err != nil {
		t.Fatal(err)
	}
	if len(query.queries) != 2 || query.queries[0] != namedAppRoleSafetySQL || query.queries[1] != roleMembershipNodeSQL || len(query.args) != 1 || query.args[0] != ApplicationRoleName {
		t.Fatalf("role named dan membership harus diverifikasi dengan parameter: queries=%v args=%v", query.queries, query.args)
	}
	missing := &roleQueryStub{row: roleRowFunc(func(...any) error { return pgx.ErrNoRows })}
	if err := verifyNamedAppRole(context.Background(), missing, ApplicationRoleName); err == nil || !strings.Contains(err.Error(), "tidak ditemukan") {
		t.Fatalf("role missing harus error jelas: %v", err)
	}
}

func TestVerifyAppRoleMembershipGraphDirectIndirectAndCycle(t *testing.T) {
	tests := []struct {
		name  string
		graph map[string]roleMembershipNode
		want  []string
	}{
		{
			name: "direct superuser parent",
			graph: map[string]roleMembershipNode{
				ApplicationRoleName: {parents: []string{"root_admin"}},
				"root_admin":        {safety: appRoleSafety{superuser: true}},
			},
			want: []string{"membership", ApplicationRoleName + " -> root_admin", "SUPERUSER"},
		},
		{
			name: "indirect bypass RLS parent",
			graph: map[string]roleMembershipNode{
				ApplicationRoleName: {parents: []string{"team"}},
				"team":              {parents: []string{"rls_admin"}},
				"rls_admin":         {safety: appRoleSafety{bypassRLS: true}},
			},
			want: []string{"membership", ApplicationRoleName + " -> team -> rls_admin", "BYPASSRLS"},
		},
		{
			name: "indirect table owner",
			graph: map[string]roleMembershipNode{
				ApplicationRoleName: {parents: []string{"team"}},
				"team":              {parents: []string{"table_owner"}},
				"table_owner":       {safety: appRoleSafety{ownsPublicTable: true}},
			},
			want: []string{"membership", ApplicationRoleName + " -> team -> table_owner", "owner tabel"},
		},
		{
			name: "direct safe parent is still forbidden",
			graph: map[string]roleMembershipNode{
				ApplicationRoleName: {parents: []string{"team"}},
				"team":              {},
			},
			want: []string{"parent membership", "NOINHERIT+SET", "team"},
		},
		{
			name: "indirect safe parent is still forbidden",
			graph: map[string]roleMembershipNode{
				ApplicationRoleName: {parents: []string{"team"}},
				"team":              {parents: []string{"audit_reader"}},
				"audit_reader":      {},
			},
			want: []string{"parent membership", "team"},
		},
		{
			name: "safe cycle terminates but is forbidden",
			graph: map[string]roleMembershipNode{
				ApplicationRoleName: {parents: []string{"team"}},
				"team":              {parents: []string{ApplicationRoleName}},
			},
			want: []string{"parent membership", "team"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for _, verifier := range []string{"current", "named"} {
				t.Run(verifier, func(t *testing.T) {
					query := &roleQueryStub{handler: func(sql string, args []any) pgx.Row {
						role := ""
						if len(args) > 0 {
							role, _ = args[0].(string)
						}
						switch sql {
						case currentAppRoleSafetySQL:
							return currentRoleStubRow(ApplicationRoleName, ApplicationRoleName, tc.graph[ApplicationRoleName].safety)
						case namedAppRoleSafetySQL:
							return namedRoleStubRow(tc.graph[ApplicationRoleName].safety)
						case roleMembershipNodeSQL:
							node, ok := tc.graph[role]
							if !ok {
								return roleRowFunc(func(...any) error { return pgx.ErrNoRows })
							}
							return membershipNodeStubRow(node)
						default:
							return roleRowFunc(func(...any) error { return errors.New("unexpected query") })
						}
					}}
					var err error
					if verifier == "current" {
						err = verifyCurrentAppRole(context.Background(), query, ApplicationRoleName)
					} else {
						err = verifyNamedAppRole(context.Background(), query, ApplicationRoleName)
					}
					if len(tc.want) == 0 {
						if err != nil {
							t.Fatalf("graph aman/cycle ditolak: %v", err)
						}
						return
					}
					if err == nil {
						t.Fatal("seluruh membership parent pada role app dedicated harus ditolak")
					}
					for _, fragment := range tc.want {
						if !strings.Contains(err.Error(), fragment) {
							t.Errorf("error %q tidak memuat %q", err, fragment)
						}
					}
				})
			}
		})
	}
}

func TestRoleGuardSQLIncludesOwnershipCatalogs(t *testing.T) {
	for _, fragment := range []string{"pg_roles", "rolsuper", "rolbypassrls", "rolcreatedb", "rolcreaterole", "rolreplication", "pg_database", "pg_namespace", "pg_class", "relowner", "nspowner"} {
		if !strings.Contains(currentAppRoleSafetySQL, fragment) {
			t.Errorf("SQL guard tidak memuat %s", fragment)
		}
	}
	for _, fragment := range []string{"pg_auth_members", "m.member = r.oid", "m.roleid", "array_agg", "parents"} {
		if !strings.Contains(roleMembershipNodeSQL, fragment) {
			t.Errorf("SQL membership tidak memuat %s", fragment)
		}
	}
}
