package config

import (
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultUploadMaxBytes = int64(20 << 20)
	DefaultImportMaxRows  = 1000
)

// DBPoolConfig mengatur kedua pool. Defaultnya sengaja konservatif untuk host
// 2 GB: maksimal 12 koneksi PostgreSQL secara total, tanpa koneksi idle yang
// dipaksa tetap hidup. Nilai nol pada struct diisi dari DefaultDBPoolConfig agar
// pemanggil lama dan unit test tetap aman.
type DBPoolConfig struct {
	AdminMaxConns         int32
	AppMaxConns           int32
	MaxConnLifetime       time.Duration
	MaxConnLifetimeJitter time.Duration
	MaxConnIdleTime       time.Duration
	HealthCheckPeriod     time.Duration
	ConnectTimeout        time.Duration
	PingTimeout           time.Duration
	QueryTimeout          time.Duration
}

func DefaultDBPoolConfig() DBPoolConfig {
	return DBPoolConfig{
		AdminMaxConns:         4,
		AppMaxConns:           8,
		MaxConnLifetime:       30 * time.Minute,
		MaxConnLifetimeJitter: 5 * time.Minute,
		MaxConnIdleTime:       5 * time.Minute,
		HealthCheckPeriod:     30 * time.Second,
		ConnectTimeout:        5 * time.Second,
		PingTimeout:           2 * time.Second,
		QueryTimeout:          30 * time.Second,
	}
}

// WithDefaults melengkapi nilai nol tanpa menimpa batas yang diisi eksplisit.
func (c DBPoolConfig) WithDefaults() DBPoolConfig {
	d := DefaultDBPoolConfig()
	if c.AdminMaxConns == 0 {
		c.AdminMaxConns = d.AdminMaxConns
	}
	if c.AppMaxConns == 0 {
		c.AppMaxConns = d.AppMaxConns
	}
	if c.MaxConnLifetime == 0 {
		c.MaxConnLifetime = d.MaxConnLifetime
	}
	if c.MaxConnLifetimeJitter == 0 {
		c.MaxConnLifetimeJitter = d.MaxConnLifetimeJitter
	}
	if c.MaxConnIdleTime == 0 {
		c.MaxConnIdleTime = d.MaxConnIdleTime
	}
	if c.HealthCheckPeriod == 0 {
		c.HealthCheckPeriod = d.HealthCheckPeriod
	}
	if c.ConnectTimeout == 0 {
		c.ConnectTimeout = d.ConnectTimeout
	}
	if c.PingTimeout == 0 {
		c.PingTimeout = d.PingTimeout
	}
	if c.QueryTimeout == 0 {
		c.QueryTimeout = d.QueryTimeout
	}
	return c
}

type Config struct {
	HTTPPort string
	Env      string

	DatabaseURL    string // admin/superuser pool (auth, migrasi, superadmin)
	DatabaseAppURL string // pool tenant (role flowcbt_app, RLS enforced)
	DBPool         DBPoolConfig

	JWTSecret       string
	AccessTokenTTL  time.Duration
	RefreshTokenTTL time.Duration

	SeedSuperAdminEmail string
	SeedSuperAdminPass  string

	// PublicBaseURL alamat publik aplikasi (tautan di pesan WhatsApp/QR); opsional.
	PublicBaseURL string
	// CORSAllowedOrigins dipisah koma; "*" (default) untuk pengembangan.
	// Produksi sebaiknya eksplisit, mis. "http://129.226.92.76:5173".
	CORSAllowedOrigins []string

	UploadDir                  string
	UploadMaxBytes             int64
	UploadMultipartMemoryBytes int64
	ImportMaxRows              int
	// Penyimpanan media per tenant default 1 GB (konfigurasi PRD 3.2)
	StorageMediaPerTenantBytes int64
	CardsMaxImageBytes         int64
	CardsMaxPDFRows            int

	// Argon2Concurrency membatasi operasi hash/verify yang berjalan serentak di
	// satu proses; parameter memory/iterations Argon2 tidak diturunkan.
	Argon2Concurrency int
	// TrustedProxies berisi IP/CIDR proxy yang boleh meneruskan X-Forwarded-For.
	// Kosong berarti header forwarding dari semua peer diabaikan.
	TrustedProxies []string

	SSEMaxConnections int
	SSECacheTTL       time.Duration
	SSEQueryTimeout   time.Duration
	SSEWriteTimeout   time.Duration

	// SnapshotEncryptionKey mengenkripsi foto proktor at-rest (AES-256-GCM,
	// 64 karakter hex = 32 byte). Produksi wajib diisi (FailFast); kosong di
	// development berarti snapshot disimpan apa adanya (legacy).
	SnapshotEncryptionKey string

	// MetricsToken membuka endpoint GET /metrics (Prometheus) melalui
	// Authorization: Bearer atau X-Metrics-Token. Kosong = endpoint tidak dipasang.
	MetricsToken string
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func intEnv(key string, def, min, max int) int {
	v, err := strconv.Atoi(strings.TrimSpace(os.Getenv(key)))
	if err != nil {
		return def
	}
	if v < min {
		return min
	}
	if v > max {
		return max
	}
	return v
}

func int64Env(key string, def, min, max int64) int64 {
	v, err := strconv.ParseInt(strings.TrimSpace(os.Getenv(key)), 10, 64)
	if err != nil {
		return def
	}
	if v < min {
		return min
	}
	if v > max {
		return max
	}
	return v
}

func durationEnv(key string, def, min, max time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	v, err := time.ParseDuration(raw)
	if err != nil {
		// Angka polos dibaca sebagai detik agar variabel ops/deployment sederhana.
		if seconds, intErr := strconv.Atoi(raw); intErr == nil {
			v = time.Duration(seconds) * time.Second
		} else {
			return def
		}
	}
	if v < min {
		return min
	}
	if v > max {
		return max
	}
	return v
}

func Argon2ConcurrencyFromEnv() int {
	return intEnv("ARGON2_CONCURRENCY", 2, 1, 64)
}

func TrustedProxiesFromEnv() []string {
	raw := strings.Split(os.Getenv("TRUSTED_PROXIES"), ",")
	out := make([]string, 0, len(raw))
	for _, proxy := range raw {
		if proxy = strings.TrimSpace(proxy); proxy != "" {
			out = append(out, proxy)
		}
	}
	return out
}

func LoadDBPool() DBPoolConfig {
	d := DefaultDBPoolConfig()
	return DBPoolConfig{
		AdminMaxConns:         int32(intEnv("DB_ADMIN_MAX_CONNS", int(d.AdminMaxConns), 1, 32)),
		AppMaxConns:           int32(intEnv("DB_APP_MAX_CONNS", int(d.AppMaxConns), 1, 64)),
		MaxConnLifetime:       durationEnv("DB_MAX_CONN_LIFETIME", d.MaxConnLifetime, time.Minute, 24*time.Hour),
		MaxConnLifetimeJitter: durationEnv("DB_MAX_CONN_LIFETIME_JITTER", d.MaxConnLifetimeJitter, 0, time.Hour),
		MaxConnIdleTime:       durationEnv("DB_MAX_CONN_IDLE_TIME", d.MaxConnIdleTime, time.Second, 24*time.Hour),
		HealthCheckPeriod:     durationEnv("DB_HEALTH_CHECK_PERIOD", d.HealthCheckPeriod, time.Second, 15*time.Minute),
		ConnectTimeout:        durationEnv("DB_CONNECT_TIMEOUT", d.ConnectTimeout, time.Second, 2*time.Minute),
		PingTimeout:           durationEnv("DB_PING_TIMEOUT", d.PingTimeout, time.Second, time.Minute),
		QueryTimeout:          durationEnv("DB_QUERY_TIMEOUT", d.QueryTimeout, time.Second, 10*time.Minute),
	}
}

func Load() *Config {
	accessTTL := 15 * time.Minute
	if m, err := strconv.Atoi(env("ACCESS_TTL_MIN", "15")); err == nil && m > 0 {
		accessTTL = time.Duration(m) * time.Minute
	}
	refreshTTL := 30 * 24 * time.Hour
	if d, err := strconv.Atoi(env("REFRESH_TTL_DAYS", "30")); err == nil && d > 0 {
		refreshTTL = time.Duration(d) * 24 * time.Hour
	}
	return &Config{
		HTTPPort:                   env("HTTP_PORT", "8080"),
		Env:                        environmentForLoad(appEnvironmentFromEnv()),
		DatabaseURL:                env("DATABASE_URL", defaultAdminDNS),
		DatabaseAppURL:             env("DATABASE_APP_URL", developmentAppDSN),
		DBPool:                     LoadDBPool(),
		JWTSecret:                  env("JWT_SECRET", "dev-secret-change-me-in-production"),
		AccessTokenTTL:             accessTTL,
		RefreshTokenTTL:            refreshTTL,
		SeedSuperAdminEmail:        env("SEED_SUPERADMIN_EMAIL", "superadmin@flowcbt.id"),
		SeedSuperAdminPass:         env("SEED_SUPERADMIN_PASS", "Admin#12345"),
		PublicBaseURL:              env("PUBLIC_BASE_URL", ""),
		CORSAllowedOrigins:         strings.Split(env("CORS_ALLOWED_ORIGINS", "*"), ","),
		UploadDir:                  env("UPLOAD_DIR", "./data/uploads"),
		UploadMaxBytes:             int64Env("UPLOAD_MAX_BYTES", DefaultUploadMaxBytes, 1<<10, 64<<20),
		UploadMultipartMemoryBytes: int64Env("UPLOAD_MULTIPART_MEMORY_BYTES", 1<<20, 32<<10, 8<<20),
		ImportMaxRows:              intEnv("IMPORT_MAX_ROWS", DefaultImportMaxRows, 1, DefaultImportMaxRows),
		StorageMediaPerTenantBytes: int64Env("STORAGE_MEDIA_PER_TENANT_BYTES", 1<<30, 1<<20, 1<<40),
		CardsMaxImageBytes:         int64Env("CARDS_MAX_IMAGE_BYTES", 5<<20, 64<<10, 20<<20),
		CardsMaxPDFRows:            intEnv("CARDS_MAX_PDF_ROWS", 2000, 1, 10000),
		Argon2Concurrency:          Argon2ConcurrencyFromEnv(),
		TrustedProxies:             TrustedProxiesFromEnv(),
		SSEMaxConnections:          intEnv("SSE_MAX_CONNECTIONS", 32, 1, 1024),
		SSECacheTTL:                durationEnv("SSE_CACHE_TTL", 2*time.Second, 100*time.Millisecond, time.Minute),
		SSEQueryTimeout:            durationEnv("SSE_QUERY_TIMEOUT", 15*time.Second, time.Second, 2*time.Minute),
		SSEWriteTimeout:            durationEnv("SSE_WRITE_TIMEOUT", 15*time.Second, time.Second, 2*time.Minute),
		SnapshotEncryptionKey:      env("SNAPSHOT_ENCRYPTION_KEY", ""),
		MetricsToken:               strings.TrimSpace(os.Getenv("METRICS_TOKEN")),
	}
}

// Kredensial legacy hanya dipakai sebagai denylist agar tidak bisa dipakai
// kembali di production. developmentAppDSN sengaja tidak mempunyai password;
// bootstrap app role wajib menerima secret dari environment/secret manager.
const (
	defaultJWTSecret     = "dev-secret-change-me-in-production"
	defaultSeedPass      = "Admin#12345"
	defaultAdminUsername = "flowcbt"
	defaultAdminPassword = "flowcbt_dev"
	defaultAppUsername   = "flowcbt_app"
	defaultAppPassword   = "app_user_dev"
	defaultAdminDNS      = "postgres://flowcbt:flowcbt_dev@127.0.0.1:5433/flowcbt?sslmode=disable"
	defaultAppDNS        = "postgres://flowcbt_app:app_user_dev@127.0.0.1:5433/flowcbt?sslmode=disable"
	developmentAppDSN    = "postgres://flowcbt_app@127.0.0.1:5433/flowcbt?sslmode=disable"
)
