# Verifikasi UX-05 & Aksesibilitas — 26 Desember 2026

| Field | Nilai |
|---|---|
| Alat | Playwright Chromium + axe-core (`tags: wcag2a, wcag2aa, wcag21a, wcag21aa, wcag22aa`) |
| Lingkungan | Vite dev lokal `127.0.0.1:43173` + API lokal `127.0.0.1:8080` (data demo) |
| Mode | Light & dark (`colorScheme`), viewport 1440×900 dan 360×900 |
| Metrik per halaman | axe serious/critical; target interaktif < 24×24 px; overflow horizontal |

## Hasil

| Cakupan | Jumlah cek | axe serious/critical | Target < 24 px | Overflow 360 px |
|---|---:|---:|---:|---:|
| Rute publik: `/login`, `/register`, `/forgot-password`, `/reset-password`, `/help`, `/help?guide=persiapan-hari-ujian`, `/help?guide=panduan-siswa`, `/s/login`, `/s/login?jalur=akun` (light+dark × 1440/360) | 36 | 0 | 0 | 0 |
| Rute guru terautentikasi: `/dashboard`, `/students`, `/classes`, `/question-sets`, `/question-sets/:id/edit`, `/exams`, `/exams/new`, `/exams/:id`, `/exams/:id/grading`, `/exams/:id/cards`, `/reports`, `/reports/live`, `/reports/history`, `/reports/exams/:id`, `/cheating`, `/billing`, `/settings`, `/help` (light+dark × 1440/360) | 72 | 0 | 0 | 0 |
| Rute siswa terautentikasi yang tersedia: `/s/exams`, `/s/history` (light+dark × 1440/360) | 8 | 0 | 0 | 0 |
| **Total** | **116** | **0** | **0** | **0** |

Catatan: audit siswa terautentikasi tidak membuka attempt baru karena data demo tidak
memiliki ujian aktif saat audit (`openCount: 0`); alur runner siswa sudah tercakup
audit 24 Nov 2026 dan tes browser runner (`attempt-keyboard.browser.test.mjs`,
`done-*.browser.test.mjs`).

## Perbaikan yang dihasilkan audit ini

- `frontend/src/guru/layout.tsx`: tombol navigasi cepat kini memakai teks terlihat + `sr-only`
  (bukan `aria-label` yang tidak memuat teks terlihat — `label-content-name-mismatch`).
- `frontend/src/guru/exams/wizard.tsx`: tombol stepper memiliki nama aksesibel
  `Langkah X dari Y` di mobile (`button-name`).
- `frontend/src/components/RichEditor.tsx`: tombol format memakai glyph terlihat +
  `sr-only` label (`label-content-name-mismatch`).
- `frontend/src/guru/qsets.tsx`: tombol judul kartu tidak lagi menimpa teks terlihat
  dengan `aria-label` yang tidak cocok.
- `frontend/src/guru/exams/cards.tsx`: tautan WhatsApp tanpa nomor diganti tombol
  disabled (bukan `<a>` tanpa `href` dengan `aria-label`), dan kelas `opacity-40/50`
  dihapus sehingga kontras tidak gagal.

## Yang belum diverifikasi manual

- Uji keyboard & pembaca layar manual menyeluruh untuk seluruh alur inti.
- Uji zoom teks 200% dan uji tugas siswa/guru dengan participant nyata.
- Audit rute siswa yang membutuhkan attempt aktif (perlu seed ujian aktif di staging).
