package exams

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
	"flowcbt/backend/internal/ctxinfo"

	"github.com/go-chi/chi/v5"
)

const staffRouteTestSecret = "staff-route-test-secret"

func staffRouteTestToken(t *testing.T, role, typ string) string {
	t.Helper()
	tok, err := auth.SignAccessToken(staffRouteTestSecret, &auth.Claims{
		UserID:   "11111111-1111-1111-1111-111111111111",
		TenantID: "22222222-2222-2222-2222-222222222222",
		SID:      "11111111-1111-1111-1111-111111111111",
		Role:     role,
		Typ:      typ,
	}, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func TestStaffOnlyRoutesRejectStudentJWT(t *testing.T) {
	a := app.New(&config.Config{JWTSecret: staffRouteTestSecret}, nil)
	r := chi.NewRouter()
	Init(a).Routes(r)
	token := staffRouteTestToken(t, "student", "student")
	attemptID := "33333333-3333-3333-3333-333333333333"
	examID := "44444444-4444-4444-4444-444444444444"
	questionID := "55555555-5555-5555-5555-555555555555"

	tests := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/attempts/" + attemptID + "/grading"},
		{http.MethodPut, "/attempts/" + attemptID + "/answers/" + questionID + "/score"},
		{http.MethodPut, "/attempts/" + attemptID + "/cheating-decision"},
		{http.MethodGet, "/exams/" + examID + "/attempts/" + attemptID + "/grading"},
		{http.MethodPut, "/exams/" + examID + "/attempts/" + attemptID + "/answers/" + questionID + "/score"},
		{http.MethodPut, "/exams/" + examID + "/attempts/" + attemptID + "/cheating-decision"},
		{http.MethodPut, "/exams/" + examID + "/cheating-decision"},
	}
	for _, tc := range tests {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
			req.Header.Set("Authorization", "Bearer "+token)
			rr := httptest.NewRecorder()
			r.ServeHTTP(rr, req)
			if rr.Code != http.StatusForbidden {
				t.Fatalf("JWT siswa harus ditolak 403, dapat %d: %s", rr.Code, rr.Body.String())
			}
		})
	}
}

func TestStaffSensitiveRoutesRemainMounted(t *testing.T) {
	a := app.New(&config.Config{JWTSecret: staffRouteTestSecret}, nil)
	r := chi.NewRouter()
	Init(a).Routes(r)
	token := staffRouteTestToken(t, "owner", "staff")
	examID := "44444444-4444-4444-4444-444444444444"
	paths := []string{
		"/attempts/bukan-uuid/grading",
		"/attempts/bukan-uuid/answers/bukan-uuid/score",
		"/attempts/bukan-uuid/cheating-decision",
		"/exams/" + examID + "/attempts/bukan-uuid/grading",
		"/exams/bukan-uuid/cheating-decision",
	}
	for _, path := range paths {
		method := http.MethodGet
		if strings.Contains(path, "score") || strings.Contains(path, "cheating-decision") {
			method = http.MethodPut
		}
		req := httptest.NewRequest(method, path, strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer "+token)
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, req)
		// 404 validasi UUID membuktikan staf melewati middleware dan route
		// sensitif masih ter-mount; 401/403 menandakan regresi otorisasi.
		if rr.Code != http.StatusNotFound {
			t.Errorf("%s %s harus masuk handler (404 UUID), dapat %d: %s", method, path, rr.Code, rr.Body.String())
		}
	}
}

func TestStudentAttemptRouteRemainsMounted(t *testing.T) {
	a := app.New(&config.Config{JWTSecret: staffRouteTestSecret}, nil)
	r := chi.NewRouter()
	Init(a).Routes(r)
	req := httptest.NewRequest(http.MethodGet, "/attempts/bukan-uuid/result", nil)
	req.Header.Set("Authorization", "Bearer "+staffRouteTestToken(t, "student", "student"))
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	// 404 dari validasi UUID membuktikan request melewati middleware dan masuk
	// handler siswa; 403 akan menandakan route siswa ikut terblokir.
	if rr.Code != http.StatusNotFound {
		t.Fatalf("route siswa harus tetap aktif (404 validasi UUID), dapat %d: %s", rr.Code, rr.Body.String())
	}
}

func TestSensitiveHandlersHaveDefenseInDepth(t *testing.T) {
	student := &auth.Claims{Role: "student", Typ: "student", TenantID: "22222222-2222-2222-2222-222222222222"}
	m := &Module{}
	handlers := []http.HandlerFunc{m.getGrading, m.putAnswerScore, m.attemptCheatingDecision}
	for _, h := range handlers {
		req := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctxinfo.WithClaims(context.Background(), student))
		rr := httptest.NewRecorder()
		h(rr, req)
		if rr.Code != http.StatusForbidden {
			t.Errorf("handler langsung dengan claims siswa harus 403, dapat %d", rr.Code)
		}
	}

	called := false
	wrapped := staffHandler(func(w http.ResponseWriter, r *http.Request) { called = true })
	req := httptest.NewRequest(http.MethodPut, "/", nil).WithContext(ctxinfo.WithClaims(context.Background(), student))
	rr := httptest.NewRecorder()
	wrapped(rr, req)
	if rr.Code != http.StatusForbidden || called {
		t.Fatalf("wrapper staf harus menolak siswa sebelum handler, code=%d called=%v", rr.Code, called)
	}
}

func TestStaffClaimsRequireStaffTokenType(t *testing.T) {
	for _, c := range []*auth.Claims{
		nil,
		{Role: "owner", Typ: "student"},
		{Role: "student", Typ: "staff"},
		{Role: "owner", Typ: "pre2fa"},
		{Role: "owner"},
	} {
		if staffClaims(c) {
			t.Errorf("claims tidak aman diterima: %+v", c)
		}
	}
	for _, role := range []string{"owner", "teacher", "superadmin"} {
		if !staffClaims(&auth.Claims{Role: role, Typ: "staff"}) {
			t.Errorf("staf %s harus diterima", role)
		}
	}
}
