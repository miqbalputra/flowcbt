// Package runtimeconfig berisi integrasi konfigurasi yang hanya boleh dibuat
// dari entrypoint cmd. Package ini sengaja berada di bawah cmd/internal agar
// tidak mengubah ownership backend/internal.
package runtimeconfig

import (
	"errors"
	"fmt"

	"flowcbt/backend/internal/config"
)

const (
	EnvironmentDevelopment = config.EnvironmentDevelopment
	EnvironmentTest        = config.EnvironmentTest
	EnvironmentStaging     = config.EnvironmentStaging
	EnvironmentProduction  = config.EnvironmentProduction
)

// NormalizeEnvironment mempertahankan helper string untuk caller cmd lama.
// Sumber kebenaran allowlist/alias berada di internal/config; nilai invalid
// dipetakan ke unknown agar guard security dapat fail-closed.
func NormalizeEnvironment(raw string) string {
	canonical, err := config.NormalizeEnvironment(raw)
	if err != nil {
		return "unknown"
	}
	return canonical
}

// ValidateEnvironment meneruskan allowlist owner config, termasuk penolakan
// nilai kosong/unknown, tanpa menduplikasi semantic yang dapat berbeda.
func ValidateEnvironment(raw string) error {
	if _, err := config.NormalizeEnvironment(raw); err != nil {
		return fmt.Errorf("APP_ENV tidak valid: %w", err)
	}
	return nil
}

// IsProductionEnvironment bersifat fail-closed untuk nilai invalid. Worker
// memakai ini untuk guard per-job; startup tetap wajib menjalankan FailFast
// agar error konfigurasi dilaporkan, bukan diam-diam diperlakukan sebagai dev.
func IsProductionEnvironment(raw string) bool {
	canonical, err := config.NormalizeEnvironment(raw)
	if err != nil {
		return true
	}
	return canonical == config.EnvironmentProduction
}

// FailFast menjalankan guard recovery production kemudian Config.FailFast.
// Validasi HTTPS kini berada di internal/config dan dipanggil langsung oleh
// Config.FailFast owner. Arah dependensi tetap cmd -> internal/config; config
// tidak mengimpor cmd/internal sehingga tidak ada import cycle.
func FailFast(cfg *config.Config) error {
	if cfg == nil {
		return errors.New("config nil")
	}
	canonicalEnv, err := config.NormalizeEnvironment(cfg.Env)
	if err != nil {
		return fmt.Errorf("APP_ENV tidak valid: %w", err)
	}
	// Kanonikkan juga struct yang dipakai setelah guard. Config.FailFast owner
	// memang menormalisasi receiver; mempertahankan side effect tersebut mencegah
	// modul lain melihat alias lama dengan perbandingan string yang berbeda.
	cfg.Env = canonicalEnv
	if err := ValidateProductionRecovery(cfg); err != nil {
		return err
	}
	return cfg.FailFast()
}

// ValidateProductionRecovery membatasi URL publik pada production agar tautan
// email/WhatsApp dan cookie yang menurunkan Secure dari URL tidak diam-diam
// memakai HTTP atau nilai kosong. Environment non-production tetap kompatibel
// dengan HTTP lokal sesuai allowlist owner config.
func ValidateProductionRecovery(cfg *config.Config) error {
	if cfg == nil {
		return errors.New("config nil")
	}
	canonicalEnv, err := config.NormalizeEnvironment(cfg.Env)
	if err != nil {
		return fmt.Errorf("APP_ENV tidak valid: %w", err)
	}
	if canonicalEnv != config.EnvironmentProduction {
		return nil
	}
	if err := config.ValidateHTTPSBaseURL(cfg.PublicBaseURL); err != nil {
		return fmt.Errorf("PUBLIC_BASE_URL production tidak aman: %w", err)
	}
	return nil
}

// ValidateHTTPSBaseURL diteruskan ke owner config agar wrapper dan pemanggil
// Config.FailFast memakai aturan HTTPS yang persis sama.
func ValidateHTTPSBaseURL(raw string) error {
	return config.ValidateHTTPSBaseURL(raw)
}
