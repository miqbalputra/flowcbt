package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type noopPlanRow struct {
	value any
	err   error
}

func (r noopPlanRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != 1 {
		return fmt.Errorf("scan width %d, want 1", len(dest))
	}
	switch value := r.value.(type) {
	case bool:
		out, ok := dest[0].(*bool)
		if !ok {
			return fmt.Errorf("destinasi bool tidak sesuai: %T", dest[0])
		}
		*out = value
		return nil
	default:
		return fmt.Errorf("nilai stub tidak didukung: %T", r.value)
	}
}

type noopPlanConn struct {
	calls       []string
	initialized bool
	applied     map[string]bool
	allowWrites bool
	txErr       error
	emptyTag    bool
}

func (c *noopPlanConn) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	c.calls = append(c.calls, "exec:"+sql)
	if sql == migrationLockSQL || sql == migrationUnlockSQL {
		return pgconn.CommandTag{}, nil
	}
	if !c.allowWrites {
		return pgconn.CommandTag{}, fmt.Errorf("write tidak diizinkan pada no-op: %s", sql)
	}
	return pgconn.CommandTag{}, nil
}

func (c *noopPlanConn) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.calls = append(c.calls, "query:"+sql)
	switch sql {
	case migrationSchemaExistsSQL:
		return noopPlanRow{value: c.initialized}
	case migrationAppliedSQL:
		name, _ := args[0].(string)
		return noopPlanRow{value: c.applied[name]}
	default:
		return noopPlanRow{err: fmt.Errorf("query tidak diharapkan: %s", sql)}
	}
}

func (c *noopPlanConn) Begin(_ context.Context) (pgx.Tx, error) {
	c.calls = append(c.calls, "begin")
	if !c.allowWrites {
		return nil, errors.New("BEGIN tidak diizinkan pada no-op")
	}
	return &noopPlanTx{conn: c}, nil
}

func (c *noopPlanConn) Close(_ context.Context) error {
	c.calls = append(c.calls, "close")
	return nil
}

type noopPlanTx struct {
	pgx.Tx
	conn *noopPlanConn
}

func (tx *noopPlanTx) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	tx.conn.calls = append(tx.conn.calls, "tx:"+sql)
	if tx.conn.txErr != nil {
		return pgconn.CommandTag{}, tx.conn.txErr
	}
	if tx.conn.emptyTag {
		return pgconn.CommandTag{}, nil
	}
	return pgconn.NewCommandTag("SELECT 1"), nil
}

func (tx *noopPlanTx) Commit(_ context.Context) error {
	tx.conn.calls = append(tx.conn.calls, "commit")
	return nil
}

func (tx *noopPlanTx) Rollback(_ context.Context) error {
	tx.conn.calls = append(tx.conn.calls, "rollback")
	return nil
}

func noopPlanCallCount(calls []string, prefix string) int {
	count := 0
	for _, call := range calls {
		if strings.HasPrefix(call, prefix) {
			count++
		}
	}
	return count
}

func TestManagedMigrationNoopSkipsHooksAndWrites(t *testing.T) {
	files := map[string]string{"001.sql": "SELECT 1", "002.sql": "SELECT 2"}
	conn := &noopPlanConn{
		initialized: true,
		applied:     map[string]bool{"001.sql": true, "002.sql": true},
	}
	before, after, verified := 0, 0, 0
	hooks := migrationConnHooks{
		before: func(context.Context, migrationConn) error { before++; return nil },
		after:  func(context.Context, migrationConn) error { after++; return nil },
	}
	verify := func(_ context.Context, got migrationConn) error {
		verified++
		if got != conn {
			t.Fatal("verifier no-op harus memakai koneksi migrasi yang sama")
		}
		return nil
	}
	if err := migrateWithConnManaged(context.Background(), conn, files, nil, hooks, verify); err != nil {
		t.Fatal(err)
	}
	if before != 0 || after != 0 || verified != 1 {
		t.Fatalf("before/after/verify = %d/%d/%d, want 0/0/1", before, after, verified)
	}
	if got := noopPlanCallCount(conn.calls, "begin"); got != 0 {
		t.Fatalf("no-op tidak boleh BEGIN: %v", conn.calls)
	}
	if got := noopPlanCallCount(conn.calls, "exec:"); got != 2 {
		t.Fatalf("no-op hanya boleh lock/unlock, dapat: %v", conn.calls)
	}
	for _, call := range conn.calls {
		upper := strings.ToUpper(call)
		for _, forbidden := range []string{"ALTER ROLE", "REVOKE", "GRANT", "CREATE TABLE", "PASSWORD"} {
			if strings.Contains(upper, forbidden) {
				t.Fatalf("no-op memuat write/rotasi %q: %v", forbidden, conn.calls)
			}
		}
	}
}

func TestManagedMigrationFreshEmptyFilesFailsClosed(t *testing.T) {
	conn := &noopPlanConn{initialized: false}
	before, after, verified := 0, 0, 0
	hooks := migrationConnHooks{
		before: func(context.Context, migrationConn) error { before++; return nil },
		after:  func(context.Context, migrationConn) error { after++; return nil },
	}
	verify := func(context.Context, migrationConn) error { verified++; return nil }
	err := migrateWithConnManaged(context.Background(), conn, map[string]string{}, nil, hooks, verify)
	if err == nil || !strings.Contains(err.Error(), "fail-safe") {
		t.Fatalf("fresh dengan files kosong harus gagal tertutup: %v", err)
	}
	if before != 0 || after != 0 || verified != 0 {
		t.Fatalf("fresh kosong before/after/verify = %d/%d/%d, want 0/0/0", before, after, verified)
	}
	if got := noopPlanCallCount(conn.calls, "exec:"+migrationLockSQL); got != 0 {
		t.Fatalf("fresh kosong tidak boleh mengambil lock: %v", conn.calls)
	}
	if got := noopPlanCallCount(conn.calls, "close"); got != 1 {
		t.Fatalf("error validasi tetap harus menutup koneksi helper: %v", conn.calls)
	}
}

func TestManagedMigrationFreshWithFilesStillBootstraps(t *testing.T) {
	conn := &noopPlanConn{initialized: false, applied: map[string]bool{}, allowWrites: true}
	before, after, verified := 0, 0, 0
	hooks := migrationConnHooks{
		before: func(context.Context, migrationConn) error { before++; return nil },
		after:  func(context.Context, migrationConn) error { after++; return nil },
	}
	verify := func(context.Context, migrationConn) error { verified++; return nil }
	if err := migrateWithConnManaged(context.Background(), conn, map[string]string{"001.sql": "SELECT 1"}, nil, hooks, verify); err != nil {
		t.Fatal(err)
	}
	if before != 1 || after != 1 || verified != 0 {
		t.Fatalf("fresh ber-file before/after/verify = %d/%d/%d, want 1/1/0", before, after, verified)
	}
	if got := noopPlanCallCount(conn.calls, "exec:"+createSchemaMigrationsSQL); got != 1 {
		t.Fatalf("fresh ber-file harus membuat schema_migrations: %v", conn.calls)
	}
	if got := noopPlanCallCount(conn.calls, "tx:SELECT 1"); got != 1 {
		t.Fatalf("fresh ber-file harus menjalankan migrasi: %v", conn.calls)
	}
}

func TestManagedMigrationPendingRunsOnlyPendingAndFinishes(t *testing.T) {
	conn := &noopPlanConn{
		initialized: true,
		applied:     map[string]bool{"001.sql": true},
		allowWrites: true,
	}
	files := map[string]string{"001.sql": "SELECT 1", "002.sql": "SELECT 2"}
	before, after, verified := 0, 0, 0
	hooks := migrationConnHooks{
		before: func(context.Context, migrationConn) error {
			before++
			// Pada saat containment, lock dan seluruh pembacaan pending sudah selesai;
			// CREATE schema_migrations belum boleh mendahului plan tersebut.
			if len(conn.calls) == 0 || conn.calls[0] != "exec:"+migrationLockSQL {
				t.Errorf("advisory lock bukan operasi pertama: %v", conn.calls)
			}
			if got := noopPlanCallCount(conn.calls, "query:"+migrationSchemaExistsSQL); got != 1 {
				t.Errorf("inisialisasi belum dicek sebelum containment: %v", conn.calls)
			}
			if got := noopPlanCallCount(conn.calls, "query:"+migrationAppliedSQL); got != len(files) {
				t.Errorf("pending belum dihitung lengkap sebelum containment: %v", conn.calls)
			}
			if got := noopPlanCallCount(conn.calls, "exec:"+createSchemaMigrationsSQL); got != 0 {
				t.Errorf("DDL mendahului containment/plan: %v", conn.calls)
			}
			return nil
		},
		after: func(context.Context, migrationConn) error { after++; return nil },
	}
	verify := func(context.Context, migrationConn) error { verified++; return nil }
	if err := migrateWithConnManaged(context.Background(), conn, files, nil, hooks, verify); err != nil {
		t.Fatal(err)
	}
	if before != 1 || after != 1 || verified != 0 {
		t.Fatalf("pending before/after/verify = %d/%d/%d, want 1/1/0", before, after, verified)
	}
	if got := noopPlanCallCount(conn.calls, "tx:SELECT 1"); got != 0 {
		t.Fatalf("file applied dieksekusi ulang: %v", conn.calls)
	}
	if got := noopPlanCallCount(conn.calls, "tx:SELECT 2"); got != 1 {
		t.Fatalf("file pending harus dieksekusi sekali: %v", conn.calls)
	}
}

func TestManagedMigrationFailureDoesNotFinishOrOpenLogin(t *testing.T) {
	conn := &noopPlanConn{initialized: true, applied: map[string]bool{}, allowWrites: true, txErr: errors.New("DDL gagal")}
	contained, login, after := false, true, 0
	hooks := migrationConnHooks{
		before: func(context.Context, migrationConn) error {
			contained = true
			login = false
			return nil
		},
		after: func(context.Context, migrationConn) error {
			after++
			login = true
			return nil
		},
	}
	err := migrateWithConnManaged(context.Background(), conn, map[string]string{"001.sql": "INVALID SQL"}, nil, hooks, nil)
	if err == nil || !strings.Contains(err.Error(), "DDL gagal") {
		t.Fatalf("error migrasi harus dipertahankan: %v", err)
	}
	if !contained || login || after != 0 {
		t.Fatalf("failure containment/login/after = %v/%v/%d; login tidak boleh dibuka", contained, login, after)
	}
	if got := noopPlanCallCount(conn.calls, "rollback"); got != 1 {
		t.Fatalf("transaksi gagal harus rollback: %v", conn.calls)
	}
}

func TestNoopNoLoginRequiresMaintenanceWithoutWrites(t *testing.T) {
	conn := &bootstrapConnStub{canLogin: false}
	cfg := appBootstrapConfig{role: ApplicationRoleName}
	err := verifyNoopAppMigration(context.Background(), conn, cfg)
	if err == nil || !strings.Contains(err.Error(), "NOLOGIN") || !strings.Contains(err.Error(), "RotateAppRoleCredentials") {
		t.Fatalf("NOLOGIN no-op harus meminta maintenance eksplisit: %v", err)
	}
	if len(conn.execs) != 0 {
		t.Fatalf("verifikasi NOLOGIN tidak boleh mengeluarkan write: %v", conn.execs)
	}
}

func TestNoopAuthenticationErrorRequiresExplicitMaintenance(t *testing.T) {
	authErr := fmt.Errorf("connect: %w", &pgconn.PgError{Code: "28P01"})
	err := noopAppConnectionError("autentikasi app DSN no-op", authErr)
	for _, wanted := range []string{"28P01", "secret DATABASE_APP_URL", "RotateAppRoleCredentials", "no-op tidak mengubah role/password"} {
		if !strings.Contains(err.Error(), wanted) {
			t.Errorf("error autentikasi %q tidak memuat %q", err, wanted)
		}
	}
	if !errors.Is(err, authErr) {
		t.Fatalf("error autentikasi asli harus dipertahankan: %v", err)
	}
	networkErr := noopAppConnectionError("autentikasi app DSN no-op", errors.New("network unreachable"))
	if strings.Contains(networkErr.Error(), "RotateAppRoleCredentials") {
		t.Fatalf("gangguan jaringan tidak boleh disalahartikan sebagai secret berubah: %v", networkErr)
	}
}

func TestRotationMaintenanceNoPendingRunsOnlyExplicitHooks(t *testing.T) {
	conn := &noopPlanConn{initialized: true, applied: map[string]bool{"001.sql": true}, allowWrites: true}
	before, after := 0, 0
	hooks := migrationConnHooks{
		before: func(context.Context, migrationConn) error { before++; return nil },
		after:  func(context.Context, migrationConn) error { after++; return nil },
	}
	if err := runMigrationWithConn(context.Background(), conn, map[string]string{"001.sql": "SELECT 1"}, nil, hooks, migrationRunOptions{
		inspectPending: true, requireNoPending: true, skipSchema: true,
	}); err != nil {
		t.Fatal(err)
	}
	if before != 1 || after != 1 {
		t.Fatalf("rotasi eksplisit harus menjalankan containment/finish: before=%d after=%d", before, after)
	}
	if got := noopPlanCallCount(conn.calls, "exec:"+createSchemaMigrationsSQL); got != 0 {
		t.Fatalf("rotasi maintenance tidak boleh membuat schema migrasi: %v", conn.calls)
	}
	if got := noopPlanCallCount(conn.calls, "begin"); got != 0 {
		t.Fatalf("rotasi maintenance tidak boleh menjalankan file migrasi: %v", conn.calls)
	}
}

func TestRotationMaintenanceRejectsFreshAndPendingBeforeContainment(t *testing.T) {
	for _, tc := range []struct {
		name        string
		initialized bool
		applied     bool
		want        string
	}{
		{name: "fresh", initialized: false, want: "database fresh"},
		{name: "pending", initialized: true, applied: false, want: "migrasi pending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := &noopPlanConn{initialized: tc.initialized, applied: map[string]bool{"001.sql": tc.applied}}
			before, after := 0, 0
			hooks := migrationConnHooks{
				before: func(context.Context, migrationConn) error { before++; return nil },
				after:  func(context.Context, migrationConn) error { after++; return nil },
			}
			err := runMigrationWithConn(context.Background(), conn, map[string]string{"001.sql": "SELECT 1"}, nil, hooks, migrationRunOptions{
				inspectPending: true, requireNoPending: true, skipSchema: true,
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want memuat %q", err, tc.want)
			}
			if before != 0 || after != 0 {
				t.Fatalf("containment/finish terjadi sebelum preflight: before=%d after=%d", before, after)
			}
			if got := noopPlanCallCount(conn.calls, "exec:"); got != 2 {
				t.Fatalf("preflight hanya boleh lock/unlock: %v", conn.calls)
			}
		})
	}
}
