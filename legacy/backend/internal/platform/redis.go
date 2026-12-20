package platform

import (
	"strings"
	"sync"

	"github.com/redis/go-redis/v9"
)

var (
	redisMu    sync.Mutex
	redisCache = map[string]*redis.Client{}
)

// getRedisClient mengurai REDIS_URL dengan benar: bila ber-skema (redis:// atau
// rediss://) memakai ParseURL (password/DB ikut terbaca); bila hanya host:port,
// diperlakukan sebagai Addr. Client di-cache per URL.
func getRedisClient(url string) *redis.Client {
	redisMu.Lock()
	defer redisMu.Unlock()
	if c, ok := redisCache[url]; ok {
		return c
	}
	var c *redis.Client
	if strings.HasPrefix(url, "redis://") || strings.HasPrefix(url, "rediss://") {
		opt, err := redis.ParseURL(url)
		if err != nil {
			opt = &redis.Options{Addr: url}
		}
		c = redis.NewClient(opt)
	} else {
		c = redis.NewClient(&redis.Options{Addr: url})
	}
	redisCache[url] = c
	return c
}

// RedisClient mengembalikan client Redis bila REDIS_URL di-set, jika tidak nil.
func RedisClient(cfg Config) *redis.Client {
	if cfg.RedisURL == "" {
		return nil
	}
	return getRedisClient(cfg.RedisURL)
}
