package exams

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/app"
	"flowcbt/backend/internal/config"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
)

func finalStatusAttemptRow(startedAt, deadlineAt *time.Time) followupFakeRow {
	return followupFakeRow{scan: func(dest ...any) error {
		*(dest[0].(*string)) = followupAttemptID
		*(dest[1].(*string)) = followupExamID
		*(dest[2].(*string)) = followupStudentID
		*(dest[3].(*int)) = 1
		*(dest[4].(*string)) = "submitted"
		*(dest[5].(**time.Time)) = startedAt
		*(dest[6].(**time.Time)) = deadlineAt
		*(dest[7].(**time.Time)) = nil
		*(dest[8].(*string)) = "DEVICE-SECRET"
		*(dest[9].(*string)) = `{"order":["PACKAGE-SECRET"],"answer_key":"ANSWER-KEY-SECRET"}`
		*(dest[10].(*float64)) = 12.5
		*(dest[11].(*string)) = "flagged"
		*(dest[12].(*float64)) = 987654.25
		*(dest[13].(*float64)) = 100
		*(dest[14].(*float64)) = 987651.75
		return nil
	}}
}

func TestFinalAttemptStatusLightDTOAndCountQuery(t *testing.T) {
	startedAt := time.Date(2026, 7, 8, 9, 10, 11, 0, time.UTC)
	deadlineAt := startedAt.Add(90 * time.Minute)
	req := followupRequest("student", "student", followupStudentID, "")
	tx := &followupFakeTx{}
	var queries []string
	tx.queryRow = func(sql string, args ...any) pgx.Row {
		queries = append(queries, sql)
		switch len(queries) {
		case 1:
			if !strings.Contains(sql, "FROM attempts WHERE id=$1") || len(args) != 1 || args[0] != followupAttemptID {
				t.Errorf("loader ownership tidak dipakai untuk attempt: %s %#v", sql, args)
			}
			return finalStatusAttemptRow(&startedAt, &deadlineAt)
		case 2:
			upper := strings.ToUpper(sql)
			for _, wanted := range []string{"COUNT(1) FROM QUESTIONS", "Q.SET_VERSION_ID=E.QUESTION_SET_VERSION_ID", "E.TENANT_ID=$2"} {
				if !strings.Contains(upper, wanted) {
					t.Errorf("query status tidak memuat %q: %s", wanted, sql)
				}
			}
			for _, forbidden := range []string{"ANSWER_KEY", "ATTEMPT_ANSWERS", "PACKAGE_JSON", "ANTI_CHEAT", "TOKEN"} {
				if strings.Contains(upper, forbidden) {
					t.Errorf("query ringan membaca data sensitif %q: %s", forbidden, sql)
				}
			}
			if len(args) != 2 || args[0] != followupExamID || args[1] != followupTenantID {
				t.Errorf("query exam tidak di-scope exam+tenant: %#v", args)
			}
			return followupFakeRow{scan: func(dest ...any) error {
				*(dest[0].(*string)) = followupExamID
				*(dest[1].(*string)) = "Ujian Akhir"
				*(dest[2].(*string)) = "CODE-LIGHT"
				*(dest[3].(*int)) = 7
				return nil
			}}
		default:
			t.Fatalf("query tambahan tidak diharapkan: %s", sql)
			return followupFakeRow{}
		}
	}

	out, err := loadAttemptStatus(context.Background(), tx, req, followupTenantID, followupAttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != "submitted" || out.Attempt.ID != followupAttemptID || out.Attempt.Status != "submitted" ||
		out.Attempt.ExamID != followupExamID || out.ExamName != "Ujian Akhir" || out.ExamCode != "CODE-LIGHT" ||
		out.QuestionCount != 7 || out.Attempt.StartedAt != &startedAt || out.Attempt.DeadlineAt != &deadlineAt {
		t.Fatalf("DTO status tidak lengkap: %+v", out)
	}
	out.ServerTime = time.Date(2026, 7, 8, 10, 0, 0, 0, time.UTC)
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"status", "attempt", "exam_name", "exam_code", "question_count", "server_time"} {
		if _, ok := payload[key]; !ok {
			t.Errorf("field level atas %q hilang: %s", key, raw)
		}
	}
	if len(payload) != 6 {
		t.Errorf("DTO level atas harus ringan/tepat, got %d field: %s", len(payload), raw)
	}
	var attempt map[string]json.RawMessage
	if err := json.Unmarshal(payload["attempt"], &attempt); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"id", "status", "exam_id", "exam_name", "exam_code", "started_at", "deadline_at"} {
		if _, ok := attempt[key]; !ok {
			t.Errorf("field attempt %q hilang: %s", key, raw)
		}
	}
	if len(attempt) != 7 {
		t.Errorf("DTO attempt harus tepat 7 field, got %d: %s", len(attempt), raw)
	}
	text := string(raw)
	for _, forbidden := range []string{
		"DEVICE-SECRET", "PACKAGE-SECRET", "ANSWER-KEY-SECRET", "987654.25", "987651.75",
		`"score"`, `"final_score"`, `"answers"`, `"answer_key"`, `"rules"`, `"package"`, `"questions"`, `"token"`,
	} {
		if strings.Contains(text, forbidden) {
			t.Errorf("respons status membocorkan %s: %s", forbidden, text)
		}
	}
}

func TestFinalAttemptStatusEnforcesJWTOwnershipBeforeMetadata(t *testing.T) {
	startedAt := time.Date(2026, 7, 8, 9, 10, 11, 0, time.UTC)
	deadlineAt := startedAt.Add(time.Hour)
	ownerToken, err := newBoundDeviceToken(followupAttemptID, followupStudentID)
	if err != nil {
		t.Fatal(err)
	}
	otherAttemptToken, err := newBoundDeviceToken(followupOtherAttempt, followupStudentID)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		req  *http.Request
	}{
		{name: "SID lain walaupun memegang cookie pemilik", req: followupRequest("student", "student", followupOtherSID, ownerToken)},
		{name: "staf dengan SID pemilik", req: followupRequest("owner", "staff", followupStudentID, ownerToken)},
		{name: "cookie terikat attempt lain", req: followupRequest("student", "student", followupStudentID, otherAttemptToken)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := &followupFakeTx{}
			queries := 0
			tx.queryRow = func(sql string, args ...any) pgx.Row {
				queries++
				if queries > 1 {
					t.Errorf("metadata exam boleh dibaca setelah ownership gagal: %s", sql)
				}
				return finalStatusAttemptRow(&startedAt, &deadlineAt)
			}
			_, err := loadAttemptStatus(context.Background(), tx, tc.req, followupTenantID, followupAttemptID)
			if apiErr := followupAPIError(t, err); apiErr.Status != http.StatusNotFound || apiErr.Code != "NOT_FOUND" {
				t.Fatalf("ownership gagal harus 404 NOT_FOUND: %+v", apiErr)
			}
			if queries != 1 {
				t.Fatalf("hanya loader attempt yang boleh berjalan, got %d query", queries)
			}
		})
	}
}

func TestFinalAttemptStatusRoutesMountedStudentOnly(t *testing.T) {
	const secret = "final-attempt-status-route-secret"
	a := app.New(&config.Config{JWTSecret: secret}, nil)
	router := chi.NewRouter()
	Init(a).Routes(router)

	mounted := map[string]bool{}
	if err := chi.Walk(router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if method == http.MethodGet {
			mounted[route] = true
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{"/attempts/{attemptID}/status", "/student/attempts/{attemptID}/status"} {
		if !mounted[route] {
			t.Errorf("GET %s tidak benar-benar ter-mount", route)
		}
	}

	for _, prefix := range []string{"/attempts/", "/student/attempts/"} {
		t.Run("staf ditolak "+prefix, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, prefix+followupAttemptID+"/status", nil)
			req.Header.Set("Authorization", "Bearer "+followupRouteToken(t, secret, "owner", "staff"))
			rr := httptest.NewRecorder()
			router.ServeHTTP(rr, req)
			if rr.Code != http.StatusForbidden {
				t.Fatalf("staf pada alias status harus 403, got %d: %s", rr.Code, rr.Body.String())
			}
		})

		t.Run("handler student terpasang "+prefix, func(t *testing.T) {
			// UUID invalid berhenti di urlUUID sebelum DB nil disentuh. Respons
			// JSON NOT_FOUND membuktikan request masuk handler, bukan 404 router.
			req := httptest.NewRequest(http.MethodGet, prefix+"bukan-uuid/status", nil)
			req.Header.Set("Authorization", "Bearer "+followupRouteToken(t, secret, "student", "student"))
			rr := httptest.NewRecorder()
			router.ServeHTTP(rr, req)
			if rr.Code != http.StatusNotFound {
				t.Fatalf("status handler student=%d: %s", rr.Code, rr.Body.String())
			}
			var payload struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			}
			if err := json.Unmarshal(rr.Body.Bytes(), &payload); err != nil || payload.Code != "NOT_FOUND" || payload.Message != "Data tidak ditemukan" {
				t.Fatalf("404 bukan dari handler status: code=%+v err=%v body=%s", payload, err, rr.Body.String())
			}
		})
	}
}
