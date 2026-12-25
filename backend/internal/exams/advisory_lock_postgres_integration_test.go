//go:build postgresql_integration

package exams

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"flowcbt/backend/internal/testutil"

	"github.com/jackc/pgx/v5"
)

func postgresqlIntegrationConnect(t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	if err := testutil.RequireDisposablePostgres(dsn); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect PostgreSQL: %v", err)
	}
	return conn
}

func postgresqlIntegrationBegin(t *testing.T, conn *pgx.Conn) pgx.Tx {
	t.Helper()
	tx, err := conn.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin PostgreSQL tx: %v", err)
	}
	return tx
}

func postgresqlIntegrationRequireBlocked(t *testing.T, dsn string, lock func(context.Context, pgx.Tx) error) {
	t.Helper()
	conn := postgresqlIntegrationConnect(t, dsn)
	defer conn.Close(context.Background())
	tx := postgresqlIntegrationBegin(t, conn)
	defer tx.Rollback(context.Background())
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	err := lock(ctx, tx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("lock yang sama harus menunggu sampai deadline, got %T %v", err, err)
	}
}

func postgresqlIntegrationRequireAcquired(t *testing.T, dsn string, lock func(context.Context, pgx.Tx) error) {
	t.Helper()
	conn := postgresqlIntegrationConnect(t, dsn)
	defer conn.Close(context.Background())
	tx := postgresqlIntegrationBegin(t, conn)
	defer tx.Rollback(context.Background())
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := lock(ctx, tx); err != nil {
		t.Fatalf("lock terisolasi harus berhasil pada PostgreSQL: %v", err)
	}
}

func TestPostgreSQLAdvisoryLockNamespaces(t *testing.T) {
	dsn := os.Getenv("FLOWCBT_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("FLOWCBT_TEST_POSTGRES_DSN tidak diset")
	}
	conn := postgresqlIntegrationConnect(t, dsn)
	defer conn.Close(context.Background())
	tx := postgresqlIntegrationBegin(t, conn)
	defer tx.Rollback(context.Background())

	// Eksekusi handler sesungguhnya: implementasi lama dengan NUL gagal di sini.
	if err := lockExamCreateIdempotency(context.Background(), tx, followupTenantID, "key-✓"); err != nil {
		t.Fatalf("exam-create lock ditolak PostgreSQL: %v", err)
	}
	if err := lockStudentExamStart(context.Background(), tx, followupTenantID, followupExamID, followupStudentID); err != nil {
		t.Fatalf("student-start lock ditolak PostgreSQL: %v", err)
	}

	// Key/tenant yang sama benar-benar saling mengecualikan pada server nyata.
	postgresqlIntegrationRequireBlocked(t, dsn, func(ctx context.Context, other pgx.Tx) error {
		return lockExamCreateIdempotency(ctx, other, followupTenantID, "key-✓")
	})
	postgresqlIntegrationRequireBlocked(t, dsn, func(ctx context.Context, other pgx.Tx) error {
		return lockStudentExamStart(ctx, other, followupTenantID, followupExamID, followupStudentID)
	})

	// Tenant lain, key lain, dan resource start lain tetap independen.
	postgresqlIntegrationRequireAcquired(t, dsn, func(ctx context.Context, other pgx.Tx) error {
		return lockExamCreateIdempotency(ctx, other, followupOtherSID, "key-✓")
	})
	postgresqlIntegrationRequireAcquired(t, dsn, func(ctx context.Context, other pgx.Tx) error {
		return lockExamCreateIdempotency(ctx, other, followupTenantID, "another-key")
	})
	postgresqlIntegrationRequireAcquired(t, dsn, func(ctx context.Context, other pgx.Tx) error {
		return lockStudentExamStart(ctx, other, followupTenantID, followupOtherAttempt, followupStudentID)
	})
}
