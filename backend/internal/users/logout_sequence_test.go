package users

import (
	"context"
	"errors"
	"testing"
	"time"

	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/httpmw"
	"flowcbt/backend/internal/httpx"
)

func TestExpiredAccessLogoutThenStaffRefreshCannotReviveSession(t *testing.T) {
	const rawToken = "staff-logout-sequence-refresh"
	store := newStaffIssueRaceStore(staffIssueRefresh)
	store.nextSessionID = 7
	hash := auth.SHA256Hex(rawToken)
	store.refreshTokens[7] = &staffRaceRefreshToken{id: 7, hash: hash, userID: "user-1", expiresAt: time.Now().Add(time.Hour)}
	store.activeSessions = 1

	claims := &auth.Claims{UserID: "user-1", TenantID: "tenant-1", Role: "owner", Typ: "staff"}
	expiredAccess, err := httpmw.SignSessionAccessToken("staff-session-generation-test", claims, -time.Minute, "7")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := auth.VerifyAccessToken("staff-session-generation-test", expiredAccess); err == nil {
		t.Fatal("test memerlukan access token yang benar-benar expired")
	}

	exec := &staffIssueRaceExec{store: store}
	revocation, err := httpmw.RevokeRefreshFamilyTx(context.Background(), exec, rawToken, "staff")
	if exec.locked {
		store.mu.Unlock()
	}
	if err != nil || !revocation.Revoked || revocation.SubjectID != "user-1" {
		t.Fatalf("logout staf dengan access expired gagal: result=%+v err=%v", revocation, err)
	}

	expected := staffRaceExpectation(staffIssueRefresh)
	expected.RefreshTokenID = 7
	expected.RefreshTokenHash = hash
	_, err, _ = store.runIssue(staffIssueTestModule(), claims, expected)
	var apiErr *httpx.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "TOKEN_INVALID" || store.inserts != 0 || store.activeSessions != 0 {
		t.Fatalf("refresh staf setelah logout menghidupkan sesi: err=%v inserts=%d active=%d", err, store.inserts, store.activeSessions)
	}
	for id, token := range store.refreshTokens {
		if !token.revoked {
			t.Fatalf("token staf %d masih aktif setelah logout: %+v", id, token)
		}
	}
}
