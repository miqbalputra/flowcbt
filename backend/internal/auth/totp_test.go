package auth

import (
	"strings"
	"testing"
	"time"
)

// Vektor uji RFC 6238 (SHA1, secret ASCII "12345678901234567890" → base32
// GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ). Pada T=59s kode 8-digit = 94287082,
// sehingga 6-digit kita = 287082.
func TestTOTPCodeRFC6238Vector(t *testing.T) {
	secret := "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	got, err := TOTPCode(secret, time.Unix(59, 0))
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if got != "287082" {
		t.Fatalf("T=59s: got %s want 287082", got)
	}
	// T=1111111109s → 8-digit 07081804 → 6-digit 081804
	got, _ = TOTPCode(secret, time.Unix(1111111109, 0))
	if got != "081804" {
		t.Fatalf("T=1111111109s: got %s want 081804", got)
	}
}

func TestVerifyTOTPWwindow(t *testing.T) {
	secret, err := NewTOTPSecret()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	code, err := TOTPCode(secret, now)
	if err != nil {
		t.Fatal(err)
	}
	if !VerifyTOTP(secret, code) {
		t.Fatal("kode saat ini harus valid")
	}
	// ±1 langkah (30s) masih diterima
	prev, _ := TOTPCode(secret, now.Add(-30*time.Second))
	if !VerifyTOTP(secret, prev) {
		t.Fatal("kode ±1 langkah harus diterima")
	}
	// ±2 langkah (60s) ditolak
	old, _ := TOTPCode(secret, now.Add(-60*time.Second))
	if old == code || old == prev {
		t.Skip("kebetulan sama")
	}
	if VerifyTOTP(secret, old) {
		t.Fatal("kode ±2 langkah harus ditolak")
	}
	if VerifyTOTP(secret, "000000x") || VerifyTOTP(secret, "") {
		t.Fatal("format kode salah harus ditolak")
	}
}

func TestBackupCodeFormat(t *testing.T) {
	c, err := NewBackupCode()
	if err != nil {
		t.Fatal(err)
	}
	if len(c) != 9 || c[4] != '-' {
		t.Fatalf("format kode cadangan salah: %q", c)
	}
	if strings.ContainsAny(c, "IO01") {
		t.Fatalf("kode cadangan mengandung karakter ambigu: %q", c)
	}
}

func TestProvisioningURI(t *testing.T) {
	u := TOTPProvisioningURI("FlowCBT", "guru@sekolah.sch.id", "ABC123")
	if !strings.HasPrefix(u, "otpauth://totp/FlowCBT:") {
		t.Fatalf("URI tidak valid: %s", u)
	}
	if !strings.Contains(u, "secret=ABC123") || !strings.Contains(u, "issuer=FlowCBT") {
		t.Fatalf("URI tidak memuat secret/issuer: %s", u)
	}
}
