package db

import "github.com/jackc/pgx/v5/pgxpool"

// PoolMetrics adalah snapshot cumulative counter dan gauge pgxpool. Counter
// dengan suffix _total hanya boleh dibandingkan antar scrape pada proses yang
// sama; restart meresetnya. EmptyAcquire mengukur acquire berhasil yang harus
// menunggu resource dilepaskan/dibuat karena pool kosong, bukan query DB lama.
type PoolMetrics struct {
	MaxConns                  int32 `json:"max_conns"`
	TotalConns                int32 `json:"total_conns"`
	AcquiredConns             int32 `json:"acquired_conns"`
	IdleConns                 int32 `json:"idle_conns"`
	ConstructingConns         int32 `json:"constructing_conns"`
	AcquireCountTotal         int64 `json:"acquire_count_total"`
	AcquireDurationUsTotal    int64 `json:"acquire_duration_us_total"`
	EmptyAcquireCountTotal    int64 `json:"empty_acquire_count_total"`
	EmptyAcquireWaitUsTotal   int64 `json:"empty_acquire_wait_us_total"`
	CanceledAcquireCountTotal int64 `json:"canceled_acquire_count_total"`
	NewConnsCountTotal        int64 `json:"new_conns_count_total"`
	MaxLifetimeDestroyTotal   int64 `json:"max_lifetime_destroy_count_total"`
	MaxIdleDestroyTotal       int64 `json:"max_idle_destroy_count_total"`
}

// SnapshotPoolMetrics mengembalikan nil untuk pool yang tidak tersedia agar
// observability tidak menyamarkan DB nil sebagai pool sehat dengan nilai nol.
func SnapshotPoolMetrics(pool *pgxpool.Pool) *PoolMetrics {
	if pool == nil {
		return nil
	}
	stat := pool.Stat()
	return &PoolMetrics{
		MaxConns:                  stat.MaxConns(),
		TotalConns:                stat.TotalConns(),
		AcquiredConns:             stat.AcquiredConns(),
		IdleConns:                 stat.IdleConns(),
		ConstructingConns:         stat.ConstructingConns(),
		AcquireCountTotal:         stat.AcquireCount(),
		AcquireDurationUsTotal:    stat.AcquireDuration().Microseconds(),
		EmptyAcquireCountTotal:    stat.EmptyAcquireCount(),
		EmptyAcquireWaitUsTotal:   stat.EmptyAcquireWaitTime().Microseconds(),
		CanceledAcquireCountTotal: stat.CanceledAcquireCount(),
		NewConnsCountTotal:        stat.NewConnsCount(),
		MaxLifetimeDestroyTotal:   stat.MaxLifetimeDestroyCount(),
		MaxIdleDestroyTotal:       stat.MaxIdleDestroyCount(),
	}
}
