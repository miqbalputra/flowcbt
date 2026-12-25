package exams

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"flowcbt/backend/internal/db"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestFinalIdempotencyUserScopeIsSetLocal(t *testing.T) {
	tx := &followupFakeTx{}
	if err := scopeExamCreateIdempotencyUser(context.Background(), tx, followupUserID); err != nil {
		t.Fatal(err)
	}
	if len(tx.execs) != 1 || !strings.Contains(tx.execs[0].sql, "set_config('app.user_id', $1, true)") ||
		len(tx.execs[0].args) != 1 || tx.execs[0].args[0] != followupUserID {
		t.Fatalf("user scope RLS tidak di-set LOCAL dengan benar: %#v", tx.execs)
	}
	if err := scopeExamCreateIdempotencyUser(context.Background(), tx, ""); followupAPIError(t, err).Code != "IDEMPOTENCY_USER_REQUIRED" {
		t.Fatalf("user kosong harus fail closed: %v", err)
	}
	if len(tx.execs) != 1 {
		t.Fatalf("user kosong tidak boleh mengeksekusi SQL: %#v", tx.execs)
	}
}

func TestFinalIdempotencyReplayHydratesOnlyOwnedCurrentToken(t *testing.T) {
	// Sengaja memuat token lama/lintas field untuk mensimulasikan record legacy
	// atau tampered. Nilai tersebut tidak boleh pernah menjadi respons replay.
	rec := &examCreateIdempotencyRecord{
		UserID: followupUserID,
		Response: json.RawMessage(`{"token":"TOP-LEVEL-LEAK","data":{"id":"` + followupExamID +
			`","name":"Ujian","token":"STALE-TOKEN"}}`),
		StatusCode: http.StatusCreated,
		ExamID:     followupExamID,
	}
	tx := &followupFakeTx{}
	queries := 0
	tx.queryRow = func(sql string, args ...any) pgx.Row {
		queries++
		upper := strings.ToUpper(sql)
		for _, wanted := range []string{"SELECT TOKEN FROM EXAMS", "TENANT_ID=$2", "CREATED_BY=$3"} {
			if !strings.Contains(upper, wanted) {
				t.Errorf("query token replay tidak memuat %q: %s", wanted, sql)
			}
		}
		if strings.Contains(upper, "EXAM_CREATE_IDEMPOTENCY") {
			t.Errorf("replay tidak boleh membaca token dari response_json: %s", sql)
		}
		if len(args) != 3 || args[0] != followupExamID || args[1] != followupTenantID || args[2] != followupUserID {
			t.Errorf("token replay tidak di-scope exam+tenant+creator: %#v", args)
		}
		return followupFakeRow{scan: func(dest ...any) error {
			*(dest[0].(*string)) = "CURRENT-OWNED-TOKEN"
			return nil
		}}
	}
	raw, err := replayExamCreateResponse(context.Background(), tx, followupTenantID, rec)
	if err != nil {
		t.Fatal(err)
	}
	if queries != 1 {
		t.Fatalf("replay harus satu query exam ter-scope, got %d", queries)
	}
	text := string(raw)
	if !strings.Contains(text, "CURRENT-OWNED-TOKEN") || strings.Contains(text, "STALE-TOKEN") || strings.Contains(text, "TOP-LEVEL-LEAK") {
		t.Fatalf("replay membocorkan/memakai token tersimpan: %s", text)
	}
	var payload struct {
		Data struct {
			ID    string `json:"id"`
			Name  string `json:"name"`
			Token string `json:"token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil || payload.Data.ID != followupExamID || payload.Data.Name != "Ujian" || payload.Data.Token != "CURRENT-OWNED-TOKEN" {
		t.Fatalf("respons replay tidak utuh: %s, %+v, %v", raw, payload, err)
	}
	if !strings.Contains(string(rec.Response), "STALE-TOKEN") {
		t.Fatal("test harus membuktikan helper tidak mengandalkan mutasi record sumber")
	}
}

func TestFinalIdempotencyReplayDoesNotFallBackToStoredToken(t *testing.T) {
	rec := &examCreateIdempotencyRecord{
		UserID:   followupUserID,
		Response: json.RawMessage(`{"data":{"id":"` + followupExamID + `","token":"MUST-NOT-LEAK"}}`),
		ExamID:   followupExamID,
	}
	tx := &followupFakeTx{queryRow: func(sql string, args ...any) pgx.Row {
		return followupFakeRow{scan: func(dest ...any) error { return pgx.ErrNoRows }}
	}}
	raw, err := replayExamCreateResponse(context.Background(), tx, followupTenantID, rec)
	if apiErr := followupAPIError(t, err); apiErr.Status != http.StatusConflict || apiErr.Code != "IDEMPOTENCY_CONFLICT" {
		t.Fatalf("exam tidak owned/tersedia harus conflict: %+v", apiErr)
	}
	if raw != nil || strings.Contains(string(raw), "MUST-NOT-LEAK") {
		t.Fatalf("stored token menjadi fallback saat ownership exam gagal: %s", raw)
	}
}

type finalIdempotencyErrorTx struct {
	pgx.Tx
	err   error
	calls int
	sql   string
	args  []any
}

func (tx *finalIdempotencyErrorTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tx.calls++
	tx.sql = sql
	tx.args = append([]any(nil), args...)
	if tx.err != nil {
		return pgconn.CommandTag{}, tx.err
	}
	return pgconn.NewCommandTag("INSERT 0 1"), nil
}

func TestFinalIdempotencyStoreRedactsAndMapsKeyConflict(t *testing.T) {
	hash := sha256.Sum256([]byte("payload"))
	response := []byte(`{"data":{"id":"` + followupExamID + `","token":"DO-NOT-STORE"}}`)
	tx := &finalIdempotencyErrorTx{err: &pgconn.PgError{Code: "23505", ConstraintName: "exam_create_idempotency_pkey"}}
	err := storeExamCreateIdempotency(context.Background(), tx, followupTenantID, "shared-key", followupUserID, hash, response, http.StatusCreated, followupExamID)
	if apiErr := followupAPIError(t, err); apiErr.Status != http.StatusConflict || apiErr.Code != "IDEMPOTENCY_CONFLICT" {
		t.Fatalf("conflict key lintas user/race harus 409, got %+v", apiErr)
	}
	if tx.calls != 1 || len(tx.args) != 7 || strings.Contains(string(tx.args[4].([]byte)), "DO-NOT-STORE") || strings.Contains(string(tx.args[4].([]byte)), `"token"`) {
		t.Fatalf("store tidak redact/map conflict dengan aman: calls=%d args=%#v", tx.calls, tx.args)
	}

	mismatch := &finalIdempotencyErrorTx{}
	err = storeExamCreateIdempotency(context.Background(), mismatch, followupTenantID, "key", followupUserID, hash,
		[]byte(`{"data":{"id":"`+followupOtherAttempt+`","token":"DO-NOT-STORE"}}`), http.StatusCreated, followupExamID)
	if apiErr := followupAPIError(t, err); apiErr.Code != "IDEMPOTENCY_RESPONSE_INVALID" {
		t.Fatalf("respons dengan exam ID berbeda harus ditolak: %+v", apiErr)
	}
	if mismatch.calls != 0 {
		t.Fatal("respons tampered tidak boleh mencapai INSERT")
	}
}

func finalMigrationSQLOnly(sql string) string {
	lines := strings.Split(sql, "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "--") {
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

func TestFinalMigration0012FailsBeforeIndexWithoutDataRewrite(t *testing.T) {
	migration, ok := db.EmbeddedMigrations()["0012_student_attempt_active_guard.up.sql"]
	if !ok {
		t.Fatal("migrasi 0012 tidak ter-embed")
	}
	if !strings.Contains(strings.ToUpper(migration), "BACKUP/STAGING") {
		t.Fatal("catatan backup/staging hilang")
	}
	upper := strings.ToUpper(finalMigrationSQLOnly(migration))
	for _, forbidden := range []string{"UPDATE ATTEMPTS", "SET STATUS", "ROW_NUMBER() OVER", "DELETE FROM ATTEMPTS", "DROP TABLE"} {
		if strings.Contains(upper, forbidden) {
			t.Errorf("migrasi fail-safe masih memuat rewrite/data destruction %q", forbidden)
		}
	}
	lockAt := strings.Index(upper, "LOCK TABLE ATTEMPTS IN SHARE ROW EXCLUSIVE MODE")
	preflightAt := strings.Index(upper, "HAVING COUNT(*) > 1")
	raiseAt := strings.Index(upper, "RAISE EXCEPTION")
	indexAt := strings.Index(upper, "CREATE UNIQUE INDEX IF NOT EXISTS IDX_ATTEMPTS_ACTIVE_STUDENT_EXAM")
	if lockAt < 0 || preflightAt < 0 || raiseAt < 0 || indexAt < 0 || !(lockAt < preflightAt && preflightAt < raiseAt && raiseAt < indexAt) {
		t.Fatalf("urutan harus lock -> preflight -> exception -> index: lock=%d preflight=%d raise=%d index=%d", lockAt, preflightAt, raiseAt, indexAt)
	}
	if !strings.Contains(upper, "IF DUPLICATE_PAIRS > 0 THEN") || !strings.Contains(upper, "REMEDIATION MANUAL") ||
		!strings.Contains(upper, "TIDAK ADA ATTEMPT YANG DIUBAH OTOMATIS") {
		t.Fatal("exception tidak fail closed/menuntut remediation manual")
	}
}

func TestFinalMigration0011RLSUserScopeAndRetention(t *testing.T) {
	migration, ok := db.EmbeddedMigrations()["0011_exam_create_idempotency.up.sql"]
	if !ok {
		t.Fatal("migrasi 0011 tidak ter-embed")
	}
	upper := strings.ToUpper(finalMigrationSQLOnly(migration))
	if got := strings.Count(upper, "CURRENT_SETTING('APP.USER_ID', TRUE)"); got != 2 {
		t.Fatalf("app.user_id harus ada pada USING dan WITH CHECK, got %d", got)
	}
	if got := strings.Count(upper, "CURRENT_SETTING('APP.TENANT_ID', TRUE)"); got != 2 {
		t.Fatalf("app.tenant_id harus ada pada USING dan WITH CHECK, got %d", got)
	}
	for _, wanted := range []string{
		"PRIMARY KEY (TENANT_ID, IDEMPOTENCY_KEY)",
		"EXAM_CREATE_IDEMPOTENCY_RESPONSE_NO_TOKEN",
		"NOT (RESPONSE_JSON ? 'TOKEN')",
		"NOT ((RESPONSE_JSON->'DATA') ? 'TOKEN')",
		"REVOKE DELETE ON EXAM_CREATE_IDEMPOTENCY FROM FLOWCBT_APP",
		"IDX_EXAM_CREATE_IDEMPOTENCY_CREATED_AT",
	} {
		if !strings.Contains(upper, wanted) {
			t.Errorf("migrasi idempotensi tidak memuat kontrol %q", wanted)
		}
	}
	commentUpper := strings.ToUpper(migration)
	if !strings.Contains(commentUpper, "RETENSI") || !strings.Contains(commentUpper, "ADMIN") || !strings.Contains(commentUpper, "EXAM_CODE") {
		t.Fatal("kebutuhan retensi/admin dan sensitivitas metadata belum didokumentasikan")
	}
}
