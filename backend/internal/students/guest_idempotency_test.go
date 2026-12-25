package students

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/db"
	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type guestIdempotencyStudent struct {
	id          string
	tenantID    string
	examID      string
	code        string
	name        string
	gender      string
	classLabel  string
	key         string
	requestHash []byte
	isGuest     bool
	status      string
	merged      bool
}

type guestIdempotencyStore struct {
	mu                 sync.Mutex
	exams              map[string]guestExamAuthorization
	students           map[string]*guestIdempotencyStudent
	participants       map[string]string
	directAssignments  map[string]bool
	restricted         bool
	studentInserts     int
	participantInserts int
}

type guestIdempotencyTx struct {
	pgx.Tx
	store   *guestIdempotencyStore
	locked  bool
	queries []string
}

func guestExamMapKey(code, token string) string {
	return strings.ToLower(strings.TrimSpace(code)) + "|" + strings.ToLower(strings.TrimSpace(token))
}

func guestParticipantMapKey(examID, studentID string) string { return examID + "|" + studentID }

func guestStudentScopeKey(tenantID, examID, key string) string {
	return tenantID + "|" + examID + "|" + key
}

func newGuestIdempotencyStore() *guestIdempotencyStore {
	exam := activeGuestExamAuthorization()
	return &guestIdempotencyStore{
		exams:             map[string]guestExamAuthorization{guestExamMapKey("CODE", "TOKEN"): exam},
		students:          map[string]*guestIdempotencyStudent{},
		participants:      map[string]string{},
		directAssignments: map[string]bool{},
	}
}

func guestIdempotencyTestRequest() guestEnrollmentRequest {
	return guestEnrollmentRequest{
		Key: "11111111-1111-4111-8111-111111111111", ExamCode: "CODE", Token: "TOKEN",
		Name: "Tamu", Gender: "L", ClassLabel: "X-1",
	}
}

func guestIdempotencyTestSecret() string { return "0123456789abcdef0123456789abcdef" }

func (s *guestIdempotencyStore) run(secret string, req guestEnrollmentRequest) (guestEnrollment, error) {
	tx := &guestIdempotencyTx{store: s}
	enrollment, err := createIdempotentGuestEnrollmentTx(context.Background(), tx, secret, req)
	if tx.locked {
		s.mu.Unlock()
	}
	return enrollment, err
}

func (tx *guestIdempotencyTx) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	upper := strings.ToUpper(query)
	tx.queries = append(tx.queries, query)
	if strings.Contains(upper, "FROM EXAMS E") && strings.Contains(upper, "FOR SHARE OF E, T") {
		tx.store.mu.Lock()
		exam, ok := tx.store.exams[guestExamMapKey(args[0].(string), args[1].(string))]
		tx.store.mu.Unlock()
		if !ok {
			return guestAuthorizationFakeRow(exam, pgx.ErrNoRows)
		}
		return guestAuthorizationFakeRow(exam, nil)
	}
	if strings.Contains(upper, "EXAM_PARTICIPANTS EP") && strings.Contains(upper, "TARGET_TYPE='STUDENT'") && len(args) == 2 {
		if !tx.locked {
			return guestAssignmentFakeRow{scan: func(...any) error { return fmt.Errorf("examaccess replay sebelum student lock") }}
		}
		examID, studentID := args[0].(string), args[1].(string)
		key := guestParticipantMapKey(examID, studentID)
		_, participant := tx.store.participants[key]
		direct := tx.store.directAssignments[key]
		restricted := tx.store.restricted || direct
		return guestAssignmentFakeRow{scan: func(dest ...any) error {
			if len(dest) != 3 {
				return fmt.Errorf("examaccess scan destination=%d", len(dest))
			}
			*(dest[0].(*bool)) = participant
			*(dest[1].(*bool)) = direct
			*(dest[2].(*bool)) = restricted
			return nil
		}}
	}
	if strings.Contains(upper, "SELECT EXISTS") && strings.Contains(upper, "FROM EXAM_ASSIGNMENTS") {
		tx.store.mu.Lock()
		restricted := tx.store.restricted
		tx.store.mu.Unlock()
		return guestAssignmentFakeRow{scan: func(dest ...any) error {
			*(dest[0].(*bool)) = restricted
			return nil
		}}
	}
	if strings.Contains(upper, "INSERT INTO STUDENTS") {
		if !tx.locked {
			tx.store.mu.Lock()
			tx.locked = true
		}
		tenantID, examID, key := args[1].(string), args[5].(string), args[6].(string)
		scope := guestStudentScopeKey(tenantID, examID, key)
		id := args[0].(string)
		code := args[2].(string)
		if tx.store.students[scope] != nil {
			return guestAssignmentFakeRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
		for _, existing := range tx.store.students {
			if existing.id == id || existing.code == code {
				return guestAssignmentFakeRow{scan: func(...any) error { return pgx.ErrNoRows }}
			}
		}
		hash := append([]byte(nil), args[7].([]byte)...)
		record := &guestIdempotencyStudent{
			id: id, tenantID: tenantID, examID: examID, code: code, name: args[3].(string), gender: args[4].(string),
			key: key, requestHash: hash, classLabel: args[8].(string), isGuest: true, status: "active",
		}
		tx.store.students[scope] = record
		tx.store.studentInserts++
		return guestAssignmentFakeRow{scan: func(dest ...any) error {
			*(dest[0].(*string)) = id
			return nil
		}}
	}
	if strings.Contains(upper, "WHERE S.GUEST_IDEMPOTENCY_KEY=$1") {
		if !tx.locked {
			tx.store.mu.Lock()
		}
		key, tenantID, examID := args[0].(string), args[1].(string), args[2].(string)
		record := tx.store.students[guestStudentScopeKey(tenantID, examID, key)]
		if record == nil && !tx.locked {
			tx.store.mu.Unlock()
			return guestAssignmentFakeRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
		tx.locked = true
		if record == nil {
			return guestAssignmentFakeRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
		hash := append([]byte(nil), record.requestHash...)
		return guestAssignmentFakeRow{scan: func(dest ...any) error {
			if len(dest) != 10 {
				return fmt.Errorf("guest replay scan destination=%d", len(dest))
			}
			*(dest[0].(*string)) = record.id
			*(dest[1].(*string)) = record.tenantID
			*(dest[2].(*string)) = record.examID
			*(dest[3].(*string)) = record.name
			*(dest[4].(*string)) = record.gender
			*(dest[5].(*bool)) = record.isGuest
			*(dest[6].(*string)) = record.status
			*(dest[7].(*bool)) = record.merged
			*(dest[8].(*[]byte)) = hash
			*(dest[9].(*string)) = record.classLabel
			return nil
		}}
	}
	if strings.Contains(upper, "FROM EXAM_PARTICIPANTS") && strings.Contains(upper, "FOR UPDATE") {
		if !tx.locked {
			return guestAssignmentFakeRow{scan: func(...any) error { return fmt.Errorf("participant lock sebelum student lock") }}
		}
		examID := args[0].(string)
		studentID := args[1].(string)
		tenantID := args[2].(string)
		participantTenant, ok := tx.store.participants[guestParticipantMapKey(examID, studentID)]
		if !ok || participantTenant != tenantID {
			return guestAssignmentFakeRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
		return guestAssignmentFakeRow{scan: func(dest ...any) error {
			*(dest[0].(*string)) = participantTenant
			return nil
		}}
	}
	return guestAssignmentFakeRow{scan: func(...any) error { return fmt.Errorf("unexpected idempotency query: %s", query) }}
}

func (tx *guestIdempotencyTx) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	upper := strings.ToUpper(query)
	if strings.Contains(upper, "LOCK TABLE EXAM_ASSIGNMENTS") {
		return pgconn.NewCommandTag("OK 0"), nil
	}
	if strings.Contains(upper, "INSERT INTO EXAM_PARTICIPANTS") {
		if !tx.locked {
			return pgconn.CommandTag{}, fmt.Errorf("participant INSERT sebelum student lock")
		}
		tenantID := args[0].(string)
		examID := args[1].(string)
		studentID := args[2].(string)
		key := guestParticipantMapKey(examID, studentID)
		if _, exists := tx.store.participants[key]; exists {
			return pgconn.NewCommandTag("INSERT 0"), nil
		}
		tx.store.participants[key] = tenantID
		tx.store.participantInserts++
		return pgconn.NewCommandTag("INSERT 1"), nil
	}
	return pgconn.CommandTag{}, fmt.Errorf("unexpected idempotency exec: %s", query)
}

func requireGuestIdempotencyError(t *testing.T, err error, code string, status int) {
	t.Helper()
	var apiErr *httpx.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != code || apiErr.Status != status {
		t.Fatalf("error=%v, mau %s HTTP %d", err, code, status)
	}
}

func TestGuestIdempotencySequentialRetryAndSecretRotation(t *testing.T) {
	store := newGuestIdempotencyStore()
	req := guestIdempotencyTestRequest()
	secret := guestIdempotencyTestSecret()
	first, err := store.run(secret, req)
	if err != nil || first.Replayed {
		t.Fatalf("initial enrollment gagal: enrollment=%+v err=%v", first, err)
	}
	expectedID, err := deriveGuestStudentID(secret, guestTestExamID, req.Key)
	if err != nil || first.StudentID != expectedID {
		t.Fatalf("student ID=%q, mau deterministic %q err=%v", first.StudentID, expectedID, err)
	}
	if store.studentInserts != 1 || store.participantInserts != 1 {
		t.Fatalf("initial write tidak tepat satu: student=%d participant=%d", store.studentInserts, store.participantInserts)
	}

	// Simulasikan response/session/cookie gagal setelah enrollment commit.
	// Retry tidak boleh bergantung pada fdev atau membutuhkan session lama.
	sessionErr := errors.New("simulated session/cookie failure after commit")
	if sessionErr == nil {
		t.Fatal("unreachable")
	}
	retry, err := store.run(secret, req)
	if err != nil || !retry.Replayed || retry.StudentID != first.StudentID || retry.TenantID != first.TenantID || retry.ExamID != first.ExamID {
		t.Fatalf("retry harus kembali ke enrollment sama: first=%+v retry=%+v err=%v", first, retry, err)
	}
	if store.studentInserts != 1 || store.participantInserts != 1 {
		t.Fatalf("retry menduplikasi write: student=%d participant=%d", store.studentInserts, store.participantInserts)
	}

	rotatedSecret := "fedcba9876543210fedcba9876543210"
	otherID, err := deriveGuestStudentID(rotatedSecret, guestTestExamID, req.Key)
	if err != nil || otherID == first.StudentID {
		t.Fatalf("test rotasi secret harus menghasilkan ID baru untuk key baru: other=%q first=%q err=%v", otherID, first.StudentID, err)
	}
	afterRotation, err := store.run(rotatedSecret, req)
	if err != nil || afterRotation.StudentID != first.StudentID || !afterRotation.Replayed {
		t.Fatalf("rotasi secret tidak boleh mengubah replay existing: %+v err=%v", afterRotation, err)
	}
	if store.studentInserts != 1 || store.participantInserts != 1 {
		t.Fatalf("rotasi secret menduplikasi enrollment: student=%d participant=%d", store.studentInserts, store.participantInserts)
	}
}

func TestGuestIdempotencyPayloadMismatchIsConflict(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*guestIdempotencyStore, *guestEnrollmentRequest)
	}{
		{name: "name", mutate: func(_ *guestIdempotencyStore, req *guestEnrollmentRequest) { req.Name = "Nama Lain" }},
		{name: "gender", mutate: func(_ *guestIdempotencyStore, req *guestEnrollmentRequest) { req.Gender = "P" }},
		{name: "class label", mutate: func(_ *guestIdempotencyStore, req *guestEnrollmentRequest) { req.ClassLabel = "X-2" }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := newGuestIdempotencyStore()
			req := guestIdempotencyTestRequest()
			if _, err := store.run(guestIdempotencyTestSecret(), req); err != nil {
				t.Fatal(err)
			}
			tc.mutate(store, &req)
			_, err := store.run(guestIdempotencyTestSecret(), req)
			requireGuestIdempotencyError(t, err, "IDEMPOTENCY_CONFLICT", 409)
			if store.studentInserts != 1 || store.participantInserts != 1 {
				t.Fatalf("conflict menulis identitas baru: student=%d participant=%d", store.studentInserts, store.participantInserts)
			}
		})
	}
}

func TestGuestIdempotencyTokenRotationReplaysButInvalidTokenIsRejected(t *testing.T) {
	store := newGuestIdempotencyStore()
	req := guestIdempotencyTestRequest()
	first, err := store.run(guestIdempotencyTestSecret(), req)
	if err != nil {
		t.Fatal(err)
	}

	// Token baru tetap valid untuk exam yang sama. Token tidak masuk identity
	// hash sehingga retry kembali ke student+participant yang sama.
	store.exams[guestExamMapKey("CODE", "TOKEN2")] = activeGuestExamAuthorization()
	req.Token = "TOKEN2"
	replayed, err := store.run(guestIdempotencyTestSecret(), req)
	if err != nil || !replayed.Replayed || replayed.StudentID != first.StudentID || replayed.ExamID != first.ExamID {
		t.Fatalf("valid token rotation harus replay guest sama: first=%+v replay=%+v err=%v", first, replayed, err)
	}
	if store.studentInserts != 1 || store.participantInserts != 1 {
		t.Fatalf("token rotation menduplikasi enrollment: student=%d participant=%d", store.studentInserts, store.participantInserts)
	}

	req.Token = "INVALID"
	_, err = store.run(guestIdempotencyTestSecret(), req)
	requireGuestIdempotencyError(t, err, "TOKEN_INVALID", 401)
	if store.studentInserts != 1 || store.participantInserts != 1 {
		t.Fatalf("invalid token menulis enrollment: student=%d participant=%d", store.studentInserts, store.participantInserts)
	}
}

func TestGuestIdempotencyClassLabelBeyondDisplayLimitStillConflicts(t *testing.T) {
	store := newGuestIdempotencyStore()
	req := guestIdempotencyTestRequest()
	req.ClassLabel = strings.Repeat("A", 120) + "A"
	if _, err := store.run(guestIdempotencyTestSecret(), req); err != nil {
		t.Fatal(err)
	}
	req.ClassLabel = strings.Repeat("A", 120) + "B"
	_, err := store.run(guestIdempotencyTestSecret(), req)
	requireGuestIdempotencyError(t, err, "IDEMPOTENCY_CONFLICT", 409)
	if store.studentInserts != 1 || store.participantInserts != 1 {
		t.Fatalf("label berbeda setelah rune 120 menduplikasi enrollment: student=%d participant=%d", store.studentInserts, store.participantInserts)
	}
}

func TestGuestStudentCodeUsesFullUUIDWithoutTruncationCollision(t *testing.T) {
	firstID := "11111111-1111-8111-8111-111111111111"
	secondID := "11111111-1111-8111-8111-222222222222"
	first := guestStudentCode(firstID)
	second := guestStudentCode(secondID)
	want := "G-" + strings.ToUpper(strings.ReplaceAll(firstID, "-", ""))
	if first != want || len(first) != 34 {
		t.Fatalf("student_code harus G-+32 hex (34 karakter): %q len=%d", first, len(first))
	}
	if first == second {
		t.Fatalf("UUID dengan prefix 48 bit sama tetap harus menghasilkan code berbeda: %q", first)
	}
}

func TestLegacyGuestResponseKeepsRequestIdentity(t *testing.T) {
	enrollment := withLegacyGuestIdentity(guestEnrollment{StudentID: guestTestStudentID}, "Tamu Legacy", "P", "Kelas Legacy")
	response := guestStudentResponse(enrollment)
	if response["id"] != guestTestStudentID || response["name"] != "Tamu Legacy" ||
		response["class_name"] != "Kelas Legacy" || response["is_guest"] != true || enrollment.Gender != "P" {
		t.Fatalf("response legacy kehilangan identitas request: enrollment=%+v response=%#v", enrollment, response)
	}
}

func TestGuestIdempotencyDoesNotTrustConflictingUUID(t *testing.T) {
	store := newGuestIdempotencyStore()
	req := guestIdempotencyTestRequest()
	derivedID, err := deriveGuestStudentID(guestIdempotencyTestSecret(), guestTestExamID, req.Key)
	if err != nil {
		t.Fatal(err)
	}
	// Baris lain sudah memakai UUID yang akan diturunkan, tetapi dengan key
	// berbeda dan bukan guest. Conflict ID tidak boleh menjadi bukti kepemilikan.
	otherKey := "22222222-2222-4222-8222-222222222222"
	store.students[guestStudentScopeKey(guestTestTenantID, guestTestExamID, otherKey)] = &guestIdempotencyStudent{
		id: derivedID, tenantID: guestTestTenantID, examID: guestTestExamID, code: guestStudentCode(derivedID), name: "Akun Lain",
		gender: "P", key: otherKey, isGuest: false, status: "active",
	}
	enrollment, err := store.run(guestIdempotencyTestSecret(), req)
	requireGuestIdempotencyError(t, err, "IDEMPOTENCY_CONFLICT", 409)
	if enrollment.StudentID != "" || store.participantInserts != 0 || store.studentInserts != 0 {
		t.Fatalf("UUID conflict dipercaya sebagai replay: enrollment=%+v student=%d participant=%d", enrollment, store.studentInserts, store.participantInserts)
	}
}

func TestGuestIdempotencyConcurrentSameKeyHasZeroDuplicate(t *testing.T) {
	for iteration := 0; iteration < 10; iteration++ {
		store := newGuestIdempotencyStore()
		req := guestIdempotencyTestRequest()
		req.Key = fmt.Sprintf("11111111-1111-4111-8111-%012d", iteration)
		start := make(chan struct{})
		type outcome struct {
			enrollment guestEnrollment
			err        error
		}
		outcomes := make(chan outcome, 8)
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				enrollment, err := store.run(guestIdempotencyTestSecret(), req)
				outcomes <- outcome{enrollment: enrollment, err: err}
			}()
		}
		close(start)
		wg.Wait()
		close(outcomes)

		creator, replays := 0, 0
		studentID := ""
		for outcome := range outcomes {
			if outcome.err != nil {
				t.Fatalf("iterasi %d: same payload harus replay tanpa error: %v", iteration, outcome.err)
			}
			if studentID == "" {
				studentID = outcome.enrollment.StudentID
			}
			if outcome.enrollment.StudentID != studentID {
				t.Fatalf("iterasi %d: student ID berbeda: %q vs %q", iteration, studentID, outcome.enrollment.StudentID)
			}
			if outcome.enrollment.Replayed {
				replays++
			} else {
				creator++
			}
		}
		if creator != 1 || replays != 7 || store.studentInserts != 1 || store.participantInserts != 1 {
			t.Fatalf("iterasi %d: creator=%d replays=%d student=%d participant=%d", iteration, creator, replays, store.studentInserts, store.participantInserts)
		}
	}
}

func TestGuestIdempotencyConcurrentPayloadConflictHasOneWinner(t *testing.T) {
	store := newGuestIdempotencyStore()
	first := guestIdempotencyTestRequest()
	second := first
	second.Name = "Payload Berbeda"
	start := make(chan struct{})
	outcomes := make(chan error, 2)
	var wg sync.WaitGroup
	for _, req := range []guestEnrollmentRequest{first, second} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := store.run(guestIdempotencyTestSecret(), req)
			outcomes <- err
		}()
	}
	close(start)
	wg.Wait()
	close(outcomes)
	success, conflicts := 0, 0
	for err := range outcomes {
		if err == nil {
			success++
			continue
		}
		requireGuestIdempotencyError(t, err, "IDEMPOTENCY_CONFLICT", 409)
		conflicts++
	}
	if success != 1 || conflicts != 1 || store.studentInserts != 1 || store.participantInserts != 1 {
		t.Fatalf("success=%d conflicts=%d student=%d participant=%d", success, conflicts, store.studentInserts, store.participantInserts)
	}
}

func TestGuestIdempotencyConcurrentSessionIssueKeepsOneActiveFamily(t *testing.T) {
	store := newStudentRefreshStore("unused")
	store.tokens = map[string]*studentRefreshToken{}
	store.nextID = 0
	m := studentRefreshTestModule()
	const goroutines = 8
	start := make(chan struct{})
	type outcome struct {
		raw    string
		access string
		err    error
	}
	outcomes := make(chan outcome, goroutines)
	var wg sync.WaitGroup
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			exec := &studentRefreshExec{store: store, tenantID: guestTestTenantID}
			claims := &auth.Claims{UserID: guestTestStudentID, TenantID: guestTestTenantID, Role: "student", Typ: "student", SID: guestTestStudentID}
			raw := fmt.Sprintf("guest-session-%d", i)
			access, err := m.issueStudentSessionTx(context.Background(), exec, claims, "agent", raw, time.Now().Add(time.Hour))
			if exec.locked {
				store.mu.Unlock()
			}
			outcomes <- outcome{raw: raw, access: access, err: err}
		}()
	}
	close(start)
	wg.Wait()
	close(outcomes)

	if store.inserts != goroutines {
		t.Fatalf("historical session INSERT=%d, mau %d", store.inserts, goroutines)
	}
	active := 0
	for _, token := range store.tokens {
		if !token.revoked {
			active++
			if token.id != store.nextID {
				t.Fatalf("family aktif bukan generasi terbaru: active=%d latest=%d", token.id, store.nextID)
			}
		}
	}
	if active != 1 {
		t.Fatalf("session family aktif=%d, mau tepat satu", active)
	}
	for outcome := range outcomes {
		if outcome.err != nil {
			t.Fatal(outcome.err)
		}
		parsed, err := auth.VerifyAccessToken("student-refresh-transaction-test", outcome.access)
		if err != nil {
			t.Fatal(err)
		}
		token := store.tokens[auth.SHA256Hex(outcome.raw)]
		if token == nil || parsed.ID != fmt.Sprint(token.id) {
			t.Fatalf("jti=%q tidak sesuai row session: token=%+v", parsed.ID, token)
		}
	}
}

func TestGuestIdempotencyKeyAndSecretValidation(t *testing.T) {
	req := guestIdempotencyTestRequest()
	key, err := normalizeGuestIdempotencyKey(strings.ToUpper(req.Key))
	if err != nil || key != req.Key {
		t.Fatalf("UUID canonicalization salah: key=%q err=%v", key, err)
	}
	for _, invalid := range []string{"", "not-a-uuid", nilUUID} {
		_, err := normalizeGuestIdempotencyKey(invalid)
		requireGuestIdempotencyError(t, err, "IDEMPOTENCY_KEY_INVALID", 400)
	}
	if _, err := deriveGuestStudentID("short", guestTestExamID, req.Key); err == nil {
		t.Fatal("weak server secret harus ditolak")
	} else {
		requireGuestIdempotencyError(t, err, "IDEMPOTENCY_SECRET_INVALID", 503)
	}
	id, err := deriveGuestStudentID(guestIdempotencyTestSecret(), guestTestExamID, req.Key)
	if err != nil || len(id) != 36 || id[14] != '8' {
		t.Fatalf("deterministic UUIDv8 tidak valid: id=%q err=%v", id, err)
	}
	hashA, err := guestRequestHash(req, guestTestExamID)
	if err != nil {
		t.Fatal(err)
	}
	hashB, err := guestRequestHash(req, guestTestExamID)
	if err != nil || string(hashA) != string(hashB) {
		t.Fatalf("fingerprint harus deterministik: %x vs %x err=%v", hashA, hashB, err)
	}
	req.Token = "TOKEN2"
	hashToken, err := guestRequestHash(req, guestTestExamID)
	if err != nil || string(hashA) != string(hashToken) {
		t.Fatalf("token tidak boleh mengubah identity fingerprint: %x vs %x err=%v", hashA, hashToken, err)
	}
	req.ClassLabel = "X-2"
	hashC, err := guestRequestHash(req, guestTestExamID)
	if err != nil || string(hashA) == string(hashC) {
		t.Fatalf("class label harus mengubah fingerprint: %x vs %x err=%v", hashA, hashC, err)
	}
}

func TestGuestIdempotencyMigrationIsAdditiveAndEmbedded(t *testing.T) {
	migration, ok := db.EmbeddedMigrations()["0015_guest_idempotency.up.sql"]
	if !ok {
		t.Fatal("migration 0015 tidak ter-embed")
	}
	upper := strings.ToUpper(migration)
	for _, fragment := range []string{
		"ALTER TABLE STUDENTS ADD COLUMN IF NOT EXISTS GUEST_IDEMPOTENCY_KEY",
		"ALTER TABLE STUDENTS ADD COLUMN IF NOT EXISTS GUEST_REQUEST_HASH",
		"ALTER TABLE STUDENTS ADD COLUMN IF NOT EXISTS GUEST_CLASS_LABEL",
		"CREATE UNIQUE INDEX IF NOT EXISTS IDX_STUDENTS_GUEST_IDEMPOTENCY_KEY_UNIQUE",
		"PREFLIGHT 0015",
	} {
		if !strings.Contains(upper, fragment) {
			t.Errorf("migration tidak memuat %s", fragment)
		}
	}
	if strings.Contains(upper, "CREATE TABLE") || strings.Contains(upper, "RESPONSE_JSON") {
		t.Fatalf("migration tidak boleh membuat tabel response/token baru: %s", migration)
	}
}
