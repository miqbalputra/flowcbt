package students

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"flowcbt/backend/internal/db"
	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const testImportSnapshotKey = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"

var testImportResponse = []byte(`{"data":{"created":1,"skipped":0,"login_cards":[{"name":"Budi","class_name":"X","username":"budi","temp_password":"secret-1"}]}}`)

func testImportScope() studentImportIdempotencyScope {
	return studentImportIdempotencyScope{
		TenantID:    "11111111-1111-4111-8111-111111111111",
		UserID:      "22222222-2222-4222-8222-222222222222",
		Key:         "import-key-1",
		RequestHash: sha256.Sum256([]byte(`{"rows":[{"name":"Budi","gender":"L","class_name":"X","nis":"1"}]}`)),
	}
}

func testImportCrypto(t *testing.T) *studentImportResponseCrypto {
	t.Helper()
	crypto, err := newStudentImportResponseCrypto(testImportSnapshotKey, "")
	if err != nil {
		t.Fatal(err)
	}
	return crypto
}

func testImportAPIError(t *testing.T, err error) *httpx.APIError {
	t.Helper()
	if err == nil {
		t.Fatal("expected API error, got nil")
	}
	var apiErr *httpx.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected APIError, got %T: %v", err, err)
	}
	return apiErr
}

type fakeImportRecordKey struct {
	tenant string
	user   string
	key    string
}

type fakeImportStore struct {
	mu      sync.Mutex
	records map[fakeImportRecordKey]*studentImportIdempotencyRecord
	effects int
}

func newFakeImportStore() *fakeImportStore {
	return &fakeImportStore{records: map[fakeImportRecordKey]*studentImportIdempotencyRecord{}}
}

func cloneImportRecord(record *studentImportIdempotencyRecord) *studentImportIdempotencyRecord {
	if record == nil {
		return nil
	}
	clone := *record
	clone.RequestHash = append([]byte(nil), record.RequestHash...)
	clone.Ciphertext = append([]byte(nil), record.Ciphertext...)
	clone.Nonce = append([]byte(nil), record.Nonce...)
	return &clone
}

type fakeImportTx struct {
	pgx.Tx
	store *fakeImportStore
}

func fakeImportKey(scope studentImportIdempotencyScope) fakeImportRecordKey {
	return fakeImportRecordKey{tenant: scope.TenantID, user: scope.UserID, key: scope.Key}
}

func (tx *fakeImportTx) Claim(_ context.Context, scope studentImportIdempotencyScope, _ time.Duration) error {
	key := fakeImportKey(scope)
	if _, exists := tx.store.records[key]; !exists {
		tx.store.records[key] = &studentImportIdempotencyRecord{
			TenantID: scope.TenantID, UserID: scope.UserID, Key: scope.Key,
			RequestHash: append([]byte(nil), scope.RequestHash[:]...), Status: "processing",
		}
	}
	return nil
}

func (tx *fakeImportTx) Load(_ context.Context, scope studentImportIdempotencyScope) (*studentImportIdempotencyRecord, error) {
	return cloneImportRecord(tx.store.records[fakeImportKey(scope)]), nil
}

func (tx *fakeImportTx) Complete(_ context.Context, scope studentImportIdempotencyScope, sealed studentImportSealedResponse, _ time.Duration) error {
	record := tx.store.records[fakeImportKey(scope)]
	if record == nil || record.Status != "processing" || !bytes.Equal(record.RequestHash, scope.RequestHash[:]) {
		return studentImportClaimLostError()
	}
	record.Status = "complete"
	record.Ciphertext = append([]byte(nil), sealed.Ciphertext...)
	record.Nonce = append([]byte(nil), sealed.Nonce...)
	record.KeyID = sealed.KeyID
	return nil
}

func (tx *fakeImportTx) recordEffect() { tx.store.effects++ }

func (store *fakeImportStore) runTx(_ context.Context, fn func(studentImportIdempotencyTx) error) error {
	store.mu.Lock()
	defer store.mu.Unlock()
	records := make(map[fakeImportRecordKey]*studentImportIdempotencyRecord, len(store.records))
	for key, record := range store.records {
		records[key] = cloneImportRecord(record)
	}
	effects := store.effects
	if err := fn(&fakeImportTx{store: store}); err != nil {
		store.records = records
		store.effects = effects
		return err
	}
	return nil
}

func (store *fakeImportStore) snapshot() (int, *studentImportIdempotencyRecord) {
	store.mu.Lock()
	defer store.mu.Unlock()
	return store.effects, cloneImportRecord(store.records[fakeImportKey(testImportScope())])
}

func TestStudentImportConcurrentSameKeyOneEffectAndEquivalentReplay(t *testing.T) {
	store := newFakeImportStore()
	crypto := testImportCrypto(t)
	scope := testImportScope()
	const goroutines = 12
	start := make(chan struct{})
	responses := make([][]byte, goroutines)
	replays := make([]bool, goroutines)
	errs := make([]error, goroutines)
	var prepareCalls atomic.Int64
	var wg sync.WaitGroup
	for index := 0; index < goroutines; index++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			responses[index], replays[index], errs[index] = runStudentImportIdempotency(
				context.Background(), store.runTx, crypto, scope, studentImportResponseRetention,
				func(context.Context) error {
					prepareCalls.Add(1)
					time.Sleep(2 * time.Millisecond)
					return nil
				},
				func(_ context.Context, tx pgx.Tx) ([]byte, error) {
					tx.(*fakeImportTx).recordEffect()
					return append([]byte(nil), testImportResponse...), nil
				},
			)
		}()
	}
	close(start)
	wg.Wait()
	for index := 0; index < goroutines; index++ {
		if errs[index] != nil {
			t.Fatalf("goroutine %d: %v", index, errs[index])
		}
		if !bytes.Equal(responses[index], testImportResponse) {
			t.Fatalf("response %d berbeda: %s", index, responses[index])
		}
	}
	effects, record := store.snapshot()
	if effects != 1 {
		t.Fatalf("harus tepat satu efek import, got %d", effects)
	}
	if record == nil || record.Status != "complete" || len(record.Nonce) != 12 || len(record.KeyID) != 64 {
		t.Fatalf("record complete/envelope tidak valid: %+v", record)
	}
	if bytes.Contains(record.Ciphertext, []byte("secret-1")) || bytes.Contains(record.Ciphertext, []byte("login_cards")) {
		t.Fatal("ciphertext menyimpan plaintext response/password")
	}
	replayCount := 0
	for _, replayed := range replays {
		if replayed {
			replayCount++
		}
	}
	if replayCount != goroutines-1 {
		t.Fatalf("hanya original finalizer yang boleh non-replay; replay=%d want=%d", replayCount, goroutines-1)
	}
	if prepareCalls.Load() == 0 || prepareCalls.Load() > goroutines {
		t.Fatalf("prepare call di luar transaksi tidak wajar: %d", prepareCalls.Load())
	}

	// Replay setelah reload tidak boleh memanggil prepare/Argon2 atau efek import.
	body, replayed, err := runStudentImportIdempotency(
		context.Background(), store.runTx, crypto, scope, studentImportResponseRetention,
		func(context.Context) error { t.Fatal("prepare dipanggil pada replay"); return nil },
		func(context.Context, pgx.Tx) ([]byte, error) {
			t.Fatal("finalize dipanggil pada replay")
			return nil, nil
		},
	)
	if err != nil || !replayed || !bytes.Equal(body, testImportResponse) {
		t.Fatalf("replay reload tidak setara: replay=%v body=%s err=%v", replayed, body, err)
	}

	// Key yang sama untuk payload berbeda conflict dan tidak menambah efek.
	other := scope
	other.RequestHash = sha256.Sum256([]byte(`{"rows":[]}`))
	_, _, err = runStudentImportIdempotency(
		context.Background(), store.runTx, crypto, other, studentImportResponseRetention,
		func(context.Context) error { return nil },
		func(_ context.Context, tx pgx.Tx) ([]byte, error) {
			tx.(*fakeImportTx).recordEffect()
			return testImportResponse, nil
		},
	)
	if got := testImportAPIError(t, err).Code; got != "IDEMPOTENCY_CONFLICT" {
		t.Fatalf("payload berbeda harus conflict, got %s", got)
	}
	effects, _ = store.snapshot()
	if effects != 1 {
		t.Fatalf("conflict membuat import baru: effects=%d", effects)
	}
}

func TestStudentImportProcessingRetryAfterFinalizeRollback(t *testing.T) {
	store := newFakeImportStore()
	crypto := testImportCrypto(t)
	scope := testImportScope()
	crash := errors.New("simulated crash")
	_, _, err := runStudentImportIdempotency(
		context.Background(), store.runTx, crypto, scope, studentImportResponseRetention,
		func(context.Context) error { return nil },
		func(_ context.Context, tx pgx.Tx) ([]byte, error) {
			tx.(*fakeImportTx).recordEffect()
			return nil, crash
		},
	)
	if !errors.Is(err, crash) {
		t.Fatalf("error finalizer harus dipertahankan: %v", err)
	}
	effects, record := store.snapshot()
	if effects != 0 || record == nil || record.Status != "processing" {
		t.Fatalf("rollback harus menyisakan claim processing tanpa efek: effects=%d record=%+v", effects, record)
	}

	body, replayed, err := runStudentImportIdempotency(
		context.Background(), store.runTx, crypto, scope, studentImportResponseRetention,
		func(context.Context) error { return nil },
		func(_ context.Context, tx pgx.Tx) ([]byte, error) {
			tx.(*fakeImportTx).recordEffect()
			return testImportResponse, nil
		},
	)
	if err != nil || replayed || !bytes.Equal(body, testImportResponse) {
		t.Fatalf("retry processing gagal: replay=%v body=%s err=%v", replayed, body, err)
	}
	effects, record = store.snapshot()
	if effects != 1 || record.Status != "complete" {
		t.Fatalf("retry harus memfinalisasi tepat sekali: effects=%d record=%+v", effects, record)
	}
}

func TestStudentImportResponseCryptoEnvelopeAndRotation(t *testing.T) {
	crypto := testImportCrypto(t)
	scope := testImportScope()
	first, err := crypto.Seal(scope, testImportResponse)
	if err != nil {
		t.Fatal(err)
	}
	second, err := crypto.Seal(scope, testImportResponse)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(first.Nonce, second.Nonce) || bytes.Equal(first.Ciphertext, second.Ciphertext) {
		t.Fatal("nonce random harus membuat envelope berbeda")
	}
	if len(first.Nonce) != 12 || len(first.KeyID) != 64 || bytes.Contains(first.Ciphertext, []byte("secret-1")) {
		t.Fatalf("envelope tidak aman: nonce=%d keyID=%d", len(first.Nonce), len(first.KeyID))
	}
	record := &studentImportIdempotencyRecord{Ciphertext: first.Ciphertext, Nonce: first.Nonce, KeyID: first.KeyID}
	plain, err := crypto.Open(scope, record)
	if err != nil || !bytes.Equal(plain, testImportResponse) {
		t.Fatalf("round-trip enkripsi gagal: %v", err)
	}

	tampered := cloneImportRecord(record)
	tampered.Ciphertext[len(tampered.Ciphertext)-1] ^= 0x80
	if _, err := crypto.Open(scope, tampered); testImportAPIError(t, err).Code != "IDEMPOTENCY_DECRYPT_FAILED" {
		t.Fatalf("tamper harus fail closed: %v", err)
	}
	otherScope := scope
	otherScope.Key = "key-lain"
	if _, err := crypto.Open(otherScope, record); testImportAPIError(t, err).Code != "IDEMPOTENCY_DECRYPT_FAILED" {
		t.Fatalf("AAD lintas key harus ditolak: %v", err)
	}
	rotated, err := newStudentImportResponseCrypto("1f1e1d1c1b1a191817161514131211100f0e0d0c0b0a09080706050403020100", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rotated.Open(scope, record); testImportAPIError(t, err).Code != "IDEMPOTENCY_KEY_ROTATED" {
		t.Fatalf("rotasi key harus error jelas: %v", err)
	}

	const jwt = "0123456789abcdef0123456789abcdef"
	fallbackA, err := newStudentImportResponseCrypto("", jwt)
	if err != nil {
		t.Fatal(err)
	}
	fallbackB, err := newStudentImportResponseCrypto("", jwt)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := fallbackA.Seal(scope, testImportResponse)
	if err != nil {
		t.Fatal(err)
	}
	plain, err = fallbackB.Open(scope, &studentImportIdempotencyRecord{Ciphertext: sealed.Ciphertext, Nonce: sealed.Nonce, KeyID: sealed.KeyID})
	if err != nil || !bytes.Equal(plain, testImportResponse) {
		t.Fatalf("fallback JWT harus deterministik setelah restart: %v", err)
	}
	both, err := newStudentImportResponseCrypto(testImportSnapshotKey, jwt)
	if err != nil {
		t.Fatal(err)
	}
	snapshotOnly, err := newStudentImportResponseCrypto(testImportSnapshotKey, "")
	if err != nil {
		t.Fatal(err)
	}
	if both.keyID != snapshotOnly.keyID {
		t.Fatal("SNAPSHOT_ENCRYPTION_KEY harus diprioritaskan bila kedua secret tersedia")
	}
	for _, tc := range []struct{ snapshot, jwt string }{{"bad", ""}, {"", "short"}} {
		if _, err := newStudentImportResponseCrypto(tc.snapshot, tc.jwt); err == nil {
			t.Fatal("konfigurasi key lemah harus ditolak")
		}
	}
}

func TestStudentImportMigrationAdditiveEncryptedRLS(t *testing.T) {
	migration, ok := db.EmbeddedMigrations()["0016_student_import_idempotency.up.sql"]
	if !ok {
		t.Fatal("migration 0016 tidak ter-embed")
	}
	lines := strings.Split(migration, "\n")
	kept := lines[:0]
	for _, line := range lines {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			kept = append(kept, line)
		}
	}
	upper := strings.ToUpper(strings.Join(kept, "\n"))
	for _, forbidden := range []string{"RESPONSE_JSON", "TEMP_PASSWORD", "DROP TABLE", "GRANT ", "REVOKE "} {
		if strings.Contains(upper, forbidden) {
			t.Errorf("migration memuat kontrol terlarang/plaintext %q", forbidden)
		}
	}
	for _, wanted := range []string{
		"PRIMARY KEY (TENANT_ID, USER_ID, IDEMPOTENCY_KEY)",
		"RESPONSE_CIPHERTEXT", "RESPONSE_NONCE", "KEY_ID", "STATUS IN ('PROCESSING', 'COMPLETE', 'EXPIRED')",
		"OCTET_LENGTH(RESPONSE_NONCE) = 12", "IDX_STUDENT_IMPORT_IDEMPOTENCY_CLEANUP",
		"ENABLE ROW LEVEL SECURITY",
	} {
		if !strings.Contains(upper, wanted) {
			t.Errorf("migration tidak memuat %q", wanted)
		}
	}
	if got := strings.Count(upper, "CURRENT_SETTING('APP.TENANT_ID', TRUE)"); got != 2 {
		t.Fatalf("tenant scope harus ada pada USING+WITH CHECK, got %d", got)
	}
	if got := strings.Count(upper, "CURRENT_SETTING('APP.USER_ID', TRUE)"); got != 2 {
		t.Fatalf("user scope harus ada pada USING+WITH CHECK, got %d", got)
	}
	comments := strings.ToUpper(migration)
	for _, wanted := range []string{"24 JAM", "7 HARI", "CLEANUP ADMIN", "SKIP LOCKED", "UUID BARU", "TIDAK LAGI MENGENALI KEY LAMA"} {
		if !strings.Contains(comments, wanted) {
			t.Errorf("retensi/cleanup tidak didokumentasikan: %s", wanted)
		}
	}
}

func TestStudentImportPrepareTimeoutCanRetrySameClaim(t *testing.T) {
	store := newFakeImportStore()
	crypto := testImportCrypto(t)
	scope := testImportScope()
	_, _, err := runStudentImportIdempotency(
		context.Background(), store.runTx, crypto, scope, studentImportResponseRetention,
		func(context.Context) error { return context.DeadlineExceeded },
		func(context.Context, pgx.Tx) ([]byte, error) {
			t.Fatal("finalize tidak boleh berjalan setelah prepare timeout")
			return nil, nil
		},
	)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout prepare harus dipertahankan: %v", err)
	}
	effects, record := store.snapshot()
	if effects != 0 || record == nil || record.Status != "processing" {
		t.Fatalf("claim setelah timeout tidak aman: effects=%d record=%+v", effects, record)
	}
	body, replayed, err := runStudentImportIdempotency(
		context.Background(), store.runTx, crypto, scope, studentImportResponseRetention,
		func(context.Context) error { return nil },
		func(_ context.Context, tx pgx.Tx) ([]byte, error) {
			tx.(*fakeImportTx).recordEffect()
			return testImportResponse, nil
		},
	)
	if err != nil || replayed || !bytes.Equal(body, testImportResponse) {
		t.Fatalf("retry setelah timeout gagal: replay=%v err=%v", replayed, err)
	}
	effects, _ = store.snapshot()
	if effects != 1 {
		t.Fatalf("retry setelah timeout harus satu efek, got %d", effects)
	}
}

func TestStudentImportExpiredAndDecryptFailureNeverFallbackToNewImport(t *testing.T) {
	for _, tc := range []struct {
		name     string
		rotate   bool
		tamper   bool
		expire   bool
		wantCode string
	}{
		{name: "expired", expire: true, wantCode: "IDEMPOTENCY_EXPIRED"},
		{name: "tamper", tamper: true, wantCode: "IDEMPOTENCY_DECRYPT_FAILED"},
		{name: "rotation", rotate: true, wantCode: "IDEMPOTENCY_KEY_ROTATED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newFakeImportStore()
			crypto := testImportCrypto(t)
			scope := testImportScope()
			_, _, err := runStudentImportIdempotency(context.Background(), store.runTx, crypto, scope, studentImportResponseRetention,
				func(context.Context) error { return nil },
				func(_ context.Context, tx pgx.Tx) ([]byte, error) {
					tx.(*fakeImportTx).recordEffect()
					return testImportResponse, nil
				})
			if err != nil {
				t.Fatal(err)
			}
			store.mu.Lock()
			record := store.records[fakeImportKey(scope)]
			if tc.expire {
				record.Status = "expired"
				record.Ciphertext = nil
				record.Nonce = nil
				record.KeyID = ""
			}
			if tc.tamper {
				record.Ciphertext[len(record.Ciphertext)-1] ^= 0x40
			}
			store.mu.Unlock()
			if tc.rotate {
				crypto, err = newStudentImportResponseCrypto("1f1e1d1c1b1a191817161514131211100f0e0d0c0b0a09080706050403020100", "")
				if err != nil {
					t.Fatal(err)
				}
			}
			_, _, err = runStudentImportIdempotency(context.Background(), store.runTx, crypto, scope, studentImportResponseRetention,
				func(context.Context) error { return nil },
				func(_ context.Context, tx pgx.Tx) ([]byte, error) {
					tx.(*fakeImportTx).recordEffect()
					return testImportResponse, nil
				})
			if got := testImportAPIError(t, err).Code; got != tc.wantCode {
				t.Fatalf("error code=%s want=%s (err=%v)", got, tc.wantCode, err)
			}
			effects, _ := store.snapshot()
			if effects != 1 {
				t.Fatalf("fail closed membuat import baru: effects=%d", effects)
			}
		})
	}
}

// ---------- Cleanup Admin fake ----------

type fakeImportAdminTx struct {
	pgx.Tx
	calls      []string
	args       [][]any
	failAt     int
	committed  bool
	rolledBack bool
}

func (tx *fakeImportAdminTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tx.calls = append(tx.calls, sql)
	tx.args = append(tx.args, append([]any(nil), args...))
	if tx.failAt == len(tx.calls) {
		return pgconn.CommandTag{}, errors.New("injected cleanup error")
	}
	if len(tx.calls) == 1 {
		return pgconn.NewCommandTag("UPDATE 3"), nil
	}
	return pgconn.NewCommandTag("DELETE 2"), nil
}
func (tx *fakeImportAdminTx) Commit(context.Context) error   { tx.committed = true; return nil }
func (tx *fakeImportAdminTx) Rollback(context.Context) error { tx.rolledBack = true; return nil }

type fakeImportAdmin struct{ tx *fakeImportAdminTx }

func (admin fakeImportAdmin) Begin(context.Context) (pgx.Tx, error) { return admin.tx, nil }

func TestCleanupStudentImportIdempotencyAdminRetention(t *testing.T) {
	tx := &fakeImportAdminTx{}
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	affected, err := CleanupExpiredStudentImportIdempotency(context.Background(), fakeImportAdmin{tx: tx}, now)
	if err != nil || affected != 5 || !tx.committed {
		t.Fatalf("cleanup tidak commit/affected salah: affected=%d err=%v committed=%v", affected, err, tx.committed)
	}
	if len(tx.calls) != 2 {
		t.Fatalf("cleanup harus expire lalu delete dalam satu transaksi: %d", len(tx.calls))
	}
	first := strings.ToUpper(tx.calls[0])
	for _, wanted := range []string{"STATUS='EXPIRED'", "RESPONSE_CIPHERTEXT=NULL", "RESPONSE_NONCE=NULL", "KEY_ID=NULL", "FOR UPDATE SKIP LOCKED"} {
		if !strings.Contains(first, wanted) {
			t.Errorf("cleanup ciphertext tidak memuat %q", wanted)
		}
	}
	if !strings.Contains(first, "EXPIRES_AT=$1::TIMESTAMPTZ+($3::DOUBLE PRECISION * INTERVAL '1 SECOND')") || strings.Contains(first, "CREATED_AT=") {
		t.Errorf("transisi complete->expired harus now+retensi tanpa mengubah created_at: %s", first)
	}
	second := strings.ToUpper(tx.calls[1])
	for _, wanted := range []string{"DELETE FROM STUDENT_IMPORT_IDEMPOTENCY", "STATUS IN ('PROCESSING','EXPIRED')", "FOR UPDATE SKIP LOCKED"} {
		if !strings.Contains(second, wanted) {
			t.Errorf("cleanup delete tidak memuat %q", wanted)
		}
	}
	if len(tx.args[0]) != 3 || tx.args[0][0] != now || tx.args[0][1] != studentImportCleanupBatchSize || tx.args[0][2] != studentImportTombstoneRetention.Seconds() {
		t.Fatalf("argumen retensi/batch salah: %#v", tx.args[0])
	}

	failing := &fakeImportAdminTx{failAt: 2}
	if _, err := CleanupExpiredStudentImportIdempotency(context.Background(), fakeImportAdmin{tx: failing}, now); err == nil || failing.committed || !failing.rolledBack {
		t.Fatalf("error cleanup harus rollback: err=%v committed=%v rollback=%v", err, failing.committed, failing.rolledBack)
	}
}
