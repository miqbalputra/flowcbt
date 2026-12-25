package main

import (
	"context"
	"testing"

	"flowcbt/backend/internal/app"
	"flowcbt/backend/internal/config"
)

func TestValidateWorkerProductionSMTP(t *testing.T) {
	if err := validateWorkerProduction(nil); err == nil {
		t.Fatal("config nil harus ditolak")
	}
	t.Setenv("SMTP_HOST", "")
	if err := validateWorkerProduction(&config.Config{Env: "development"}); err != nil {
		t.Fatalf("development harus tetap log-only: %v", err)
	}
	if err := validateWorkerProduction(&config.Config{Env: "production"}); err == nil {
		t.Fatal("production tanpa SMTP_HOST harus gagal start")
	}
	t.Setenv("SMTP_HOST", "smtp.example.test")
	if err := validateWorkerProduction(&config.Config{Env: "production"}); err != nil {
		t.Fatalf("production dengan SMTP_HOST ditolak: %v", err)
	}
}

func TestProcessEmailJobProductionNeverLogOnly(t *testing.T) {
	t.Setenv("SMTP_HOST", "")
	a := app.New(&config.Config{Env: "production"}, nil)
	err := processEmailJob(context.Background(), a, jobItem{
		ID:      100,
		Payload: []byte(`{"to":"siswa@example.test","subject":"uji","body":"uji"}`),
	})
	if err == nil {
		t.Fatal("production tanpa SMTP_HOST tidak boleh mengembalikan sukses log-only")
	}
}

func TestProcessEmailJobDevelopmentRemainsLogOnly(t *testing.T) {
	t.Setenv("SMTP_HOST", "")
	a := app.New(&config.Config{Env: "development"}, nil)
	if err := processEmailJob(context.Background(), a, jobItem{
		ID:      101,
		Payload: []byte(`{"to":"siswa@example.test","subject":"uji","body":"uji"}`),
	}); err != nil {
		t.Fatalf("development log-only berubah: %v", err)
	}
}

func TestProductionEnvironmentAliasesNeverEnableLogOnly(t *testing.T) {
	for _, env := range []string{"production", " PROD ", "PrOd", "production\n"} {
		t.Setenv("SMTP_HOST", "")
		a := app.New(&config.Config{Env: env}, nil)
		if !isProductionEnvironment(a) {
			t.Errorf("environment %q tidak dikenali sebagai production", env)
		}
		if err := processEmailJob(context.Background(), a, jobItem{
			ID: 102, Payload: []byte(`{"to":"siswa@example.test","subject":"uji","body":"uji"}`),
		}); err == nil {
			t.Errorf("environment %q membuka log-only production", env)
		}
	}
}

func TestValidateWorkerProductionRejectsExplicitPlaintextAlias(t *testing.T) {
	t.Setenv("SMTP_HOST", "smtp.example.test")
	t.Setenv("SMTP_PORT", "587")
	t.Setenv("SMTP_TLS_MODE", "plaintext")
	if err := validateWorkerProduction(&config.Config{Env: " PROD "}); err == nil {
		t.Fatal("alias production dengan plaintext eksplisit harus gagal startup")
	}
}
