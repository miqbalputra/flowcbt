package platform

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// RateLimiter membatasi percobaan per kunci (login/token) — FR-1.2, anti brute-force (Bagian 12).
// Implementasi default in-memory; dengan REDIS_URL tersedia, bisa diganti impl Redis.
type RateLimiter interface {
	// Allow mengembalikan true bila masih dalam batas; mengembalikan retryAfter bila ditolak.
	Allow(ctx context.Context, key string, limit int, window time.Duration) (allowed bool, retryAfter time.Duration)
}

type MemLimiter struct {
	mu   sync.Mutex
	hits map[string][]time.Time
}

func NewMemLimiter() *MemLimiter {
	return &MemLimiter{hits: map[string][]time.Time{}}
}

// maxMemKeys membatasi pertumbuhan map MemLimiter (anti memory-DoS saat Redis
// tidak tersedia): bila jumlah kunci melebihi ini, kunci kedaluwarsa disapu.
const maxMemKeys = 8192

func (m *MemLimiter) Allow(ctx context.Context, key string, limit int, window time.Duration) (bool, time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	cutoff := now.Add(-window)
	if len(m.hits) > maxMemKeys {
		// sapu kunci yang seluruh hit-nya sudah kedaluwarsa
		for k, ts := range m.hits {
			last := ts[len(ts)-1]
			if !last.After(cutoff) {
				delete(m.hits, k)
			}
		}
	}
	var kept []time.Time
	for _, t := range m.hits[key] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= limit {
		retry := kept[0].Add(window).Sub(now)
		if retry < 0 {
			retry = 0
		}
		m.hits[key] = kept
		return false, retry
	}
	m.hits[key] = append(kept, now)
	return true, 0
}

// RedisLimiter menggunakan Redis (SLIDING window sederhana via INCR+EXPIRE).
type RedisLimiter struct {
	Do         func(ctx context.Context, key string, limit int, window time.Duration) (bool, time.Duration, error)
	FailClosed bool // B-06: di produksi, Redis mati harus menolak (bukan mengizinkan) endpoint auth.
}

func (r RedisLimiter) Allow(ctx context.Context, key string, limit int, window time.Duration) (bool, time.Duration) {
	ok, retry, err := r.Do(ctx, key, limit, window)
	if err != nil {
		if r.FailClosed {
			return false, window
		}
		return true, 0
	}
	return ok, retry
}

// NewRateLimiter: bila Redis dikonfigurasi, limiter WAJIB fail-closed saat Redis
// error (apa pun env-nya) — rate limit yang gagal-open bisa disalahgunakan.
func NewRateLimiter(redisURL string, failClosed bool) RateLimiter {
	if redisURL != "" {
		return &RedisLimiter{Do: redisAllowFactory(redisURL), FailClosed: true}
	}
	return NewMemLimiter()
}

func redisAllowFactory(redisURL string) func(ctx context.Context, key string, limit int, window time.Duration) (bool, time.Duration, error) {
	return func(ctx context.Context, key string, limit int, window time.Duration) (bool, time.Duration, error) {
		rdb := getRedisClient(redisURL)
		k := fmt.Sprintf("rl:%s", key)
		n, err := rdb.Incr(ctx, k).Result()
		if err != nil {
			return true, 0, err
		}
		if n == 1 {
			// kunci kadaluarsa wajib terset; bila gagal, kunci bisa hidup selamanya
			// (limit macet permanen) — kembalikan error agar limiter fail-closed.
			if _, err := rdb.Expire(ctx, k, window).Result(); err != nil {
				return true, 0, err
			}
		}
		if int(n) > limit {
			ttl, _ := rdb.TTL(ctx, k).Result()
			return false, ttl, nil
		}
		return true, 0, nil
	}
}
