package config

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	minimumJWTSecretBytes    = 32
	minimumSeedPasswordBytes = 14
)

// FailFast menormalisasi environment dan menolak konfigurasi berbahaya sebelum
// entrypoint membuka pool, menjalankan migrasi, atau mendengarkan socket.
func (c *Config) FailFast() error {
	if c == nil {
		return errors.New("config nil")
	}
	canonicalEnv, err := NormalizeEnvironment(c.Env)
	if err != nil {
		return fmt.Errorf("APP_ENV tidak valid: %w", err)
	}
	c.Env = canonicalEnv
	if canonicalEnv != EnvironmentProduction && canonicalEnv != EnvironmentStaging {
		return nil
	}

	problems := []string{}
	if canonicalEnv == EnvironmentProduction {
		if err := validateJWTSecret(c.JWTSecret); err != nil {
			problems = append(problems, "JWT_SECRET "+err.Error())
		}
		if err := validateSeedPassword(c.SeedSuperAdminPass); err != nil {
			problems = append(problems, "SEED_SUPERADMIN_PASS "+err.Error())
		}
	}
	// DSN diverifikasi pada production DAN staging. Helper ini juga melindungi
	// pemanggil langsung; loopback/development mempunyai pengecualian eksplisit.
	// Staging lama mengizinkan DSN kosong sampai entrypoint membuka koneksi.
	// Pertahankan kompatibilitas itu hanya untuk value kosong; setiap endpoint
	// yang diisi tetap wajib lolos parsing dan kebijakan TLS remote.
	if canonicalEnv == EnvironmentProduction || strings.TrimSpace(c.DatabaseURL) != "" {
		if err := validateProductionDSN(c.DatabaseURL, canonicalEnv); err != nil {
			problems = append(problems, "DATABASE_URL "+err.Error())
		}
	}
	if canonicalEnv == EnvironmentProduction || strings.TrimSpace(c.DatabaseAppURL) != "" {
		if err := validateProductionDSN(c.DatabaseAppURL, canonicalEnv); err != nil {
			problems = append(problems, "DATABASE_APP_URL "+err.Error())
		}
	}
	if canonicalEnv == EnvironmentProduction {
		if err := validateSnapshotEncryptionKey(c.SnapshotEncryptionKey); err != nil {
			problems = append(problems, "SNAPSHOT_ENCRYPTION_KEY "+err.Error())
		}
		if err := ValidateHTTPSBaseURL(c.PublicBaseURL); err != nil {
			problems = append(problems, "PUBLIC_BASE_URL "+err.Error())
		}
	}
	if len(problems) > 0 {
		label := canonicalEnv
		if canonicalEnv == EnvironmentProduction {
			label = "produksi"
		}
		return fmt.Errorf("konfigurasi %s tidak aman: %s", label, strings.Join(problems, "; "))
	}
	return nil
}

func validateJWTSecret(secret string) error {
	if secret == "" {
		return errors.New("wajib di-set")
	}
	if !utf8.ValidString(secret) || secret != strings.TrimSpace(secret) {
		return errors.New("mengandung encoding/whitespace tepi yang tidak valid")
	}
	if strings.EqualFold(secret, defaultJWTSecret) {
		return errors.New("masih memakai default publik")
	}
	if len([]byte(secret)) < minimumJWTSecretBytes {
		return fmt.Errorf("terlalu pendek; minimal %d byte", minimumJWTSecretBytes)
	}
	if repeatedRunes(secret) {
		return errors.New("tidak boleh terdiri dari satu karakter berulang")
	}
	return nil
}

func validateSeedPassword(password string) error {
	if password == "" {
		return errors.New("wajib di-set")
	}
	if !utf8.ValidString(password) || password != strings.TrimSpace(password) {
		return errors.New("mengandung encoding/whitespace tepi yang tidak valid")
	}
	lower := strings.ToLower(password)
	if strings.EqualFold(password, defaultSeedPass) || isWeakSeedPassword(lower) {
		return errors.New("masih memakai password default/umum")
	}
	if len([]byte(password)) < minimumSeedPasswordBytes {
		return fmt.Errorf("terlalu pendek; minimal %d byte", minimumSeedPasswordBytes)
	}
	if repeatedRunes(password) || repeatedBytePattern([]byte(password)) {
		return errors.New("tidak boleh memakai karakter/pola berulang")
	}
	classes := passwordClasses(password)
	// Passphrase panjang tetap diterima tanpa memaksakan kompleksitas karakter;
	// password lebih pendek harus memakai minimal tiga kelas karakter.
	if classes < 3 && len([]byte(password)) < 20 {
		return errors.New("terlalu lemah; gunakan minimal tiga kelas karakter atau passphrase minimal 20 byte")
	}
	return nil
}

var weakSeedPasswords = map[string]bool{
	"admin":         true,
	"admin123":      true,
	"changeme":      true,
	"flowcbt":       true,
	"password":      true,
	"password123":   true,
	"password1234":  true,
	"secret":        true,
	"superadmin":    true,
	"superadmin123": true,
}

func isWeakSeedPassword(lower string) bool {
	if weakSeedPasswords[lower] {
		return true
	}
	return strings.HasPrefix(lower, "admin") ||
		strings.Contains(lower, "password") ||
		strings.Contains(lower, "changeme") ||
		strings.Contains(lower, "flowcbt")
}

func passwordClasses(value string) int {
	var lower, upper, digit, symbol bool
	for _, r := range value {
		switch {
		case unicode.IsLower(r):
			lower = true
		case unicode.IsUpper(r):
			upper = true
		case unicode.IsDigit(r):
			digit = true
		case unicode.IsSpace(r):
			// Spasi bagian dari passphrase, bukan kelas kompleksitas.
		default:
			symbol = true
		}
	}
	classes := 0
	for _, present := range []bool{lower, upper, digit, symbol} {
		if present {
			classes++
		}
	}
	return classes
}

func repeatedRunes(value string) bool {
	if value == "" {
		return false
	}
	first := []rune(value)[0]
	for _, r := range value {
		if r != first {
			return false
		}
	}
	return true
}

func validateProductionDSN(raw string, environments ...string) error {
	environment := EnvironmentProduction
	if len(environments) > 1 {
		return errors.New("hanya satu environment yang boleh divalidasi")
	}
	if len(environments) == 1 {
		canonical, err := NormalizeEnvironment(environments[0])
		if err != nil {
			return fmt.Errorf("environment DSN tidak valid: %w", err)
		}
		environment = canonical
	}
	effective, err := ParseEffectivePostgresConfig(raw)
	if err != nil {
		return err
	}
	if !effective.rawPasswordSet || strings.TrimSpace(effective.ConnConfig.Password) == "" {
		return errors.New("password eksplisit pada userinfo URL kosong")
	}
	// Validasi memakai identitas efektif yang sama dengan koneksi pgx. Query
	// override telah ditolak parser sebelum perbandingan default credential.
	if effective.ConnConfig.Password == defaultAdminPassword || effective.ConnConfig.Password == defaultAppPassword ||
		(effective.ConnConfig.User == defaultAdminUsername && effective.ConnConfig.Password == defaultAdminPassword) ||
		(effective.ConnConfig.User == defaultAppUsername && effective.ConnConfig.Password == defaultAppPassword) {
		return errors.New("masih memakai kredensial default publik")
	}
	if environment != EnvironmentProduction && environment != EnvironmentStaging {
		return nil
	}
	return validateRemotePostgresTLS(effective)
}

func validateSnapshotEncryptionKey(key string) error {
	if key == "" {
		return errors.New("belum diset; buat dengan openssl rand -hex 32")
	}
	if key != strings.TrimSpace(key) || !utf8.ValidString(key) {
		return errors.New("mengandung whitespace/encoding yang tidak valid")
	}
	raw, err := hex.DecodeString(key)
	if err != nil || len(raw) != 32 {
		return errors.New("harus tepat 64 karakter hex / 32 byte")
	}
	allZero := true
	for _, b := range raw {
		if b != 0 {
			allZero = false
			break
		}
	}
	if allZero {
		return errors.New("tidak boleh berisi 32 byte nol")
	}
	if repeatedBytePattern(raw) {
		return errors.New("tidak boleh memakai pola byte berulang")
	}
	return nil
}

func repeatedBytePattern(raw []byte) bool {
	for _, period := range []int{1, 2, 4, 8, 16} {
		if period >= len(raw) || len(raw)%period != 0 {
			continue
		}
		repeated := true
		for i := period; i < len(raw); i++ {
			if raw[i] != raw[i%period] {
				repeated = false
				break
			}
		}
		if repeated {
			return true
		}
	}
	return false
}

// ValidateHTTPSBaseURL melindungi pemanggil Config.FailFast langsung maupun
// wrapper entrypoint. Base URL produksi harus HTTPS absolut tanpa userinfo,
// query, atau fragment agar pembuat tautan dan browser menafsirkannya sama.
func ValidateHTTPSBaseURL(raw string) error {
	if raw == "" {
		return errors.New("wajib di-set dengan URL HTTPS absolut")
	}
	if !utf8.ValidString(raw) || raw != strings.TrimSpace(raw) || strings.ContainsAny(raw, " \t\r\n") {
		return errors.New("mengandung whitespace/encoding yang tidak valid")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("URL tidak valid: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return errors.New("scheme harus https")
	}
	if u.Opaque != "" || u.Host == "" || u.Hostname() == "" {
		return errors.New("harus berupa URL HTTPS absolut dengan host")
	}
	if u.User != nil {
		return errors.New("userinfo/kredensial tidak boleh ada")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#") {
		return errors.New("query dan fragment tidak boleh ada")
	}
	if port := u.Port(); port != "" {
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 {
			return errors.New("port tidak valid")
		}
	}
	return nil
}
