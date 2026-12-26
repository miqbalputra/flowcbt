# SLO dan Error Budget FlowCBT

Dokumen ini menetapkan target keandalan yang diukur di staging/produksi. Angka di
bawah adalah **target operasional**, bukan klaim hasil pengukuran. Isi kolom
"bukti" setelah pengukuran nyata tersedia.

## 1. Indikator layanan

| Indikator | Definisi | Sumber | Target |
|---|---|---|---|
| Ketersediaan API & web | Permintaan non-5xx dibagi seluruh permintaan `/api/v1/*` dan halaman web, dihitung per bulan | `flowcbt_http_requests_total` di `GET /metrics` (token `METRICS_TOKEN`) | ≥ 99,5% / bulan |
| Latensi baca | p95 endpoint baca (daftar ujian, laporan, dashboard) | histogram `flowcbt_http_request_duration_seconds` per route | < 300 ms |
| Latensi sinkronisasi jawaban | p95 `POST /student/attempts/{id}/answers:sync` | histogram route yang sama | < 500 ms |
| Keberhasilan sinkronisasi | Event yang diterima (ACKed) dibagi event yang dikirim, di luar penolakan validasi yang memang definitif | Metrik klien anonim / log agregat | > 99,9% |
| Kesegaran laporan live | Selisih waktu jawaban tersimpan sampai guru melihat perubahan | Uji dua browser + log SSE | p95 < 3 detik |
| Pemulihan bencana | RPO / RTO | Drill restore `deploy/RUNBOOK.md` §5 | ≤ 5 menit / ≤ 30 menit |

## 2. Jendela dan error budget

- Jendela pengukuran: 30 hari bergulir.
- Budget ketersediaan 99,5% = sekitar 3 jam 39 menit gangguan penuh per 30 hari.
- Budget latensi dihitung dari persentase permintaan yang melewati ambang.
- **Kebijakan pembakaran budget:**
  - > 50% budget habis dalam 7 hari: tunda perubahan non-darurat, fokus pada reliabilitas.
  - 100% habis: hanya perbaikan bug, keamanan, dan pemulihan yang boleh dirilis sampai dua minggu stabil.
  - Pelanggaran SLO selama ujian aktif: aktifkan jalur insiden dan pertimbangkan deploy freeze manual.

## 3. Metrik minimum yang dipantau

`GET /metrics` hanya tersedia bila `METRICS_TOKEN` diisi; akses memakai
`Authorization: Bearer <token>` atau header `X-Metrics-Token`. Tanpa token,
endpoint mengembalikan 404.

Metrik yang sudah diekspos:

- `flowcbt_http_requests_total{method,route,status}`
- `flowcbt_http_request_duration_seconds_bucket|sum|count{method,route,status}`
- `flowcbt_http_requests_in_flight`
- `flowcbt_db_pool_max_conns{pool}`
- `flowcbt_db_pool_acquired_conns{pool}`
- `flowcbt_db_pool_empty_acquire_total{pool}`
- `flowcbt_live_cache_hits_total`, `flowcbt_live_cache_misses_total`
- `flowcbt_live_cache_entries`, `flowcbt_live_cache_bytes`
- `flowcbt_sse_clients`, `flowcbt_sse_rejected_total`

Telemetri produk/performa (EF-07) tersedia di halaman admin `/telemetry`
(ringkasan 30 hari: funnel tugas, tingkat error, p75 LCP/INP/CLS, kesehatan
sinkronisasi) tanpa PII.

Metrik yang masih memerlukan instrumentasi/ekspor lanjutan:

- `sse_dropped_total` (pengiriman frame gagal), `worker_jobs_failed_total`, `email_outbox_pending`
- ekspor otomatis metrik klien (Web Vitals/sync) ke Prometheus; saat ini dilihat lewat `/telemetry`

## 4. Alarm minimum

| Alarm | Ambang | Tindakan awal |
|---|---|---|
| Tingkat 5xx | > 1% selama 5 menit | Periksa log `request_id`, DB pool, dan rilis terakhir |
| Pool DB penuh | `acquired ≈ max` atau acquire menunggu naik terus | Periksa query lambat dan kapasitas koneksi |
| Ujian aktif tanpa guru terhubung | Ada ujian berjalan tetapi tidak ada klien live | Periksa SSE, proxy, dan koneksi guru |
| Worker berhenti | Heartbeat hilang > 2 menit | Restart worker dan periksa job gagal |
| Disk/media penuh | Penggunaan > 80% | Bersihkan berkas sementara/retensi, tambah kapasitas |
| Kegagalan restore | Drill gagal atau > RTO | Blokir rilis besar sampai pulih |
| Telemetri: error funnel | rasio error > 1% selama 5 menit | Buka `/telemetry`, periksa kode error & rilis terakhir |
| Telemetri: sinkronisasi tertunda | `sync.retry` / `sync.dead_letter` naik signifikan | Periksa `/telemetry` panel sinkronisasi dan koneksi siswa |
| Web Vitals memburuk | p75 LCP > 2,5 dtk atau INP > 200 ms | Periksa bundel/rute yang berubah, ulangi audit anggaran |

## 5. Bukti yang wajib disimpan

Simpan hasil scrape, tangkapan dashboard, log alarm, dan catatan latihan restore
sebagai artefak rilis. Target tanpa bukti dianggap belum terverifikasi.
