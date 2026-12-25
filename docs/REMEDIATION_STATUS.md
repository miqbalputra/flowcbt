# Status Remediation Hardening FlowCBT

> **Baseline:** commit `079d80f`  
> **Branch:** `fix/quality-remediation`  
> **Status:** implementasi dan verifikasi lokal; **bukan production-ready**.

Dokumen ini memisahkan perubahan yang benar-benar dibuat dari gate yang masih
memerlukan lingkungan produksi/staging. Tidak ada commit, merge, rebase, push,
deploy, atau perubahan produksi yang dilakukan oleh tugas ini.

## Ruang lingkup dan kepemilikan

Workstream DevOps sebelumnya dibatasi pada `deploy/**`, `.github/**`,
`backend/cmd/**`, `Makefile`, `scripts/**`, `.env.example`, `README.md`, dan
`docs/**`. Follow-up runtime/config hanya mengubah `backend/cmd/**`,
`.env.example`, `README.md`, `docs/**`, dan test terkait. Pada kedua workstream,
`backend/internal/**`, `frontend/src/**`, manifest package, serta
`go.mod`/`go.sum` tidak diubah. Workspace bersama sempat/masih
memuat perubahan konkuren di luar ruang lingkup tersebut; perubahan itu bukan
bagian dari remediation ini dan tidak boleh ditimpa atau dianggap sudah
terverifikasi oleh dokumen ini.

## Peta seluruh workstream

Dokumen ini bukan laporan DevOps saja. Tabel berikut memisahkan ownership agar
hasil satu workstream tidak diklaim sebagai hasil workstream lain.

| Workstream | Cakupan dan status integrasi |
|---|---|
| Runtime/config follow-up | Entrypoint cmd meneruskan `Config.DBPool`, memvalidasi trusted proxy dan Argon2, serta menambahkan guard recovery HTTPS/SMTP production. Implementasi berada di `backend/cmd/**` dan diuji dengan test cmd baru. |
| Efficiency/resource | `Config.DBPool`, query/pool timeout, upload/import/cards/storage limits, Argon2 limiter, dan SSE limits berada pada perubahan efficiency agent di `backend/internal/**`. `.env.example` sekarang mendokumentasikan seluruh variabel dan defaultnya; cmd mengonsumsi config eksplisit. File internal tidak diedit oleh workstream DevOps/follow-up ini. |
| Backend security | Trusted-proxy validation, Argon2 concurrency, RLS/tenant isolation, auth/webhook hardening, upload/archive limits, dan proteksi resource berkaitan berada pada perubahan backend security/efficiency di workspace. Router sudah memasang trusted proxy dan tidak memakai `middleware.RealIP`; follow-up tidak mengembalikannya. Verifikasi gabungan memakai test backend penuh, bukan klaim audit manual yang belum dilakukan. |
| Backend domain/data | Perubahan exams/grading/attempts, students/import/export, questionsets/media/dokumen, cards/PDF/WhatsApp, billing/webhooks, reports/SSE/export, dan mailq/push adalah workstream domain terpisah di `backend/internal/**`. Statusnya dipantau melalui test paket dan `go test ./...`; tidak diklaim sebagai perubahan DevOps. |
| Frontend/offline/UX | Perubahan React, PWA/offline queue/sync, sanitasi, wizard, aksesibilitas, responsivitas, dan service worker berada pada workstream frontend di `frontend/**`. Workstream ini tidak mengeditnya; verifikasi memakai runner Node `.mjs`, typecheck, dan build produksi. |
| DevOps/CI/deployment | CI, Makefile, image, systemd, nginx, backup/restore, watchdog, dan skrip build/ikon adalah cakupan workstream sebelumnya. Gate lokal dan gate staging/produksi dipisahkan di bawah. |
| Dependency/security response | Remediasi vulnerability Go/npm memerlukan pemilik toolchain/manifest. CI dan audit sudah dipasang, tetapi temuan yang masih merah tidak ditutupi atau diturunkan severity-nya. |

## Implementasi follow-up runtime/config

- `cmd/api`, `cmd/worker`, dan `cmd/seed` kini memanggil
  `db.ConnectWithPoolConfig(ctx, cfg.DatabaseURL, cfg.DatabaseAppURL, cfg.DBPool)`.
  `cmd/probe` tetap memakai `pgxpool` langsung karena hanya memerlukan satu pool
  admin untuk utilitas smoke, bukan konstruksi `db.DB` dua pool.
- API memanggil `httpx.ConfigureTrustedProxies(cfg.TrustedProxies)` dan
  `auth.ConfigureArgon2Concurrency(cfg.Argon2Concurrency)` sebelum migrasi/listen
  dan mengembalikan error bila invalid. Worker/seeder menerapkan Argon2 sebelum
  operasi auth yang relevan; probe hanya menandatangani JWT sehingga Argon2 tidak
  relevan untuk utilitas tersebut.
- `backend/cmd/internal/runtimeconfig.FailFast` menjalankan validasi recovery
  kemudian `Config.FailFast` dan dipakai oleh API/worker/seed/probe. Production
  menolak `PUBLIC_BASE_URL` kosong, non-HTTPS, malformed, userinfo, query,
  fragment, whitespace, atau port invalid. Development tetap kompatibel.
- Worker production menolak `SMTP_HOST` kosong saat startup. Guard per job juga
  mengembalikan error bila SMTP hilang setelah startup sehingga outcome masuk
  retry/failed, bukan `done`; development tetap log-only.
- **Batas internal:** `Config.FailFast` itu sendiri belum diedit karena ownership.
  Pemilik internal config harus menyinkronkan validasi HTTPS ke method tersebut
  agar pemanggil di luar cmd turut terlindungi. Pada tree terbaru cookie device
  di `internal/exams/handlers_student.go` sudah menyetel `Secure: true` oleh
  pemilik modul; guard URL tetap diperlukan untuk cookie lain yang menurunkan
  flag dari URL dan untuk tautan publik.

## Implementasi DevOps dan build

| Area | Perubahan |
|---|---|
| CI | `actions/setup-go` membaca `backend/go.mod` melalui `go-version-file`; backend di-vet/test/build; frontend di-typecheck/test/build; test Node `.mjs` benar-benar dijalankan; audit produksi `frontend` memakai `npm audit --omit=dev --audit-level=high` selain audit web legacy; `govulncheck`, gitleaks, dan pemanggilan bersyarat skrip route/contract tersedia. |
| Build/image | `Makefile` memiliki target terpisah untuk `flowcbt-api`, `flowcbt-worker`, dan `flowcbt-webserve`, serta test backend/frontend. Dockerfile backend mengikuti minor Go pada `go.mod` dan membangun ketiga binary. Dockerfile frontend memakai context root yang eksplisit, Node sesuai CI, copy selektif, dan ikon reproducible. |
| Runtime cmd | Selain integrasi config pada bagian follow-up, API mempertahankan `HTTP_PORT`/`HTTP_ADDR` loopback, deadline migrasi/startup/shutdown, `-migrate-only`, dan graceful shutdown. Worker mempertahankan format job/loop tanpa Redis dengan deadline dan SMTP context+TLS. `webserve` mendapat timeout, graceful shutdown, containment path, dan trusted-proxy handling. Seeder/probe memiliki validasi konfigurasi dan deadline. |
| systemd | Semua service memakai `User=flowcbt`/`Group=flowcbt`, `NoNewPrivileges`, filesystem protektif, `ReadWritePaths` hanya `/opt/flowcbt/data`, serta `MemoryMax`, `CPUQuota`, dan `TasksMax`. API/webserve listen loopback. Unit backup/watchdog memerlukan provisioning grup Docker atau socket proxy yang setara aman. |
| nginx/proxy | `X-Forwarded-For` ditulis dari `$remote_addr`, bukan `$proxy_add_x_forwarded_for`; header `Forwarded` dihapus. Default tidak mempercayai upstream proxy. Allowlist `set_real_ip_from` dan `TRUSTED_PROXIES` harus diisi secara eksplisit dan konsisten bila ada proxy tepercaya. |
| Backup | `umask 077`, lock bila `flock` tersedia, temporary file, `gzip -t`, SHA-256 manifest, marker `.complete`, rename atomic, retensi aman, dan arsip media opsional. Offsite dapat berupa direktori mount, remote rclone, atau command dengan argumen; tidak ada kredensial offsite hardcoded. Nama dump mempertahankan pola lama dengan suffix hanya untuk menghindari collision. |
| Restore | Verifikasi gzip dan checksum/manifest, penolakan symlink, `chmod 600`, pemeriksaan tabel target, konfirmasi frase/`--yes`, transaksi `ON_ERROR_STOP`, dan backup pra-restore produksi. Target non-empty hanya melalui break-glass `--force` yang tetap memerlukan konfirmasi; jalur normal memakai database bersih. Media tidak ditimpa otomatis. |
| Skrip | `scripts/make-icons.sh` menangani format manifest aktual, validasi PNG, temp+rename, mode `--check`, dan tidak melakukan `git add`. `scripts/test-frontend.sh` menjalankan typecheck, script test paket bila ada, dan test Node `.mjs`. Watchdog menghindari `eval`, membatasi webhook HTTP(S), dan menulis status atomik mode `0600`. |

## Bukti pemeriksaan lokal

Hasil berikut adalah hasil yang diamati di workspace, bukan klaim gate CI remote.
Workspace konkuren dapat membuat hasil berubah; rerun diperlukan setelah semua
perubahan di luar scope selesai.

| Pemeriksaan | Hasil yang diamati |
|---|---|
| `go test ./cmd/... -count=1` dan `go vet ./cmd/...` | **PASS** pada follow-up: API, worker, webserve, seed/probe, dan `cmd/internal/runtimeconfig`. |
| `go test ./internal/config ./internal/db ./internal/auth ./internal/httpx ./internal/api -count=1` | **PASS**: API config/pool/auth/proxy/router yang diintegrasikan tetap hijau. |
| Cross-check env internal terhadap `.env.example` | **PASS**: 39 kunci environment yang ditemukan di `backend/internal` semuanya terdokumentasi, termasuk DB pool/upload/import/cards/Argon2/SSE dan WhatsApp Cloud opsional. |
| `go test ./... -count=1` di `backend` | **PASS** pada pemeriksaan penuh; mencakup test cmd baru. |
| `go build ./...` dan `go vet ./...` di `backend` | **PASS** pada pemeriksaan penuh yang sama. |
| `go test ./cmd/api ./cmd/worker ./cmd/webserve -count=1` | **PASS**. |
| `go test -race ./cmd/... -count=1` | **PASS** pada follow-up, termasuk package runtimeconfig dan test production recovery. |
| `make BACKEND_BIN=<temp> build-backend` | **PASS** pada rerun setelah tree konsisten: `flowcbt-api`, `flowcbt-worker`, dan `flowcbt-webserve` semuanya dihasilkan dan executable. Percobaan sebelumnya sempat terblokir oleh perubahan konkuren di luar scope, sehingga tetap perlu rerun pada CI yang bersih. |
| `make BACKEND_BIN=<temp> test build` | **PASS** pada follow-up: test backend/frontend, ketiga binary, ikon, dan build frontend setelah integrasi runtimeconfig. |
| `bash scripts/test-frontend.sh` | **PASS**: typecheck dan seluruh test Node `.mjs` yang ditemukan (35 pada pemeriksaan follow-up terakhir). |
| `npm run build` di `frontend` | **PASS** pada follow-up; TypeScript, Vite, dan generasi service worker/PWA berhasil. |
| `sh scripts/make-icons.sh && sh scripts/make-icons.sh --check` | **PASS**: 4 PNG sesuai byte manifest, mode `0644`. |
| Mock backup/restore/offsite/watchdog | **PASS**: gzip/checksum/media/mode `0600`, restore bersih, penolakan target kotor/gzip rusak, cleanup dump gagal, offsite, dan status watchdog. Tidak memakai database atau Docker nyata. |
| `bash -n` pada skrip shell dan `node --check scripts/serve-web.mjs` | **PASS**. ShellCheck `0.9.0` juga **PASS** setelah dijalankan dari paket sementara; tidak ada pemasangan sistem. |
| `systemd-analyze verify deploy/systemd/*.service deploy/systemd/*.timer` | **PASS**; hanya warning unit host lain di luar repo. |
| `docker compose -f deploy/docker-compose.yml config` | **PASS**. Docker image build tidak dijalankan karena daemon Docker menolak akses socket di environment ini. |
| `npm audit --omit=dev --audit-level=high` di `frontend` | **FAIL (temuan nyata):** 2 vulnerability pada rantai `react-router`/`react-router-dom` (1 moderate, 1 high). Perbaikan yang disarankan npm memerlukan upgrade breaking; manifest/lock tidak diubah karena di luar kepemilikan. |
| `go run golang.org/x/vuln/cmd/govulncheck@latest ./...` | **FAIL (temuan nyata):** 6 vulnerability pada toolchain lokal Go `1.27.4` dan/atau `golang.org/x/net v0.62.0`; output menyebut fixed Go `1.27.5` dan `x/net v0.64.0`. `go.mod`/`go.sum` tidak diubah karena di luar kepemilikan. |
| Route/contract script | Tidak ada skrip terkait di baseline. CI akan menjalankannya bila file yang didukung ditambahkan; build/test tetap menjadi gate. |
| `nginx -t`, Docker build, audit/gitleaks GitHub Actions | **BELUM DIJALANKAN** di lingkungan ini (binary/daemon/runner tidak tersedia). |

## Isu integrasi lintas workstream yang belum selesai

1. **FailFast internal:** guard HTTPS sudah aktif pada entrypoint cmd, tetapi
   `backend/internal/config.Config.FailFast` masih memerlukan perubahan dari
   pemiliknya agar semua pemanggil mendapatkan aturan yang sama.
2. **Cookie device:** pada pemeriksaan terbaru pemilik modul sudah menambahkan
   `Secure: true` di `internal/exams/handlers_student.go`. Verifikasi regression
   dan kompatibilitas HTTP development/HTTPS production tetap menjadi gate
   integrasi; jangan menganggap perubahan konkuren sudah teruji hanya dari diff.
3. **Dependency:** temuan npm/govulncheck pada tabel bukti tetap menjadi
   blocker sampai pemilik manifest/toolchain meremediasi dan menjalankan ulang
   audit. Tidak ada penurunan severity atau perubahan manifest pada follow-up.
4. **Workspace bersama:** perubahan internal/frontend milik workstream lain
   tidak dihitung sebagai edit follow-up. Hasil test dicatat untuk tree yang
   diamati dan harus diulang pada CI bersih setelah integrasi selesai.

## Gate produksi/staging yang masih wajib

- Uji startup production untuk `PUBLIC_BASE_URL` kosong/HTTP/malformed, proxy
  invalid, Argon2 invalid, dan SMTP kosong; pastikan development tetap dapat
  memakai HTTP lokal dan log-only. Uji pula seluruh `Set-Cookie`, termasuk
  cookie device, memiliki `Secure` pada production.
- Verifikasi nilai DB pool/upload/import/cards/Argon2/SSE dari environment
  benar-benar sampai ke pool/handler, bukan hanya tercantum di `.env.example`.
- Provisioning dan verifikasi aktual user `flowcbt`, permission `0600` env,
  direktori data, systemd daemon-reload, restart, resource limit, dan journald.
- `nginx -t` serta uji header melalui topologi proxy nyata. Tentukan IP/CIDR
  trusted proxy yang sama di nginx dan API; jangan mempercayai semua peer.
- Build dan scan image Docker dengan toolchain yang sama dengan `go.mod`, lalu
  uji api/worker/webserve dan frontend di staging.
- Backup dan restore terhadap PostgreSQL staging yang benar-benar terisolasi,
  termasuk verifikasi manifest, media, retensi, offsite rclone/mount, serta
  latihan recovery dan RPO/RTO. Mock bukan bukti recoverability produksi.
- Remediasi dependency Go/npm di pemilik manifest, kemudian jalankan ulang
  `govulncheck` dan audit produksi sampai gate yang disepakati hijau. Jangan
  menurunkan severity hanya agar CI lewat.
- Jalankan route/contract checks bila skripnya tersedia, smoke E2E, load test,
  dan review secret/TLS/rotation. Multi-replica migration memerlukan lock
  eksternal; `WORKER_RUN_MIGRATIONS=true` tidak boleh dianggap lock.
- Tinjau risiko `SupplementaryGroups=docker` (grup Docker pada dasarnya setara
  root). Untuk isolasi kuat gunakan rootless Docker/socket proxy dengan kebijakan
  yang diaudit. Offsite directory di luar data juga memerlukan pengecualian
  `ReadWritePaths` yang disengaja atau gunakan rclone.

## Tindakan operator sebelum memakai konfigurasi ini

1. Baca `README.md` bagian operasional dan sesuaikan provisioning dengan host.
2. Isi secret melalui secret manager/`/opt/flowcbt/flowcbt.env` mode `0600`;
   jangan memindahkan kredensial ke repo atau argumen skrip.
3. Tentukan topologi loopback/nginx/trusted proxy dan direktori offsite.
4. Jalankan seluruh gate lokal dan staging di atas, lalu catat buktinya di
   dokumen ini sebelum ada klaim kesiapan produksi.
