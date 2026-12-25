//go:build postgresql_integration

package users

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/app"
	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/config"
	"flowcbt/backend/internal/db"
	"flowcbt/backend/internal/testutil"

	"github.com/jackc/pgx/v5"
)

func authRecoveryPGIdentifier(value string) string {
	return `"` + strings.ReplaceAll(value, `"`, `""`) + `"`
}

func authRecoveryPGApply(ctx context.Context, conn *pgx.Conn, name string) error {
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

func TestPostgreSQLVerifyEmailPurposeAndTOTPConfirmReplay(t *testing.T) {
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
		t.Fatalf("refusing non-loopback test host %q", cfg.Host)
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
	var suffixRaw [6]byte
	if _, err := rand.Read(suffixRaw[:]); err != nil {
		t.Fatal(err)
	}
	schema := "auth_recovery_" + hex.EncodeToString(suffixRaw[:])
	quoted := authRecoveryPGIdentifier(schema)
	defer func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanupCancel()
		_, _ = conn.Exec(cleanupCtx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %s CASCADE`, quoted))
	}()
	for _, statement := range []string{
		fmt.Sprintf(`CREATE SCHEMA %s`, quoted),
		fmt.Sprintf(`SET search_path TO %s`, quoted),
		`CREATE TABLE users (
			id UUID PRIMARY KEY, email TEXT NOT NULL, status TEXT NOT NULL,
			email_verified_at TIMESTAMPTZ, email_verify_token TEXT, pending_new_email TEXT,
			updated_at TIMESTAMPTZ NOT NULL DEFAULT now(), totp_secret TEXT,
			totp_enabled BOOLEAN NOT NULL DEFAULT false, totp_confirmed_at TIMESTAMPTZ,
			totp_backup_hashes TEXT[] NOT NULL DEFAULT '{}'
		)`,
		`CREATE UNIQUE INDEX users_email_unique ON users(lower(email))`,
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := authRecoveryPGApply(ctx, conn, "0018_totp_confirm_replay.up.sql"); err != nil {
		t.Fatalf("apply 0018: %v", err)
	}

	const (
		registerID = "11111111-1111-4111-8111-111111111111"
		changeID   = "22222222-2222-4222-8222-222222222222"
		confirmID  = "33333333-3333-4333-8333-333333333333"
	)
	secret, err := auth.NewTOTPSecret()
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		fmt.Sprintf(`INSERT INTO users(id,email,status,email_verify_token) VALUES ('%s','old-register@example.test','pending_verification','%s')`, registerID, auth.SHA256Hex("register-raw")),
		fmt.Sprintf(`INSERT INTO users(id,email,status,email_verify_token,pending_new_email) VALUES ('%s','old-change@example.test','active','%s','new-change@example.test')`, changeID, auth.SHA256Hex("change-raw")),
		fmt.Sprintf(`INSERT INTO users(id,email,status,totp_secret) VALUES ('%s','confirm@example.test','active','%s')`, confirmID, secret),
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		userID      string
		rawToken    string
		wantPurpose string
		wantEmail   string
	}{
		{userID: registerID, rawToken: "register-raw", wantPurpose: verifyEmailPurposeRegister, wantEmail: "old-register@example.test"},
		{userID: changeID, rawToken: "change-raw", wantPurpose: verifyEmailPurposeChangeEmail, wantEmail: "new-change@example.test"},
	} {
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		result, verifyErr := verifyEmailTxAndPurpose(ctx, tx, tc.rawToken)
		if verifyErr == nil {
			verifyErr = tx.Commit(ctx)
		} else {
			_ = tx.Rollback(context.Background())
		}
		if verifyErr != nil || result.Purpose != tc.wantPurpose {
			t.Fatalf("verify purpose=%s result=%+v err=%v", tc.wantPurpose, result, verifyErr)
		}
		var email, token string
		if err := conn.QueryRow(ctx, `SELECT email,COALESCE(email_verify_token,'') FROM users WHERE id=$1`, tc.userID).Scan(&email, &token); err != nil || email != tc.wantEmail || token != "" {
			t.Fatalf("verify DB email=%q token=%q err=%v", email, token, err)
		}
	}

	m := Init(app.New(&config.Config{JWTSecret: "0123456789abcdef0123456789abcdef"}, nil))
	code, err := auth.TOTPCode(secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	const key = "44444444-4444-4444-8444-444444444444"
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	first, confirmErr := m.twofaConfirmTx(ctx, tx, confirmID, key, code)
	if confirmErr == nil {
		confirmErr = tx.Commit(ctx)
	} else {
		_ = tx.Rollback(context.Background())
	}
	if confirmErr != nil || first["replay"] != false || len(first["backup_codes"].([]string)) != 10 {
		t.Fatalf("first confirm SQL: response=%#v err=%v", first, confirmErr)
	}
	tx, err = conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	replay, confirmErr := m.twofaConfirmTx(ctx, tx, confirmID, key, code)
	if confirmErr == nil {
		confirmErr = tx.Commit(ctx)
	} else {
		_ = tx.Rollback(context.Background())
	}
	if confirmErr != nil || replay["replay"] != true || replay["backup_codes_status"] != "not_recoverable" || len(replay["backup_codes"].([]string)) != 0 {
		t.Fatalf("replay confirm SQL: response=%#v err=%v", replay, confirmErr)
	}
	var keyHash, requestHash, secretHash string
	var hashes []string
	if err := conn.QueryRow(ctx, `SELECT totp_confirm_key_hash,totp_confirm_request_hash,totp_confirm_secret_hash,totp_backup_hashes FROM users WHERE id=$1`, confirmID).Scan(&keyHash, &requestHash, &secretHash, &hashes); err != nil {
		t.Fatal(err)
	}
	if len(keyHash) != 64 || len(requestHash) != 64 || len(secretHash) != 64 || len(hashes) != 10 {
		t.Fatalf("metadata/hash DB tidak valid: %q/%q/%q hashes=%d", keyHash, requestHash, secretHash, len(hashes))
	}
	for _, plain := range first["backup_codes"].([]string) {
		for _, stored := range hashes {
			if plain == stored {
				t.Fatalf("plaintext backup code ditemukan di DB: %q", plain)
			}
		}
	}
	if err := authRecoveryPGApply(ctx, conn, "0018_totp_confirm_replay.up.sql"); err != nil {
		t.Fatalf("0018 idempotent rerun: %v", err)
	}
}
