package config

import (
	"testing"
	"time"
)

func TestResourceDefaultsAreConservative(t *testing.T) {
	for _, key := range []string{
		"DB_ADMIN_MAX_CONNS", "DB_APP_MAX_CONNS", "DB_MAX_CONN_LIFETIME",
		"DB_MAX_CONN_LIFETIME_JITTER", "DB_MAX_CONN_IDLE_TIME", "DB_HEALTH_CHECK_PERIOD",
		"DB_CONNECT_TIMEOUT", "DB_PING_TIMEOUT", "DB_QUERY_TIMEOUT", "IMPORT_MAX_ROWS",
	} {
		t.Setenv(key, "")
	}
	pool := LoadDBPool()
	if pool.AdminMaxConns != 4 || pool.AppMaxConns != 8 {
		t.Fatalf("default pool = admin %d app %d, want 4/8", pool.AdminMaxConns, pool.AppMaxConns)
	}
	if pool.QueryTimeout <= 0 || pool.ConnectTimeout <= 0 || pool.PingTimeout <= 0 {
		t.Fatalf("timeout pool harus positif: %+v", pool)
	}
	cfg := Load()
	if cfg.ImportMaxRows != DefaultImportMaxRows || cfg.UploadMaxBytes != DefaultUploadMaxBytes {
		t.Fatalf("default import/upload berubah: %+v", cfg)
	}
	if cfg.Argon2Concurrency < 1 || cfg.SSEMaxConnections < 1 {
		t.Fatalf("batas konkurensi harus positif: %+v", cfg)
	}
}

func TestResourceEnvironmentIsClamped(t *testing.T) {
	t.Setenv("DB_ADMIN_MAX_CONNS", "9999")
	t.Setenv("DB_APP_MAX_CONNS", "12")
	t.Setenv("DB_QUERY_TIMEOUT", "3")
	t.Setenv("IMPORT_MAX_ROWS", "999999")
	t.Setenv("ARGON2_CONCURRENCY", "3")
	pool := LoadDBPool()
	if pool.AdminMaxConns != 32 || pool.AppMaxConns != 12 || pool.QueryTimeout != 3*time.Second {
		t.Fatalf("pool env tidak diterapkan/di-clamp: %+v", pool)
	}
	cfg := Load()
	if cfg.ImportMaxRows != DefaultImportMaxRows || cfg.Argon2Concurrency != 3 {
		t.Fatalf("resource env tidak diterapkan/di-clamp: import=%d argon=%d", cfg.ImportMaxRows, cfg.Argon2Concurrency)
	}
}
