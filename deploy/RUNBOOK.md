# Runbook operasional FlowCBT

Dokumen ini adalah template untuk staging/produksi. Jalankan hanya setelah meninjau
Topologi, backup, secret, dan rollback organisasi Anda. Tidak ada perintah di dokumen
ini yang dijalankan otomatis oleh remediasi lokal.

## 1. Boundary keamanan

- `DATABASE_URL`: role admin untuk auth/registrasi/superadmin/billing/bootstrap/migrasi.
- `DATABASE_APP_URL`: role `flowcbt_app` non-superuser, NOBYPASSRLS, non-owner, tanpa
  privileged membership. Semua query data tenant melewati pool App/`WithTenant`.
- `BACKUP_DB_USER`: role **full-read khusus backup** yang terpisah. Role ini memerlukan
  BYPASSRLS agar `pg_dump` membaca seluruh tenant, tetapi harus non-superuser, tanpa
  CREATEDB/CREATEROLE/replication, non-owner, tanpa privileged membership, dan read-only.
  Kredensialnya sangat sensitif; jangan dipakai oleh API, worker, atau watchdog.
- `RESTORE_DB_USER`: role admin restore terpisah. Jangan memakai role backup untuk restore.
- `WATCHDOG_DB_USER`: sebaiknya role monitoring terpisah dengan hak minimum `pg_isready`.
- Tidak ada akun layanan yang perlu masuk grup `docker`, sudo umum, atau akses Docker socket.

Simpan env dan password file dengan owner/group yang sengaja dan mode `0600` atau
`0640 root:flowcbt`; jangan membuatnya world-readable. Offsite backup wajib berada pada
storage terenkripsi dan access-controlled karena dump memuat seluruh data tenant.

## 2. Bootstrap dan migrasi aplikasi

### Fresh install

1. Provision PostgreSQL 16 dengan SSL. Buat role admin dan database; jangan membuat role
   aplikasi dengan password publik.
2. Isi `DATABASE_URL` dan `DATABASE_APP_URL`. Keduanya harus menunjuk host, port, dan
   database yang sama tetapi memakai role berbeda. App user harus `flowcbt_app` dan
   password acak minimal 14 byte; production membutuhkan secret yang lebih kuat.
3. Jalankan FailFast dan migrasi melalui entrypoint, misalnya:

   ```bash
   cd backend
   go run ./cmd/api -migrate-only
   ```

   `MigrateWithAppURL` menjalankan satu koneksi di bawah advisory lock dengan urutan:
   bootstrap role NOLOGIN → migrasi → revoke hak lama → allowlist grant → verifikasi
   role/membership/hak → rotasi password → LOGIN. Jangan menggantinya dengan SQL
   `CREATE ROLE ... PASSWORD 'app_user_dev'`.
4. Start API/worker hanya setelah migrasi berhasil. Startup berikutnya membuka dua pool
   dan memverifikasi role App aktual sebelum listen/memproses job.
5. Uji `/healthz` (liveness) dan `/readyz` (kedua pool), lalu jalankan RLS tenant A/B
   pada staging. RLS adalah boundary trusted-backend; kebocoran credential App tetap
   insiden keamanan karena role tepercaya dapat mengubah GUC tenant.

### Rotasi credential atau upgrade database lama

1. Umumkan maintenance window dan stop API/worker serta writer lain.
2. Buat backup complete dan simpan rollback. Untuk memutus session App lama, admin dapat
   meninjau lalu menjalankan:

   ```sql
   SELECT pg_terminate_backend(pid)
   FROM pg_stat_activity
   WHERE usename = 'flowcbt_app' AND pid <> pg_backend_pid();
   ```

   NOLOGIN/rotasi password tidak memutus koneksi yang sudah ada.
3. Jalankan preflight berikut dan remediasikan data secara manual bila hasilnya tidak
   kosong. Migrasi sengaja gagal daripada memilih/mengubah data otomatis:

   ```sql
   -- 0012: attempt aktif duplikat
   SELECT exam_id, student_id, COUNT(*)
   FROM attempts
   WHERE student_id IS NOT NULL AND status IN ('in_progress','pending_sync')
   GROUP BY exam_id, student_id HAVING COUNT(*) > 1;

   -- 0014: attempt aktif tanpa deadline server
   SELECT id, exam_id, student_id, status, started_at
   FROM attempts
   WHERE status IN ('in_progress','pending_sync') AND deadline_at IS NULL;

   -- 0015: key idempotency guest duplikat
   SELECT guest_idempotency_key, COUNT(*)
   FROM students WHERE guest_idempotency_key IS NOT NULL
   GROUP BY guest_idempotency_key HAVING COUNT(*) > 1;
   ```

4. Jalankan migrasi dengan secret App baru. containment mematikan LOGIN sementara dan
   mencabut hak luas sebelum DDL; login diaktifkan hanya setelah grant/verify berhasil.
5. Verifikasi katalog role, membership rekursif, ownership, hak tabel admin-only, RLS,
   dua migrator konkuren pada staging, dan smoke aplikasi sebelum membuka trafik.

## 3. Instalasi systemd dan quiesce

1. Buat akun `flowcbt` tanpa grup Docker. Direktori `/opt/flowcbt/bin`, script, binary,
   dan unit harus root-owned serta tidak writable oleh `flowcbt`; jika tidak, akun tersebut
   dapat mengubah kode yang dijalankan helper root.
2. Instal script root:root `0755`, unit root:root `0644`, dan rule polkit root:root `0644`:

   ```bash
   sudo install -m 0755 -o root -g root deploy/backup-db.sh deploy/restore-db.sh \
     deploy/watchdog.sh /opt/flowcbt/bin/
   sudo install -m 0644 -o root -g root deploy/systemd/*.service deploy/systemd/*.timer \
     /etc/systemd/system/
   sudo install -m 0644 -o root -g root deploy/polkit/flowcbt-backup.rules \
     /etc/polkit-1/rules.d/50-flowcbt-backup.rules
   ```

3. Rule hanya mengizinkan user `flowcbt` melakukan `start` pada
   `flowcbt-backup-quiesce-stop.service` dan `flowcbt-backup-quiesce-start.service`.
   Helper root hanya menerima `--quiesce-stop`/`--quiesce-start` dan hanya mengelola
   `flowcbt-api.service` serta `flowcbt-worker.service`.
4. Siapkan `/opt/flowcbt/data` yang writable oleh `flowcbt`, env mode terbatas, role
   backup/restore/monitoring, dan CA SSL. Jalankan:

   ```bash
   systemd-analyze verify /etc/systemd/system/flowcbt-*.service \
     /etc/systemd/system/flowcbt-*.timer
   sudo systemctl restart polkit
   sudo systemctl daemon-reload
   sudo systemctl enable --now flowcbt-api.service flowcbt-webserve.service \
     flowcbt-worker.service flowcbt-backup.timer flowcbt-watchdog.timer
   ```

5. Uji bahwa service yang sebelumnya inactive tetap inactive setelah quiesce, resume
   berjalan setelah sukses/gagal, dan tidak ada unit lain yang dapat dimulai oleh rule.

## 4. Backup dan RPO/downtime

Backup terjadwal memakai libpq network + SSL, bukan Docker. Dengan media, API/worker
berhenti selama pg_dump, arsip media, manifest, dan transfer artefak. Ini disengaja agar
referensi DB dan file media berasal dari titik konsisten yang sama.

- **RPO**: backup terakhir yang mempunyai marker `.complete` setelah seluruh artefak dan
  offsite berhasil.
- **Downtime**: jendela stop writer sampai dump+media+manifest dan transfer artefak
  selesai. Writer diresume sebelum marker; kegagalan resume membuat backup gagal.
- Artefak tanpa marker boleh disimpan untuk forensik tetapi tidak boleh direstore.
- Retensi hanya menghapus keluarga backup complete.
- Tidak ada transaksi atomik lintas host. SIGKILL/power loss antara marker remote dan
  rename lokal dapat meninggalkan marker remote yatim; rekonsiliasi BASE/marker dan
  jalankan fase `cleanup` sebelum retry.

Backup manual:

```bash
sudo systemctl start flowcbt-backup.service
journalctl -u flowcbt-backup.service
```

Untuk uji DB-only tanpa writer media, baca usage script dan gunakan
`BACKUP_INCLUDE_MEDIA=false BACKUP_QUIESCE=disabled` hanya pada lingkungan disposable.
Jangan memakai mode disabled untuk backup DB+media.

Offsite command dipanggil tanpa eval dengan `FLOWCBT_BACKUP_PHASE=artifacts|complete|cleanup`,
`FLOWCBT_BACKUP_BASE`, dan `FLOWCBT_BACKUP_MARKER_NAME`. Command harus atomic dan
membersihkan marker remote pada cleanup. Dir/rclone memakai temp+rename/delete.

## 5. Restore stage (tanpa mengubah produksi)

1. Siapkan target DB dan direktori media **baru/kosong**, role restore admin terpisah,
   serta PGPASSFILE/secret untuk maintenance DB dan target.
2. Jalankan:

   ```bash
   sudo -u flowcbt /opt/flowcbt/bin/restore-db.sh \
     /opt/flowcbt/data/backups/<base>.manifest.json \
     --target-db flowcbt_stage_yyyymmdd \
     --media-target-dir /opt/flowcbt/data/restore-stage/yyyymmdd \
     --yes
   ```

3. Script wajib memverifikasi manifest+marker v2, seluruh SHA dump/media, dan membekukan
   input sebelum akses DB. Media hilang/hash salah/backup legacy ditolak sebelum psql.
   Target aktif/source, non-empty, koneksi lain, dan `--force` in-place ditolak.
4. Script membuat receipt lalu **berhenti sebelum cutover**. Verifikasi jumlah data,
   fixture aplikasi, hash media, ownership, grants, membership, dan RLS pada stage.

## 6. Controlled cutover dan rollback

Cutover tidak diotomatisasi karena topologi DB/media setiap host berbeda. Minimum:

1. Umumkan downtime; stop timer backup, API, worker, dan seluruh writer media lain.
2. Pastikan quiesce benar-benar aktif dan buat backup pra-cutover yang complete.
3. Jalankan bootstrap/grant/verify pada stage bila diperlukan. Dump dibuat
   `--no-owner --no-privileges`, sehingga receipt bukan bukti privilege kompatibel.
4. Dengan admin DB, akhiri koneksi target lalu rename DB aktif menjadi rollback dan DB
   stage menjadi aktif secara eksplisit. Jangan drop satu-satunya rollback sebelum smoke.
5. Swap direktori media secara atomic pada filesystem yang sama; simpan direktori lama
   untuk rollback. Jangan menyalin live media di atas direktori aktif.
6. Start API/worker, verifikasi `/readyz`, login, RLS tenant A/B, attempt/submit pada
   staging, media, dan job worker. Baru buka webserve/trafik publik.
7. Bila gate gagal: stop writer, kembalikan DB dan direktori media rollback, start
   service, dan verifikasi ulang. Catat RPO/RTO serta keputusan operator.

## 7. Gate yang tidak boleh dianggap selesai dari unit/mock

- Provisioning host, polkit, SSL/CA, role/membership, dan quiesce systemd nyata.
- Backup/restore PostgreSQL dengan media dan offsite failure pada staging; drill cutover
  dan rollback dengan RPO/RTO terukur.
- Nginx/TLS/trusted proxy/XFF/HTTPS, upload lambat, idle SSE, dan restart drain.
- Payment sandbox dengan signature/nominal/replay aktual serta SMTP STARTTLS/implicit TLS.
- k6 pada VPS 2 GB/2 vCore dengan p50/p95/p99, CPU, RSS, swap, IO, pool wait, error,
  dan pemulihan. Hasil host lain hanya merupakan pembanding.
