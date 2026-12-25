// main — util sementara smoke test modul exams (DIHAPUS setelah uji).
// Menyiapkan: kelas + siswa pada tenant ujian (11c96089), lalu mencetak
// token siswa yang dipakai curl. DATABASE_URL/DATABASE_APP_URL/JWT_SECRET dibaca
// dari config; bootstrap/migrasi mendahului guarded pool. SMOKE_TENANT_ID dapat
// override tenant dan seluruh query smoke dibatasi 15 detik.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"flowcbt/backend/cmd/internal/runtimeconfig"
	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/config"
	"flowcbt/backend/internal/db"
)

const defaultTenant = "11c96089-5518-451e-b0e0-a74d22bf796b" // tenant ujian smoke

var migrateProbeWithAppURL = db.MigrateWithAppURL

func migrateProbe(ctx context.Context, cfg *config.Config) error {
	return migrateProbeWithAppURL(ctx, cfg.DatabaseURL, cfg.DatabaseAppURL, db.EmbeddedMigrations(), slog.Default())
}

func probeMigrationTimeout() time.Duration {
	const fallback = time.Minute
	raw := strings.TrimSpace(os.Getenv("MIGRATION_TIMEOUT"))
	if raw == "" {
		return fallback
	}
	if value, err := time.ParseDuration(raw); err == nil && value > 0 {
		return value
	}
	if seconds, err := strconv.Atoi(raw); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	return fallback
}

func main() {
	cfg := config.Load()
	if err := runtimeconfig.FailFast(cfg); err != nil {
		fmt.Println("config:", err)
		os.Exit(1)
	}
	migrationCtx, migrationCancel := context.WithTimeout(context.Background(), probeMigrationTimeout())
	err := migrateProbe(migrationCtx, cfg)
	migrationCancel()
	if err != nil {
		fmt.Println("migrasi:", err)
		os.Exit(1)
	}
	tenant := os.Getenv("SMOKE_TENANT_ID")
	if tenant == "" {
		tenant = defaultTenant
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	database, err := db.ConnectWithPoolConfig(ctx, cfg.DatabaseURL, cfg.DatabaseAppURL, cfg.DBPool)
	if err != nil {
		fmt.Println("pool:", err)
		os.Exit(1)
	}
	defer database.Close()
	// Query smoke memang membutuhkan admin; pool app tetap dibuka dan diverifikasi
	// oleh ConnectWithPoolConfig agar startup memakai guard yang sama dengan API.
	pool := database.Admin

	// Kelas XI IPA 1 (tenant smoke) — buat bila belum ada.
	var classID string
	err = pool.QueryRow(ctx, `
		INSERT INTO classes(tenant_id, name, academic_year)
		SELECT $1,'XI IPA 1','2025/2026'
		WHERE NOT EXISTS (
			SELECT 1 FROM classes
			WHERE tenant_id=$1 AND name='XI IPA 1')
		RETURNING id::text`, tenant).Scan(&classID)
	if err != nil {
		// Kemungkinan kelas sudah ada → ambil.
		if e2 := pool.QueryRow(ctx, `
			SELECT id::text FROM classes
			WHERE tenant_id=$1 AND name='XI IPA 1'`, tenant).Scan(&classID); e2 != nil {
			fmt.Println("class:", e2)
			os.Exit(1)
		}
	}

	// Siswa smoke (unique tenant+code) — aman dipanggil ulang.
	var stuID string
	err = pool.QueryRow(ctx, `
		INSERT INTO students(tenant_id, student_code, nis, name, gender, username, status, class_id)
		SELECT $1,'S-TEST-11C1','2025001','Budi Siswa','L','budisiswa11c','active',$2
		RETURNING id::text`, tenant, classID).Scan(&stuID)
	if err != nil {
		if e2 := pool.QueryRow(ctx, `
			SELECT id::text FROM students
			WHERE tenant_id=$1 AND student_code='S-TEST-11C1'`, tenant).Scan(&stuID); e2 != nil {
			fmt.Println("student:", e2)
			os.Exit(1)
		}
	}

	// Token siswa (role=student, TTL 2 jam).
	at, terr := auth.SignAccessToken(cfg.JWTSecret, &auth.Claims{
		UserID: stuID, TenantID: tenant, Role: "student", Typ: "student", SID: stuID,
	}, 2*time.Hour)
	if terr != nil {
		fmt.Println("token:", terr)
		os.Exit(1)
	}
	out, _ := json.Marshal(map[string]string{
		"tenant": tenant, "class_id": classID, "student_id": stuID, "student_token": at,
	})
	fmt.Println(string(out))
}
