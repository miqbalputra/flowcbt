package exams

// Test remediasi integritas ini sengaja hanya memakai helper murni/multipart;
// tidak ada koneksi DB yang dibutuhkan.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
)

func integrityRemediationAPIError(t *testing.T, err error) *httpx.APIError {
	t.Helper()
	if err == nil {
		t.Fatal("expected API error, got nil")
	}
	var apiErr *httpx.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *httpx.APIError, got %T: %v", err, err)
	}
	return apiErr
}

func integrityRemediationAttempt(status string, started, deadline time.Time) *attemptRecord {
	return &attemptRecord{ID: "attempt-1", Status: status, StartedAt: &started, DeadlineAt: &deadline}
}

func integrityRemediationExam(style string) *examRecord {
	return &examRecord{ID: "exam-1", DurationMinutes: 60, TimeStyle: style}
}

func TestIntegrityRemediationSyncStateGate(t *testing.T) {
	started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	deadline := started.Add(time.Hour)
	e := integrityRemediationExam("grace")
	ac := defaultAntiCheat()
	ev := syncEventReq{Type: "answer", ClientTS: started.UnixMilli()}

	for _, tc := range []struct {
		status string
		reason string
	}{
		{status: "submitted", reason: "attempt_final"},
		{status: "graded", reason: "attempt_final"},
		{status: "disqualified", reason: "attempt_final"},
		{status: "expired", reason: "attempt_expired"},
		{status: "not_started", reason: "attempt_not_active"},
	} {
		a := integrityRemediationAttempt(tc.status, started, deadline)
		if got := syncEventGate(a, e, ac, ev, started); got != tc.reason {
			t.Errorf("status %s: gate=%q, want %q", tc.status, got, tc.reason)
		}
	}

	a := integrityRemediationAttempt("in_progress", started, deadline)
	if got := syncEventGate(a, e, ac, ev, started); got != "" {
		t.Fatalf("active attempt harus diterima sebelum deadline: %q", got)
	}

	// pending_sync bukan final, tetapi pengurasan antrean dibatasi grace.
	a.Status = "pending_sync"
	ev.ClientTS = deadline.Add(-time.Minute).UnixMilli()
	withinGrace := deadline.Add(time.Minute)
	if got := syncEventGate(a, e, ac, ev, withinGrace); got != "" {
		t.Fatalf("pending_sync dalam grace harus dapat dikuras: %q", got)
	}
	outside := toleranceDeadline(a, e, ac)
	if outside == nil {
		t.Fatal("deadline toleransi tidak boleh nil")
	}
	if got := syncEventGate(a, e, ac, ev, outside.Add(time.Nanosecond)); got != "late_after_deadline" {
		t.Fatalf("pending_sync setelah grace harus ditolak, got %q", got)
	}
}

func TestIntegrityRemediationReplayKeepsOriginalOutcome(t *testing.T) {
	ev := syncEventReq{ClientEventID: "event-1", Type: "answer", Payload: syncPayloadReq{Answer: json.RawMessage(`"A"`)}}
	resp := newSyncResp(time.Now())
	appendSyncReplay(&resp, ev, &syncEventRecord{Type: "answer", Payload: json.RawMessage(`{"answer":"A"}`)})
	if len(resp.Acked) != 1 || len(resp.Rejected) != 0 {
		t.Fatalf("replay diterima harus ACK tanpa rejection: %+v", resp)
	}

	resp = newSyncResp(time.Now())
	appendSyncReplay(&resp, ev, &syncEventRecord{Type: "answer", Payload: json.RawMessage(`{"answer":"A","rejected":true,"reason":"late_after_deadline"}`)})
	if len(resp.Acked) != 0 || len(resp.Rejected) != 1 || resp.Rejected[0].Reason != "late_after_deadline" {
		t.Fatalf("replay rejection harus tetap rejection: %+v", resp)
	}

	resp = newSyncResp(time.Now())
	appendSyncReplay(&resp, ev, &syncEventRecord{Type: "flag", Payload: json.RawMessage(`{}`)})
	if len(resp.Acked) != 0 || len(resp.Rejected) != 1 || resp.Rejected[0].Reason != "EVENT_ID_REUSED" {
		t.Fatalf("ID lintas tipe tidak boleh dianggap replay sah: %+v", resp)
	}

	// Setiap inisialisasi retry mendapat slice/status baru, bukan akumulasi
	// respons transaksi sebelumnya.
	first := newSyncResp(time.Now())
	first.Acked = append(first.Acked, "rolled-back")
	first.Status = "submitted"
	second := newSyncResp(time.Now())
	if len(second.Acked) != 0 || len(second.Rejected) != 0 || second.Status != "" {
		t.Fatalf("respons retry tidak direset: %+v", second)
	}
}

func TestIntegrityRemediationDeadlineUsesServerAndSharedSubmitPolicy(t *testing.T) {
	started := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	deadline := started.Add(time.Hour)
	a := integrityRemediationAttempt("in_progress", started, deadline)
	e := integrityRemediationExam("grace")
	ac := defaultAntiCheat()

	// Timestamp klien yang maju tidak menjadi otoritas tunggal saat server
	// masih sebelum deadline.
	futureClient := syncEventReq{Type: "answer", ClientTS: deadline.Add(2 * time.Hour).UnixMilli()}
	if got := syncAnswerDeadlineReason(a, e, ac, futureClient, deadline.Add(-time.Minute)); got != "" {
		t.Fatalf("client_ts maju tidak boleh menolak sendiri: %q", got)
	}

	// Timestamp lama tidak dapat melewati batas waktu server.
	oldClient := syncEventReq{Type: "answer", ClientTS: started.Add(-24 * time.Hour).UnixMilli()}
	outside := toleranceDeadline(a, e, ac)
	if got := syncAnswerDeadlineReason(a, e, ac, oldClient, outside.Add(time.Second)); got != "late_after_deadline" {
		t.Fatalf("server setelah grace harus menolak walau client_ts lama: %q", got)
	}

	// Dalam grace, bukti waktu event tetap diperlukan; elapsed per event
	// diprioritaskan dibanding wall clock klien.
	withinGrace := deadline.Add(time.Minute)
	missingEvidence := syncEventReq{Type: "answer"}
	if got := syncAnswerDeadlineReason(a, e, ac, missingEvidence, withinGrace); got != "late_after_deadline" {
		t.Fatalf("event tanpa bukti waktu dalam grace harus fail-closed: %q", got)
	}
	withElapsed := syncEventReq{Type: "answer", ClientElapsedMS: int64(30 * time.Minute / time.Millisecond), ClientTS: outside.Add(time.Hour).UnixMilli()}
	if got := syncAnswerDeadlineReason(a, e, ac, withElapsed, withinGrace); got != "" {
		t.Fatalf("elapsed monotonic yang valid harus menjadi bukti pendukung: %q", got)
	}
	overflowElapsed := syncEventReq{Type: "answer", ClientElapsedMS: int64(^uint64(0) >> 1)}
	if got := syncAnswerDeadlineReason(a, e, ac, overflowElapsed, withinGrace); got != "late_after_deadline" {
		t.Fatalf("elapsed overflow harus fail-closed: %q", got)
	}

	afterGrace := outside.Add(time.Second)
	late, err := submissionTiming(a, e, ac, afterGrace)
	if err != nil || !late {
		t.Fatalf("grace submit harus late tetapi diterima: late=%v err=%v", late, err)
	}
	hardExam := integrityRemediationExam("hard_close")
	late, err = submissionTiming(a, hardExam, ac, afterGrace)
	if err == nil || late {
		t.Fatalf("hard_close setelah grace harus ditolak: late=%v err=%v", late, err)
	}
	if got := integrityRemediationAPIError(t, err).Code; got != "ATTEMPT_EXPIRED" {
		t.Fatalf("kode hard_close=%q, want ATTEMPT_EXPIRED", got)
	}

	beforeStart := started.Add(-time.Second)
	if _, err := submissionTiming(a, e, ac, beforeStart); integrityRemediationAPIError(t, err).Code != "BAD_REQUEST" {
		t.Fatalf("submit sebelum started_at harus BAD_REQUEST: %v", err)
	}
}

// integrityRemediationTx hanya mengoverride QueryRow yang dipakai
// hasUngradedEssay; metode lain tidak pernah dipanggil oleh storedSubmitResult.
type integrityRemediationTx struct {
	pgx.Tx
}

func (tx *integrityRemediationTx) QueryRow(context.Context, string, ...any) pgx.Row {
	return integrityRemediationRow{}
}

type integrityRemediationRow struct{}

func (integrityRemediationRow) Scan(dest ...any) error {
	if len(dest) == 1 {
		if count, ok := dest[0].(*int); ok {
			*count = 0
		}
	}
	return nil
}

func TestIntegrityRemediationScoreReleaseDTO(t *testing.T) {
	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	a := &attemptRecord{ID: "attempt-1", Status: "graded", Score: 17, FinalScore: 85, SubmittedAt: &now}
	hidden, err := storedSubmitResult(context.Background(), &integrityRemediationTx{}, a, &examRecord{ScoreReleased: false}, now)
	if err != nil {
		t.Fatal(err)
	}
	if hidden.Score != nil || hidden.FinalScore != nil || hidden.Code != "SCORE_HIDDEN" {
		t.Fatalf("skor bocor saat ScoreReleased=false: %+v", hidden)
	}
	assertIntegrityRemediationNoScoreKeys(t, hidden)

	released := buildSubmitResult(a, &examRecord{ScoreReleased: true}, now, false)
	if released.Score == nil || *released.Score != 17 || released.FinalScore == nil || *released.FinalScore != 85 {
		t.Fatalf("skor harus tersedia setelah rilis: %+v", released)
	}
	assertIntegrityRemediationNoScoreKeys(t, attemptResult{})
	assertIntegrityRemediationNoScoreKeys(t, historyItem{})
}

func assertIntegrityRemediationNoScoreKeys(t *testing.T, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"score", "final_score"} {
		if _, exists := fields[key]; exists {
			t.Errorf("DTO %T memuat %q saat nilai belum dirilis: %s", value, key, raw)
		}
	}
}

func TestIntegrityRemediationStudentExamWindowAndAuthorizedCode(t *testing.T) {
	now := time.Date(2026, 4, 5, 6, 7, 8, 0, time.UTC)
	e := &examRecord{Status: "draft", OpenAt: now.Add(-time.Hour), CloseAt: now.Add(time.Hour)}
	if err := studentExamWindowError(e, now); integrityRemediationAPIError(t, err).Code != "NOT_OPEN" {
		t.Fatalf("draft harus ditolak: %v", err)
	}
	e.Status = "published"
	if err := studentExamWindowError(e, now.Add(-2*time.Hour)); integrityRemediationAPIError(t, err).Code != "NOT_OPEN" {
		t.Fatalf("jadwal sebelum open harus ditolak: %v", err)
	}
	if err := studentExamWindowError(e, now.Add(2*time.Hour)); integrityRemediationAPIError(t, err).Code != "EXAM_CLOSED" {
		t.Fatalf("jadwal setelah close harus ditolak: %v", err)
	}
	if err := studentExamWindowError(e, now); err != nil {
		t.Fatalf("jadwal published yang valid harus diterima: %v", err)
	}

	// Kode ujian bukan pengganti otorisasi. Field ini konsisten dengan
	// myExams dan hanya diisi handler setelah enrollment/assignment, status
	// published, jadwal, serta login_mode diverifikasi.
	raw, err := json.Marshal(studentExamView{ExamCode: "CODE-AUTHORIZED"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"exam_code":"CODE-AUTHORIZED"`) {
		t.Fatalf("kontrak exam_code peserta terautorisasi tidak konsisten: %s", raw)
	}
}

func integrityRemediationMultipart(t *testing.T, photoSize, paddingSize int) (*bytes.Buffer, string) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("photo", "photo.jpg")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(bytes.Repeat([]byte{0x5a}, photoSize)); err != nil {
		t.Fatal(err)
	}
	if paddingSize > 0 {
		if err := writer.WriteField("padding", strings.Repeat("x", paddingSize)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return &body, writer.FormDataContentType()
}

func integrityRemediationMultipartRequest(t *testing.T, photoSize, paddingSize int) *http.Request {
	t.Helper()
	body, contentType := integrityRemediationMultipart(t, photoSize, paddingSize)
	req := httptest.NewRequest(http.MethodPost, "/snapshots", bytes.NewReader(body.Bytes()))
	req.Header.Set("Content-Type", contentType)
	return req
}

func TestIntegrityRemediationSnapshotBodyAndPhotoLimits(t *testing.T) {
	t.Run("photo over five MB", func(t *testing.T) {
		// Overhead multipart kecil sehingga total body masih di bawah batas
		// total; pembacaan isi foto tetap harus menolaknya.
		req := integrityRemediationMultipartRequest(t, int(snapshotMaxBytes+1), 0)
		cleanup, err := prepareSnapshotMultipart(httptest.NewRecorder(), req)
		defer cleanup()
		if err != nil {
			t.Fatalf("multipart seharusnya parsed sebelum cek isi foto: %v", err)
		}
		_, err = readSnapshotPhoto(req)
		if got := integrityRemediationAPIError(t, err).Status; got != http.StatusRequestEntityTooLarge {
			t.Fatalf("status foto terlalu besar=%d, want 413", got)
		}
	})

	t.Run("total body over limit", func(t *testing.T) {
		req := integrityRemediationMultipartRequest(t, 1024, int(snapshotMaxBodyBytes))
		cleanup, err := prepareSnapshotMultipart(httptest.NewRecorder(), req)
		defer cleanup()
		if got := integrityRemediationAPIError(t, err).Status; got != http.StatusRequestEntityTooLarge {
			t.Fatalf("status total body terlalu besar=%d, want 413", got)
		}
	})

	t.Run("multipart temp files removed", func(t *testing.T) {
		// Lebih besar dari snapshotFormMemoryBytes sehingga multipart memakai
		// temporary file, tetapi masih jauh di bawah batas foto/body.
		req := integrityRemediationMultipartRequest(t, int(snapshotFormMemoryBytes+1), 0)
		cleanup, err := prepareSnapshotMultipart(httptest.NewRecorder(), req)
		if err != nil {
			t.Fatal(err)
		}
		defer cleanup()
		var tempName string
		for _, header := range req.MultipartForm.File["photo"] {
			file, err := header.Open()
			if err != nil {
				t.Fatal(err)
			}
			if named, ok := file.(interface{ Name() string }); ok {
				tempName = named.Name()
			}
			_ = file.Close()
		}
		if tempName == "" {
			cleanup()
			t.Fatal("test mengharapkan temporary file multipart")
		}
		cleanup()
		if _, err := os.Stat(tempName); !os.IsNotExist(err) {
			t.Fatalf("temporary multipart belum dihapus: %s (err=%v)", tempName, err)
		}
	})
}

func TestIntegrityRemediationSnapshotUsesConfiguredDirectory(t *testing.T) {
	root := filepath.Join(string(filepath.Separator), "srv", "flowcbt-uploads")
	got := snapshotObjectKey(root, "tenant", "exam", "attempt", "snapshot", ".jpg")
	want := filepath.Join(root, "tenant", "exam-snapshots", "exam", "attempt", "snapshot.jpg")
	if got != want {
		t.Fatalf("object key=%q, want %q", got, want)
	}
	if strings.Contains(got, filepath.Join("data", "uploads")) {
		t.Fatalf("path hardcoded data/uploads masih dipakai: %q", got)
	}
}
