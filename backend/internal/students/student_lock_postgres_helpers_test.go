//go:build postgresql_integration

package students

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/app"
	"flowcbt/backend/internal/config"
	"flowcbt/backend/internal/db"
	"flowcbt/backend/internal/testutil"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type studentLockPGEnv struct {
	ctx         context.Context
	cancel      context.CancelFunc
	conn        *pgx.Conn
	pool        *pgxpool.Pool
	application *app.App
	schema      string
}

func studentLockPGIdentifier(value string) string {
	return `"` + strings.ReplaceAll(value, `"`, `""`) + `"`
}

func studentLockPGSchemaName(t *testing.T) string {
	t.Helper()
	var raw [6]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatal(err)
	}
	return "student_lock_" + hex.EncodeToString(raw[:])
}

func studentLockPGApplyMigration(ctx context.Context, conn *pgx.Conn, name string) error {
	migration := db.EmbeddedMigrations()[name]
	if migration == "" {
		return fmt.Errorf("migration %s tidak tersedia", name)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, migration); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func newStudentLockPGEnv(t *testing.T) *studentLockPGEnv {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("FLOWCBT_TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("set FLOWCBT_TEST_POSTGRES_DSN ke PostgreSQL disposable loopback")
		return nil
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
		t.Fatalf("refusing non-loopback test host %q", cfg.Host)
	}
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = map[string]string{}
	}
	cfg.RuntimeParams["client_encoding"] = "UTF8"
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	env := &studentLockPGEnv{ctx: ctx, cancel: cancel, conn: conn, schema: studentLockPGSchemaName(t)}
	t.Cleanup(func() {
		if env.pool != nil {
			env.pool.Close()
		}
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanupCancel()
		_, _ = conn.Exec(cleanupCtx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %s CASCADE`, studentLockPGIdentifier(env.schema)))
		_ = conn.Close(context.Background())
		cancel()
	})

	quoted := studentLockPGIdentifier(env.schema)
	for _, statement := range []string{
		fmt.Sprintf(`CREATE SCHEMA %s`, quoted),
		fmt.Sprintf(`SET search_path TO %s`, quoted),
		`CREATE TABLE tenants (id UUID PRIMARY KEY, status TEXT NOT NULL DEFAULT 'active')`,
		`CREATE TABLE classes (id UUID PRIMARY KEY, tenant_id UUID NOT NULL, name TEXT NOT NULL)`,
		`CREATE TABLE students (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(), tenant_id UUID NOT NULL REFERENCES tenants(id),
			student_code TEXT NOT NULL UNIQUE, nis TEXT, name TEXT NOT NULL, gender CHAR(1) NOT NULL,
			class_id UUID REFERENCES classes(id), username TEXT, password_hash TEXT,
			is_guest BOOLEAN NOT NULL DEFAULT false, merged_into_id UUID,
			status TEXT NOT NULL DEFAULT 'active', created_at TIMESTAMPTZ NOT NULL DEFAULT now()
		)`,
		`CREATE TABLE exams (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(), tenant_id UUID NOT NULL REFERENCES tenants(id),
			exam_code TEXT NOT NULL, token TEXT NOT NULL, login_mode TEXT NOT NULL DEFAULT 'both',
			guest_nis_required BOOLEAN NOT NULL DEFAULT false, status TEXT NOT NULL DEFAULT 'published',
			token_active BOOLEAN NOT NULL DEFAULT true, paused BOOLEAN NOT NULL DEFAULT false,
			open_at TIMESTAMPTZ NOT NULL, close_at TIMESTAMPTZ NOT NULL,
			created_at TIMESTAMPTZ NOT NULL DEFAULT now()
		)`,
		`CREATE TABLE exam_assignments (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(), tenant_id UUID NOT NULL,
			exam_id UUID NOT NULL, target_type TEXT NOT NULL, class_id UUID, student_id UUID
		)`,
		`CREATE TABLE exam_participants (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(), tenant_id UUID NOT NULL,
			exam_id UUID NOT NULL REFERENCES exams(id), student_id UUID NOT NULL REFERENCES students(id),
			extra_time_seconds INT NOT NULL DEFAULT 0, attempts_override INT,
			created_at TIMESTAMPTZ NOT NULL DEFAULT now(), UNIQUE(exam_id,student_id)
		)`,
		`CREATE TABLE refresh_tokens (
			id BIGSERIAL PRIMARY KEY, tenant_id UUID REFERENCES tenants(id), user_id UUID NOT NULL,
			token_hash TEXT NOT NULL UNIQUE, typ TEXT NOT NULL, sid TEXT, user_agent TEXT,
			expires_at TIMESTAMPTZ NOT NULL, revoked BOOLEAN NOT NULL DEFAULT false,
			created_at TIMESTAMPTZ NOT NULL DEFAULT now()
		)`,
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatalf("setup schema: %v", err)
		}
	}
	for _, migration := range []string{"0015_guest_idempotency.up.sql", "0017_guest_exam_scope.up.sql"} {
		if err := studentLockPGApplyMigration(ctx, conn, migration); err != nil {
			t.Fatalf("apply %s: %v", migration, err)
		}
	}

	poolCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	poolCfg.ConnConfig = cfg
	poolCfg.ConnConfig.RuntimeParams["search_path"] = env.schema
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		t.Fatal(err)
	}
	env.pool = pool
	env.application = app.New(&config.Config{
		JWTSecret: "0123456789abcdef0123456789abcdef", AccessTokenTTL: time.Hour,
		RefreshTokenTTL: time.Hour, PublicBaseURL: "https://cbt.example.test",
	}, &db.DB{Admin: pool})
	return env
}

func (env *studentLockPGEnv) router() http.Handler {
	router := chi.NewRouter()
	Init(env.application).Routes(router)
	return router
}

func studentLockPGRequest(ctx context.Context, path string, body any, idempotencyKey string) *http.Request {
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	return req
}

func (env *studentLockPGEnv) waitForLockQuery(t *testing.T, pattern string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var count int
		if err := env.conn.QueryRow(env.ctx, `
			SELECT COUNT(*) FROM pg_stat_activity
			WHERE datname=current_database() AND pid<>pg_backend_pid()
			  AND wait_event_type='Lock' AND query ILIKE $1`, pattern).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count > 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("query lock tidak terlihat dengan pola %q", pattern)
}

func (env *studentLockPGEnv) counts(t *testing.T) (students, participants, sessions int) {
	t.Helper()
	if err := env.conn.QueryRow(env.ctx, `SELECT
		(SELECT COUNT(*) FROM students),
		(SELECT COUNT(*) FROM exam_participants),
		(SELECT COUNT(*) FROM refresh_tokens)`).Scan(&students, &participants, &sessions); err != nil {
		t.Fatal(err)
	}
	return students, participants, sessions
}

func (env *studentLockPGEnv) insertExam(t *testing.T, tenantID, examID, code, token string) {
	t.Helper()
	if _, err := env.conn.Exec(env.ctx, `INSERT INTO tenants(id,status) VALUES ($1,'active')`, tenantID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.conn.Exec(env.ctx, `
		INSERT INTO exams(id,tenant_id,exam_code,token,login_mode,status,open_at,close_at)
		VALUES ($1,$2,$3,$4,'both','published',now()-interval '1 hour',now()+interval '1 hour')`,
		examID, tenantID, code, token); err != nil {
		t.Fatal(err)
	}
}
