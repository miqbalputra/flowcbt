# Query Panas & Kapasitas — EF-05 (Rencana 26)

Dokumen ini mencatat query panas, indeks yang ditambahkan, cara mengukur
`EXPLAIN (ANALYZE, BUFFERS)`, dan batas kapasitas. **Angka performa aktual
harus diisi setelah pengukuran staging dengan data acuan** (5.000–10.000 siswa,
ujian 300 peserta, arsip beberapa semester).

## 1. Query panas & indeks (migrasi `0021_hotpath_indexes`)

| Query | Lokasi | Index baru | Alasan |
|---|---|---|---|
| Laporan live: `MAX(attempt_events.server_ts)` per attempt | `reports/live.go` `liveStudentsSQL` | `idx_attempt_events_attempt_server_ts (attempt_id, server_ts DESC)` | Menghindari scan seluruh event attempt untuk status online (>60 dtk) |
| Laporan live: jumlah pelanggaran aktif | `reports/live.go` | `idx_attempt_violations_active_attempt (attempt_id) WHERE NOT cancelled` | Partial index lebih kecil dan cocok dengan `NOT cancelled` |
| Daftar ujian live: jendela published | `reports/live.go` `liveListSQL`, dashboard | `idx_exams_published_window (tenant_id, open_at, close_at) WHERE status='published'` | Query live hanya menyentuh ujian published yang sedang berjalan |
| Riwayat kelas saat pindah/reset kelas | `students/handlers_students.go` update & batch | `idx_student_class_history_open (tenant_id, student_id) WHERE to_date IS NULL` | Update `to_date` per siswa tanpa scan riwayat lama |
| Daftar siswa keyset (EF-04) | `students/handlers_students.go` | `idx_students_tenant_name_id` & `idx_students_tenant_class_name_id` (migrasi 0019) | Keyset `(name, id)` + filter kelas |

Migrasi `0021` memiliki pasangan `.down.sql` untuk rollback indeks.

## 2. Metrik laporan live (ditambahkan ke `GET /metrics`)

- `flowcbt_live_cache_hits_total`, `flowcbt_live_cache_misses_total`
- `flowcbt_live_cache_entries`, `flowcbt_live_cache_bytes`
- `flowcbt_sse_clients` (koneksi aktif), `flowcbt_sse_rejected_total`

Cache snapshot TTL, singleflight, batas koneksi SSE (`SSE_MAX_CONNECTIONS`),
heartbeat 15–30 detik, dan batas sesi 30 menit yang sudah ada dipertahankan.

## 3. Perintah EXPLAIN untuk staging

Jalankan di database staging (bukan produksi) dengan data acuan:

```sql
-- daftar siswa keyset halaman 50 (ganti cursor dengan hasil halaman 49)
EXPLAIN (ANALYZE, BUFFERS)
SELECT s.id, s.name FROM students s
WHERE s.merged_into_id IS NULL AND s.is_guest = false
  AND (s.name, s.id) > ('Nama Siswa 500', '00000000-0000-0000-0000-000000000000'::uuid)
ORDER BY s.name, s.id LIMIT 26;

-- laporan live detail 300 peserta
EXPLAIN (ANALYZE, BUFFERS)
SELECT a.id, a.student_id, a.status,
  (SELECT MAX(ev.server_ts) FROM attempt_events ev WHERE ev.attempt_id=a.id) AS last_activity,
  (SELECT COUNT(1) FROM attempt_answers aa WHERE aa.attempt_id=a.id) AS answered,
  (SELECT COUNT(1) FROM attempt_violations vv WHERE vv.attempt_id=a.id AND NOT vv.cancelled) AS violations
FROM attempts a WHERE a.exam_id = '<exam-uuid>';

-- jendela ujian published
EXPLAIN (ANALYZE, BUFFERS)
SELECT id, name FROM exams
WHERE status='published' AND now() BETWEEN open_at AND close_at;
```

Template lengkap ada di `scripts/explain-hotpaths.sql`.

## 3b. Hasil benchmark lokal (26 Des 2026)

Dijalankan pada cluster PostgreSQL 16 sementara (embedded-postgres) dengan
migrasi 0001–0021 dan data sintetis: **5.030 siswa, 300 attempt aktif,
9.000 event, 2.100 jawaban** — bukan pengganti staging/produksi, hanya bukti
awal bentuk rencana & perbandingan query.

| Query / pengukuran | Hasil lokal |
|---|---:|
| Daftar siswa keyset halaman 50 (rata-rata 30 run) | **4,95 ms** |
| Daftar siswa lama `OFFSET 1250` (rata-rata 30 run) | **11,95 ms** |
| Live detail 300 attempt: aktivitas terakhir + jawaban + pelanggaran | **7,26 ms** |
| Index `idx_attempt_events_attempt_server_ts` | **terpakai** (`Index Only Scan`, 300 loop) |
| Index `idx_answers_attempt` | **terpakai** (`Bitmap Index Scan`, 300 loop) |
| Jendela ujian published | 0,011 ms (1 baris) |

Catatan: pada dataset kecil tersebut planner masih memilih seq scan untuk
daftar siswa (5030 baris); keyset tetap ~59% lebih cepat daripada OFFSET.
Pengukuran pada perangkat staging, data acuan penuh, dan beban konkuren
(100 siswa sync bersamaan, guru memantau) tetap menjadi gate staging.

## 4. Kapasitas aman & replika

- Satu API proses memakai cache/singleflight **in-memory**; SSE/realtime tidak
  dibagi antar-replika. Jalankan **1 replika API** sampai pub/sub atau validasi
  versi lintas proses tersedia (atau pastikan hanya satu replika yang melayani
  SSE).
- Batas koneksi SSE default 32 per proses (dapat diatur `SSE_MAX_CONNECTIONS`
  hingga 1024). Melebihi batas menghasilkan 503 `SSE_BUSY` dan terhitung di
  `flowcbt_sse_rejected_total`.
- Kapasitas maksimum yang aman **belum dapat ditetapkan** sampai uji beban
  skenario nyata (siswa mulai → jawab berkala → offline → sync → submit +
  guru memantau) dijalankan di staging. Lihat `deploy/loadtest/` untuk skrip
  k6 yang tersedia.
