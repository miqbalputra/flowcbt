package main

// Worker FlowCBT — loop job periodik tanpa Redis (plain loop):
//  1. Retensi (PRD 3.2, AC-11): tenant dengan akses berakhir → mode
//     baca-saja 7 hari, kemudian penandaan penghapusan permanen.
//  2. Email jobs: proses jobs kind='email' (pending) — kirim SMTP nyata
//     bila SMTP_HOST diset (net/smtp sederhana); log-only hanya untuk development.
//     Production tanpa SMTP_HOST gagal start/job agar tidak menandai email done palsu.
//     Model retry nyata: gagal → attempts++ dan run_at mundur eksponensial
//     (2^attempts menit); attempts >= 5 → failed. Sukses → done.
//  3. Snapshot proctor kedaluwarsa dibersihkan dari DB.
//  4. Ciphertext/tombstone idempotensi import siswa dibersihkan sesuai retensi.
//
// Keandalan: setiap tahap DAN setiap job email dibungkus recover — panic
// satu job dicatat (dengan stack, log server) dan tidak mematikan loop.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"flowcbt/backend/cmd/internal/runtimeconfig"
	"flowcbt/backend/internal/app"
	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/config"
	"flowcbt/backend/internal/db"
	"flowcbt/backend/internal/students"
)

const (
	maxEmailAttempts        = 5
	defaultWorkerInterval   = 60 * time.Second
	defaultWorkerStageTime  = 45 * time.Second
	defaultWorkerJobTimeout = 45 * time.Second
	defaultSMTPTimeout      = 15 * time.Second
)

// jobItem satu baris job yang dipegang worker untuk diproses.
type jobItem struct {
	ID      int64
	Payload []byte
}

func main() {
	if err := runWorker(); err != nil {
		slog.Error("worker berhenti", "err", err)
		os.Exit(1)
	}
}

func runWorker() error {
	cfg := config.Load()
	if err := runtimeconfig.FailFast(cfg); err != nil {
		return fmt.Errorf("tolak start: %w", err)
	}
	if err := auth.ConfigureArgon2Concurrency(cfg.Argon2Concurrency); err != nil {
		return fmt.Errorf("ARGON2_CONCURRENCY tidak valid: %w", err)
	}
	if err := validateWorkerProduction(cfg); err != nil {
		return err
	}
	database, err := startWorkerDatabase(cfg)
	if err != nil {
		return err
	}
	defer database.Close()

	a := app.New(cfg, database)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	interval := durationEnv("WORKER_INTERVAL", defaultWorkerInterval)
	slog.Info("worker berjalan", "interval", interval)
	runOnce(ctx, a) // langsung eksekusi sekali di awal

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			slog.Info("worker: sinyal berhenti diterima; menunggu tahap aktif selesai")
			return nil
		case <-ticker.C:
			runOnce(ctx, a)
		}
	}
}

// validateWorkerProduction mencegah worker production berjalan dengan mode
// simulasi email. Guard per job di processEmailJob tetap diperlukan bila env
// berubah setelah startup; development tetap memakai log-only.
func validateWorkerProduction(cfg *config.Config) error {
	if cfg == nil {
		return errors.New("worker: config nil")
	}
	production := runtimeconfig.IsProductionEnvironment(cfg.Env)
	if production && strings.TrimSpace(os.Getenv("SMTP_HOST")) == "" {
		return errors.New("worker production: SMTP_HOST wajib di-set; mode log-only dinonaktifkan")
	}
	if err := validateSMTPSettings(production); err != nil {
		return fmt.Errorf("worker: %w", err)
	}
	return nil
}

// migrateWorkerWithAppURL adalah seam test; kedua DSN selalu berasal dari
// Config yang sama dengan ConnectWithPoolConfig setelah bootstrap selesai.
var migrateWorkerWithAppURL = db.MigrateWithAppURL
var connectWorkerDB = db.ConnectWithPoolConfig

// migrateWorker adalah opt-in untuk deployment yang memisahkan worker dari
// API. Jangan aktifkan pada banyak replica tanpa migration lock eksternal.
func migrateWorker(cfg *config.Config) error {
	ctx, cancel := context.WithTimeout(context.Background(), durationEnv("MIGRATION_TIMEOUT", 60*time.Second))
	defer cancel()
	if err := migrateWorkerWithAppURL(ctx, cfg.DatabaseURL, cfg.DatabaseAppURL, db.EmbeddedMigrations(), slog.Default()); err != nil {
		return fmt.Errorf("worker: migrasi gagal: %w", err)
	}
	return nil
}

// startWorkerDatabase menjalankan migrasi hanya bila secara eksplisit diaktifkan,
// kemudian membuka pool. Dipisahkan agar startup test dapat membuktikan urutan
// fail-fast/migrasi/koneksi tanpa menjalankan loop worker.
func startWorkerDatabase(cfg *config.Config) (*db.DB, error) {
	// API tetap menjadi owner migrasi secara default. Operator yang menjalankan
	// worker terpisah dapat secara eksplisit mengaktifkan migrasi dengan
	// WORKER_RUN_MIGRATIONS=true; deadline tetap diterapkan.
	if envBool("WORKER_RUN_MIGRATIONS", false) {
		if err := migrateWorker(cfg); err != nil {
			return nil, err
		}
	}

	startupCtx, startupCancel := context.WithTimeout(context.Background(), durationEnv("STARTUP_TIMEOUT", 30*time.Second))
	database, err := connectWorkerDB(startupCtx, cfg.DatabaseURL, cfg.DatabaseAppURL, cfg.DBPool)
	startupErr := startupCtx.Err()
	startupCancel()
	if err != nil {
		return nil, fmt.Errorf("worker: koneksi db gagal: %w", err)
	}
	if startupErr != nil {
		database.Close()
		return nil, fmt.Errorf("worker: startup melampaui batas waktu: %w", startupErr)
	}
	return database, nil
}

// runOnce menjalankan seluruh job siklus worker. Setiap tahap dibungkus
// recover (safeRun) agar panic satu tahap tidak mematikan loop worker.
func runOnce(ctx context.Context, a *app.App) {
	safeRun(ctx, a, "retensi", runRetention)
	safeRun(ctx, a, "email", runEmailJobs)
	safeRun(ctx, a, "proctor-snapshots", cleanupProctorSnapshots)
	safeRun(ctx, a, "student-import-idempotency", cleanupStudentImportIdempotency)
	safeRun(ctx, a, "telemetry-retention", cleanupTelemetryEvents)
}

// cleanupTelemetryEvents membatasi retensi event telemetri (90 hari).
func cleanupTelemetryEvents(ctx context.Context, a *app.App) {
	tag, err := a.DB.Admin.Exec(ctx,
		`DELETE FROM telemetry_events WHERE created_at < now() - interval '90 days'`)
	if err != nil {
		slog.Warn("worker cleanup telemetri gagal", "err", err)
		return
	}
	if n := tag.RowsAffected(); n > 0 {
		slog.Info("worker telemetri: event kedaluwarsa dihapus", "jumlah", n)
	}
}

// safeRun menjalankan satu tahap worker dengan deadline dan perlindungan
// recover. Operasi DB/SMTP harus memakai ctx yang diteruskan agar batas waktu
// benar-benar cooperative; panic satu tahap tetap tidak mematikan loop.
func safeRun(ctx context.Context, a *app.App, tahap string, fn func(context.Context, *app.App)) {
	stageCtx, cancel := context.WithTimeout(ctx, durationEnv("WORKER_STAGE_TIMEOUT", defaultWorkerStageTime))
	defer cancel()
	defer func() {
		if rec := recover(); rec != nil {
			stack := make([]byte, 8192)
			n := runtime.Stack(stack, false)
			slog.Error("worker: tahap panic dipulihkan",
				"tahap", tahap, "err", rec, "stack", string(stack[:n]))
		}
	}()
	fn(stageCtx, a)
	if err := stageCtx.Err(); err != nil && ctx.Err() == nil {
		slog.Warn("worker: batas waktu tahap terlampaui", "tahap", tahap, "err", err)
	}
}

// runRetention menandai tenant hak aksesnya berakhir → mode baca-saja
// selama 7 hari (PRD 3.2 / AC-11). rights_ends_at dihitung dari titik
// terakhir antara trial_ends_at dan close_at ujian terakhir.
func runRetention(ctx context.Context, a *app.App) {
	const q = `
		WITH target AS (
			SELECT t.id,
			       GREATEST(
			           COALESCE(t.trial_ends_at, t.created_at),
			           COALESCE((SELECT MAX(e.close_at) FROM exams e
			                     WHERE e.tenant_id = t.id), t.created_at)
			       ) AS rights_ends
			FROM tenants t
			WHERE t.status = 'active'
			  AND COALESCE(t.trial_ends_at, t.created_at) < now()
			  AND NOT EXISTS (SELECT 1 FROM subscriptions s
			                  WHERE s.tenant_id = t.id AND s.status='active'
			                    AND (s.ends_at IS NULL OR s.ends_at > now()))
			  AND COALESCE((SELECT SUM(ec.quantity - ec.used) FROM exam_credits ec
			                WHERE ec.tenant_id = t.id), 0) <= 0
		)
		UPDATE tenants t SET
			status='read_only',
			rights_ends_at=x.rights_ends,
			retention_started_at=x.rights_ends,
			retention_delete_at=x.rights_ends + interval '7 days',
			updated_at=now()
		FROM target x WHERE t.id = x.id`
	tag, err := a.DB.Admin.Exec(ctx, q)
	if err != nil {
		slog.Warn("worker retensi gagal", "err", err)
		return
	}
	if n := tag.RowsAffected(); n > 0 {
		slog.Info("worker retensi: tenant masuk baca-saja", "jumlah", n)
	}
}

// runEmailJobs memproses jobs kind='email': status pending, belum melewati
// batas retry (attempts < maxEmailAttempts) dan run_at <= now.
// Per-job dibungkus recover; hasil proses dicatat dengan model retry nyata:
//   - sukses  → done
//   - gagal   → attempts++ & run_at = now() + 2^attempts menit (backoff
//     eksponensial); attempts mencapai maxEmailAttempts → failed + last_error.
func runEmailJobs(ctx context.Context, a *app.App) {
	rows, err := a.DB.Admin.Query(ctx, `
		SELECT id, payload FROM jobs
		WHERE kind='email' AND status='pending' AND attempts < $1 AND run_at <= now()
		ORDER BY run_at LIMIT 20`, maxEmailAttempts)
	if err != nil {
		slog.Warn("worker email query gagal", "err", err)
		return
	}
	defer rows.Close()
	var jobs []jobItem
	for rows.Next() {
		var it jobItem
		if err := rows.Scan(&it.ID, &it.Payload); err != nil {
			slog.Warn("worker email scan gagal", "err", err)
			continue
		}
		jobs = append(jobs, it)
	}
	if err := rows.Err(); err != nil {
		slog.Warn("worker email rows gagal", "err", err)
		return
	}
	rows.Close()

	for _, jb := range jobs {
		if ctx.Err() != nil {
			return
		}
		jobCtx, jobCancel := context.WithTimeout(ctx, durationEnv("WORKER_JOB_TIMEOUT", defaultWorkerJobTimeout))
		// Recover per job: panic satu job dianggap kegagalan job itu —
		// dicatat dengan stack, siklus & job lain lanjut.
		derr := func() (err error) {
			defer func() {
				if rec := recover(); rec != nil {
					stack := make([]byte, 8192)
					n := runtime.Stack(stack, false)
					slog.Error("worker email job panic", "id", jb.ID, "err", rec,
						"stack", string(stack[:n]))
					err = fmt.Errorf("panic job email: %v", rec)
				}
			}()
			return processEmailJob(jobCtx, a, jb)
		}()
		jobCancel()
		markEmailOutcome(ctx, a, jb.ID, derr)
	}
}

// emailPayload bentuk payload job kind='email'. Bidang alias ditoleransi
// agar job dari modul/produsen lama tetap terbaca.
type emailPayload struct {
	To      string `json:"to"`
	Email   string `json:"email"` // alias To
	Subject string `json:"subject"`
	Body    string `json:"body"`
	Text    string `json:"text"` // alias Body
}

// processEmailJob mengirim satu email job. SMTP_HOST kosong hanya diperbolehkan
// pada development (log-only); production mengembalikan error agar job masuk
// mekanisme retry dan tidak pernah ditandai done secara palsu.
func processEmailJob(ctx context.Context, a *app.App, jb jobItem) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	host := strings.TrimSpace(os.Getenv("SMTP_HOST"))
	if host == "" && isProductionEnvironment(a) {
		return errors.New("SMTP_HOST kosong pada production; job email gagal dan akan diretry")
	}
	var p emailPayload
	if err := json.Unmarshal(jb.Payload, &p); err != nil {
		return fmt.Errorf("payload tidak valid: %w", err)
	}
	to := p.To
	if to == "" {
		to = p.Email
	}
	to = sanitizeHeader(to)
	body := p.Body
	if body == "" {
		body = p.Text
	}
	if to == "" || !strings.Contains(to, "@") {
		return errors.New("payload email tanpa penerima (to) yang valid")
	}
	subject := sanitizeHeader(p.Subject)
	if host != "" {
		if err := sendViaSMTPContextForEnvironment(ctx, host, to, subject, body, isProductionEnvironment(a)); err != nil {
			return fmt.Errorf("smtp kirim: %w", err)
		}
		slog.Info("job email terkirim (SMTP)", "id", jb.ID, "to", to, "subject", subject)
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Log-only hanya untuk development; isi email dijejak agar alur lokal dapat
	// diaudit. Guard di atas mencegah cabang ini berjalan pada production.
	slog.Info("job email (log-only development, SMTP_HOST belum diset)",
		"id", jb.ID, "to", to, "subject", subject, "payload", string(jb.Payload))
	return nil
}

func isProductionEnvironment(a *app.App) bool {
	if a != nil && a.Cfg != nil {
		// Config yang eksplisit kosong/invalid tidak boleh jatuh ke log-only;
		// startup FailFast akan melaporkannya, guard per-job tetap fail-closed.
		return runtimeconfig.IsProductionEnvironment(a.Cfg.Env)
	}
	// Helper tanpa App juga fail-closed: unset tidak boleh mengaktifkan
	// log-only development. Hanya development/test eksplisit yang dikecualikan.
	raw, ok := os.LookupEnv("APP_ENV")
	if !ok {
		return true
	}
	return runtimeconfig.IsProductionEnvironment(raw)
}

// sanitizeHeader mencegah header injection: buang CR/LF dari nilai header.
func sanitizeHeader(v string) string {
	v = strings.ReplaceAll(v, "\r", " ")
	v = strings.ReplaceAll(v, "\n", " ")
	return strings.TrimSpace(v)
}

// sendViaSMTP mempertahankan helper lama untuk pemanggil yang sudah ada.
// Kode produksi memakai sendViaSMTPContext agar cancellation dan deadline
// pekerjaan ikut berlaku selama dial, handshake, dan pengiriman DATA.
func sendViaSMTP(host, to, subject, body string) error {
	return sendViaSMTPContext(context.Background(), host, to, subject, body)
}

// markEmailOutcome mencatat hasil proses job:
//   - sukses → done (attempts++);
//   - gagal  → attempts++; bila mencapai maxEmailAttempts → failed
//     (+ last_error); selain itu tetap pending dengan backoff
//     run_at = now() + 2^attempts_epoch menit.
func markEmailOutcome(ctx context.Context, a *app.App, id int64, deliverErr error) {
	// Hasil pengiriman tetap perlu dicatat walaupun job context baru saja
	// timeout/dibatalkan. Gunakan context baru yang tetap dibatasi agar
	// shutdown tidak menggantung pada update DB.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), durationEnv("WORKER_DB_TIMEOUT", 10*time.Second))
	defer cancel()
	if deliverErr == nil {
		if _, err := a.DB.Admin.Exec(ctx,
			`UPDATE jobs SET status='done', attempts=attempts+1 WHERE id=$1 AND status='pending'`, id); err != nil {
			slog.Warn("worker email update gagal", "id", id, "err", err)
		}
		return
	}
	tag, err := a.DB.Admin.Exec(ctx, `
		UPDATE jobs SET
			attempts = attempts + 1,
			run_at = now() + (power(2, attempts + 1) * interval '1 minute'),
			last_error = $2,
			status = CASE WHEN attempts + 1 >= $3 THEN 'failed' ELSE status END
		WHERE id=$1 AND status='pending'`, id, deliverErr.Error(), maxEmailAttempts)
	if err != nil {
		slog.Warn("worker email update gagal (retry)", "id", id, "err", err)
		return
	}
	if tag.RowsAffected() == 0 {
		slog.Warn("worker email: job sudah tidak pending", "id", id)
		return
	}
	slog.Warn("worker email job gagal, dijadwalkan ulang (backoff eksponensial)",
		"id", id, "err", deliverErr)
}

// cleanupStudentImportIdempotency menegakkan replay ciphertext 24 jam dan
// tombstone 7 hari. Setelah tombstone dihapus key lama tidak lagi dikenali;
// import baru wajib UUID baru. Hanya jumlah baris/error DB yang dicatat;
// response/key/secret tidak pernah log.
func cleanupStudentImportIdempotency(ctx context.Context, a *app.App) {
	affected, err := students.CleanupExpiredStudentImportIdempotency(ctx, a.DB.Admin, time.Now().UTC())
	if err != nil {
		slog.Warn("worker pembersihan idempotensi import siswa gagal", "err", err)
		return
	}
	if affected > 0 {
		slog.Info("worker pembersihan idempotensi import siswa", "jumlah", affected)
	}
}

// cleanupProctorSnapshots menghapus baris snapshot yang kedaluwarsa
// (expires_at < now); berkas fisik tetap dibiarkan v1.
func cleanupProctorSnapshots(ctx context.Context, a *app.App) {
	_, err := a.DB.Admin.Exec(ctx,
		`DELETE FROM proctor_snapshots WHERE expires_at < now()`)
	if err != nil {
		slog.Warn("worker pembersihan snapshot gagal", "err", err)
	}
}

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
	slog.Warn("durasi worker tidak valid; memakai default", "key", key, "value", raw, "default", fallback)
	return fallback
}

func envBool(key string, fallback bool) bool {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		slog.Warn("boolean worker tidak valid; memakai default", "key", key, "value", raw, "default", fallback)
		return fallback
	}
	return value
}
