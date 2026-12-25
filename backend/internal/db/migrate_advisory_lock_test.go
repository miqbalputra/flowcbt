package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type recordedMigrationCall struct {
	kind        string
	sql         string
	args        []any
	ctxErr      error
	hasDeadline bool
}

type fakeMigrationConn struct {
	calls     []recordedMigrationCall
	exists    map[string]bool
	lockErr   error
	queryErr  error
	unlockErr error
	closeErr  error
	tx        *fakeMigrationTx
}

func (c *fakeMigrationConn) record(kind, sql string, ctx context.Context, args []any) {
	_, hasDeadline := ctx.Deadline()
	copiedArgs := append([]any(nil), args...)
	c.calls = append(c.calls, recordedMigrationCall{
		kind: kind, sql: sql, args: copiedArgs, ctxErr: ctx.Err(), hasDeadline: hasDeadline,
	})
}

func (c *fakeMigrationConn) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.record("exec", sql, ctx, args)
	switch sql {
	case migrationLockSQL:
		return pgconn.CommandTag{}, c.lockErr
	case migrationUnlockSQL:
		return pgconn.CommandTag{}, c.unlockErr
	default:
		return pgconn.CommandTag{}, nil
	}
}

func (c *fakeMigrationConn) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.record("check", sql, ctx, args)
	if c.queryErr != nil {
		return fakeMigrationRow{err: c.queryErr}
	}
	name, _ := args[0].(string)
	return fakeMigrationRow{exists: c.exists[name]}
}

func (c *fakeMigrationConn) Begin(ctx context.Context) (pgx.Tx, error) {
	c.record("begin", "BEGIN", ctx, nil)
	c.tx = &fakeMigrationTx{conn: c}
	return c.tx, nil
}

func (c *fakeMigrationConn) Close(ctx context.Context) error {
	c.record("close", "CLOSE", ctx, nil)
	return c.closeErr
}

type fakeMigrationRow struct {
	exists bool
	err    error
}

func (r fakeMigrationRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != 1 {
		return fmt.Errorf("unexpected scan destinations: %d", len(dest))
	}
	out, ok := dest[0].(*bool)
	if !ok {
		return fmt.Errorf("unexpected scan destination %T", dest[0])
	}
	*out = r.exists
	return nil
}

type fakeMigrationTx struct {
	pgx.Tx
	conn      *fakeMigrationConn
	execErr   error
	commitErr error
}

func (tx *fakeMigrationTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tx.conn.record("tx-exec", sql, ctx, args)
	if tx.execErr != nil {
		return pgconn.CommandTag{}, tx.execErr
	}
	return pgconn.NewCommandTag("SELECT 1"), nil
}

func (tx *fakeMigrationTx) Commit(ctx context.Context) error {
	tx.conn.record("commit", "COMMIT", ctx, nil)
	return tx.commitErr
}

func (tx *fakeMigrationTx) Rollback(ctx context.Context) error {
	tx.conn.record("rollback", "ROLLBACK", ctx, nil)
	return nil
}

func countMigrationCalls(calls []recordedMigrationCall, kind, sql string) int {
	count := 0
	for _, call := range calls {
		if call.kind == kind && (sql == "" || call.sql == sql) {
			count++
		}
	}
	return count
}

func findMigrationCall(calls []recordedMigrationCall, kind, sql string) int {
	for i, call := range calls {
		if call.kind == kind && call.sql == sql {
			return i
		}
	}
	return -1
}

func TestMigrateWithConnUsesOneSessionLockForWholeBatch(t *testing.T) {
	conn := &fakeMigrationConn{exists: map[string]bool{"000_applied.sql": true}}
	files := map[string]string{
		"002_second.sql":  "SELECT 2",
		"000_applied.sql": "SELECT 0",
		"001_first.sql":   "SELECT 1",
	}
	if err := migrateWithConn(context.Background(), conn, files, nil); err != nil {
		t.Fatal(err)
	}

	if got := countMigrationCalls(conn.calls, "exec", migrationLockSQL); got != 1 {
		t.Fatalf("pg_advisory_lock count = %d, want 1", got)
	}
	if got := countMigrationCalls(conn.calls, "exec", migrationUnlockSQL); got != 1 {
		t.Fatalf("pg_advisory_unlock count = %d, want 1", got)
	}
	if got := countMigrationCalls(conn.calls, "close", "CLOSE"); got != 1 {
		t.Fatalf("Close count = %d, want 1", got)
	}
	if strings.Contains(strings.ToLower(migrationLockSQL), "xact") {
		t.Fatal("migrasi harus memakai session lock, bukan transaction lock")
	}

	lockIndex := findMigrationCall(conn.calls, "exec", migrationLockSQL)
	createIndex := findMigrationCall(conn.calls, "exec", "CREATE TABLE IF NOT EXISTS schema_migrations (\n\t\tname TEXT PRIMARY KEY,\n\t\tapplied_at TIMESTAMPTZ NOT NULL DEFAULT now()\n\t)")
	if lockIndex != 0 || createIndex <= lockIndex {
		t.Fatalf("lock harus sebelum CREATE schema_migrations: calls=%+v", conn.calls)
	}
	unlockIndex := findMigrationCall(conn.calls, "exec", migrationUnlockSQL)
	closeIndex := findMigrationCall(conn.calls, "close", "CLOSE")
	if unlockIndex != len(conn.calls)-2 || closeIndex != len(conn.calls)-1 {
		t.Fatalf("urutan cleanup harus unlock lalu close: calls=%+v", conn.calls)
	}
	for _, index := range []int{lockIndex, unlockIndex} {
		call := conn.calls[index]
		if len(call.args) != 1 || call.args[0] != migrationAdvisoryLockID {
			t.Fatalf("lock key berbeda pada call %d: %+v", index, call.args)
		}
	}

	checkOrder := []string{}
	ddlOrder := []string{}
	for _, call := range conn.calls {
		if call.kind == "check" {
			checkOrder = append(checkOrder, call.args[0].(string))
		}
		if call.kind == "tx-exec" && strings.HasPrefix(call.sql, "SELECT ") {
			ddlOrder = append(ddlOrder, call.sql)
		}
	}
	if fmt.Sprint(checkOrder) != "[000_applied.sql 001_first.sql 002_second.sql]" {
		t.Fatalf("check tidak terurut: %v", checkOrder)
	}
	if fmt.Sprint(ddlOrder) != "[SELECT 1 SELECT 2]" {
		t.Fatalf("DDL tidak terurut atau file applied dieksekusi ulang: %v", ddlOrder)
	}
	if unlockIndex < createIndex {
		t.Fatal("unlock terjadi sebelum migration selesai")
	}
}

func TestMigrateWithConnCancellationStillUnlocksAndCloses(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	errUnlock := errors.New("unlock connection lost")
	conn := &fakeMigrationConn{lockErr: context.Canceled, unlockErr: errUnlock}

	err := migrateWithConn(ctx, conn, map[string]string{"001.sql": "SELECT 1"}, nil)
	if !errors.Is(err, context.Canceled) || !errors.Is(err, errUnlock) {
		t.Fatalf("primary/cleanup error tidak dipertahankan: %v", err)
	}
	if findMigrationCall(conn.calls, "exec", "CREATE TABLE IF NOT EXISTS schema_migrations (\n\t\tname TEXT PRIMARY KEY,\n\t\tapplied_at TIMESTAMPTZ NOT NULL DEFAULT now()\n\t)") >= 0 {
		t.Fatal("CREATE dijalankan setelah lock gagal")
	}

	unlockIndex := findMigrationCall(conn.calls, "exec", migrationUnlockSQL)
	closeIndex := findMigrationCall(conn.calls, "close", "CLOSE")
	if unlockIndex < 0 || closeIndex != len(conn.calls)-1 || unlockIndex > closeIndex {
		t.Fatalf("unlock/close fallback tidak dijalankan: %+v", conn.calls)
	}
	for _, index := range []int{unlockIndex, closeIndex} {
		call := conn.calls[index]
		if call.ctxErr != nil {
			t.Errorf("cleanup mewarisi cancellation parent pada %s: %v", call.kind, call.ctxErr)
		}
		if !call.hasDeadline {
			t.Errorf("cleanup %s tidak mempunyai timeout", call.kind)
		}
	}
}

func TestMigrateWithConnJoinsPrimaryAndCleanupErrors(t *testing.T) {
	errQuery := errors.New("query failed")
	errUnlock := errors.New("unlock failed")
	errClose := errors.New("close failed")
	conn := &fakeMigrationConn{queryErr: errQuery, unlockErr: errUnlock, closeErr: errClose}
	err := migrateWithConn(context.Background(), conn, map[string]string{"001.sql": "SELECT 1"}, nil)
	for _, wanted := range []error{errQuery, errUnlock, errClose} {
		if !errors.Is(err, wanted) {
			t.Errorf("error %v hilang dari %v", wanted, err)
		}
	}
	if findMigrationCall(conn.calls, "close", "CLOSE") != len(conn.calls)-1 {
		t.Fatal("Close harus tetap menjadi cleanup terakhir")
	}
}

func TestMigrationCleanupContextIsIndependentAndBounded(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	cancel()
	cleanupCtx, cleanupCancel := migrationCleanupContext(parent)
	defer cleanupCancel()
	if cleanupCtx.Err() != nil {
		t.Fatalf("cleanup context mewarisi cancellation: %v", cleanupCtx.Err())
	}
	deadline, ok := cleanupCtx.Deadline()
	if !ok {
		t.Fatal("cleanup context tidak mempunyai deadline")
	}
	remaining := time.Until(deadline)
	if remaining <= 0 || remaining > migrationCleanupTimeout {
		t.Fatalf("deadline cleanup tidak dibatasi dengan benar: %v", remaining)
	}
}

func TestPingPoolWithTimeoutUsesIndependentContexts(t *testing.T) {
	var firstCtx context.Context
	if err := pingPoolWithTimeout(context.Background(), time.Minute, func(ctx context.Context) error {
		firstCtx = ctx
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(firstCtx.Err(), context.Canceled) {
		t.Fatal("context ping pertama tidak dibersihkan setelah call")
	}
	if err := pingPoolWithTimeout(context.Background(), time.Minute, func(ctx context.Context) error {
		if ctx.Err() != nil {
			t.Fatalf("ping kedua memakai context yang sudah dibatalkan: %v", ctx.Err())
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("ping kedua tidak mempunyai timeout")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
