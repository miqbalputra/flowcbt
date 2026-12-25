package db

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"flowcbt/backend/internal/config"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.up.sql
var migrationsFS embed.FS

// EmbeddedMigrations memetakan nama file -> SQL untuk dipakai Migrate.
func EmbeddedMigrations() map[string]string {
	out := map[string]string{}
	entries, _ := migrationsFS.ReadDir("migrations")
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		b, err := migrationsFS.ReadFile("migrations/" + e.Name())
		if err == nil {
			out[e.Name()] = string(b)
		}
	}
	return out
}

// DB memegang dua pool:
//   - Admin: superuser, bypass RLS. Dipakai untuk auth (login cek email global),
//     migrasi, superadmin console, dan alur awal siswa (lookup kode ujian).
//   - App: role non-superuser, RLS aktif. Semua query data tenant WAJIB lewat sini.
type DB struct {
	Admin *pgxpool.Pool
	App   *pgxpool.Pool

	queryTimeout time.Duration
}

// Connect mempertahankan signature lama dan membaca batas pool dari environment
// melalui config.LoadDBPool. Dengan demikian cmd yang sudah ada otomatis memakai
// default konservatif tanpa memerlukan perubahan entrypoint.
func Connect(ctx context.Context, adminURL, appURL string) (*DB, error) {
	return ConnectWithPoolConfig(ctx, adminURL, appURL, config.LoadDBPool())
}

// ConnectWithPoolConfig membuka pool dengan batas eksplisit (berguna untuk
// entrypoint lain dan pengujian). Semua error path menutup pool yang terlanjur
// dibuat agar koneksi tidak bocor saat startup gagal.
func ConnectWithPoolConfig(ctx context.Context, adminURL, appURL string, poolConfig config.DBPoolConfig) (*DB, error) {
	poolConfig = poolConfig.WithDefaults()
	adminEffective, err := config.ParseEffectivePostgresConfig(adminURL)
	if err != nil {
		return nil, fmt.Errorf("parse admin url: %w", err)
	}
	adminCfg := adminEffective.PoolConfig
	appEffective, err := config.ParseEffectivePostgresConfig(appURL)
	if err != nil {
		return nil, fmt.Errorf("parse app url: %w", err)
	}
	appCfg := appEffective.PoolConfig
	// Bandingkan objek efektif yang juga akan dipakai pgxpool di bawah. Jangan
	// memparse ulang adminURL/appURL: validasi dan dial harus satu representasi.
	if err := validateDistinctAppEffectiveConfigs(adminEffective, appEffective); err != nil {
		return nil, fmt.Errorf("guard DSN admin/app: %w", err)
	}

	configurePool(adminCfg, poolConfig.AdminMaxConns, poolConfig)
	configurePool(appCfg, poolConfig.AppMaxConns, poolConfig)
	admin, err := pgxpool.NewWithConfig(ctx, adminCfg)
	if err != nil {
		return nil, fmt.Errorf("connect admin: %w", err)
	}
	app, err := pgxpool.NewWithConfig(ctx, appCfg)
	if err != nil {
		admin.Close()
		return nil, fmt.Errorf("connect app: %w", err)
	}
	// Setiap pool mendapat budget ping sendiri. Context parent tetap membatasi
	// keduanya bila caller mempunyai deadline yang lebih awal.
	if err := pingPoolWithTimeout(ctx, poolConfig.ConnectTimeout, admin.Ping); err != nil {
		admin.Close()
		app.Close()
		return nil, fmt.Errorf("ping admin: %w", err)
	}
	if err := pingPoolWithTimeout(ctx, poolConfig.ConnectTimeout, app.Ping); err != nil {
		admin.Close()
		app.Close()
		return nil, fmt.Errorf("ping app (RLS role): %w", err)
	}
	verifyCtx, verifyCancel := context.WithTimeout(ctx, poolConfig.ConnectTimeout)
	verifyErr := verifyAppPoolConnection(verifyCtx, app, appCfg.ConnConfig.User)
	verifyCancel()
	if verifyErr != nil {
		admin.Close()
		app.Close()
		return nil, fmt.Errorf("guard role app: %w", verifyErr)
	}
	return &DB{Admin: admin, App: app, queryTimeout: poolConfig.QueryTimeout}, nil
}

// verifyAppPoolConnection memin role dan ACL pada SATU koneksi App aktual.
// QueryRow saja cukup untuk seluruh verifier; pool tidak perlu diekspos ke helper.
func verifyAppPoolConnection(ctx context.Context, pool *pgxpool.Pool, expectedRole string) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire koneksi app untuk verifikasi: %w", err)
	}
	defer conn.Release()
	if err := verifyCurrentAppRole(ctx, conn, expectedRole); err != nil {
		return err
	}
	if err := verifyAppRoleGrants(ctx, conn, expectedRole); err != nil {
		return fmt.Errorf("guard effective ACL app: %w", err)
	}
	return nil
}

func pingPoolWithTimeout(ctx context.Context, timeout time.Duration, ping func(context.Context) error) error {
	pingCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return ping(pingCtx)
}

func configurePool(cfg *pgxpool.Config, maxConns int32, limits config.DBPoolConfig) {
	cfg.MaxConns = maxConns
	cfg.MinConns = 0
	cfg.MinIdleConns = 0
	cfg.MaxConnLifetime = limits.MaxConnLifetime
	cfg.MaxConnLifetimeJitter = limits.MaxConnLifetimeJitter
	cfg.MaxConnIdleTime = limits.MaxConnIdleTime
	cfg.HealthCheckPeriod = limits.HealthCheckPeriod
	cfg.PingTimeout = limits.PingTimeout
	cfg.ConnConfig.ConnectTimeout = limits.ConnectTimeout
}

func (d *DB) Close() {
	if d.Admin != nil {
		d.Admin.Close()
	}
	if d.App != nil {
		d.App.Close()
	}
}

// WithTenant menjalankan fn dalam satu transaksi pada pool App (RLS),
// dengan SET LOCAL app.tenant_id sehingga semua query dibatasi tenant tersebut.
// Bila transaksi gagal karena serialisasi/deadlock (SQLSTATE 40001/40P01) —
// kondisi normal saat beban tinggi (lonjakan Mulai/Submit) — fn diulang
// maksimum 3 kali dengan jeda singkat. Seluruh retry memakai satu budget
// queryTimeout, bukan timeout baru pada setiap attempt.
func (d *DB) WithTenant(ctx context.Context, tenantID string, fn func(pgx.Tx) error) error {
	return d.withTenantOn(ctx, d.App, tenantID, fn)
}

func (d *DB) withQueryTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if d.queryTimeout <= 0 {
		return ctx, func() {}
	}
	// context.WithTimeout otomatis memakai deadline lebih awal bila caller
	// sudah mempunyai budget yang lebih ketat.
	return context.WithTimeout(ctx, d.queryTimeout)
}

func (d *DB) withTenantOnce(ctx context.Context, tenantID string, fn func(pgx.Tx) error) error {
	return d.withTenantOnceOn(ctx, d.App, tenantID, fn)
}

// rollbackTx tetap memberi kesempatan membersihkan transaksi ketika context
// request sudah dibatalkan. Kegagalan rollback asli tetap dikembalikan oleh
// jalur pemanggil; helper ini hanya mencegah cleanup memakai context mati.
func rollbackTx(ctx context.Context, tx pgx.Tx) {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = tx.Rollback(cleanupCtx)
}

// retryableTxErr: konflik konkurensi Postgres yang wajar diulang.
func retryableTxErr(err error) bool {
	if err == nil {
		return false
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		// 40001 serialization_failure, 40P01 deadlock_detected
		return pgErr.Code == "40001" || pgErr.Code == "40P01"
	}
	return strings.Contains(err.Error(), "deadlock detected") ||
		strings.Contains(err.Error(), "serialization failure")
}

// WithAdminTx menjalankan fn dalam transaksi pada pool Admin (bypass RLS).
// Hanya untuk operasi lintas-tenant yang sah: auth, registrasi, superadmin.
func (d *DB) WithAdminTx(ctx context.Context, fn func(pgx.Tx) error) error {
	return d.withAdminTxOn(ctx, d.Admin, fn)
}

const (
	// Key tetap untuk seluruh file dan seluruh proses yang menjalankan migrasi
	// pada database yang sama. Nilainya dipilih khusus untuk FlowCBT ("FlowCBT1").
	migrationAdvisoryLockID int64 = 0x466c6f7743425431
	migrationCleanupTimeout       = 5 * time.Second
	migrationLockSQL              = `SELECT pg_advisory_lock($1)`
	migrationUnlockSQL            = `SELECT pg_advisory_unlock($1)`
)

// migrationConn adalah subset *pgx.Conn yang dipakai migrasi. Interface kecil
// ini memungkinkan unit test memverifikasi urutan lock/DDL/unlock tanpa DB.
type migrationConn interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	QueryRow(context.Context, string, ...any) pgx.Row
	Begin(context.Context) (pgx.Tx, error)
	Close(context.Context) error
}

func migrationCleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	// WithoutCancel penting: cancellation request tidak boleh membatalkan unlock
	// atau close. Deadline baru tetap membatasi cleanup agar tidak menggantung.
	return context.WithTimeout(context.WithoutCancel(ctx), migrationCleanupTimeout)
}

type migrationConnHooks struct {
	before func(context.Context, migrationConn) error
	after  func(context.Context, migrationConn) error
}

type migrationRunOptions struct {
	inspectPending   bool
	requireNoPending bool
	skipSchema       bool
	verifyNoop       func(context.Context, migrationConn) error
}

const (
	migrationSchemaExistsSQL  = `SELECT to_regclass('public.schema_migrations') IS NOT NULL`
	migrationAppliedSQL       = `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE name=$1)`
	createSchemaMigrationsSQL = `CREATE TABLE IF NOT EXISTS schema_migrations (
		name TEXT PRIMARY KEY,
		applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
	)`
)

func sortedMigrationNames(files map[string]string) []string {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// pendingMigrations hanya membaca katalog dan schema_migrations. initialized=false
// membedakan database fresh dari initialized database yang memang tidak mempunyai
// file pending; keduanya tidak boleh diperlakukan sebagai no-op yang sama.
func pendingMigrations(ctx context.Context, conn migrationConn, names []string) (initialized bool, pending []string, err error) {
	if err := conn.QueryRow(ctx, migrationSchemaExistsSQL).Scan(&initialized); err != nil {
		return false, nil, fmt.Errorf("cek inisialisasi schema_migrations: %w", err)
	}
	if !initialized {
		return false, names, nil
	}
	pending = make([]string, 0, len(names))
	for _, name := range names {
		var applied bool
		if err := conn.QueryRow(ctx, migrationAppliedSQL, name).Scan(&applied); err != nil {
			return false, nil, fmt.Errorf("cek migrasi pending %s: %w", name, err)
		}
		if !applied {
			pending = append(pending, name)
		}
	}
	return true, pending, nil
}

// migrateWithConn menjalankan seluruh migrasi pada SATU session/koneksi.
// Session-level advisory lock mencakup CREATE schema_migrations, seluruh check,
// dan seluruh transaksi file; lock tidak dilepaskan di antara file.
func migrateWithConn(ctx context.Context, conn migrationConn, files map[string]string, logger *slog.Logger) error {
	return migrateWithConnHooks(ctx, conn, files, logger, migrationConnHooks{})
}

func migrateWithConnHooks(ctx context.Context, conn migrationConn, files map[string]string, logger *slog.Logger, hooks migrationConnHooks) error {
	// Mempertahankan helper lama untuk caller/test yang secara eksplisit meminta
	// bootstrap+finish. Entrypoint produksi memakai migrateWithConnManaged di bawah.
	return runMigrationWithConn(ctx, conn, files, logger, hooks, migrationRunOptions{})
}

func migrateWithConnManaged(ctx context.Context, conn migrationConn, files map[string]string, logger *slog.Logger, hooks migrationConnHooks, verifyNoop func(context.Context, migrationConn) error) error {
	return runMigrationWithConn(ctx, conn, files, logger, hooks, migrationRunOptions{
		inspectPending: true,
		verifyNoop:     verifyNoop,
	})
}

func runMigrationWithConn(ctx context.Context, conn migrationConn, files map[string]string, logger *slog.Logger, hooks migrationConnHooks, options migrationRunOptions) (retErr error) {
	defer func() {
		// Unlock harus dicoba bahkan bila Exec lock kembali error: cancellation
		// dapat terjadi setelah server memperoleh lock tetapi sebelum client
		// menerima respons. Unlock pada session lain tidak akan berpengaruh,
		// karena itu panggilan ini wajib memakai conn yang sama.
		unlockCtx, unlockCancel := migrationCleanupContext(ctx)
		_, unlockErr := conn.Exec(unlockCtx, migrationUnlockSQL, migrationAdvisoryLockID)
		unlockCancel()
		if unlockErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("unlock advisory lock migrasi: %w", unlockErr))
		}

		// Close adalah fallback pelepasan lock session apabila unlock gagal atau
		// koneksi putus. Close juga mendapat context+timeout yang independen.
		closeCtx, closeCancel := migrationCleanupContext(ctx)
		closeErr := conn.Close(closeCtx)
		closeCancel()
		if closeErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("tutup koneksi migrasi: %w", closeErr))
		}
	}()

	if options.inspectPending {
		// Validasi tetap sebelum lock/hook, tetapi cleanup sudah terdaftar agar
		// helper langsung tidak membocorkan koneksi pada error validasi.
		if err := validateManagedMigrationFiles(files); err != nil {
			return err
		}
	}
	if _, err := conn.Exec(ctx, migrationLockSQL, migrationAdvisoryLockID); err != nil {
		return fmt.Errorf("advisory lock migrasi: %w", err)
	}

	names := sortedMigrationNames(files)
	pending := names
	initialized := true
	if options.inspectPending {
		var err error
		initialized, pending, err = pendingMigrations(ctx, conn, names)
		if err != nil {
			return fmt.Errorf("rencanakan migrasi di bawah advisory lock: %w", err)
		}
		if options.requireNoPending {
			if !initialized {
				return errors.New("rotasi maintenance ditolak pada database fresh; jalankan MigrateWithAppURL untuk bootstrap awal")
			}
			if len(pending) > 0 {
				return fmt.Errorf("rotasi maintenance ditolak karena masih ada %d migrasi pending; jalankan MigrateWithAppURL lebih dahulu", len(pending))
			}
		} else if initialized && len(pending) == 0 {
			if options.verifyNoop == nil {
				return errors.New("verifier read-only migrasi no-op tidak dikonfigurasi")
			}
			if logger != nil {
				logger.Info("migrasi sudah terbaru; verifikasi app role read-only tanpa containment atau rotasi")
			}
			if err := options.verifyNoop(ctx, conn); err != nil {
				return fmt.Errorf("verifikasi read-only migrasi no-op: %w", err)
			}
			return nil
		}
	}

	// Containment hanya terjadi untuk inisialisasi/migrasi nyata, atau untuk
	// RotateAppRoleCredentials yang secara eksplisit memerlukan no-pending.
	if hooks.before != nil {
		if err := hooks.before(ctx, conn); err != nil {
			return fmt.Errorf("bootstrap app role: %w", err)
		}
	}

	if !options.skipSchema {
		if _, err := conn.Exec(ctx, createSchemaMigrationsSQL); err != nil {
			return err
		}
	}

	for _, name := range pending {
		var exists bool
		if err := conn.QueryRow(ctx, migrationAppliedSQL, name).Scan(&exists); err != nil {
			return err
		}
		if exists {
			continue
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, files[name])
		if err != nil {
			rollbackTx(ctx, tx)
			return fmt.Errorf("migrate %s: %w", name, err)
		}
		if tag.String() == "" {
			rollbackTx(ctx, tx)
			return fmt.Errorf("migrate %s: command tag kosong setelah Exec; empty query tidak boleh di-INSERT ke schema_migrations", name)
		}
		if _, err := tx.Exec(ctx, "INSERT INTO schema_migrations(name) VALUES ($1)", name); err != nil {
			rollbackTx(ctx, tx)
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			rollbackTx(ctx, tx)
			return err
		}
		if logger != nil {
			logger.Info("migrasi diterapkan", "file", name)
		}
	}
	if hooks.after != nil {
		if err := hooks.after(ctx, conn); err != nil {
			return fmt.Errorf("grant/verify app role: %w", err)
		}
	}
	return nil
}

// Migrate mempertahankan signature lama dan membaca DATABASE_APP_URL melalui
// config.Load. Secret app role karena itu harus berasal dari environment/
// secret manager. Caller yang sudah memegang Config sebaiknya memakai
// MigrateWithAppURL agar DSN yang diverifikasi sama persis dengan DSN pool.
func Migrate(ctx context.Context, adminURL string, files map[string]string, logger *slog.Logger) error {
	return MigrateWithAppURL(ctx, adminURL, config.Load().DatabaseAppURL, files, logger)
}

func connectMigrationAdmin(ctx context.Context, effective *config.EffectivePostgresConfig) (*pgx.Conn, error) {
	if effective == nil || effective.ConnConfig == nil {
		return nil, errors.New("konfigurasi efektif admin migrasi tidak tersedia")
	}
	// Gunakan endpoint/TLS efektif yang sudah dibandingkan dengan App. Copy hanya
	// untuk mengubah exec mode; jangan memparse ulang DSN atau memutasi shared config.
	connCfg := effective.ConnConfig.Copy()
	// simple protocol supaya satu file berisi banyak statement bisa dieksekusi.
	connCfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	conn, err := pgx.ConnectConfig(ctx, connCfg)
	if err != nil {
		return nil, fmt.Errorf("connect admin migrasi: %w", err)
	}
	return conn, nil
}

func appRoleMigrationHooks(cfg appBootstrapConfig) migrationConnHooks {
	return migrationConnHooks{
		before: func(ctx context.Context, conn migrationConn) error {
			return bootstrapAppRole(ctx, conn, cfg)
		},
		after: func(ctx context.Context, conn migrationConn) error {
			return finishAppRoleBootstrap(ctx, conn, cfg)
		},
	}
}

const appRoleLoginStateSQL = `SELECT rolcanlogin FROM pg_roles WHERE rolname = $1`

func noopAppConnectionError(action string, err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && (pgErr.Code == "28P01" || pgErr.Code == "28000") {
		return fmt.Errorf("%s gagal (SQLSTATE %s); secret DATABASE_APP_URL mungkin telah dirotasi. Verifikasi secret yang dimaksud lalu gunakan RotateAppRoleCredentials sebagai maintenance eksplisit; no-op tidak mengubah role/password: %w",
			action, pgErr.Code, err)
	}
	return fmt.Errorf("%s: %w", action, err)
}

// verifyNoopAppMigration tidak mengeluarkan ALTER/GRANT/REVOKE. Selain katalog
// melalui admin, DSN app benar-benar dihubungkan agar password/role aktual dan
// session_user=current_user terverifikasi; koneksi app yang sudah ada tidak disentuh.
// Autentikasi dibuktikan sebelum audit grant agar secret yang berubah tidak pernah
// ditutupi oleh no-op sukses ataupun oleh error ACL yang tidak relevan.
func verifyNoopAppMigration(ctx context.Context, admin migrationConn, cfg appBootstrapConfig) (retErr error) {
	if err := verifyNamedAppRole(ctx, admin, cfg.role); err != nil {
		return fmt.Errorf("verifikasi role app no-op: %w", err)
	}
	var canLogin bool
	if err := admin.QueryRow(ctx, appRoleLoginStateSQL, cfg.role).Scan(&canLogin); err != nil {
		return fmt.Errorf("verifikasi status login app no-op: %w", err)
	}
	if !canLogin {
		return fmt.Errorf("app role %q masih NOLOGIN; periksa kegagalan sebelumnya lalu jalankan RotateAppRoleCredentials sebagai maintenance eksplisit", cfg.role)
	}

	// Gunakan konfigurasi efektif yang sudah dibandingkan dengan Admin saat
	// parsing bootstrap. No-op tidak boleh memparse ulang string dan berpotensi
	// mengaudit endpoint lain daripada endpoint yang disetujui.
	effective := cfg.app.effective
	if effective == nil || effective.ConnConfig == nil {
		return errors.New("konfigurasi efektif app no-op tidak tersedia; parsing bootstrap harus diselesaikan lebih dahulu")
	}
	app, err := pgx.ConnectConfig(ctx, effective.ConnConfig)
	if err != nil {
		return noopAppConnectionError("autentikasi app DSN no-op", err)
	}
	defer func() {
		closeCtx, cancel := migrationCleanupContext(ctx)
		closeErr := app.Close(closeCtx)
		cancel()
		if closeErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("tutup koneksi verifikasi app no-op: %w", closeErr))
		}
	}()
	if err := app.Ping(ctx); err != nil {
		return noopAppConnectionError("ping app DSN no-op", err)
	}
	if err := verifyCurrentAppRole(ctx, app, cfg.role); err != nil {
		return fmt.Errorf("verifikasi role aktual app DSN no-op: %w", err)
	}
	if err := verifyAppRoleGrants(ctx, app, cfg.role); err != nil {
		return fmt.Errorf("verifikasi effective grant app no-op read-only: %w", err)
	}
	return nil
}

// MigrateWithAppURL menjalankan bootstrap admin-only -> migrasi -> grant/verify
// pada SATU koneksi dan di bawah session advisory lock yang sama. Setelah lock,
// pending ditentukan lebih dahulu. Initialized tanpa pending hanya memverifikasi
// role/DSN/grant secara read-only: tidak ada containment, re-grant, atau rotasi.
func MigrateWithAppURL(ctx context.Context, adminURL, appURL string, files map[string]string, logger *slog.Logger) error {
	if err := validateManagedMigrationFiles(files); err != nil {
		return err
	}
	bootstrapCfg, err := parseAppBootstrapConfig(adminURL, appURL)
	if err != nil {
		return fmt.Errorf("konfigurasi bootstrap app role: %w", err)
	}
	conn, err := connectMigrationAdmin(ctx, bootstrapCfg.admin.effective)
	if err != nil {
		return err
	}
	hooks := appRoleMigrationHooks(bootstrapCfg)
	verifyNoop := func(ctx context.Context, admin migrationConn) error {
		return verifyNoopAppMigration(ctx, admin, bootstrapCfg)
	}
	return migrateWithConnManaged(ctx, conn, files, logger, hooks, verifyNoop)
}

// RotateAppRoleCredentials adalah satu-satunya jalur rotasi pada database yang
// sudah initialized dan tidak mempunyai migrasi pending. Fungsi ini sengaja
// terpisah dari startup agar restart/migrator kedua tidak mematikan login atau
// mengganti password. Pending/fresh database ditolak sebelum containment.
func RotateAppRoleCredentials(ctx context.Context, adminURL, appURL string) error {
	bootstrapCfg, err := parseAppBootstrapConfig(adminURL, appURL)
	if err != nil {
		return fmt.Errorf("konfigurasi rotasi app role: %w", err)
	}
	conn, err := connectMigrationAdmin(ctx, bootstrapCfg.admin.effective)
	if err != nil {
		return err
	}
	return runMigrationWithConn(ctx, conn, EmbeddedMigrations(), nil, appRoleMigrationHooks(bootstrapCfg), migrationRunOptions{
		inspectPending:   true,
		requireNoPending: true,
		skipSchema:       true,
	})
}

type Logger interface {
	Printf(format string, args ...any)
}
