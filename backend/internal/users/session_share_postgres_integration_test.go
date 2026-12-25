//go:build postgresql_integration

package users

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/httpx"
	"flowcbt/backend/internal/testutil"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestPostgreSQLStaffIssueShareBlocksSuspend(t *testing.T) {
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
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	schema := "staff_share_" + hex.EncodeToString(suffix[:])
	quoted := `"` + strings.ReplaceAll(schema, `"`, `""`) + `"`
	poolCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	poolCfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	if poolCfg.ConnConfig.RuntimeParams == nil {
		poolCfg.ConnConfig.RuntimeParams = map[string]string{}
	}
	poolCfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	defer func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		_, _ = conn.Exec(cleanupCtx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %s CASCADE`, quoted))
	}()
	for _, statement := range []string{
		fmt.Sprintf(`CREATE SCHEMA %s`, quoted),
		fmt.Sprintf(`SET search_path TO %s`, quoted),
		`CREATE TABLE tenants (id UUID PRIMARY KEY, status TEXT NOT NULL)`,
		`INSERT INTO tenants(id,status) VALUES ('11111111-1111-4111-8111-111111111111','active')`,
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	const tenantID = "11111111-1111-4111-8111-111111111111"

	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if err := lockTenantForStaffIssue(ctx, holder, tenantID); err != nil {
		t.Fatalf("SHARE awal harus berhasil: %v", err)
	}
	writer, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Exec(ctx, `SET LOCAL lock_timeout='300ms'`); err != nil {
		t.Fatal(err)
	}
	_, updateErr := writer.Exec(ctx, `UPDATE tenants SET status='suspended' WHERE id=$1`, tenantID)
	_ = writer.Rollback(context.Background())
	var pgErr *pgconn.PgError
	if !errors.As(updateErr, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("UPDATE suspend harus diblokir SHARE dengan 55P03: %v", updateErr)
	}

	peer, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := lockTenantForStaffIssue(ctx, peer, tenantID); err != nil {
		_ = peer.Rollback(context.Background())
		t.Fatalf("peer SHARE tidak boleh terserialisasi: %v", err)
	}
	_ = peer.Rollback(context.Background())
	_ = holder.Rollback(context.Background())

	if _, err := conn.Exec(ctx, `UPDATE tenants SET status='suspended' WHERE id=$1`, tenantID); err != nil {
		t.Fatal(err)
	}
	suspended, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer suspended.Rollback(context.Background())
	err = lockTenantForStaffIssue(ctx, suspended, tenantID)
	var apiErr *httpx.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "TENANT_SUSPENDED" {
		t.Fatalf("status suspended commit harus ditolak: %v", err)
	}
}
