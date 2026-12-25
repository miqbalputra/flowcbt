//go:build postgresql_integration

package exams

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/db"
	"flowcbt/backend/internal/testutil"

	"github.com/jackc/pgx/v5"
)

func postgresqlMigrationConnect(t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	if err := testutil.RequireDisposablePostgres(dsn); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("connect migration PostgreSQL: %v", err)
	}
	return conn
}

func postgresqlMigrationExec(conn *pgx.Conn, sql string, args ...any) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := conn.Exec(ctx, sql, args...)
	return err
}

func postgresqlMigrationMustExec(t *testing.T, conn *pgx.Conn, sql string, args ...any) {
	t.Helper()
	if err := postgresqlMigrationExec(conn, sql, args...); err != nil {
		t.Fatalf("SQL setup/gate gagal: %v\nSQL: %s", err, sql)
	}
}

func postgresqlMigrationRun(conn *pgx.Conn, sql string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, sql); err != nil {
		_ = tx.Rollback(context.Background())
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		_ = tx.Rollback(context.Background())
		return err
	}
	return nil
}

func postgresqlMigrationBool(t *testing.T, conn *pgx.Conn, sql string, args ...any) bool {
	t.Helper()
	var value bool
	if err := conn.QueryRow(context.Background(), sql, args...).Scan(&value); err != nil {
		t.Fatalf("scalar bool gagal: %v\nSQL: %s", err, sql)
	}
	return value
}

func postgresqlMigrationString(t *testing.T, conn *pgx.Conn, sql string, args ...any) string {
	t.Helper()
	var value string
	if err := conn.QueryRow(context.Background(), sql, args...).Scan(&value); err != nil {
		t.Fatalf("scalar string gagal: %v\nSQL: %s", err, sql)
	}
	return value
}

func postgresqlMigrationCreateAttempts(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	postgresqlMigrationMustExec(t, conn, `DROP TABLE IF EXISTS attempts CASCADE`)
	postgresqlMigrationMustExec(t, conn, `
		CREATE TABLE attempts (
			id UUID PRIMARY KEY,
			exam_id UUID NOT NULL,
			student_id UUID,
			status TEXT NOT NULL,
			started_at TIMESTAMPTZ,
			deadline_at TIMESTAMPTZ,
			created_at TIMESTAMPTZ NOT NULL DEFAULT now()
		)`)
}

func TestPostgreSQLMigration0012DuplicateFailsAtomically(t *testing.T) {
	dsn := os.Getenv("FLOWCBT_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("FLOWCBT_TEST_POSTGRES_DSN tidak diset")
	}
	conn := postgresqlMigrationConnect(t, dsn)
	defer conn.Close(context.Background())
	postgresqlMigrationCreateAttempts(t, conn)
	defer postgresqlMigrationMustExec(t, conn, `DROP TABLE IF EXISTS attempts CASCADE`)

	for _, id := range []string{followupAttemptID, followupOtherAttempt} {
		postgresqlMigrationMustExec(t, conn, `
			INSERT INTO attempts(id, exam_id, student_id, status, started_at, deadline_at)
			VALUES ($1,$2,$3,'in_progress',now(),now()+interval '1 hour')`,
			id, followupExamID, followupStudentID)
	}
	migration := db.EmbeddedMigrations()["0012_student_attempt_active_guard.up.sql"]
	err := postgresqlMigrationRun(conn, migration)
	if err == nil || !strings.Contains(err.Error(), "remediation manual") {
		t.Fatalf("duplikat harus exception manual remediation: %v", err)
	}
	for _, id := range []string{followupAttemptID, followupOtherAttempt} {
		if got := postgresqlMigrationString(t, conn, `SELECT status FROM attempts WHERE id=$1`, id); got != "in_progress" {
			t.Fatalf("migrasi mengubah data saat gagal: id=%s status=%s", id, got)
		}
	}
	if postgresqlMigrationBool(t, conn, `SELECT EXISTS(SELECT 1 FROM pg_indexes WHERE indexname='idx_attempts_active_student_exam')`) {
		t.Fatal("unique index terbuat meski preflight gagal")
	}

	// Remediation di sini dilakukan eksplisit oleh test/operator, bukan migrasi.
	postgresqlMigrationMustExec(t, conn, `UPDATE attempts SET status='submitted' WHERE id=$1`, followupOtherAttempt)
	if err := postgresqlMigrationRun(conn, migration); err != nil {
		t.Fatalf("migrasi setelah preflight bersih gagal: %v", err)
	}
	if !postgresqlMigrationBool(t, conn, `SELECT EXISTS(SELECT 1 FROM pg_indexes WHERE indexname='idx_attempts_active_student_exam')`) {
		t.Fatal("unique index tidak terbuat setelah preflight bersih")
	}
	if err := postgresqlMigrationExec(conn, `
		INSERT INTO attempts(id, exam_id, student_id, status, started_at, deadline_at)
		VALUES ('aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa',$1,$2,'pending_sync',now(),now()+interval '1 hour')`,
		followupExamID, followupStudentID); err == nil {
		t.Fatal("unique index tidak menolak active attempt duplikat baru")
	}
}

func TestPostgreSQLMigration0013ClientHashConstraint(t *testing.T) {
	dsn := os.Getenv("FLOWCBT_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("FLOWCBT_TEST_POSTGRES_DSN tidak diset")
	}
	conn := postgresqlMigrationConnect(t, dsn)
	defer conn.Close(context.Background())
	postgresqlMigrationMustExec(t, conn, `DROP TABLE IF EXISTS attempt_events CASCADE`)
	defer postgresqlMigrationMustExec(t, conn, `DROP TABLE IF EXISTS attempt_events CASCADE`)
	postgresqlMigrationMustExec(t, conn, `CREATE TABLE attempt_events (id BIGSERIAL PRIMARY KEY)`)
	if err := postgresqlMigrationRun(conn, db.EmbeddedMigrations()["0013_attempt_event_client_hash.up.sql"]); err != nil {
		t.Fatalf("migrasi 0013 gagal: %v", err)
	}
	postgresqlMigrationMustExec(t, conn, `INSERT INTO attempt_events(client_hash) VALUES (NULL)`)
	postgresqlMigrationMustExec(t, conn, `INSERT INTO attempt_events(client_hash) VALUES (decode(repeat('11',32),'hex'))`)
	if err := postgresqlMigrationExec(conn, `INSERT INTO attempt_events(client_hash) VALUES (decode(repeat('11',31),'hex'))`); err == nil {
		t.Fatal("hash 31 byte harus ditolak constraint")
	}
}

func TestPostgreSQLMigration0014NullDeadlineFailsAtomically(t *testing.T) {
	dsn := os.Getenv("FLOWCBT_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("FLOWCBT_TEST_POSTGRES_DSN tidak diset")
	}
	conn := postgresqlMigrationConnect(t, dsn)
	defer conn.Close(context.Background())
	postgresqlMigrationCreateAttempts(t, conn)
	defer postgresqlMigrationMustExec(t, conn, `DROP TABLE IF EXISTS attempts CASCADE`)
	postgresqlMigrationMustExec(t, conn, `
		INSERT INTO attempts(id, exam_id, student_id, status, started_at, deadline_at)
		VALUES ($1,$2,$3,'in_progress',now(),NULL)`, followupAttemptID, followupExamID, followupStudentID)

	migration := db.EmbeddedMigrations()["0014_active_attempt_deadline_guard.up.sql"]
	err := postgresqlMigrationRun(conn, migration)
	if err == nil || !strings.Contains(err.Error(), "remediation manual") {
		t.Fatalf("deadline NULL harus exception manual remediation: %v", err)
	}
	if !postgresqlMigrationBool(t, conn, `SELECT deadline_at IS NULL FROM attempts WHERE id=$1`, followupAttemptID) {
		t.Fatal("migrasi melakukan backfill deadline saat gagal")
	}
	if postgresqlMigrationBool(t, conn, `SELECT EXISTS(SELECT 1 FROM pg_constraint WHERE conname='attempts_active_deadline_required')`) {
		t.Fatal("constraint terpasang meski preflight gagal")
	}

	// Operator/test menetapkan deadline secara eksplisit; bukan migrasi.
	postgresqlMigrationMustExec(t, conn, `UPDATE attempts SET deadline_at=now()+interval '1 hour' WHERE id=$1`, followupAttemptID)
	if err := postgresqlMigrationRun(conn, migration); err != nil {
		t.Fatalf("migrasi 0014 setelah remediation gagal: %v", err)
	}
	if err := postgresqlMigrationExec(conn, `
		INSERT INTO attempts(id, exam_id, student_id, status, deadline_at)
		VALUES ('aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa',$1,$2,'pending_sync',NULL)`,
		followupExamID, followupStudentID); err == nil {
		t.Fatal("constraint mengizinkan active attempt baru tanpa deadline")
	}
	if err := postgresqlMigrationExec(conn, `UPDATE attempts SET deadline_at=NULL WHERE id=$1`, followupAttemptID); err == nil {
		t.Fatal("constraint mengizinkan deadline aktif dihapus")
	}
	// Baris final legacy tetap kompatibel dan tidak di-backfill.
	postgresqlMigrationMustExec(t, conn, `
		INSERT INTO attempts(id, exam_id, student_id, status, deadline_at)
		VALUES ('bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb',$1,$2,'submitted',NULL)`,
		followupExamID, followupStudentID)
}
