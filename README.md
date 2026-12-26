# Nilayku

**Nilayku — Ujian tenang, nilai jelas.** Platform CBT & penilaian online multi-sekolah (SaaS) — sesuai `PRD_FlowCBT.md` v1.2.

> Nama produk resmi: **Nilayku**. Identifier teknis internal (`flowcbt.*`, package Android `id.flowcbt.exam`, bridge native `FlowCBTNative`, header internal) dipertahankan agar sesi, data offline, dan update aplikasi yang sudah terpasang tidak rusak. Domain target: `nilayku.com`.

Platform ujian berbasis komputer untuk sekolah/lembaga dari jenjang apa pun: guru membuat soal format AKM, menjadwalkan ujian, dan memantau real-time; siswa mengerjakan lewat browser (HP/komputer) dengan **mode offline penuh** — jawaban tersimpan lokal dan tersinkron otomatis saat online kembali.

## Stack

| Lapisan | Teknologi |
|---|---|
| Backend | Go 1.26 (lihat `backend/go.mod`; chi, pgx, migrasi embedded), arsitektur modular `internal/<modul>` |
| Database | PostgreSQL 16 dengan **Row-Level Security** per tenant |
| Frontend | React 18 + TypeScript + Vite + Tailwind, PWA (offline-first, IndexedDB) |
| Worker | Go worker (retensi data 7 hari, job email) |
| Deploy | VPS + Coolify (Docker) — lihat `deploy/` |

## Struktur Repository

```
├── backend/
│   ├── cmd/api         # API server (migrasi otomatis saat start)
│   ├── cmd/worker      # Worker jobqueue (retensi, email)
│   ├── cmd/webserve    # Static frontend + reverse proxy production
│   ├── cmd/seed        # Seeder data demo
│   ├── cmd/probe       # Probe kesehatan DB/API
│   ├── cmd/internal/runtimeconfig # Guard recovery bersama entrypoint
│   └── internal/       # users, billing, students, questionsets,
│                       # exams, reports, grading, auth, db, httpx, ...
├── android/            # Aplikasi Android peserta (Kotlin + Compose + WebView aman)
├── frontend/           # React SPA + PWA (area guru src/guru, siswa src/siswa)
├── deploy/             # Dockerfile, docker-compose, catatan Coolify
├── docs/               # PROGRESS.md, konvensi
├── scripts/            # make-icons.sh (restore ikon PWA)
├── tests/              # smoke_e2e.py (53 asersi: AC-1..AC-12 + SSE + PDF)
├── web/                # workspace pnpm lama: dua PWA (apps/teacher, apps/student)
│                       #   — masih di-build di CI job `web`; lihat legacy/README.md
├── legacy/             # arsip kode arsitektur lama sebelum restructure
│                       #   (tidak ikut build; referensi porting fix ke arsitektur baru)
├── CONVENTIONS.md      # Konvensi wajib kode (RLS, modul, grading)
└── PRD_FlowCBT.md      # Product Requirements Document v1.2
```

> **Catatan:** `web/` (PWA teacher/student) dan `legacy/` adalah warisan arsitektur
> lama yang tetap di-push agar tidak hilang. Aplikasi produksi saat ini dibangun dari
> `backend/` + `frontend/`. Fix keamanan/UX yang ada di `legacy/` perlu di-port
> ke arsitektur baru secara bertahap — lihat `legacy/README.md`.

## Menjalankan Lingkungan Pengembangan

### 1. Database

```bash
# PostgreSQL 16 di Docker (host port 5433)
docker run -d --name flowcbt-pg -p 5433:5432 \
  -e POSTGRES_USER=flowcbt -e POSTGRES_PASSWORD=flowcbt_dev \
  -e POSTGRES_DB=flowcbt postgres:16

# Role aplikasi RLS (sekali saja)
docker exec -i flowcbt-pg psql -U flowcbt -d flowcbt <<'SQL'
CREATE ROLE flowcbt_app LOGIN PASSWORD 'app_user_dev';
GRANT USAGE ON SCHEMA public TO flowcbt_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO flowcbt_app;
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO flowcbt_app;
SQL
```

### 2. Migrasi & Seed

Migrasi berjalan otomatis saat API start. Data demo:

```bash
cd backend
go run ./cmd/seed
```

### 3. API & Worker

```bash
cd backend
go build -o /tmp/flowcbt-api ./cmd/api
DATABASE_URL='postgres://flowcbt:flowcbt_dev@localhost:5433/flowcbt?sslmode=disable' \
HTTP_ADDR=127.0.0.1:8080 HTTP_PORT=8080 /tmp/flowcbt-api

# Worker (retensi 7 hari + email jobs, interval 60 dtk)
go build -o /tmp/flowcbt-worker ./cmd/worker
DATABASE_URL='postgres://flowcbt:flowcbt_dev@localhost:5433/flowcbt?sslmode=disable' /tmp/flowcbt-worker

# Atau build ketiga binary sekaligus dari root: make build-backend
# Migrasi tanpa menjalankan server: make migrate
```

Health check: `curl http://localhost:8080/healthz`

### Konfigurasi runtime eksplisit

- `cmd/api`, `cmd/worker`, dan `cmd/seed` meneruskan `cfg.DBPool` ke
  `db.ConnectWithPoolConfig`; jangan kembali ke `db.Connect` yang membaca env
  secara terpisah. Seluruh batas pool/upload/import/kartu/Argon2/SSE dan
  defaultnya didokumentasikan di `.env.example`.
- API memvalidasi `httpx.ConfigureTrustedProxies(cfg.TrustedProxies)` dan
  `auth.ConfigureArgon2Concurrency(cfg.Argon2Concurrency)` sebelum migrasi/listen;
  error konfigurasi menghentikan startup. Worker dan seeder juga menerapkan
  konfigurasi Argon2 sebelum operasi auth yang relevan.
- `GET /metrics` (format Prometheus: request, latensi, dan pool DB) hanya
  dipasang bila `METRICS_TOKEN` diisi; scrape memakai
  `Authorization: Bearer <token>` atau `X-Metrics-Token`. Tanpa token endpoint
  mengembalikan 404. Lihat `docs/SLO.md` untuk target dan alarm.
- `GET /livez` (sama dengan `/healthz`) untuk liveness tanpa DB, `/readyz`
  untuk readiness kedua pool, dan setiap respons membawa `X-Request-Id` yang
  sama dengan log server. Aturan rollback ada di `docs/ROLLBACK.md`.
- Entrypoint memakai `runtimeconfig.FailFast`, yang menjalankan guard recovery
  kemudian `Config.FailFast`. Pada production `PUBLIC_BASE_URL` wajib berupa URL
  HTTPS absolut; development tetap mengizinkan HTTP lokal/nilai kosong.
- Worker production menolak `SMTP_HOST` kosong saat startup. Jika konfigurasi
  hilang setelah startup, job email mengembalikan error untuk retry, bukan
  log-only lalu `done`. Development tetap log-only.

### 4. Frontend

```bash
cd frontend
npm ci
npm run dev        # dev server
npm run build      # build produksi + PWA (service worker)
```

### 5. Ikon PWA (pasca-clone)

File PNG tidak disimpan di git (commit ini dipush via GitHub API yang hanya
mendukung teks) — regenerasi sekali saja:

```bash
sh scripts/make-icons.sh          # buat ulang 4 file PNG dari manifest
sh scripts/make-icons.sh --check  # verifikasi byte tanpa mengubah working tree
```

Skrip ini deterministik, memvalidasi signature PNG, memakai temporary file +
rename, dan tidak menjalankan `git add`.

## Operasional Server (systemd + backup)

Ini adalah baseline hardening, **bukan pernyataan production-ready**. Gate
produksi, bukti restore/offsite, dan isu integrasi dicatat di
`docs/REMEDIATION_STATUS.md`.

Contoh provisioning host (jalankan hanya setelah meninjau user, secret, dan
topologi nginx Anda):

```bash
# Sekali saja; sesuaikan bila akun/direktori sudah ada.
sudo groupadd --system flowcbt
sudo useradd --system --gid flowcbt --home-dir /opt/flowcbt \
  --shell /usr/sbin/nologin flowcbt
# Dibutuhkan oleh unit backup/watchdog yang memakai docker CLI. Grup docker
# setara root; untuk isolasi ketat gunakan rootless Docker/socket proxy dan
# hapus SupplementaryGroups=docker dari unit tersebut.
sudo usermod -a -G docker flowcbt
sudo install -d -m 0755 -o flowcbt -g flowcbt /opt/flowcbt /opt/flowcbt/bin
sudo install -d -m 0700 -o flowcbt -g flowcbt \
  /opt/flowcbt/data /opt/flowcbt/data/uploads /opt/flowcbt/data/backups
sudo install -d -m 0755 -o flowcbt -g flowcbt /opt/flowcbt/frontend/dist
sudo install -m 0600 -o flowcbt -g flowcbt .env /opt/flowcbt/flowcbt.env

# Dari root repo; menghasilkan api, worker, dan webserve.
make build-backend build-frontend
sudo install -m 0755 backend/bin/flowcbt-api backend/bin/flowcbt-worker \
  backend/bin/flowcbt-webserve /opt/flowcbt/bin/
sudo cp -a frontend/dist/. /opt/flowcbt/frontend/dist/
sudo install -m 0755 deploy/backup-db.sh deploy/restore-db.sh deploy/watchdog.sh \
  /opt/flowcbt/bin/
sudo install -m 0644 deploy/systemd/*.service deploy/systemd/*.timer \
  /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now flowcbt-api.service flowcbt-webserve.service \
  flowcbt-worker.service flowcbt-backup.timer flowcbt-watchdog.timer
```

Build image secara lokal (tidak menjalankan deploy) memakai context yang
berbeda dan harus disesuaikan dengan orkestrator Anda:

```bash
docker build -f deploy/backend.Dockerfile -t flowcbt-backend:local backend
docker build -f deploy/frontend.Dockerfile -t flowcbt-frontend:local .
```

Image backend berisi tiga binary. Untuk menjalankan `flowcbt-webserve` dari
image tersebut, mount hasil `frontend/dist` dan override `CMD` serta `-dist`
nya. `HTTP_ADDR=0.0.0.0:8080` di image hanya untuk jaringan internal container;
jangan mempublish port API langsung ke internet.

API dan webserve pada unit tersebut hanya listen di `127.0.0.1` (port 8080 dan
5173). Nginx harus menjadi satu-satunya entrypoint publik. `deploy/nginx.conf`
menimpa `X-Forwarded-For` dari peer langsung dan secara default tidak
mempercayai upstream proxy. Jika ada proxy di depan nginx/API, daftarkan hanya
IP/CIDR tersebut di `TRUSTED_PROXIES` API dan konfigurasi `set_real_ip_from`
nginx yang sesuai; jangan memakai allowlist `0.0.0.0/0`. Webserve juga hanya
meneruskan chain XFF dari peer yang tercantum; peer lain selalu ditimpa dari
`RemoteAddr`.

Backup berjalan harian pukul 02:30 ke `/opt/flowcbt/data/backups` (retensi 14),
dengan manifest SHA-256 dan media bila tersedia. File ditulis dengan umask
`077`, diuji dengan `gzip -t`, lalu dipublish melalui rename atomic. Offsite
opsional diatur dengan `BACKUP_OFFSITE_DIR`, `BACKUP_OFFSITE_REMOTE` (rclone
`remote:path`), atau `BACKUP_OFFSITE_COMMAND`; kredensial tetap di secret
manager/config tool terkait, bukan di repo. Pada unit dengan `ProtectHome` dan
`ProtectSystem=strict`, path config/cache rclone juga harus berada di lokasi yang
diizinkan atau unit harus ditinjau secara eksplisit—jangan menonaktifkan sandbox
secara sembarangan.

```bash
systemctl status flowcbt-api flowcbt-webserve flowcbt-worker
journalctl -u flowcbt-api -f
sudo systemctl start flowcbt-backup.service       # backup manual
sudo -u flowcbt /opt/flowcbt/bin/restore-db.sh \
  /opt/flowcbt/data/backups/<file>.sql.gz --target-db flowcbt_restore_test
```

Restore normal mensyaratkan database tujuan tanpa tabel user dan konfirmasi
frase `RESTORE <target>`. Backup baru juga harus memiliki marker `.complete`
saat manifest dipakai. `--yes` hanya untuk automation yang disengaja.
`--force` adalah break-glass untuk target produksi/non-empty dan tetap
memerlukan konfirmasi; target produksi juga membuat backup pra-restore.
Jangan memakainya sebagai pengganti runbook recovery. Arsip media tidak
ditimpa otomatis oleh restore DB.

**Kunci rahasia** hidup di `/opt/flowcbt/flowcbt.env` (mode 600). API & worker
**menolak menyala** bila `APP_ENV=production` masih memakai secret/password
default (JWT dev, seed `Admin#12345`, DB `flowcbt_dev`), tanpa
`SNAPSHOT_ENCRYPTION_KEY` (64 karakter hex), atau tanpa `PUBLIC_BASE_URL` HTTPS
yang valid. Worker production juga memerlukan `SMTP_HOST`.

**Batas integrasi internal:** guard HTTPS saat ini berada di
`backend/cmd/internal/runtimeconfig` karena file internal config tidak boleh
diedit pada workstream ini. Pemilik internal config masih perlu menyinkronkan
aturan tersebut ke `Config.FailFast` untuk pemanggil di luar cmd. Cookie yang
menurunkan `Secure` dari `PUBLIC_BASE_URL` terlindungi oleh guard tersebut.
Pada tree terbaru cookie device di `internal/exams/handlers_student.go` sudah
menyetel `Secure: true` oleh pemilik modul; tetap verifikasi seluruh cookie dan
kompatibilitas HTTP development versus HTTPS production pada staging.

**Referensi & uji beban**: `deploy/openapi.yaml` (spesifikasi API parsial)
dan `deploy/loadtest/k6-smoke.js` (`k6 run deploy/loadtest/k6-smoke.js`).

## Akun Demo (hasil `cmd/seed`)

| Peran | Login | Password |
|---|---|---|
| Guru/Admin sekolah | `guru@demo.cbt` | `Guru#12345` |
| Siswa (30 akun) | `siswa2001` … `siswa2030` | `Siswa#123` |
| Super Admin platform | `superadmin@flowcbt.id` | `Admin#12345` |

Ujian demo: **kode `DEMO01`, token `AA3141`** (terbuka 4 jam sejak seed).
Siswa juga bisa login **tanpa akun** (guest): isi nama + kelas + kode + token.

## Menjalankan Smoke Test E2E

```bash
# API & worker harus berjalan; seeder sudah dijalankan
cd /home/ubuntu/project/App_CBT
python3 tests/smoke_e2e.py
# Harap: 43 PASS / 0 FAIL (mencakup AC-1..AC-12 PRD)
```

## Uji Coba Alur Lengkap (Manual)

1. **Guru** — login → import siswa (template xlsx/csv) → buat paket soal (5 tipe AKM: PG, PG kompleks, menjodohkan, isian, uraian) → publish (validasi kuota) → buat ujian (wizard: info → soal → peserta → jadwal → publish) → catat kode + token.
2. **Siswa** — login (`siswa2001`) → pilih ujian → masukkan token → baca tata tertib → kerjakan (matikan Wi-Fi untuk uji offline: jawaban tetap tersimpan, indikator 🔴; nyalakan lagi → sinkron otomatis 🟢) → selesai → nilai.
3. **Guru** — pantau Laporan Real-Time (progres, status koneksi, pelanggaran) → nilai uraian → lihat laporan historis & analisis butir → export.

## Keamanan & Integritas (Ringkas)

- Argon2id untuk password; JWT access + refresh (rotasi).
- RLS PostgreSQL per tenant + `app.tenant_id` diset per transaksi; data lintas tenant → 404.
- Kunci jawaban **tidak pernah** dikirim ke klien; penilaian & penalti dihitung di server.
- Sinkronisasi jawaban idempoten (`client_event_id`), resolusi konflik last-write-wins per `sequence_number`.
- Anti-cheat: deteksi keluar aplikasi dengan toleransi + penalti/laporan curang; token ujian + rate limiting.
- Audit log untuk aksi sensitif (override nilai, reset attempt, pembatalan penalti).

## Status & Roadmap

Lihat `docs/PROGRESS.md`. MVP (P0) tuntas + inti P1 (SSE real-time, export PDF, guest login, proctoring snapshot, item analysis, retensi+export-all, Super Admin) — smoke test 53/53. Berikutnya: Mayar/SMTP produksi (butuh kredensial), E2E Playwright offline, uji beban k6, deploy Coolify.
