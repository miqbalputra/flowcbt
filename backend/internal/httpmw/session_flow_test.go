package httpmw

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/auth"

	"github.com/jackc/pgx/v5"
)

func TestRequireAuthSessionLifecycleWithSignedTokens(t *testing.T) {
	const secret = "signed-session-lifecycle"
	now := time.Now().Truncate(time.Second)
	record := activeStaffRecord(now)
	querier := &fakeStatusQuerier{queryFunc: func(context.Context, string, ...any) pgx.Row {
		return staffRow(record)
	}}
	checker := NewCurrentStatusChecker(querier, CurrentStatusOptions{})
	handler := WithCurrentStatusChecker(checker)(RequireAuth(secret, "owner")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})))

	issue := func(sessionID string) string {
		claims := makeStatusClaims("staff", "owner", "user-1", "tenant-1", now)
		claims.ID = sessionID
		return signStatusTestToken(t, secret, claims)
	}
	request := func(token string) (int, string) {
		req := httptest.NewRequest(http.MethodGet, "/protected", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	require := func(token string, wantCode int, wantAPIError string) {
		t.Helper()
		code, body := request(token)
		if code != wantCode || (wantAPIError != "" && !strings.Contains(body, wantAPIError)) {
			t.Fatalf("request code=%d body=%s; mau HTTP=%d error=%s", code, body, wantCode, wantAPIError)
		}
	}

	// Login -> request.
	loginToken := issue("1")
	require(loginToken, http.StatusOK, "")

	// Refresh -> access token lama ditolak, access token baru diterima.
	record.latestSessionID = "2"
	checker.Invalidate("user-1", "staff")
	refreshedToken := issue("2")
	require(loginToken, http.StatusUnauthorized, "SESSION_REVOKED")
	require(refreshedToken, http.StatusOK, "")

	// Logout -> kedua access token dari generasi yang dicabut ditolak.
	record.hasActiveSession = false
	record.latestSessionID = ""
	checker.Invalidate("user-1", "staff")
	require(loginToken, http.StatusUnauthorized, "SESSION_REVOKED")
	require(refreshedToken, http.StatusUnauthorized, "SESSION_REVOKED")

	// Login kembali lalu reset password -> token sesi aktif tersebut ditolak.
	record.hasActiveSession = true
	record.latestSessionID = "3"
	checker.Invalidate("user-1", "staff")
	afterLoginToken := issue("3")
	require(afterLoginToken, http.StatusOK, "")
	record.hasActiveSession = false
	record.latestSessionID = ""
	checker.Invalidate("user-1", "staff")
	require(afterLoginToken, http.StatusUnauthorized, "SESSION_REVOKED")

	// Access token legacy mendapat semantic berbeda dan dapat digantikan oleh
	// sesi hasil refresh; token legacy bukan bukti revokasi eksplisit.
	record.hasActiveSession = true
	record.latestSessionID = "4"
	checker.Invalidate("user-1", "staff")
	legacyClaims := makeStatusClaims("staff", "owner", "user-1", "tenant-1", now)
	legacyClaims.ID = ""
	legacyToken, err := auth.SignAccessToken(secret, legacyClaims, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	require(legacyToken, http.StatusUnauthorized, "SESSION_LEGACY_REAUTH")
	record.latestSessionID = "5"
	checker.Invalidate("user-1", "staff")
	require(issue("5"), http.StatusOK, "")
}
