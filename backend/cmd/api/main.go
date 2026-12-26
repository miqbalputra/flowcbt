package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"flowcbt/backend/cmd/internal/httpruntime"
	"flowcbt/backend/cmd/internal/runtimeconfig"
	"flowcbt/backend/internal/api"
	"flowcbt/backend/internal/app"
	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/config"
	"flowcbt/backend/internal/db"
	"flowcbt/backend/internal/httpx"
)

const (
	defaultStartupTimeout               = 30 * time.Second
	defaultMigrationTimeout             = 60 * time.Second
	defaultShutdownTimeout              = 45 * time.Second
	defaultUploadDrainTimeout           = 30 * time.Second
	defaultRequestTimeout               = 30 * time.Second
	defaultBodyTimeout                  = 15 * time.Second
	defaultUploadRequestTimeout         = 5 * time.Minute
	defaultUploadBodyTimeout            = 5 * time.Minute
	defaultExtendedRequestTimeout       = 5 * time.Minute
	defaultExtendedBodyTimeout          = 30 * time.Second
	defaultJSONBodyLimit          int64 = 5 << 20
	maxUploadBodyLimit            int64 = 65 << 20
)

func main() {
	migrateOnly := flag.Bool("migrate-only", false, "jalankan migrasi lalu keluar tanpa membuka HTTP server")
	rotateAppRoleOnly := flag.Bool("rotate-app-role-credentials", false, "rotasi credential role app sebagai maintenance eksplisit lalu keluar tanpa membuka HTTP server")
	flag.Parse()
	if err := runWithOptions(*migrateOnly, *rotateAppRoleOnly); err != nil {
		slog.Error("API berhenti", "err", err)
		os.Exit(1)
	}
}

func run(migrateOnly bool) error {
	return runWithOptions(migrateOnly, false)
}

func runWithOptions(migrateOnly, rotateAppRoleOnly bool) error {
	if migrateOnly && rotateAppRoleOnly {
		return errors.New("-migrate-only dan -rotate-app-role-credentials tidak boleh dipakai bersamaan")
	}
	cfg := config.Load()
	if err := runtimeconfig.FailFast(cfg); err != nil {
		return fmt.Errorf("tolak start: %w", err)
	}
	// Validasi dilakukan di entrypoint sebelum migration/listen agar konfigurasi
	// invalid mengembalikan error, bukan hanya fail-closed di router.
	if err := configureAPIRuntime(cfg); err != nil {
		return err
	}

	if rotateAppRoleOnly {
		if err := rotateAppRoleCredentials(cfg); err != nil {
			return err
		}
		slog.Info("rotasi credential app role selesai; terminasi backend lama tetap menjadi langkah maintenance operasional")
		return nil
	}

	if err := migrate(cfg); err != nil {
		return err
	}
	if migrateOnly {
		slog.Info("migrasi selesai")
		return nil
	}

	startupCtx, startupCancel := context.WithTimeout(context.Background(), durationEnv("STARTUP_TIMEOUT", defaultStartupTimeout))
	database, err := db.ConnectWithPoolConfig(startupCtx, cfg.DatabaseURL, cfg.DatabaseAppURL, cfg.DBPool)
	if err != nil {
		startupCancel()
		return fmt.Errorf("koneksi DB gagal: %w", err)
	}
	seed(startupCtx, database, cfg)
	startupErr := startupCtx.Err()
	startupCancel()
	if startupErr != nil {
		database.Close()
		return fmt.Errorf("startup melampaui batas waktu: %w", startupErr)
	}
	defer database.Close()

	a := app.New(cfg, database)
	handler, requestTracker := httpruntime.New(api.NewRouter(a), apiHTTPOptions(cfg))
	srv := &http.Server{
		Addr:    listenAddress(cfg.HTTPPort),
		Handler: handler,
		// ReadTimeout global sengaja 0: ia memotong upload dan SSE. Header
		// tetap dibatasi; body/request/upload memakai deadline per route di
		// httpruntime, sedangkan SSE hanya memakai write deadline per event.
		ReadHeaderTimeout: durationEnv("HTTP_READ_HEADER_TIMEOUT", 5*time.Second),
		ReadTimeout:       0,
		WriteTimeout:      0,
		IdleTimeout:       durationEnv("HTTP_IDLE_TIMEOUT", 120*time.Second),
		MaxHeaderBytes:    1 << 20,
	}

	serverErr := make(chan error, 1)
	go func() {
		slog.Info("Nilayku API berjalan", "addr", srv.Addr, "env", cfg.Env)
		serverErr <- srv.ListenAndServe()
	}()

	signalCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	select {
	case err := <-serverErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("server berhenti: %w", err)
		}
		return nil
	case <-signalCtx.Done():
		slog.Info("sinyal berhenti diterima; graceful shutdown")
	}

	if err := httpruntime.Shutdown(srv, requestTracker,
		durationEnv("SHUTDOWN_TIMEOUT", defaultShutdownTimeout),
		shutdownUploadDrainTimeout()); err != nil {
		_ = srv.Close()
		return err
	}
	if err := <-serverErr; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("server berhenti saat shutdown: %w", err)
	}
	return nil
}

func apiHTTPOptions(cfg *config.Config) httpruntime.Options {
	uploadLimit := maxUploadBodyLimit
	if cfg != nil && cfg.UploadMaxBytes > 0 {
		if cfg.UploadMaxBytes >= maxUploadBodyLimit-httpx.MultipartOverheadBytes {
			uploadLimit = maxUploadBodyLimit
		} else {
			uploadLimit = cfg.UploadMaxBytes + httpx.MultipartOverheadBytes
		}
	}
	return httpruntime.Options{
		RequestTimeout:         durationEnv("HTTP_REQUEST_TIMEOUT", defaultRequestTimeout),
		BodyTimeout:            durationEnv("HTTP_BODY_TIMEOUT", defaultBodyTimeout),
		UploadRequestTimeout:   durationEnv("HTTP_UPLOAD_TIMEOUT", defaultUploadRequestTimeout),
		UploadBodyTimeout:      durationEnv("HTTP_UPLOAD_BODY_TIMEOUT", defaultUploadBodyTimeout),
		ExtendedRequestTimeout: durationEnv("HTTP_EXTENDED_TIMEOUT", defaultExtendedRequestTimeout),
		ExtendedBodyTimeout:    durationEnv("HTTP_EXTENDED_BODY_TIMEOUT", defaultExtendedBodyTimeout),
		BodyLimit:              positiveInt64Env("HTTP_MAX_BODY_BYTES", defaultJSONBodyLimit),
		UploadBodyLimit:        positiveInt64Env("HTTP_MAX_UPLOAD_BYTES", uploadLimit),
	}
}

func positiveInt64Env(key string, fallback int64) int64 {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err == nil && value > 0 {
		return value
	}
	slog.Warn("batas body tidak valid; memakai default", "key", key, "value", raw, "default", fallback)
	return fallback
}

func shutdownUploadDrainTimeout() time.Duration {
	// UPLOAD_DRAIN_TIMEOUT adalah alias singkat untuk deployment lama;
	// nama kanonik baru membuat relasinya dengan SHUTDOWN_TIMEOUT eksplisit.
	if strings.TrimSpace(os.Getenv("UPLOAD_DRAIN_TIMEOUT")) != "" {
		return durationEnv("UPLOAD_DRAIN_TIMEOUT", defaultUploadDrainTimeout)
	}
	return durationEnv("SHUTDOWN_UPLOAD_DRAIN_TIMEOUT", defaultUploadDrainTimeout)
}

func configureAPIRuntime(cfg *config.Config) error {
	if cfg == nil {
		return errors.New("config nil")
	}
	if err := httpx.ConfigureTrustedProxies(cfg.TrustedProxies); err != nil {
		return fmt.Errorf("TRUSTED_PROXIES tidak valid: %w", err)
	}
	if err := auth.ConfigureArgon2Concurrency(cfg.Argon2Concurrency); err != nil {
		return fmt.Errorf("ARGON2_CONCURRENCY tidak valid: %w", err)
	}
	return nil
}

// migrateWithAppURL adalah seam test; produksi selalu menunjuk ke
// db.MigrateWithAppURL dan tidak pernah membaca DSN app dari environment lain.
var migrateWithAppURL = db.MigrateWithAppURL

// migrate memberi deadline tersendiri agar migrasi yang lambat tidak
// menggantung proses deploy atau menahan startup tanpa batas.
func migrate(cfg *config.Config) error {
	ctx, cancel := context.WithTimeout(context.Background(), durationEnv("MIGRATION_TIMEOUT", defaultMigrationTimeout))
	defer cancel()
	if err := migrateWithAppURL(ctx, cfg.DatabaseURL, cfg.DatabaseAppURL, db.EmbeddedMigrations(), slog.Default()); err != nil {
		return fmt.Errorf("migrasi gagal: %w", err)
	}
	return nil
}

// rotateAppRoleCredentialsWithDSN adalah seam test; produksi selalu memakai
// DSN admin/app dari Config yang sama dan tidak membuka HTTP server.
var rotateAppRoleCredentialsWithDSN = db.RotateAppRoleCredentials

func rotateAppRoleCredentials(cfg *config.Config) error {
	ctx, cancel := context.WithTimeout(context.Background(), durationEnv("MIGRATION_TIMEOUT", defaultMigrationTimeout))
	defer cancel()
	if err := rotateAppRoleCredentialsWithDSN(ctx, cfg.DatabaseURL, cfg.DatabaseAppURL); err != nil {
		return fmt.Errorf("rotasi credential app role gagal: %w", err)
	}
	return nil
}

// listenAddress menjaga kompatibilitas HTTP_PORT sekaligus membuat default
// bind aman (loopback). HTTP_ADDR hanya dipakai bila operator benar-benar
// membutuhkannya, misalnya 0.0.0.0:8080 di dalam container.
func listenAddress(port string) string {
	if addr := strings.TrimSpace(os.Getenv("HTTP_ADDR")); addr != "" {
		return addr
	}
	if strings.TrimSpace(port) == "" {
		port = "8080"
	}
	return net.JoinHostPort("127.0.0.1", strings.TrimSpace(port))
}

// durationEnv menerima format Go (mis. 30s/5m) atau angka detik. Nilai invalid
// atau non-positif ditolak dengan fallback yang aman, bukan menimbulkan timeout
// tak terbatas secara tidak sengaja.
func durationEnv(key string, fallback time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	if value, err := time.ParseDuration(raw); err == nil && value > 0 {
		return value
	}
	if seconds, err := strconv.Atoi(raw); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	slog.Warn("durasi tidak valid; memakai default", "key", key, "value", raw, "default", fallback)
	return fallback
}

// seed memastikan superadmin platform ada.
func seed(ctx context.Context, d *db.DB, cfg *config.Config) {
	var count int
	if err := d.Admin.QueryRow(ctx, `SELECT COUNT(1) FROM users WHERE role='superadmin'`).Scan(&count); err != nil {
		slog.Warn("seed superadmin: pemeriksaan gagal", "err", err)
		return
	}
	if count > 0 {
		return
	}
	hash, err := auth.HashPassword(cfg.SeedSuperAdminPass)
	if err != nil {
		slog.Warn("seed superadmin: hash gagal", "err", err)
		return
	}
	_, err = d.Admin.Exec(ctx, `
		INSERT INTO users(name, email, password_hash, role, status, email_verified_at)
		VALUES ('Super Admin Nilayku', $1, $2, 'superadmin', 'active', now())
		ON CONFLICT DO NOTHING`, cfg.SeedSuperAdminEmail, hash)
	if err != nil {
		slog.Warn("seed superadmin", "err", err)
	} else {
		slog.Info("superadmin dibuat", "email", cfg.SeedSuperAdminEmail)
	}
}
