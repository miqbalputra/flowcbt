package config

import (
	"os"
	"strings"
	"testing"
)

func unsetAppEnvironmentForTest(t *testing.T) {
	t.Helper()
	old, present := os.LookupEnv("APP_ENV")
	if err := os.Unsetenv("APP_ENV"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if present {
			_ = os.Setenv("APP_ENV", old)
		} else {
			_ = os.Unsetenv("APP_ENV")
		}
	})
}

func TestLoadUnsetAppEnvironmentFailsClosed(t *testing.T) {
	unsetAppEnvironmentForTest(t)
	cfg := Load()
	err := cfg.FailFast()
	if err == nil || !strings.Contains(err.Error(), "APP_ENV") {
		t.Fatalf("APP_ENV unset harus gagal sebelum entrypoint melanjutkan: %v", err)
	}
}

func TestExplicitDevelopmentAndTestRemainSupported(t *testing.T) {
	for _, environment := range []string{EnvironmentDevelopment, EnvironmentTest} {
		t.Run(environment, func(t *testing.T) {
			t.Setenv("APP_ENV", environment)
			cfg := Load()
			if err := cfg.FailFast(); err != nil {
				t.Fatalf("environment eksplisit %s harus didukung: %v", environment, err)
			}
			direct := &Config{Env: environment}
			if err := direct.FailFast(); err != nil {
				t.Fatalf("Config langsung %s harus didukung: %v", environment, err)
			}
		})
	}
}
