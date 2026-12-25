package db

import (
	"context"
	"strings"
	"testing"
)

func TestMigrationSQLExecutableTokenScanner(t *testing.T) {
	for _, sql := range []string{
		"", " \n\t ", "; ;", "-- comment", "-- comment\n ; -- lain",
		"/* comment */ ;", "/* outer /* nested */ still outer */ ;",
		"; /* comment */ -- line\n ;",
	} {
		executable, err := migrationSQLHasExecutableToken(sql)
		if err != nil || executable {
			t.Errorf("blank SQL %q: executable=%v err=%v", sql, executable, err)
		}
	}
	for _, sql := range []string{
		"SELECT 1", "; -- comment\n SELECT 1", "/* comment */ INSERT INTO t VALUES (1)",
		"'-- bukan comment'", "$$/* bukan comment */$$", "/", "-",
	} {
		executable, err := migrationSQLHasExecutableToken(sql)
		if err != nil || !executable {
			t.Errorf("executable SQL %q: executable=%v err=%v", sql, executable, err)
		}
	}
	if _, err := migrationSQLHasExecutableToken("/* tidak ditutup"); err == nil {
		t.Fatal("block comment yang tidak ditutup harus error")
	}
}

func TestManagedMigrationRejectsEmptyAndBlankBeforeAnyHook(t *testing.T) {
	for _, initialized := range []bool{false, true} {
		for _, files := range []map[string]string{
			{},
			{"001.sql": ""},
			{"001.sql": " ; -- comment\n /* nested /* comment */ */ ;"},
			{"001.sql": "/* tidak ditutup"},
			{"": "SELECT 1"},
		} {
			conn := &noopPlanConn{initialized: initialized, applied: map[string]bool{}, allowWrites: true}
			before, after, verified := 0, 0, 0
			hooks := migrationConnHooks{
				before: func(context.Context, migrationConn) error { before++; return nil },
				after:  func(context.Context, migrationConn) error { after++; return nil },
			}
			verify := func(context.Context, migrationConn) error { verified++; return nil }
			err := migrateWithConnManaged(context.Background(), conn, files, nil, hooks, verify)
			if err == nil {
				t.Fatalf("initialized=%v files=%v harus ditolak", initialized, files)
			}
			if before != 0 || after != 0 || verified != 0 || noopPlanCallCount(conn.calls, "exec:"+migrationLockSQL) != 0 || noopPlanCallCount(conn.calls, "query:") != 0 {
				t.Fatalf("invalid files mencapai lock/hook: initialized=%v before=%d after=%d verify=%d calls=%v", initialized, before, after, verified, conn.calls)
			}
			if noopPlanCallCount(conn.calls, "close") != 1 {
				t.Fatalf("cleanup koneksi tidak berjalan pada error validasi: %v", conn.calls)
			}
		}
	}
}

func TestManagedMigrationEmptyCommandTagRollsBackWithoutInsert(t *testing.T) {
	conn := &noopPlanConn{initialized: true, applied: map[string]bool{}, allowWrites: true, emptyTag: true}
	after := 0
	hooks := migrationConnHooks{after: func(context.Context, migrationConn) error { after++; return nil }}
	err := migrateWithConnManaged(context.Background(), conn, map[string]string{"001.sql": "SELECT 1"}, nil, hooks, nil)
	if err == nil || !strings.Contains(err.Error(), "command tag kosong") {
		t.Fatalf("empty command tag harus gagal: %v", err)
	}
	if after != 0 {
		t.Fatal("finish hook dijalankan setelah empty query")
	}
	if got := noopPlanCallCount(conn.calls, "rollback"); got != 1 {
		t.Fatalf("empty query harus rollback sekali: %v", conn.calls)
	}
	for _, call := range conn.calls {
		if strings.Contains(call, "INSERT INTO schema_migrations") {
			t.Fatalf("empty query di-INSERT ke schema_migrations: %v", conn.calls)
		}
	}
}

func TestPublicMigrationValidatesFilesBeforeDSNOrConnect(t *testing.T) {
	err := MigrateWithAppURL(context.Background(), "://admin-invalid", "://app-invalid", map[string]string{}, nil)
	if err == nil || !strings.Contains(err.Error(), "set file migrasi kosong") {
		t.Fatalf("validasi file harus terjadi sebelum parse/connect DSN: %v", err)
	}
}
