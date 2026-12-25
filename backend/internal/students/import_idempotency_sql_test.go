package students

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type importSQLCall struct {
	sql  string
	args []any
}

type importSQLRow struct{ scan func(...any) error }

func (row importSQLRow) Scan(dest ...any) error {
	if row.scan == nil {
		return pgx.ErrNoRows
	}
	return row.scan(dest...)
}

type importSQLTx struct {
	pgx.Tx
	execs   []importSQLCall
	queries []importSQLCall
	row     importSQLRow
	tag     string
}

func (tx *importSQLTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tx.execs = append(tx.execs, importSQLCall{sql: sql, args: append([]any(nil), args...)})
	if tx.tag == "" {
		tx.tag = "UPDATE 1"
	}
	return pgconn.NewCommandTag(tx.tag), nil
}

func (tx *importSQLTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	tx.queries = append(tx.queries, importSQLCall{sql: sql, args: append([]any(nil), args...)})
	return tx.row
}

func TestStudentImportPostgresAdapterClaimLoadComplete(t *testing.T) {
	scope := testImportScope()
	fake := &importSQLTx{}
	tx := &studentImportPostgresTx{Tx: fake}
	if err := tx.Claim(context.Background(), scope, studentImportResponseRetention); err != nil {
		t.Fatal(err)
	}
	if len(fake.execs) != 2 {
		t.Fatalf("claim harus lock tenant lalu satu INSERT: %d", len(fake.execs))
	}
	lock := fake.execs[0]
	if !strings.Contains(lock.sql, "FROM tenants") || !strings.Contains(lock.sql, "FOR UPDATE") ||
		len(lock.args) != 1 || lock.args[0] != scope.TenantID {
		t.Fatalf("claim harus mengunci tenant lebih dulu: %+v", lock)
	}
	claim := fake.execs[1]
	for _, wanted := range []string{"INSERT INTO student_import_idempotency", "ON CONFLICT (tenant_id,user_id,idempotency_key) DO NOTHING", "'processing'"} {
		if !strings.Contains(claim.sql, wanted) {
			t.Errorf("claim tidak memuat %q: %s", wanted, claim.sql)
		}
	}
	if len(claim.args) != 5 || claim.args[0] != scope.TenantID || claim.args[1] != scope.UserID || claim.args[2] != scope.Key ||
		!bytes.Equal(claim.args[3].([]byte), scope.RequestHash[:]) || claim.args[4] != studentImportResponseRetention.Seconds() {
		t.Fatalf("argumen claim tidak ter-scope: %#v", claim.args)
	}

	fake.row = importSQLRow{scan: func(dest ...any) error {
		*(dest[0].(*string)) = scope.TenantID
		*(dest[1].(*string)) = scope.UserID
		*(dest[2].(*string)) = scope.Key
		*(dest[3].(*[]byte)) = append([]byte(nil), scope.RequestHash[:]...)
		*(dest[4].(*string)) = "processing"
		*(dest[5].(*[]byte)) = []byte{}
		*(dest[6].(*[]byte)) = []byte{}
		*(dest[7].(*string)) = ""
		return nil
	}}
	record, err := tx.Load(context.Background(), scope)
	if err != nil || record == nil || record.Status != "processing" {
		t.Fatalf("load processing gagal: record=%+v err=%v", record, err)
	}
	if len(fake.queries) != 1 || !strings.Contains(fake.queries[0].sql, "FOR UPDATE") ||
		!strings.Contains(fake.queries[0].sql, "tenant_id=$1 AND user_id=$2 AND idempotency_key=$3") {
		t.Fatalf("load harus mengunci scope tenant+user+key: %+v", fake.queries)
	}
	if len(fake.execs) != 3 || !strings.Contains(fake.execs[2].sql, "FROM tenants") ||
		!strings.Contains(fake.execs[2].sql, "FOR UPDATE") {
		t.Fatalf("load harus mengunci tenant sebelum row idempotency: %+v", fake.execs)
	}

	sealed := studentImportSealedResponse{Ciphertext: []byte{1, 2, 3}, Nonce: make([]byte, 12), KeyID: strings.Repeat("a", 64)}
	if err := tx.Complete(context.Background(), scope, sealed, studentImportResponseRetention); err != nil {
		t.Fatal(err)
	}
	complete := fake.execs[len(fake.execs)-1]
	for _, wanted := range []string{"UPDATE student_import_idempotency", "status='complete'", "request_hash=$8 AND status='processing'"} {
		if !strings.Contains(complete.sql, wanted) {
			t.Errorf("complete tidak memuat %q: %s", wanted, complete.sql)
		}
	}
	if len(complete.args) != 8 || !bytes.Equal(complete.args[3].([]byte), sealed.Ciphertext) ||
		!bytes.Equal(complete.args[4].([]byte), sealed.Nonce) || complete.args[5] != sealed.KeyID ||
		!bytes.Equal(complete.args[7].([]byte), scope.RequestHash[:]) {
		t.Fatalf("argumen complete/envelope salah: %#v", complete.args)
	}

	fake.tag = "UPDATE 0"
	if err := tx.Complete(context.Background(), scope, sealed, studentImportResponseRetention); testImportAPIError(t, err).Code != "IDEMPOTENCY_CLAIM_LOST" {
		t.Fatalf("complete tanpa row harus fail closed: %v", err)
	}
}

func TestScopeStudentImportIdempotencyUser(t *testing.T) {
	fake := &importSQLTx{}
	if err := scopeStudentImportIdempotencyUser(context.Background(), fake, "user-1"); err != nil {
		t.Fatal(err)
	}
	if len(fake.execs) != 1 || !strings.Contains(fake.execs[0].sql, "set_config('app.user_id', $1, true)") || fake.execs[0].args[0] != "user-1" {
		t.Fatalf("user scope tidak di-set LOCAL: %+v", fake.execs)
	}
	if err := scopeStudentImportIdempotencyUser(context.Background(), fake, ""); testImportAPIError(t, err).Code != "IDEMPOTENCY_USER_REQUIRED" {
		t.Fatalf("user kosong harus fail closed: %v", err)
	}
	if len(fake.execs) != 1 {
		t.Fatal("user kosong tidak boleh mengeksekusi SQL")
	}
}

func TestStudentImportKeyValidation(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/students/import/commit", nil)
	if _, err := studentImportKey(req); testImportAPIError(t, err).Code != "IDEMPOTENCY_KEY_REQUIRED" {
		t.Fatalf("key wajib: %v", err)
	}
	req.Header.Set(studentImportIdempotencyHeader, " import-key-1 ")
	key, err := studentImportKey(req)
	if err != nil || key != "import-key-1" {
		t.Fatalf("key valid ditolak: key=%q err=%v", key, err)
	}
	req.Header.Add(studentImportIdempotencyHeader, "key-2")
	if _, err := studentImportKey(req); testImportAPIError(t, err).Code != "IDEMPOTENCY_KEY_INVALID" {
		t.Fatalf("header ganda harus ditolak: %v", err)
	}
	for _, invalid := range []string{"   ", strings.Repeat("x", maxStudentImportIdempotencyKeyBytes+1), "bad\nkey"} {
		req = httptest.NewRequest(http.MethodPost, "/students/import/commit", nil)
		req.Header.Set(studentImportIdempotencyHeader, invalid)
		if _, err := studentImportKey(req); testImportAPIError(t, err).Code != "IDEMPOTENCY_KEY_INVALID" {
			t.Errorf("key invalid diterima %q: %v", invalid, err)
		}
	}
}

func TestReadStudentImportCommitBodyRestoresAndLimits(t *testing.T) {
	payload := []byte(`{"rows":[{"name":"Budi"}]}`)
	req := httptest.NewRequest(http.MethodPost, "/students/import/commit", bytes.NewReader(payload))
	body, err := readStudentImportCommitBody(httptest.NewRecorder(), req)
	if err != nil || !bytes.Equal(body, payload) {
		t.Fatalf("body hash tidak sesuai: %v", err)
	}
	restored, err := io.ReadAll(req.Body)
	if err != nil || !bytes.Equal(restored, payload) {
		t.Fatalf("body tidak dipulihkan untuk validateReq: %q %v", restored, err)
	}

	req = httptest.NewRequest(http.MethodPost, "/students/import/commit", bytes.NewReader(make([]byte, studentImportCommitBodyMaxBytes+1)))
	if _, err := readStudentImportCommitBody(httptest.NewRecorder(), req); testImportAPIError(t, err).Code != "BODY_TOO_LARGE" {
		t.Fatalf("batas body harus dipertahankan: %v", err)
	}
}

func TestWriteStudentImportResponseReplayHeader(t *testing.T) {
	recorder := httptest.NewRecorder()
	writeStudentImportResponse(recorder, testImportResponse, true)
	if recorder.Code != http.StatusOK || recorder.Header().Get("Idempotency-Replayed") != "true" || recorder.Body.String() != string(testImportResponse)+"\n" {
		t.Fatalf("response replay berubah: code=%d header=%v body=%q", recorder.Code, recorder.Header(), recorder.Body.String())
	}
	recorder = httptest.NewRecorder()
	writeStudentImportResponse(recorder, testImportResponse, false)
	if recorder.Header().Get("Idempotency-Replayed") != "" {
		t.Fatal("original response tidak boleh ditandai replay")
	}
}

func TestExecuteStudentImportTxRejectsCredentialMismatchBeforeQuery(t *testing.T) {
	fake := &importSQLTx{}
	_, err := executeStudentImportTx(context.Background(), fake, "tenant", "actor", 10, classAccess{}, []importCommitRow{{Name: "Budi"}}, 0, nil)
	if testImportAPIError(t, err).Code != "IMPORT_CREDENTIAL_INVALID" {
		t.Fatalf("credential mismatch harus fail closed: %v", err)
	}
	if len(fake.queries) != 0 || len(fake.execs) != 0 {
		t.Fatal("credential mismatch tidak boleh menyentuh efek import")
	}
}

func TestRunStudentImportIdempotencyValidatesScope(t *testing.T) {
	store := newFakeImportStore()
	crypto := testImportCrypto(t)
	scope := testImportScope()
	scope.UserID = ""
	_, _, err := runStudentImportIdempotency(context.Background(), store.runTx, crypto, scope, studentImportResponseRetention,
		func(context.Context) error { return nil }, func(context.Context, pgx.Tx) ([]byte, error) { return testImportResponse, nil })
	if testImportAPIError(t, err).Code != "IDEMPOTENCY_USER_REQUIRED" {
		t.Fatalf("scope kosong harus ditolak: %v", err)
	}
}
