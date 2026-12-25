package students

import (
	"context"
	"testing"
	"time"

	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/httpmw"
)

func TestExpiredAccessLogoutThenStudentRefreshCannotReviveSession(t *testing.T) {
	const rawToken = "student-logout-sequence-refresh"
	store := newStudentRefreshStore(rawToken)
	m := studentRefreshTestModule()
	claims := &auth.Claims{UserID: "student-1", TenantID: "tenant-1", Role: "student", Typ: "student", SID: "student-1"}
	expiredAccess, err := httpmw.SignSessionAccessToken("student-refresh-transaction-test", claims, -time.Minute, "1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := auth.VerifyAccessToken("student-refresh-transaction-test", expiredAccess); err == nil {
		t.Fatal("test memerlukan access token yang benar-benar expired")
	}

	// Handler logout publik memakai helper ini di satu WithAdminTx. Access
	// expired tidak dibaca sama sekali ketika refresh credential tersedia.
	exec := &studentRefreshExec{store: store}
	revocation, err := httpmw.RevokeRefreshFamilyTx(context.Background(), exec, rawToken, "student")
	if exec.locked {
		store.mu.Unlock()
	}
	if err != nil || !revocation.Revoked || revocation.SubjectID != "student-1" {
		t.Fatalf("logout dengan access expired gagal mencabut refresh: result=%+v err=%v", revocation, err)
	}

	result, _, err := store.runRefresh(m, rawToken)
	if err != nil || result.apiErr == nil || result.apiErr.Code != "TOKEN_REUSE_DETECTED" || store.inserts != 0 {
		t.Fatalf("refresh setelah logout menghidupkan sesi: result=%+v err=%v inserts=%d", result, err, store.inserts)
	}
	for hash, token := range store.tokens {
		if !token.revoked {
			t.Fatalf("family masih aktif setelah logout/refresh: hash=%s token=%+v", hash, token)
		}
	}
}
