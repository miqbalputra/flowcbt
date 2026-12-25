package users

import (
	"context"
	"strings"
	"testing"

	"flowcbt/backend/internal/app"
	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/config"
)

func TestVerifyEmailPurposeResponseAndLegacyLinks(t *testing.T) {
	for _, tc := range []struct {
		name            string
		changeEmail     bool
		wantPurpose     string
		wantContext     string
		wantNewEmail    bool
		wantActivated   bool
		wantMessagePart string
	}{
		{name: "register legacy", wantPurpose: verifyEmailPurposeRegister, wantContext: verifyEmailContextActivation, wantActivated: true, wantMessagePart: "Silakan login"},
		{name: "change email", changeEmail: true, wantPurpose: verifyEmailPurposeChangeEmail, wantContext: verifyEmailContextChangeEmail, wantNewEmail: true, wantMessagePart: "Email baru"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := &recoveryFakeTx{rows: []recoveryFakeRow{{values: []any{"user-1", tc.changeEmail}}}}
			result, err := verifyEmailTxAndPurpose(context.Background(), tx, "raw-verify-token")
			if err != nil {
				t.Fatal(err)
			}
			if result.Purpose != tc.wantPurpose || result.Context != tc.wantContext ||
				result.VerifiedNewEmail != tc.wantNewEmail || result.AccountActivated != tc.wantActivated {
				t.Fatalf("purpose hasil salah: %+v", result)
			}
			response := verifyEmailResponse(result)
			if response["purpose"] != tc.wantPurpose || response["context"] != tc.wantContext ||
				response["verified_new_email"] != tc.wantNewEmail || response["account_activated"] != tc.wantActivated ||
				!strings.Contains(response["message"].(string), tc.wantMessagePart) {
				t.Fatalf("response purpose tidak eksplisit: %#v", response)
			}
			if len(tx.queries) != 1 || tx.queries[0].args[0] != auth.SHA256Hex("raw-verify-token") {
				t.Fatalf("token verifikasi tidak di-hash: %+v", tx.queries)
			}
			query := strings.ToUpper(tx.queries[0].query)
			for _, fragment := range []string{"WITH TARGET AS", "FOR UPDATE", "TARGET.CHANGE_EMAIL", "PENDING_NEW_EMAIL=NULL"} {
				if !strings.Contains(query, fragment) {
					t.Errorf("query purpose kehilangan %s: %s", fragment, query)
				}
			}
		})
	}

	m := Init(app.New(&config.Config{PublicBaseURL: "https://cbt.example.test/"}, nil))
	legacy := m.actionEmailBody("Activate", "/register", "raw token", "valid")
	if !strings.Contains(legacy, "https://cbt.example.test/register?token=raw+token") || strings.Contains(legacy, "context=") {
		t.Fatalf("link register lama berubah: %s", legacy)
	}
	change := m.actionEmailBodyWithContext("Verify", "/verify-email", "raw token", "valid", "change-email")
	if !strings.Contains(change, "https://cbt.example.test/verify-email?context=change-email&token=raw+token") {
		t.Fatalf("link change-email tidak membawa context: %s", change)
	}
}
