package students

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/app"
	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/config"
	"flowcbt/backend/internal/httpmw"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestGuestAccountLinkingIsRejectedBeforeDB(t *testing.T) {
	m := Init(app.New(&config.Config{Env: "test"}, nil))
	tests := []struct {
		name string
		body string
	}{
		{
			name: "nomor kartu",
			body: `{"exam_code":"DEMO01","token":"AA3141","name":"Budi","gender":"L","card_number":"TA-26-03-10-0028-0001-2"}`,
		},
		{
			name: "NIS akun",
			body: `{"exam_code":"DEMO01","token":"AA3141","name":"Budi","gender":"L","class_name":"X-1","nis":"2002"}`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/student/auth/guest", strings.NewReader(tc.body))
			rr := httptest.NewRecorder()
			// DB sengaja nil: panic akan terjadi bila ada lookup identitas sebelum penolakan.
			m.studentGuest(rr, req)
			if rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "ACCOUNT_LINKING_DISABLED") {
				t.Fatalf("linking harus ditolak sebelum DB, code=%d body=%s", rr.Code, rr.Body.String())
			}
		})
	}
}

func TestCardLookupDoesNotDisclosePII(t *testing.T) {
	m := Init(app.New(&config.Config{Env: "test"}, nil))
	req := httptest.NewRequest(http.MethodPost, "/student/auth/card-lookup", strings.NewReader(
		`{"exam_code":"DEMO01","token":"AA3141","card_number":"TA-26-03-10-0028-0001-2"}`,
	))
	rr := httptest.NewRecorder()
	m.cardLookup(rr, req)
	if rr.Code != http.StatusGone || !strings.Contains(rr.Body.String(), "CARD_LOOKUP_DISABLED") {
		t.Fatalf("lookup lama harus ditutup, code=%d body=%s", rr.Code, rr.Body.String())
	}
	for _, field := range []string{`"name":`, `"nis":`, `"gender":`, `"class_name":`, `"student_code":`} {
		if strings.Contains(rr.Body.String(), field) {
			t.Errorf("response preauth membocorkan field %s: %s", field, rr.Body.String())
		}
	}
}

func TestStudentLogoutPublicRequiresCSRFAndIgnoresExpiredOrStaffAccess(t *testing.T) {
	const secret = "student-logout-test-secret"
	a := app.New(&config.Config{JWTSecret: secret}, nil)
	r := chi.NewRouter()
	Init(a).Routes(r)

	t.Run("tanpa header CSRF", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/student/auth/logout", nil)
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, req)
		if rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "LOGOUT_CSRF_REQUIRED") {
			t.Fatalf("logout publik tetap wajib anti-CSRF: %d %s", rr.Code, rr.Body.String())
		}
	})

	for _, tc := range []struct {
		name  string
		claim *auth.Claims
		ttl   time.Duration
	}{
		{name: "access siswa expired", claim: &auth.Claims{Role: "student", Typ: "student", UserID: "s1", SID: "s1", TenantID: "t1"}, ttl: -time.Minute},
		{name: "access staf bukan kredensial siswa", claim: &auth.Claims{Role: "owner", Typ: "staff", UserID: "u1"}, ttl: time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tok, err := auth.SignAccessToken(secret, tc.claim, tc.ttl)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/student/auth/logout", nil)
			req.Header.Set("Authorization", "Bearer "+tok)
			req.Header.Set(httpmw.LogoutCSRFHeader, httpmw.LogoutCSRFValue)
			rr := httptest.NewRecorder()
			r.ServeHTTP(rr, req)
			// Access invalid/expired/salah typ tetap dipresentasikan sebagai credential;
			// DB unavailable memberi respons sama dan cookie tidak boleh dibuang.
			if rr.Code != http.StatusServiceUnavailable || !strings.Contains(rr.Body.String(), "DATABASE_UNAVAILABLE") {
				t.Fatalf("respons credential yang dipresentasikan tidak sesuai: %d %s", rr.Code, rr.Body.String())
			}
			if strings.Contains(rr.Header().Get("Set-Cookie"), studentRTCookieName+"=;") {
				t.Fatalf("cookie refresh siswa dibuang sebelum retry aman: %q", rr.Header().Values("Set-Cookie"))
			}
		})
	}

	t.Run("missing credential tetap 400", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/student/auth/logout", nil)
		req.Header.Set(httpmw.LogoutCSRFHeader, httpmw.LogoutCSRFValue)
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, req)
		if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "LOGOUT_CREDENTIAL_REQUIRED") {
			t.Fatalf("missing credential harus 400: %d %s", rr.Code, rr.Body.String())
		}
		if !strings.Contains(rr.Header().Get("Set-Cookie"), studentRTCookieName+"=;") {
			t.Fatalf("cookie kosong harus dibersihkan: %q", rr.Header().Values("Set-Cookie"))
		}
	})
}

type recordingStudentTokenExec struct {
	query string
	args  []any
}

func (f *recordingStudentTokenExec) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	f.query = query
	f.args = append([]any(nil), args...)
	return pgconn.CommandTag{}, nil
}

func TestRevokeStudentRefreshTokensIsTenantScoped(t *testing.T) {
	ex := &recordingStudentTokenExec{}
	if err := revokeStudentRefreshTokens(context.Background(), ex, "student-1", "tenant-1"); err != nil {
		t.Fatal(err)
	}
	if len(ex.args) != 2 || ex.args[0] != "student-1" || ex.args[1] != "tenant-1" {
		t.Fatalf("argumen revokasi tidak ter-scope: %#v", ex.args)
	}
	q := strings.ToUpper(ex.query)
	for _, fragment := range []string{"USER_ID=$1", "TENANT_ID=$2", "TYP='STUDENT'", "REVOKED=TRUE"} {
		if !strings.Contains(q, fragment) {
			t.Errorf("query revokasi tidak memuat %s: %s", fragment, ex.query)
		}
	}
	if err := revokeStudentRefreshTokens(context.Background(), ex, "", "tenant-1"); err == nil {
		t.Fatal("student ID kosong harus ditolak")
	}
}
