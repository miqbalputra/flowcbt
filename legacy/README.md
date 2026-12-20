# Legacy — arsip arsitektur lama (pre-restructure)

Direktori ini **tidak ikut build** (di luar modul Go `backend/` dan workspace
`frontend/`). Isinya adalah kode dari arsitektur lama (sebelum restructure ke
`backend/internal/{api,students,exams,...}` + `frontend/`) yang masih memuat
perbaikan keamanan/UX/ pylus dari audit enterprise, disimpan sebagai referensi
untuk porting ke arsitektur baru.

## Isi

- `backend/internal/...` — package lama (auth, exam, student, report, attempt,
  questionbank, classroom, admin, billing, platform, httpx, server) dengan
  perbaikan: refresh token sebagai cookie `HttpOnly; Secure; SameSite=Strict`,
  guest login hanya dicocokkan via NIS, rate-limit berdasarkan hop XFF
  terakhir yang tepercaya, validasi MIME upload media, sanitasi HTML pada
  `options_json`/`explanation`, scope guru berbasis `teacher_class_assignments`
  (package `authz`), FORCE RLS (migrasi `000014`), dsb.
- `deploy/docker-compose.dev.yml` — compose dev arsitektur lama.
- `scripts/backup.sh`, `scripts/check-deploy-freeze.sh` — skrip ops lama.

## Yang sudah di-port ke arsitektur baru

- (isi saat porting dilakukan — lihat `docs/PROGRESS.md`)

## Yang sengaja tidak di-port apa adanya

- Migrasi `backend/db/migrations/0000xx_*` lama — arsitektur baru memakai migrasi
  embedded di `backend/internal/db/migrations/`.
- `cmd/migrate` — API baru menjalankan migrasi otomatis saat start.
