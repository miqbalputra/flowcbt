package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// ---------- TOTP (RFC 6238, HMAC-SHA1, step 30s, 6 digit) ----------
// Implementasi stdlib agar tanpa dependency baru; kompatibel dengan semua
// aplikasi authenticator (Google Authenticator, Authy, 1Password, dsb).

const (
	totpStepSeconds = 30
	totpDigits      = 6
	totpWindow      = 1 // ±1 step toleransi skew waktu
)

// NewTOTPSecret mengembalikan secret base32 (no padding) yang siap dipakai
// di aplikasi authenticator.
func NewTOTPSecret() (string, error) {
	b := make([]byte, 20) // 160 bit, standar industri
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return strings.TrimRight(base32.StdEncoding.EncodeToString(b), "="), nil
}

// TOTPCode menghitung kode TOTP pada waktu tertentu.
func TOTPCode(secret string, t time.Time) (string, error) {
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(secret))
	if err != nil {
		return "", fmt.Errorf("secret tidak valid: %w", err)
	}
	counter := uint64(t.Unix()) / totpStepSeconds
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], counter)
	mac := hmac.New(sha1.New, key)
	mac.Write(buf[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	code := (uint32(sum[offset])&0x7f)<<24 |
		uint32(sum[offset+1])<<16 |
		uint32(sum[offset+2])<<8 |
		uint32(sum[offset+3])
	mod := uint32(1)
	for i := 0; i < totpDigits; i++ {
		mod *= 10
	}
	return fmt.Sprintf("%0*d", totpDigits, code%mod), nil
}

// VerifyTOTP memeriksa kode dengan toleransi ±totpWindow langkah waktu.
func VerifyTOTP(secret, code string) bool {
	code = strings.TrimSpace(code)
	if len(code) != totpDigits {
		return false
	}
	now := time.Now()
	for w := -totpWindow; w <= totpWindow; w++ {
		want, err := TOTPCode(secret, now.Add(time.Duration(w)*totpStepSeconds*time.Second))
		if err != nil {
			return false
		}
		if hmac.Equal([]byte(want), []byte(code)) {
			return true
		}
	}
	return false
}

// TOTPProvisioningURI membangun URI otpauth:// untuk QR code.
func TOTPProvisioningURI(issuer, account, secret string) string {
	v := url.Values{}
	v.Set("secret", secret)
	v.Set("issuer", issuer)
	v.Set("algorithm", "SHA1")
	v.Set("digits", fmt.Sprint(totpDigits))
	v.Set("period", fmt.Sprint(totpStepSeconds))
	return "otpauth://totp/" + url.PathEscape(issuer) + ":" + url.PathEscape(account) + "?" + v.Encode()
}

// NewBackupCode mengembalikan satu kode cadangan dengan format XXXX-XXXX.
func NewBackupCode() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789" // tanpa huruf/angka yang mirip (I,O,0,1)
	out := make([]byte, 0, 9)
	for i := 0; i < 8; i++ {
		out = append(out, alphabet[int(b[i])%len(alphabet)])
		if i == 3 {
			out = append(out, '-')
		}
	}
	return string(out), nil
}
