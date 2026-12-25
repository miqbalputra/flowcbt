//go:build postgresql_integration

package students

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"flowcbt/backend/internal/db"
	"flowcbt/backend/internal/testutil"

	"github.com/jackc/pgx/v5"
)

func studentImportPGIdentifier(value string) string {
	return `"` + strings.ReplaceAll(value, `"`, `""`) + `"`
}

func studentImportPGSuffix(t *testing.T) string {
	t.Helper()
	var raw [6]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(raw[:])
}

// TestPostgreSQLStudentImportConcurrentReplay memerlukan DATABASE DISPOSABLE.
// Test membuat schema+role unik lalu menghapusnya; jangan arahkan ke production.
func TestPostgreSQLStudentImportConcurrentReplay(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("FLOWCBT_TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("set FLOWCBT_TEST_POSTGRES_DSN ke PostgreSQL disposable untuk concurrent replay/RLS integration")
	}
	if err := testutil.RequireDisposablePostgres(dsn); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	config.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	admin, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect PostgreSQL: %v", err)
	}
	defer admin.Close(context.Background())

	suffix := studentImportPGSuffix(t)
	schema := "student_import_" + suffix
	role := "student_import_app_" + suffix
	schemaSQL := studentImportPGIdentifier(schema)
	roleSQL := studentImportPGIdentifier(role)
	defer func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanupCancel()
		_, _ = admin.Exec(cleanupCtx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %s CASCADE`, schemaSQL))
		_, _ = admin.Exec(cleanupCtx, fmt.Sprintf(`DROP ROLE IF EXISTS %s`, roleSQL))
	}()
	for _, statement := range []string{
		fmt.Sprintf(`CREATE SCHEMA %s`, schemaSQL),
		fmt.Sprintf(`CREATE ROLE %s WITH NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS`, roleSQL),
		fmt.Sprintf(`SET search_path TO %s`, schemaSQL),
		`CREATE TABLE tenants (id UUID PRIMARY KEY)`,
	} {
		if _, err := admin.Exec(ctx, statement); err != nil {
			t.Fatalf("setup %s: %v", statement, err)
		}
	}
	migration := db.EmbeddedMigrations()["0016_student_import_idempotency.up.sql"]
	if migration == "" {
		t.Fatal("migration 0016 tidak tersedia")
	}
	if _, err := admin.Exec(ctx, migration); err != nil {
		t.Fatalf("apply migration 0016: %v", err)
	}
	for _, statement := range []string{
		`CREATE TABLE import_effect_probe (tenant_id UUID NOT NULL, payload TEXT NOT NULL)`,
		fmt.Sprintf(`GRANT USAGE ON SCHEMA %s TO %s`, schemaSQL, roleSQL),
		fmt.Sprintf(`GRANT SELECT,UPDATE ON TABLE %s.tenants TO %s`, schemaSQL, roleSQL),
		fmt.Sprintf(`GRANT SELECT,INSERT,UPDATE ON TABLE %s.student_import_idempotency TO %s`, schemaSQL, roleSQL),
		fmt.Sprintf(`GRANT INSERT ON TABLE %s.import_effect_probe TO %s`, schemaSQL, roleSQL),
	} {
		if _, err := admin.Exec(ctx, statement); err != nil {
			t.Fatalf("setup privilege/probe: %v", err)
		}
	}

	scope := testImportScope()
	if _, err := admin.Exec(ctx, `INSERT INTO tenants(id) VALUES ($1)`, scope.TenantID); err != nil {
		t.Fatal(err)
	}
	connectApp := func() *pgx.Conn {
		conn, err := pgx.Connect(ctx, dsn)
		if err != nil {
			t.Fatalf("connect app: %v", err)
		}
		for _, statement := range []string{
			fmt.Sprintf(`SET search_path TO %s`, schemaSQL),
			fmt.Sprintf(`SET ROLE %s`, roleSQL),
		} {
			if _, err := conn.Exec(ctx, statement); err != nil {
				conn.Close(context.Background())
				t.Fatalf("setup app role: %v", err)
			}
		}
		return conn
	}
	runTx := func(conn *pgx.Conn, scoped studentImportIdempotencyScope) studentImportTxRunner {
		return func(ctx context.Context, fn func(studentImportIdempotencyTx) error) error {
			tx, err := conn.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(context.Background())
			if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id',$1,true)`, scoped.TenantID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `SELECT set_config('app.user_id',$1,true)`, scoped.UserID); err != nil {
				return err
			}
			if err := fn(&studentImportPostgresTx{Tx: tx}); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}
	}
	crypto := testImportCrypto(t)
	prepare := func(context.Context) error {
		time.Sleep(10 * time.Millisecond)
		return nil
	}
	finalize := func(ctx context.Context, tx pgx.Tx) ([]byte, error) {
		if _, err := tx.Exec(ctx, `INSERT INTO import_effect_probe(tenant_id,payload) VALUES ($1,'import-effect')`, scope.TenantID); err != nil {
			return nil, err
		}
		return append([]byte(nil), testImportResponse...), nil
	}

	const goroutines = 8
	start := make(chan struct{})
	responses := make([][]byte, goroutines)
	replays := make([]bool, goroutines)
	errs := make([]error, goroutines)
	connections := make([]*pgx.Conn, goroutines)
	for index := range connections {
		connections[index] = connectApp()
		defer func(conn *pgx.Conn) { conn.Close(context.Background()) }(connections[index])
	}
	var wg sync.WaitGroup
	for index := 0; index < goroutines; index++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			<-start
			responses[index], replays[index], errs[index] = runStudentImportIdempotency(
				ctx, runTx(connections[index], scope), crypto, scope, studentImportResponseRetention, prepare, finalize,
			)
		}(index)
	}
	close(start)
	wg.Wait()
	replayCount := 0
	for index := 0; index < goroutines; index++ {
		if errs[index] != nil {
			t.Fatalf("concurrent %d: %v", index, errs[index])
		}
		if !bytes.Equal(responses[index], testImportResponse) {
			t.Fatalf("response concurrent %d berbeda: %s", index, responses[index])
		}
		if replays[index] {
			replayCount++
		}
	}
	if replayCount != goroutines-1 {
		t.Fatalf("hanya satu original finalizer diharapkan, replay=%d", replayCount)
	}
	var effects int
	if err := admin.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s.import_effect_probe`, schemaSQL)).Scan(&effects); err != nil {
		t.Fatal(err)
	}
	if effects != 1 {
		t.Fatalf("PostgreSQL concurrent harus satu efek, got %d", effects)
	}
	var status, keyID string
	var ciphertext, nonce []byte
	if err := admin.QueryRow(ctx, fmt.Sprintf(`SELECT status,response_ciphertext,response_nonce,key_id FROM %s.student_import_idempotency WHERE tenant_id=$1 AND user_id=$2 AND idempotency_key=$3`, schemaSQL), scope.TenantID, scope.UserID, scope.Key).Scan(&status, &ciphertext, &nonce, &keyID); err != nil {
		t.Fatal(err)
	}
	if status != "complete" || len(nonce) != 12 || len(keyID) != 64 || bytes.Contains(ciphertext, []byte("secret-1")) || bytes.Contains(ciphertext, []byte("login_cards")) {
		t.Fatalf("envelope PostgreSQL tidak aman: status=%s nonce=%d keyID=%d", status, len(nonce), len(keyID))
	}

	// Replay setelah koneksi/reload baru tetap identical dan tidak menambah efek.
	conn := connectApp()
	body, replayed, err := runStudentImportIdempotency(ctx, runTx(conn, scope), crypto, scope, studentImportResponseRetention,
		func(context.Context) error { t.Fatal("prepare pada replay"); return nil },
		func(context.Context, pgx.Tx) ([]byte, error) { t.Fatal("finalize pada replay"); return nil, nil })
	conn.Close(context.Background())
	if err != nil || !replayed || !bytes.Equal(body, testImportResponse) {
		t.Fatalf("replay PostgreSQL tidak setara: replay=%v err=%v", replayed, err)
	}

	other := scope
	other.RequestHash = sha256.Sum256([]byte("payload-berbeda"))
	conn = connectApp()
	_, _, err = runStudentImportIdempotency(ctx, runTx(conn, other), crypto, other, studentImportResponseRetention, prepare, finalize)
	conn.Close(context.Background())
	if testImportAPIError(t, err).Code != "IDEMPOTENCY_CONFLICT" {
		t.Fatalf("payload berbeda harus 409: %v", err)
	}
	rotated, err := newStudentImportResponseCrypto("1f1e1d1c1b1a191817161514131211100f0e0d0c0b0a09080706050403020100", "")
	if err != nil {
		t.Fatal(err)
	}
	conn = connectApp()
	_, _, err = runStudentImportIdempotency(ctx, runTx(conn, scope), rotated, scope, studentImportResponseRetention, prepare, finalize)
	conn.Close(context.Background())
	if testImportAPIError(t, err).Code != "IDEMPOTENCY_KEY_ROTATED" {
		t.Fatalf("rotasi harus fail closed: %v", err)
	}
	if err := admin.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s.import_effect_probe`, schemaSQL)).Scan(&effects); err != nil || effects != 1 {
		t.Fatalf("conflict/rotasi menambah efek: effects=%d err=%v", effects, err)
	}

	// Role app tidak boleh membaca record user lain walaupun tenant sama.
	otherUser := scope
	otherUser.UserID = "33333333-3333-4333-8333-333333333333"
	conn = connectApp()
	visible := -1
	err = runTx(conn, otherUser)(ctx, func(tx studentImportIdempotencyTx) error {
		return tx.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s.student_import_idempotency WHERE tenant_id=$1`, schemaSQL), scope.TenantID).Scan(&visible)
	})
	conn.Close(context.Background())
	if err != nil || visible != 0 {
		t.Fatalf("RLS tenant+user bocor: visible=%d err=%v", visible, err)
	}

	// Cleanup Admin: complete -> expired tanpa ciphertext, lalu tombstone dihapus.
	// Fixture time-travel harus menjaga CHECK expires_at>created_at pada setiap update.
	now := time.Now().UTC()
	fixtureCreatedAt := now.Add(-2 * time.Hour)
	fixtureExpiresAt := now.Add(-time.Hour)
	assertExpiryInvariant := func(stage string) {
		t.Helper()
		var valid bool
		if err := admin.QueryRow(ctx, fmt.Sprintf(`SELECT expires_at>created_at FROM %s.student_import_idempotency WHERE tenant_id=$1 AND user_id=$2 AND idempotency_key=$3`, schemaSQL), scope.TenantID, scope.UserID, scope.Key).Scan(&valid); err != nil || !valid {
			t.Fatalf("invariant expiry rusak pada %s: valid=%v err=%v", stage, valid, err)
		}
	}
	if _, err := admin.Exec(ctx, fmt.Sprintf(`UPDATE %s.student_import_idempotency SET created_at=$1,expires_at=$2 WHERE tenant_id=$3 AND user_id=$4 AND idempotency_key=$5`, schemaSQL), fixtureCreatedAt, fixtureExpiresAt, scope.TenantID, scope.UserID, scope.Key); err != nil {
		t.Fatal(err)
	}
	assertExpiryInvariant("fixture complete")
	affected, err := CleanupExpiredStudentImportIdempotency(ctx, admin, now)
	if err != nil || affected != 1 {
		t.Fatalf("cleanup complete->expired: affected=%d err=%v", affected, err)
	}
	assertExpiryInvariant("transisi aktual complete->expired")
	if err := admin.QueryRow(ctx, fmt.Sprintf(`SELECT status,COALESCE(octet_length(response_ciphertext),0),COALESCE(key_id,'') FROM %s.student_import_idempotency WHERE tenant_id=$1 AND user_id=$2 AND idempotency_key=$3`, schemaSQL), scope.TenantID, scope.UserID, scope.Key).Scan(&status, &effects, &keyID); err != nil {
		t.Fatal(err)
	}
	if status != "expired" || effects != 0 || keyID != "" {
		t.Fatalf("ciphertext tidak dibersihkan: status=%s bytes=%d keyID=%q", status, effects, keyID)
	}
	conn = connectApp()
	_, _, err = runStudentImportIdempotency(ctx, runTx(conn, scope), crypto, scope, studentImportResponseRetention, prepare, finalize)
	conn.Close(context.Background())
	if testImportAPIError(t, err).Code != "IDEMPOTENCY_EXPIRED" {
		t.Fatalf("expired harus fail closed: %v", err)
	}
	if _, err := admin.Exec(ctx, fmt.Sprintf(`UPDATE %s.student_import_idempotency SET created_at=$1,expires_at=$2 WHERE tenant_id=$3 AND user_id=$4 AND idempotency_key=$5`, schemaSQL), fixtureCreatedAt, fixtureExpiresAt, scope.TenantID, scope.UserID, scope.Key); err != nil {
		t.Fatal(err)
	}
	assertExpiryInvariant("fixture tombstone")
	affected, err = CleanupExpiredStudentImportIdempotency(ctx, admin, now)
	if err != nil || affected != 1 {
		t.Fatalf("cleanup tombstone: affected=%d err=%v", affected, err)
	}
	var records int
	if err := admin.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s.student_import_idempotency`, schemaSQL)).Scan(&records); err != nil || records != 0 {
		t.Fatalf("tombstone tidak dihapus: records=%d err=%v", records, err)
	}
}
