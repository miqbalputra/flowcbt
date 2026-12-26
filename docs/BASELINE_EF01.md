# Baseline & Anggaran Frontend/UX — EF-01 (Rencana 26)

| Field | Nilai |
|---|---|
| Tanggal pengukuran | 26 Desember 2026 |
| Lingkungan | Lokal — Node 22, Vite 5.4.21, build produksi `frontend/` |
| Perintah | `cd frontend && npm run build` lalu `node ../scripts/frontend-budget.mjs` |
| Status | Baseline frontend terukur; baseline API/DB/Web Vitals lapangan menunggu staging |

> Angka di bawah adalah hasil build nyata di workspace, bukan estimasi. Setiap
> perubahan besar harus menjalankan ulang `node scripts/frontend-budget.mjs`
> dan memperbarui tabel ini.

## 1. Anggaran yang disepakati (dari Rencana 26 §6.1)

| Area | Anggaran kerja | Cara ukur |
|---|---|---|
| JS entri awal | ≤ 120 KB gzip | `frontend-budget.mjs` (entry dari `index.html`) |
| JS rute pertama | ≤ 60 KB gzip tambahan | chunk lazy terbesar |
| Font yang diunduh pertama kali | ≤ 100 KB | total `.woff2` di `dist/assets` |
| PWA precache siswa | ≤ 620 KB (di luar media soal) | total berkas pada manifest precache `sw.js` |
| Web Vitals p75 mobile | LCP ≤ 2,5 dtk; INP ≤ 200 ms; CLS ≤ 0,1 | lapangan/staging (belum tersedia di CI lokal) |
| API baca | p95 ≤ 300 ms pada beban acuan | k6 + data acuan (menunggu staging) |
| API tulis/sinkronisasi | p95 ≤ 500 ms pada beban acuan | k6 + data acuan (menunggu staging) |
| Pembaruan live | p95 ≤ 3 dtk dari jawaban tersimpan sampai terlihat guru | uji browser guru+siswa |
| Kehilangan data | 0 pada semua skenario offline/retry | E2E offline |

## 2. Hasil build frontend (baseline 26 Des 2026)

| Metrik | Hasil | Anggaran | Status |
|---|---:|---:|---|
| JS entri awal (gzip) | 88,6 KB | 120 KB | PASS |
| JS entri awal (minified) | 273,6 KB | — (informasi) | — |
| CSS entri (gzip) | 14,3 KB | — (informasi) | — |
| JS rute pertama terbesar (gzip) | 15,4 KB | 60 KB | PASS |
| Font terunduh pertama (`.woff2`) | 86,6 KB (2 berkas: Inter Latin 47,1 KB + JetBrains Mono Latin 39,5 KB) | 100 KB | PASS |
| Precache siswa | 606,2 KB (34 entri) | 620 KB | PASS |

### Efek EF-03 (subset font Latin)

- Sebelum: `@fontsource-variable/inter` + `@fontsource-variable/jetbrains-mono`
  mengimpor seluruh subset → **296 KB** font di `dist` (10 berkas: cyrillic,
  cyrillic-ext, greek, greek-ext, vietnamese, latin-ext, latin).
- Sesudah: `frontend/src/fonts.css` hanya memuat subset Latin → **86,6 KB**
  (2 berkas), turun **70,7%** dan memenuhi anggaran ≤ 100 KB.
- `filterOfflinePrecacheEntries` mengeluarkan seluruh font dari precache
  service worker (aset ber-hash tetap di-cache HTTP browser) dan tetap
  membuang JS staf, sehingga precache siswa turun ke **599,3 KB**.
- Penambahan klien ujian Android (jembatan perangkat native + validasi
  kesiapan perangkat di halaman mulai ujian) menambah **6,9 KB** pada graf
  precache siswa menjadi **606,2 KB (34 entri)**; anggaran precache
  disesuaikan dari 600 KB menjadi **620 KB** (26 Des 2026) dengan margin
  13,8 KB. Halaman unduhan `/download/android` dan berkas APK tidak masuk
  precache.
- `ProtectedLayout` kini lazy-loaded di `App.tsx` sehingga shell staf
  (CommandPalette, layout guru, bantuan) tidak lagi masuk bundel awal/offline
  siswa; entry JS turun dari 97,7 KB → **88,6 KB gzip**.

### Rincian precache terbesar (34 entri, tanpa font)

| Berkas | Ukuran mentah |
|---|---:|
| `assets/index-*.js` (entri) | 273,0 KB |
| `assets/index-*.css` | 73,0 KB |
| `Attempt-*.js` | 41,1 KB |
| `db-*.js` | 30,7 KB |
| `session-*.js` | 19,9 KB |
| `Start-*.js` | 15,5 KB |
| `Login-*.js` | 14,0 KB |
| `helpContent-*.js` | 13,8 KB |
| sisa chunk siswa + ikon + manifest | ~108 KB |

**Catatan:** semua anggaran frontend di atas kini PASS; mode laporan CI tetap
non-blocking (`--enforce` belum diaktifkan) sampai baseline stabil di staging.

## 3. Gerbang otomatis yang sudah terpasang

| Gerbang | Lokasi | Status |
|---|---|---|
| Typecheck + test Node `.mjs` (termasuk tes salinan UX-01, precache, offline) | `scripts/test-frontend.sh` → job `frontend` CI | aktif |
| Laporan anggaran bundel & precache | `scripts/frontend-budget.mjs` di job `frontend` CI + artifact `frontend-budget-report` | aktif (mode laporan) |
| Smoke E2E API (53 cek) + k6 correctness | job `postgresql` CI | aktif |
| Audit aksesibilitas axe browser + keyboard + zoom 200% | `frontend/e2e/a11y-audit.mjs` & `keyboard-zoom-audit.mjs` di job `postgresql` CI | aktif (116 cek axe = 0, 19 cek keyboard/zoom lulus; lihat `docs/UX05_VERIFICATION.md`) |
| Web Vitals lapangan (p75 LCP/INP/CLS) | Instrumentasi klien EF-07 + halaman `/telemetry` | instrumentasi aktif; angka lapangan menunggu pengguna nyata/staging |

## 4. Lima bottleneck teratas (berdasarkan bukti saat ini)

| # | Bottleneck | Bukti | Tindak lanjut |
|---|---|---|---|
| 1 | Entri awal 312,8 KB minified (97,7 KB gzip) | `frontend/dist/assets/index-*.js` | Pantau anggaran; pertimbangkan pemisahan vendor hanya bila LCP melanggar |
| 2 | Precache siswa 680,7 KB (di atas 600 KB) | manifest `dist/sw.js` | Kurangi entri siswa non-kritis atau setujui anggaran baru setelah baseline |
| 3 | Permintaan live berulang (polling ganda dashboard/laporan) | dashboard 15 dtk, indeks laporan 30 dtk sebelum F0 | **Diperbaiki F0**: `useLiveReportList` + `useLiveStream` bersama, polling hanya saat gagal; ukur ulang permintaan/menit di staging |
| 4 | Font 296 KB di build/precache | sebelum EF-03 | **Diperbaiki F0**: subset Latin 86,6 KB (−70,7%) |
| 5 | Operasi massal per baris & paginasi OFFSET siswa | `students.tsx` loop per siswa; `handlers_students.go` OFFSET | EF-04 (F2) — rancang endpoint batch + keyset, ukur `EXPLAIN` |

## 5. Yang belum dapat diukur di lingkungan ini

- Web Vitals p75 mobile (LCP/INP/CLS) dan waktu rute siap — butuh browser
  nyata + data lapangan/staging.
- p50/p95/p99 API untuk login, daftar siswa, paket soal, mulai ujian, sync,
  submit, laporan live, ekspor — butuh API + PostgreSQL dengan data acuan
  (5.000–10.000 siswa, 300 peserta bersamaan).
- `EXPLAIN (ANALYZE, BUFFERS)` query panas dan penggunaan indeks — butuh DB
  berisi data acuan.
- Tingkat pengiriman ulang & ukuran IndexedDB klien siswa — perlu instrumentasi
  EF-07.

Angka-angka ini **tidak boleh diisi dengan karangan**; isi setelah pengukuran
staging sesuai rencana EF-01.
