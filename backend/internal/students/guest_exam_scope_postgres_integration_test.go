//go:build postgresql_integration

package students

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/db"
	"flowcbt/backend/internal/testutil"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func guestScopePGIdentifier(value string) string {
	return `"` + strings.ReplaceAll(value, `"`, `""`) + `"`
}

func guestScopePGSuffix(t *testing.T) string {
	t.Helper()
	var raw [6]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(raw[:])
}

func guestScopePGSchema(t *testing.T, ctx context.Context, conn *pgx.Conn, name string) {
	t.Helper()
	quoted := guestScopePGIdentifier(name)
	for _, statement := range []string{
		fmt.Sprintf(`CREATE SCHEMA %s`, quoted),
		fmt.Sprintf(`SET search_path TO %s`, quoted),
		`CREATE TABLE tenants (id UUID PRIMARY KEY)`,
		`CREATE TABLE exams (id UUID PRIMARY KEY, tenant_id UUID NOT NULL, exam_code TEXT NOT NULL)`,
		`CREATE TABLE students (
			id UUID PRIMARY KEY, tenant_id UUID NOT NULL, student_code TEXT NOT NULL UNIQUE,
			name TEXT NOT NULL, gender CHAR(1) NOT NULL, is_guest BOOLEAN NOT NULL DEFAULT false,
			status TEXT NOT NULL DEFAULT 'active', merged_into_id UUID,
			created_at TIMESTAMPTZ NOT NULL DEFAULT now()
		)`,
		`CREATE TABLE exam_participants (
			tenant_id UUID NOT NULL, exam_id UUID NOT NULL, student_id UUID NOT NULL,
			UNIQUE(exam_id,student_id)
		)`,
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatalf("setup schema %s: %v", name, err)
		}
	}
}

func guestScopePGApply(t *testing.T, ctx context.Context, conn *pgx.Conn, name string) error {
	t.Helper()
	migration := db.EmbeddedMigrations()[name]
	if migration == "" {
		t.Fatalf("migration %s tidak tersedia", name)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, migration); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func guestScopePGInsertStudent(ctx context.Context, conn *pgx.Conn, id, tenantID, code, key, examID string) error {
	_, err := conn.Exec(ctx, `
		INSERT INTO students(id,tenant_id,student_code,name,gender,is_guest,status,
			guest_idempotency_key,guest_request_hash,guest_class_label,guest_exam_id)
		VALUES ($1,$2,$3,'Guest','L',true,'active',$4,decode(repeat('ab',32),'hex'),'',$5)`,
		id, tenantID, code, key, nilIfEmpty(examID))
	return err
}

func nilIfEmpty(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func TestPostgreSQLGuestExamScopeMigrationBackfillAndFailSafe(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("FLOWCBT_TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("set FLOWCBT_TEST_POSTGRES_DSN ke PostgreSQL disposable loopback")
	}
	if err := testutil.RequireDisposablePostgres(dsn); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	ip := net.ParseIP(cfg.Host)
	if cfg.Host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		t.Fatalf("refusing non-loopback migration test host %q", cfg.Host)
	}
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = map[string]string{}
	}
	cfg.RuntimeParams["client_encoding"] = "UTF8"
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())

	suffix := guestScopePGSuffix(t)
	schemaOK := "guest_scope_ok_" + suffix
	schemaBad := "guest_scope_bad_" + suffix
	defer func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanupCancel()
		_, _ = conn.Exec(cleanupCtx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %s CASCADE`, guestScopePGIdentifier(schemaOK)))
		_, _ = conn.Exec(cleanupCtx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %s CASCADE`, guestScopePGIdentifier(schemaBad)))
	}()

	const (
		tenant1 = "11111111-1111-4111-8111-111111111111"
		tenant2 = "22222222-2222-4222-8222-222222222222"
		exam1   = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
		exam2   = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
		key     = "33333333-3333-4333-8333-333333333333"
	)

	t.Run("backfill dan unique per tenant exam", func(t *testing.T) {
		guestScopePGSchema(t, ctx, conn, schemaOK)
		if err := guestScopePGApply(t, ctx, conn, "0015_guest_idempotency.up.sql"); err != nil {
			t.Fatal(err)
		}
		for _, statement := range []string{
			`INSERT INTO tenants(id) VALUES ('11111111-1111-4111-8111-111111111111'),('22222222-2222-4222-8222-222222222222')`,
			`INSERT INTO exams(id,tenant_id,exam_code) VALUES ('aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa','11111111-1111-4111-8111-111111111111','SAME'),('bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb','22222222-2222-4222-8222-222222222222','SAME')`,
		} {
			if _, err := conn.Exec(ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		// 0015 belum mempunyai guest_exam_id; insert manual khusus fixture lama.
		if _, err := conn.Exec(ctx, `
			INSERT INTO students(id,tenant_id,student_code,name,gender,is_guest,status,guest_idempotency_key,guest_request_hash,guest_class_label)
			VALUES ('44444444-4444-4444-8444-444444444444','11111111-1111-4111-8111-111111111111','G-OLD','Guest','L',true,'active','33333333-3333-4333-8333-333333333333',decode(repeat('ab',32),'hex'),'')`); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, `INSERT INTO exam_participants(tenant_id,exam_id,student_id) VALUES ('11111111-1111-4111-8111-111111111111','aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa','44444444-4444-4444-8444-444444444444')`); err != nil {
			t.Fatal(err)
		}
		if err := guestScopePGApply(t, ctx, conn, "0017_guest_exam_scope.up.sql"); err != nil {
			t.Fatalf("backfill valid harus sukses: %v", err)
		}
		var scoped string
		if err := conn.QueryRow(ctx, `SELECT guest_exam_id::text FROM students WHERE id='44444444-4444-4444-8444-444444444444'`).Scan(&scoped); err != nil || scoped != exam1 {
			t.Fatalf("backfill exam=%q err=%v, mau %s", scoped, err, exam1)
		}
		// Key sama pada tenant+exam lain sekarang sah.
		if err := guestScopePGInsertStudent(ctx, conn, "55555555-5555-4555-8555-555555555555", tenant2, "G-NEW", key, exam2); err != nil {
			t.Fatalf("key lintas tenant+exam harus diizinkan: %v", err)
		}
		// Key sama pada scope yang sama tetap ditolak unique index.
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, insertErr := tx.Exec(ctx, `
			INSERT INTO students(id,tenant_id,student_code,name,gender,is_guest,status,guest_idempotency_key,guest_request_hash,guest_class_label,guest_exam_id)
			VALUES ('66666666-6666-4666-8666-666666666666','11111111-1111-4111-8111-111111111111','G-DUP','Guest','L',true,'active','33333333-3333-4333-8333-333333333333',decode(repeat('ab',32),'hex'),'','aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa')`)
		_ = tx.Rollback(context.Background())
		var pgErr *pgconn.PgError
		if !errors.As(insertErr, &pgErr) || pgErr.Code != "23505" {
			t.Fatalf("duplicate scope harus SQLSTATE 23505: %v", insertErr)
		}
	})

	t.Run("participant ambigu rollback lalu remediasi", func(t *testing.T) {
		guestScopePGSchema(t, ctx, conn, schemaBad)
		if err := guestScopePGApply(t, ctx, conn, "0015_guest_idempotency.up.sql"); err != nil {
			t.Fatal(err)
		}
		for _, statement := range []string{
			`INSERT INTO tenants(id) VALUES ('11111111-1111-4111-8111-111111111111')`,
			`INSERT INTO exams(id,tenant_id,exam_code) VALUES ('aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa','11111111-1111-4111-8111-111111111111','A'),('bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb','11111111-1111-4111-8111-111111111111','B')`,
			`INSERT INTO students(id,tenant_id,student_code,name,gender,is_guest,status,guest_idempotency_key,guest_request_hash,guest_class_label) VALUES ('44444444-4444-4444-8444-444444444444','11111111-1111-4111-8111-111111111111','G-AMBIG','Guest','L',true,'active','33333333-3333-4333-8333-333333333333',decode(repeat('ab',32),'hex'),'')`,
			`INSERT INTO exam_participants(tenant_id,exam_id,student_id) VALUES ('11111111-1111-4111-8111-111111111111','aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa','44444444-4444-4444-8444-444444444444'),('11111111-1111-4111-8111-111111111111','bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb','44444444-4444-4444-8444-444444444444')`,
		} {
			if _, err := conn.Exec(ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		if err := guestScopePGApply(t, ctx, conn, "0017_guest_exam_scope.up.sql"); err == nil || !strings.Contains(err.Error(), "Preflight 0017") {
			t.Fatalf("participant ambigu harus abort preflight: %v", err)
		}
		var columns int
		if err := conn.QueryRow(ctx, `SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=$1 AND table_name='students' AND column_name='guest_exam_id'`, schemaBad).Scan(&columns); err != nil || columns != 0 {
			t.Fatalf("migrasi gagal harus rollback ADD COLUMN: columns=%d err=%v", columns, err)
		}
		if _, err := conn.Exec(ctx, `DELETE FROM exam_participants WHERE exam_id='bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb'`); err != nil {
			t.Fatal(err)
		}
		if err := guestScopePGApply(t, ctx, conn, "0017_guest_exam_scope.up.sql"); err != nil {
			t.Fatalf("remediasi menjadi exactly one harus sukses: %v", err)
		}
	})
}
