package config

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

const (
	EnvironmentDevelopment = "development"
	EnvironmentTest        = "test"
	EnvironmentStaging     = "staging"
	EnvironmentProduction  = "production"
)

var environmentAliases = map[string]string{
	"development": EnvironmentDevelopment,
	"dev":         EnvironmentDevelopment,
	"local":       EnvironmentDevelopment,
	"test":        EnvironmentTest,
	"testing":     EnvironmentTest,
	"staging":     EnvironmentStaging,
	"stage":       EnvironmentStaging,
	"production":  EnvironmentProduction,
	"prod":        EnvironmentProduction,
}

// NormalizeEnvironment memetakan alias yang secara eksplisit didukung ke satu
// nilai kanonik. Value kosong atau di luar allowlist adalah error; tidak pernah
// diam-diam dianggap development.
func NormalizeEnvironment(raw string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(raw))
	if normalized == "" {
		return "", errors.New("value kosong; gunakan development, test, staging, atau production")
	}
	if canonical, ok := environmentAliases[normalized]; ok {
		return canonical, nil
	}
	return "", fmt.Errorf("unknown value %q; allowlist: development/dev/local, test/testing, staging/stage, production/prod", raw)
}

func appEnvironmentFromEnv() string {
	raw, ok := os.LookupEnv("APP_ENV")
	if !ok {
		// Jangan menebak development pada entrypoint. Nilai invalid ini sengaja
		// dipertahankan agar FailFast berhenti sebelum migrasi/pool/listen.
		return ""
	}
	return raw
}

// environmentForLoad mempertahankan value invalid agar FailFast dapat
// melaporkannya. Load tidak mempunyai return error dan tidak boleh menelan
// unknown environment menjadi development.
func environmentForLoad(raw string) string {
	canonical, err := NormalizeEnvironment(raw)
	if err != nil {
		return raw
	}
	return canonical
}

// NormalizeEnvironment menormalisasi Env pada struct, termasuk struct yang
// dibuat langsung oleh caller dan bukan melalui Load.
func (c *Config) NormalizeEnvironment() error {
	if c == nil {
		return errors.New("config nil")
	}
	canonical, err := NormalizeEnvironment(c.Env)
	if err != nil {
		return fmt.Errorf("APP_ENV tidak valid: %w", err)
	}
	c.Env = canonical
	return nil
}

// IsProduction dapat dipakai cmd setelah FailFast/NormalizeEnvironment.
// Value invalid tidak pernah dianggap production; FailFast wajib tetap
// dijalankan karena IsProduction sengaja tidak menyembunyikan error config.
func (c *Config) IsProduction() bool {
	if c == nil {
		return false
	}
	canonical, err := NormalizeEnvironment(c.Env)
	return err == nil && canonical == EnvironmentProduction
}
