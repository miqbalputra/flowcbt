package exams

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/app"
	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/config"
	"flowcbt/backend/internal/ctxinfo"
	"flowcbt/backend/internal/db"
	"flowcbt/backend/internal/httpx"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	followupAttemptID    = "11111111-1111-4111-8111-111111111111"
	followupStudentID    = "22222222-2222-4222-8222-222222222222"
	followupOtherSID     = "33333333-3333-4333-8333-333333333333"
	followupOtherAttempt = "44444444-4444-4444-8444-444444444444"
	followupTenantID     = "55555555-5555-4555-8555-555555555555"
	followupUserID       = "66666666-6666-4666-8666-666666666666"
	followupExamID       = "77777777-7777-4777-8777-777777777777"
)

func followupAPIError(t *testing.T, err error) *httpx.APIError {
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

type followupExecCall struct {
	sql  string
	args []any
}

type followupFakeTx struct {
	pgx.Tx
	execs    []followupExecCall
	queryRow func(sql string, args ...any) pgx.Row
}

func (tx *followupFakeTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tx.execs = append(tx.execs, followupExecCall{sql: sql, args: append([]any(nil), args...)})
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func (tx *followupFakeTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	if tx.queryRow != nil {
		return tx.queryRow(sql, args...)
	}
	return followupFakeRow{}
}

type followupFakeRow struct {
	scan func(dest ...any) error
}

func (r followupFakeRow) Scan(dest ...any) error {
	if r.scan != nil {
		return r.scan(dest...)
	}
	return pgx.ErrNoRows
}

func TestFollowupIdempotencyKeyAndRawBody(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/exams", strings.NewReader(`{"name":"A"}`))
	wizardKey := "exam-create-" + strings.Repeat("k", 200)
	req.Header.Set(examIdempotencyHeader, wizardKey)
	key, err := examCreateKey(req)
	if err != nil || key != wizardKey {
		t.Fatalf("wizard key harus diterima: key=%q err=%v", key, err)
	}
	body, err := readExamCreateBody(httptest.NewRecorder(), req)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := io.ReadAll(req.Body)
	if err != nil || !bytes.Equal(body, restored) {
		t.Fatalf("body harus tetap dapat didecode: %q, %q, %v", body, restored, err)
	}
	if sha256.Sum256(body) == sha256.Sum256([]byte(`{"name":"B"}`)) {
		t.Fatal("payload berbeda menghasilkan hash sama")
	}

	req.Header.Set(examIdempotencyHeader, strings.Repeat("x", maxExamIdempotencyKeyBytes+1))
	if _, err := examCreateKey(req); followupAPIError(t, err).Code != "IDEMPOTENCY_KEY_INVALID" {
		t.Fatalf("key terlalu panjang harus ditolak: %v", err)
	}
	req.Header.Set(examIdempotencyHeader, "   ")
	if _, err := examCreateKey(req); followupAPIError(t, err).Code != "IDEMPOTENCY_KEY_INVALID" {
		t.Fatalf("blank key harus ditolak: %v", err)
	}
	req.Header.Del(examIdempotencyHeader)
	if key, err := examCreateKey(req); err != nil || key != "" {
		t.Fatalf("header opsional untuk kompatibilitas: key=%q err=%v", key, err)
	}
}

func TestFollowupIdempotencyReplayAndStore(t *testing.T) {
	hash := sha256.Sum256([]byte(`{"name":"A"}`))
	otherHash := sha256.Sum256([]byte(`{"name":"B"}`))
	rec := &examCreateIdempotencyRecord{UserID: followupUserID, RequestHash: hash[:], Response: json.RawMessage(`{"data":{"id":"exam"}}`), StatusCode: 201, ExamID: followupExamID}
	if err := validateExamCreateReplay(rec, followupUserID, hash); err != nil {
		t.Fatalf("replay sah ditolak: %v", err)
	}
	if err := validateExamCreateReplay(rec, followupUserID, otherHash); followupAPIError(t, err).Code != "IDEMPOTENCY_CONFLICT" {
		t.Fatalf("payload berbeda harus conflict: %v", err)
	}
	if err := validateExamCreateReplay(rec, followupOtherSID, hash); followupAPIError(t, err).Code != "IDEMPOTENCY_KEY_REUSE" {
		t.Fatalf("reuse lintas user harus ditolak: %v", err)
	}

	tx := &followupFakeTx{}
	response := []byte(`{"data":{"id":"` + followupExamID + `","name":"A","token":"SECRET-TOKEN"}}`)
	rr := httptest.NewRecorder()
	writeExamCreateResponse(rr, 201, response)
	if rr.Code != 201 || rr.Body.String() != string(response)+"\n" {
		t.Fatalf("respons replay tidak sama: code=%d body=%q", rr.Code, rr.Body.String())
	}
	if err := storeExamCreateIdempotency(context.Background(), tx, followupTenantID, "exam-create-key", followupUserID, hash, response, 201, followupExamID); err != nil {
		t.Fatal(err)
	}
	if len(tx.execs) != 1 {
		t.Fatalf("store harus satu INSERT atomik, got %d", len(tx.execs))
	}
	call := tx.execs[0]
	for _, wanted := range []string{"INSERT INTO exam_create_idempotency", "idempotency_key", "request_hash", "response_json"} {
		if !strings.Contains(call.sql, wanted) {
			t.Errorf("SQL store tidak memuat %q: %s", wanted, call.sql)
		}
	}
	if len(call.args) != 7 || call.args[0] != followupTenantID || call.args[1] != "exam-create-key" || call.args[2] != followupUserID || call.args[6] != followupExamID {
		t.Fatalf("argumen key/tenant/user/exam tidak lengkap: %#v", call.args)
	}
	storedResponse := call.args[4].([]byte)
	if !bytes.Equal(call.args[3].([]byte), hash[:]) || call.args[5] != 201 {
		t.Fatalf("hash/status tidak disimpan: %#v", call.args)
	}
	if bytes.Contains(storedResponse, []byte("SECRET-TOKEN")) || bytes.Contains(storedResponse, []byte(`"token"`)) {
		t.Fatalf("token tidak boleh dipersist dalam response_json: %s", storedResponse)
	}
	var stored struct {
		Data struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"data"`
	}
	if err := json.Unmarshal(storedResponse, &stored); err != nil || stored.Data.ID != followupExamID || stored.Data.Name != "A" {
		t.Fatalf("respons non-token harus tetap tersimpan: %s, %+v, %v", storedResponse, stored, err)
	}
}

func TestFollowupIdempotencyLoadAndAdvisoryLocks(t *testing.T) {
	hash := sha256.Sum256([]byte("payload"))
	tx := &followupFakeTx{}
	tx.queryRow = func(sql string, args ...any) pgx.Row {
		if !strings.Contains(sql, "FOR UPDATE") || !strings.Contains(sql, "user_id=$2") ||
			len(args) != 3 || args[0] != followupTenantID || args[1] != followupUserID || args[2] != "key" {
			t.Errorf("lookup tidak mengunci scope tenant+user+key: %s %#v", sql, args)
		}
		return followupFakeRow{scan: func(dest ...any) error {
			*(dest[0].(*string)) = followupUserID
			*(dest[1].(*[]byte)) = hash[:]
			*(dest[2].(*json.RawMessage)) = json.RawMessage(`{"data":{}}`)
			*(dest[3].(*int)) = 201
			*(dest[4].(*string)) = followupExamID
			return nil
		}}
	}
	rec, err := loadExamCreateIdempotency(context.Background(), tx, followupTenantID, followupUserID, "key")
	if err != nil || rec == nil || rec.UserID != followupUserID || rec.ExamID != followupExamID || rec.StatusCode != 201 {
		t.Fatalf("record replay tidak terbaca: %+v, %v", rec, err)
	}

	lockTx := &followupFakeTx{}
	if err := lockExamCreateIdempotency(context.Background(), lockTx, followupTenantID, "key"); err != nil {
		t.Fatal(err)
	}
	if err := lockStudentExamStart(context.Background(), lockTx, followupTenantID, followupExamID, followupStudentID); err != nil {
		t.Fatal(err)
	}
	if len(lockTx.execs) != 2 {
		t.Fatalf("dua advisory lock diharapkan: %d", len(lockTx.execs))
	}
	for _, call := range lockTx.execs {
		if !strings.Contains(call.sql, "pg_advisory_xact_lock") {
			t.Errorf("lock harus transaction-scoped: %s", call.sql)
		}
	}
	if lockTx.execs[0].args[0] != followupTenantID || lockTx.execs[0].args[1] != advisoryLockNamespace("exam-create", "key") ||
		lockTx.execs[1].args[0] != followupTenantID || lockTx.execs[1].args[1] != advisoryLockNamespace("student-start", followupExamID, followupStudentID) {
		t.Fatalf("tenant/namespace lock tidak terikat resource: %#v", lockTx.execs)
	}
}

func TestFollowupAttemptConflictMapping(t *testing.T) {
	for _, tc := range []struct {
		constraint string
		code       string
	}{
		{constraint: activeAttemptUniqueIndex, code: "ATTEMPT_ACTIVE_CONFLICT"},
		{constraint: attemptNumberUniqueIndex, code: "ATTEMPT_CONFLICT"},
	} {
		err := examDBError(&pgconn.PgError{Code: "23505", ConstraintName: tc.constraint})
		apiErr := followupAPIError(t, err)
		if apiErr.Status != http.StatusConflict || apiErr.Code != tc.code {
			t.Errorf("constraint %s: status=%d code=%s", tc.constraint, apiErr.Status, apiErr.Code)
		}
	}
}

func TestFollowupResumeStatus(t *testing.T) {
	if err := resumeAttemptStatusError("in_progress"); err != nil {
		t.Fatalf("in_progress harus resume: %v", err)
	}
	if err := resumeAttemptStatusError("pending_sync"); followupAPIError(t, err).Code != "ATTEMPT_PENDING_SYNC" {
		t.Fatalf("pending_sync harus 409: %v", err)
	}
	if err := resumeAttemptStatusError("submitted"); followupAPIError(t, err).Code != "ATTEMPT_ACTIVE_CONFLICT" {
		t.Fatalf("status final tidak boleh diresume: %v", err)
	}
}

func followupRequest(role, typ, sid, cookie string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	claims := &auth.Claims{Role: role, Typ: typ, SID: sid, TenantID: followupTenantID, UserID: followupUserID}
	req = req.WithContext(ctxinfo.WithClaims(req.Context(), claims))
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: deviceCookieName, Value: cookie})
	}
	return req
}

func TestFollowupOwnershipRejectsCookieFallback(t *testing.T) {
	token, err := newBoundDeviceToken(followupAttemptID, followupStudentID)
	if err != nil {
		t.Fatal(err)
	}
	attempt := &attemptRecord{ID: followupAttemptID, StudentID: followupStudentID, DeviceToken: token}
	if err := ensureAttemptOwned(attempt, followupRequest("student", "student", followupStudentID, "")); err != nil {
		t.Fatalf("SID pemilik tanpa cookie harus tetap bisa akses: %v", err)
	}
	if err := ensureAttemptOwned(attempt, followupRequest("student", "student", followupStudentID, token)); err != nil {
		t.Fatalf("cookie bound yang cocok harus diterima sebagai faktor tambahan: %v", err)
	}

	otherToken, err := newBoundDeviceToken(followupOtherAttempt, followupStudentID)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		role   string
		typ    string
		sid    string
		cookie string
	}{
		{name: "cookie pemilik tidak menggantikan SID lain", role: "student", typ: "student", sid: followupOtherSID, cookie: token},
		{name: "cookie tanpa SID", role: "student", typ: "student", sid: "", cookie: token},
		{name: "staf tidak lewat loader siswa", role: "owner", typ: "staff", sid: followupStudentID, cookie: token},
		{name: "binding attempt lain", role: "student", typ: "student", sid: followupStudentID, cookie: otherToken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := ensureAttemptOwned(attempt, followupRequest(tc.role, tc.typ, tc.sid, tc.cookie)); followupAPIError(t, err).Status != http.StatusNotFound {
				t.Fatalf("akses harus 404: %v", err)
			}
		})
	}

	wrongNonce := followupAttemptID + "." + followupStudentID + "." + followupOtherAttempt
	if err := ensureAttemptOwned(attempt, followupRequest("student", "student", followupStudentID, wrongNonce)); followupAPIError(t, err).Status != http.StatusNotFound {
		t.Fatalf("nonce berbeda harus ditolak: %v", err)
	}
	// Cookie legacy tidak lagi menjadi faktor, tetapi juga tidak mencabut akses
	// JWT yang sah; cookie tersebut tidak pernah menjadi fallback identitas.
	if err := ensureAttemptOwned(attempt, followupRequest("student", "student", followupStudentID, "legacy-cookie")); err != nil {
		t.Fatalf("cookie legacy tidak boleh membatalkan JWT sah: %v", err)
	}
}

func TestFollowupUUIDFormat(t *testing.T) {
	raw := make([]byte, 16)
	for i := range raw {
		raw[i] = byte(i)
	}
	if got, want := formatUUID(raw), "00010203-0405-0607-0809-0a0b0c0d0e0f"; got != want {
		t.Fatalf("formatUUID=%q, want %q", got, want)
	}
	generated, err := newUUID()
	if err != nil || len(generated) != 36 || !uuidRe.MatchString(generated) {
		t.Fatalf("UUID generated tidak valid: %q (%d), %v", generated, len(generated), err)
	}
}

func TestFollowupDeviceCookieBindingAndAttributes(t *testing.T) {
	token, err := newBoundDeviceToken(followupAttemptID, followupStudentID)
	if err != nil {
		t.Fatal(err)
	}
	second, err := newBoundDeviceToken(followupAttemptID, followupStudentID)
	if err != nil {
		t.Fatal(err)
	}
	if token == second || !validDeviceTokenForAttempt(token, followupAttemptID, followupStudentID) || validDeviceTokenForAttempt(token, followupOtherAttempt, followupStudentID) {
		t.Fatalf("binding token tidak unik/spesifik: %q %q", token, second)
	}

	now := time.Date(2026, 6, 7, 8, 9, 10, 0, time.UTC)
	deadline := now.Add(2 * time.Hour)
	rr := httptest.NewRecorder()
	setDeviceCookie(rr, token, &deadline, now)
	cookies := rr.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookie count=%d", len(cookies))
	}
	cookie := cookies[0]
	if cookie.Value != token || !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode || cookie.Path != "/api/v1" || cookie.MaxAge != 7200 || !cookie.Expires.Equal(deadline) {
		t.Fatalf("atribut cookie tidak aman/terbatas: %+v", cookie)
	}
}

func TestFollowupResumeRotatesLegacyBinding(t *testing.T) {
	foreign, err := newBoundDeviceToken(followupOtherAttempt, followupOtherSID)
	if err != nil {
		t.Fatal(err)
	}
	req := followupRequest("student", "student", followupStudentID, foreign)
	attempt := &attemptRecord{ID: followupAttemptID, StudentID: followupStudentID, DeviceToken: "legacy"}
	tx := &followupFakeTx{}
	rr := httptest.NewRecorder()
	if err := ensureDeviceCookie(tx, followupTenantID, attempt, req, rr, nil); err != nil {
		t.Fatal(err)
	}
	if len(tx.execs) != 1 || !validDeviceTokenForAttempt(attempt.DeviceToken, followupAttemptID, followupStudentID) || attempt.DeviceToken == foreign {
		t.Fatalf("legacy token harus dirotasi terikat: token=%q execs=%#v", attempt.DeviceToken, tx.execs)
	}
	args := tx.execs[0].args
	if len(args) != 4 || args[0] != followupAttemptID || args[2] != followupStudentID || args[3] != followupTenantID {
		t.Fatalf("UPDATE binding harus scoped attempt+SID+tenant: %#v", args)
	}
	cookies := rr.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Value != attempt.DeviceToken || !cookies[0].Secure {
		t.Fatalf("cookie hasil rotasi tidak terikat/aman: %+v", cookies)
	}
}

func TestFollowupMigrationsAreEmbeddedAndCompatible(t *testing.T) {
	migrations := db.EmbeddedMigrations()
	idempotency, ok := migrations["0011_exam_create_idempotency.up.sql"]
	if !ok {
		t.Fatal("migrasi idempotensi tidak ter-embed")
	}
	upper := strings.ToUpper(idempotency)
	for _, wanted := range []string{
		"CREATE TABLE IF NOT EXISTS EXAM_CREATE_IDEMPOTENCY",
		"PRIMARY KEY (TENANT_ID, IDEMPOTENCY_KEY)",
		"USER_ID UUID NOT NULL",
		"REQUEST_HASH BYTEA NOT NULL",
		"RESPONSE_JSON JSONB NOT NULL",
		"EXAM_CREATE_IDEMPOTENCY_RESPONSE_NO_TOKEN",
		"ENABLE ROW LEVEL SECURITY",
		"CURRENT_SETTING('APP.USER_ID', TRUE)",
		"WITH CHECK",
		"REVOKE DELETE",
	} {
		if !strings.Contains(upper, wanted) {
			t.Errorf("migrasi idempotensi tidak memuat %q", wanted)
		}
	}

	active, ok := migrations["0012_student_attempt_active_guard.up.sql"]
	if !ok {
		t.Fatal("migrasi active attempt tidak ter-embed")
	}
	upper = strings.ToUpper(active)
	for _, wanted := range []string{
		"LOCK TABLE ATTEMPTS IN SHARE ROW EXCLUSIVE MODE",
		"RAISE EXCEPTION",
		"REMEDIATION MANUAL",
		"HAVING COUNT(*) > 1",
		"CREATE UNIQUE INDEX IF NOT EXISTS IDX_ATTEMPTS_ACTIVE_STUDENT_EXAM",
		"ON ATTEMPTS (EXAM_ID, STUDENT_ID)",
		"STATUS IN ('IN_PROGRESS', 'PENDING_SYNC')",
	} {
		if !strings.Contains(upper, wanted) {
			t.Errorf("migrasi attempt tidak memuat %q", wanted)
		}
	}
	for _, forbidden := range []string{
		"DROP TABLE", "DELETE FROM ATTEMPTS", "UPDATE ATTEMPTS", "SET STATUS", "ROW_NUMBER() OVER",
	} {
		if strings.Contains(upper, forbidden) {
			t.Errorf("migrasi merusak kompatibilitas data: %s", forbidden)
		}
	}
}

func followupRouteToken(t *testing.T, secret, role, typ string) string {
	t.Helper()
	token, err := auth.SignAccessToken(secret, &auth.Claims{
		UserID: followupUserID, TenantID: followupTenantID, SID: followupStudentID,
		Role: role, Typ: typ,
	}, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func TestFollowupStaffCannotUseStudentAttemptAlias(t *testing.T) {
	const secret = "followup-route-secret"
	a := app.New(&config.Config{JWTSecret: secret}, nil)
	router := chi.NewRouter()
	Init(a).Routes(router)

	req := httptest.NewRequest(http.MethodGet, "/attempts/"+followupAttemptID+"/result", nil)
	req.Header.Set("Authorization", "Bearer "+followupRouteToken(t, secret, "owner", "staff"))
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("staf pada alias siswa harus 403, got %d: %s", rr.Code, rr.Body.String())
	}

	// Route staf yang berwenang tetap mounted; UUID invalid memberi 404 sebelum
	// handler menyentuh DB nil pada unit test ini.
	req = httptest.NewRequest(http.MethodGet, "/attempts/bukan-uuid/grading", nil)
	req.Header.Set("Authorization", "Bearer "+followupRouteToken(t, secret, "owner", "staff"))
	rr = httptest.NewRecorder()
	router.ServeHTTP(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("route staf terotorisasi harus tetap aktif, got %d: %s", rr.Code, rr.Body.String())
	}
}
