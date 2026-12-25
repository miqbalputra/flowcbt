package main

import (
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/config"
	"flowcbt/backend/internal/httpx"
)

func TestListenAddressDefaultsToLoopback(t *testing.T) {
	t.Setenv("HTTP_ADDR", "")
	if got := listenAddress("8080"); got != "127.0.0.1:8080" {
		t.Fatalf("default listen address = %q", got)
	}
	t.Setenv("HTTP_ADDR", "127.0.0.1:9090")
	if got := listenAddress("8080"); got != "127.0.0.1:9090" {
		t.Fatalf("explicit listen address = %q", got)
	}
}

func TestAPIDurationEnv(t *testing.T) {
	t.Setenv("API_TEST_DURATION", "250ms")
	if got := durationEnv("API_TEST_DURATION", time.Second); got != 250*time.Millisecond {
		t.Fatalf("duration = %s", got)
	}
	t.Setenv("API_TEST_DURATION", "0")
	if got := durationEnv("API_TEST_DURATION", 2*time.Second); got != 2*time.Second {
		t.Fatalf("zero harus fallback, got %s", got)
	}
}

func TestConfigureAPIRuntimeRejectsInvalidArgonConcurrency(t *testing.T) {
	if err := configureAPIRuntime(nil); err == nil {
		t.Fatal("config nil harus ditolak")
	}
	t.Cleanup(func() { _ = auth.ConfigureArgon2Concurrency(2) })
	err := configureAPIRuntime(&config.Config{Argon2Concurrency: 0})
	if err == nil || !strings.Contains(err.Error(), "ARGON2_CONCURRENCY") {
		t.Fatalf("Argon2 invalid harus mengembalikan error, got %v", err)
	}
}

func TestRunRejectsInvalidTrustedProxiesBeforeStartup(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("TRUSTED_PROXIES", "not-an-ip")
	t.Cleanup(func() { _ = httpx.ConfigureTrustedProxies(nil) })
	err := run(false)
	if err == nil || !strings.Contains(err.Error(), "TRUSTED_PROXIES") {
		t.Fatalf("proxy invalid harus menghentikan startup sebelum DB/listen, got %v", err)
	}
}

func TestAPIHTTPOptionsSeparateUploadAndBodyBudgets(t *testing.T) {
	for _, key := range []string{"HTTP_REQUEST_TIMEOUT", "HTTP_BODY_TIMEOUT", "HTTP_UPLOAD_TIMEOUT", "HTTP_UPLOAD_BODY_TIMEOUT", "HTTP_EXTENDED_TIMEOUT", "HTTP_EXTENDED_BODY_TIMEOUT", "HTTP_MAX_BODY_BYTES", "HTTP_MAX_UPLOAD_BYTES"} {
		t.Setenv(key, "")
	}
	opts := apiHTTPOptions(&config.Config{UploadMaxBytes: 20 << 20})
	if opts.RequestTimeout != 30*time.Second || opts.BodyTimeout != 15*time.Second {
		t.Fatalf("budget request biasa berubah: %+v", opts)
	}
	if opts.UploadRequestTimeout != 5*time.Minute || opts.UploadBodyTimeout != 5*time.Minute {
		t.Fatalf("budget upload tidak realistis: %+v", opts)
	}
	if opts.ExtendedRequestTimeout != 5*time.Minute || opts.ExtendedBodyTimeout != 30*time.Second {
		t.Fatalf("budget extended tidak realistis: %+v", opts)
	}
	if opts.BodyLimit != 5<<20 || opts.UploadBodyLimit != 22020096 {
		t.Fatalf("body limit = %d/%d, want 5MiB/22020096 (21MiB)", opts.BodyLimit, opts.UploadBodyLimit)
	}
	t.Setenv("HTTP_MAX_UPLOAD_BYTES", "23068672")
	opts = apiHTTPOptions(&config.Config{UploadMaxBytes: 20 << 20})
	if opts.UploadBodyLimit != 23068672 {
		t.Fatalf("legacy override proxy harus tetap dihormati, got %d", opts.UploadBodyLimit)
	}
	t.Setenv("HTTP_MAX_UPLOAD_BYTES", " ")
	opts = apiHTTPOptions(&config.Config{UploadMaxBytes: 20 << 20})
	if opts.UploadBodyLimit != 22020096 {
		t.Fatalf("override kosong harus memakai default Go 21MiB, got %d", opts.UploadBodyLimit)
	}
	t.Setenv("HTTP_UPLOAD_TIMEOUT", "2m")
	t.Setenv("HTTP_MAX_UPLOAD_BYTES", "12345")
	opts = apiHTTPOptions(&config.Config{UploadMaxBytes: 20 << 20})
	if opts.UploadRequestTimeout != 2*time.Minute || opts.UploadBodyLimit != 12345 {
		t.Fatalf("override upload tidak diterapkan: %+v", opts)
	}
}

func TestAPIHTTPOptionsUploadLimitCannotOverflow(t *testing.T) {
	for _, key := range []string{"HTTP_MAX_BODY_BYTES", "HTTP_MAX_UPLOAD_BYTES"} {
		t.Setenv(key, "")
	}
	opts := apiHTTPOptions(&config.Config{UploadMaxBytes: int64(1<<63 - 1)})
	if opts.UploadBodyLimit != maxUploadBodyLimit {
		t.Fatalf("limit overflow tidak di-cap: %d", opts.UploadBodyLimit)
	}
}
