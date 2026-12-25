package students

import (
	"net/http/httptest"
	"testing"
	"time"
)

func TestStudentRefreshCookieIsHttpOnlyAndBodyRemainsCompatible(t *testing.T) {
	m := studentRefreshTestModule()
	m.a.Cfg.PublicBaseURL = "https://cbt.example.test"
	m.a.Cfg.RefreshTokenTTL = time.Hour
	resp := map[string]any{"refresh_token": "raw-refresh"}
	rr := httptest.NewRecorder()
	m.setStudentRefreshCookie(rr, resp)
	if resp["refresh_token"] != "raw-refresh" || resp["refresh_in_cookie"] != true {
		t.Fatalf("body legacy tidak boleh dihapus: %#v", resp)
	}
	cookies := rr.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookie refresh tidak diterbitkan: %#v", cookies)
	}
	cookie := cookies[0]
	if cookie.Name != studentRTCookieName || cookie.Value != "raw-refresh" || !cookie.HttpOnly || !cookie.Secure ||
		cookie.Path != "/api/v1/student/auth" || cookie.MaxAge != 3600 {
		t.Fatalf("atribut cookie refresh siswa tidak aman: %+v", cookie)
	}
}
