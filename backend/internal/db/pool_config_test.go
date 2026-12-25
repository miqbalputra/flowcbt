package db

import (
	"testing"
	"time"

	"flowcbt/backend/internal/config"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestConfigurePoolAppliesLimitsAndTimeouts(t *testing.T) {
	cfg, err := pgxpool.ParseConfig("postgres://user:pass@127.0.0.1:5432/db")
	if err != nil {
		t.Fatal(err)
	}
	limits := config.DefaultDBPoolConfig()
	limits.MaxConnLifetime = 11 * time.Minute
	limits.MaxConnIdleTime = 7 * time.Minute
	limits.ConnectTimeout = 3 * time.Second
	limits.PingTimeout = 2 * time.Second
	configurePool(cfg, 6, limits)
	if cfg.MaxConns != 6 || cfg.MinConns != 0 || cfg.MinIdleConns != 0 {
		t.Fatalf("batas koneksi salah: max=%d min=%d idle=%d", cfg.MaxConns, cfg.MinConns, cfg.MinIdleConns)
	}
	if cfg.MaxConnLifetime != limits.MaxConnLifetime || cfg.MaxConnIdleTime != limits.MaxConnIdleTime {
		t.Fatalf("lifecycle koneksi salah: %+v", cfg)
	}
	if cfg.ConnConfig.ConnectTimeout != 3*time.Second || cfg.PingTimeout != 2*time.Second {
		t.Fatalf("timeout tidak diterapkan: connect=%v ping=%v", cfg.ConnConfig.ConnectTimeout, cfg.PingTimeout)
	}
}
