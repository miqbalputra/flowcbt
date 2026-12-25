package db

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestSnapshotPoolMetricsNilAndLazyPool(t *testing.T) {
	if got := SnapshotPoolMetrics(nil); got != nil {
		t.Fatalf("pool nil harus menghasilkan metric unavailable, got=%+v", got)
	}

	// NewWithConfig bersifat lazy: test ini memverifikasi gauge/counter tanpa
	// membuka koneksi jaringan. Integrasi/load test memverifikasi counter nyata.
	cfg, err := pgxpool.ParseConfig("postgres://metric:metric@127.0.0.1:1/metric?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 7
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	got := SnapshotPoolMetrics(pool)
	if got == nil {
		t.Fatal("pool tersedia menghasilkan metric nil")
	}
	if got.MaxConns != 7 || got.TotalConns != 0 || got.AcquiredConns != 0 || got.IdleConns != 0 {
		t.Fatalf("gauge awal salah: %+v", got)
	}
	if got.AcquireCountTotal != 0 || got.EmptyAcquireCountTotal != 0 ||
		got.EmptyAcquireWaitUsTotal != 0 || got.CanceledAcquireCountTotal != 0 {
		t.Fatalf("counter awal harus nol: %+v", got)
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{
		`"max_conns":7`, `"empty_acquire_count_total":0`,
		`"empty_acquire_wait_us_total":0`, `"canceled_acquire_count_total":0`,
	} {
		if !strings.Contains(string(encoded), field) {
			t.Errorf("JSON metric tidak memuat %s: %s", field, encoded)
		}
	}
}
