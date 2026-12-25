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
| PWA precache siswa | ≤ 600 KB (di luar media soal) | total berkas pada manifest precache `sw.js` |
| Web Vitals p75 mobile | LCP ≤ 2,5 dtk; INP ≤ 200 ms; CLS ≤ 0,1 | lapangan/staging (belum tersedia di CI lokal) |
| API baca | p95 ≤ 300 ms pada beban acuan | k6 + data acuan (menunggu staging) |
| API tulis/sinkronisasi | p95 ≤ 500 ms pada beban acuan | k6 + data acuan (menunggu staging) |
| Pembaruan live | p95 ≤ 3 dtk dari jawaban tersimpan sampai terlihat guru | uji browser guru+siswa |
| Kehilangan data | 0 pada semua skenario offline/retry | E2E offline |

## 2. Hasil build frontend (baseline 26 Des 2026)

| Metrik | Hasil | Anggaran | Status |
|---|---:|---:|---|
| JS entri awal (gzip) | 97,7 KB | 120 KB | PASS |
| JS entri awal (minified) | 312,8 KB | — (informasi) | — |
| CSS entri (gzip) | 14,1 KB | — (informasi) | — |
| JS rute pertama terbesar (gzip) | 14,7 KB | 60 KB | PASS |
| Font terunduh pertama (`.woff2`) | 86,6 KB (2 berkas: Inter Latin 47,1 KB + JetBrains Mono Latin 39,5 KB) | 100 KB | PASS |
| Precache siswa | 675,4 KB (28 entri) | 600 KB | **OVER (75,4 KB)** |

### Efek EF-03 (subset font Latin)

- Sebelum: `@fontsource-variable/inter` + `@fontsource-variable/jetbrains-mono`
  mengimpor seluruh subset → **296 KB** font di `dist` (10 berkas: cyrillic,
  cyrillic-ext, greek, greek-ext, vietnamese, latin-ext, latin).
- Sesudah: `frontend/src/fonts.css` hanya memuat subset Latin → **86,6 KB**
  (2 berkas), turun **70,7%** dan memenuhi anggaran ≤ 100 KB.
- `filterOfflinePrecacheEntries` kini juga membuang subset font non-Latin
  sebagai pertahanan kedua bila suatu saat ada impor font penuh lagi.

### Rincian precache terbesar (28 entri)

| Berkas | Ukuran mentah |
|---|---:|
| `assets/index-*.js` (entri) | 305,5 KB |
| `assets/index-*.css` | 71,2 KB |
| `inter-latin-*.woff2` | 47,1 KB |
| `Attempt-*.js` | 40,4 KB |
| `jetbrains-mono-latin-*.woff2` | 39,5 KB |
| `db-*.js` | 30,7 KB |
| `session-*.js` | 19,9 KB |
| sisa chunk siswa + ikon + manifest | ~121 KB |

**Catatan jujur:** precache 675,4 KB masih di atas anggaran 600 KB. Mode
pelaporan belum memblokir CI (`--enforce` belum diaktifkan) sampai baseline
stabil. Kandidat pengurangan berikutnya: memisahkan vendor React/router/query
dari entri tanpa menambah total (tidak menurunkan precache), atau menunda
precache halaman siswa yang jarang dipakai pada kunjungan pertama. Font sudah
tidak lagi menjadi penyebab utama (dari 296 KB → 86,6 KB).

## 3. Gerbang otomatis yang sudah terpasang

| Gerbang | Lokasi | Status |
|---|---|---|
| Typecheck + test Node `.mjs` (termasuk tes salinan UX-01, precache, offline) | `scripts/test-frontend.sh` → job `frontend` CI | aktif |
| Laporan anggaran bundel & precache | `scripts/frontend-budget.mjs` di job `frontend` CI + artifact `frontend-budget-report` | aktif (mode laporan) |
| Smoke E2E API (53 cek) + k6 correctness | job `postgresql` CI | aktif |
| Audit aksesibilitas axe browser | `web/e2e/axe-audit.ts` (warisan `web/`) | **belum dipindah ke `frontend/`**; perlu suite Playwright frontend |
| Web Vitals lapangan (p75 LCP/INP/CLS) | belum ada instrumentasi | **belum** |

## 4. Lima bottleneck teratas (berdasarkan bukti saat ini)

| # | Bottleneck | Bukti | Tindak lanjut |
|---|---|---|---|
| 1 | Entri awal 312,8 KB minified (97,7 KB gzip) | `frontend/dist/assets/index-*.js` | Pantau anggaran; pertimbangkan pemisahan vendor hanya bila LCP melanggar |
| 2 | Precache siswa 675,4 KB (di atas 600 KB) | manifest `dist/sw.js` | Kurangi entri siswa non-kritis atau setujui anggaran baru setelah baseline |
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
