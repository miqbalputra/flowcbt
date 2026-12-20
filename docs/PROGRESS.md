# PROGRESS â Status Pembangunan FlowCBT

Update terakhir: SSE real-time (FR-9.3) + export PDF (FR-9.11/3.7) selesai; smoke test E2E 51/51 PASS.

## Status Smoke Test E2E (tests/smoke_e2e.py)

**53 PASS / 0 FAIL** â mencakup AC-1 s.d. AC-12 dari PRD (offline answering,
auto-sync, idempotensi, submit offline, deadline, batas percobaan, publish
gating, penalti, isolasi tenant, import siswa, retensi stub, mobile payload).

## Kontrak API aktif (backend internal/api)

| Modul | Status | Catatan |
|---|---|---|
| auth guru (register/verify/login/refresh/logout/me/reset/change-email) | â | internal/users |
| billing: plans, subscription, checkout, simulate-pay, webhooks, superadmin console, export-all, prorata | â | internal/billing |
| classes & students + import/export xlsx/csv + track record + guru mgmt + auth siswa (login/guest) | â | internal/students |
| question sets/questions (5 tipe AKM) + publish/version + import/export template + media | â | internal/questionsets |
| exams CRUD + publish gating kuota + token + assignments + sync idempoten + submit + violations/penalti + cheating report + grading guru + regrade | â | internal/exams |
| laporan live/history/exam stats/item-analysis/export xlsx+csv | â | internal/reports |
| worker (retensi 7 hari + email jobs) | â | cmd/worker |
| seeder data demo | â | cmd/seed (tenant SMA Demo CBT, guru@demo.cbt / Guru#12345, 30 siswa, ujian DEMO01/AA3141) |
| superadmin | â | superadmin@flowcbt.id / Admin#12345 |

## Halaman frontend

| Area | Status | Catatan |
|---|---|---|
| Fondasi router + tema dark/light + api client (auto-refresh) | â | |
| src/guru/** (dashboard, siswa, kelas, soal, wizard ujian, monitoring, grading, laporan, billing, settings) | â | |
| src/siswa/** (PWA offline-first: IndexedDB queue, sync, timer server, anti-cheat, review, history) | â | |
| PWA build (service worker + manifest, precache) | â | vite-plugin-pwa |

## Perbaikan penting saat integrasi (2026-11-20)

1. `grading.Grade` â pre-parse `json.RawMessage`/`[]byte` dari DB agar semua
   tipe soal (matching map, short answer string, mcq_complex array) dinilai benar.
2. `billing.applyPurchase` â urutan kolom SELECT vs Scan tertukar
   (statusâplan_id) sehingga simulate-pay/webhook tidak pernah menerapkan
   pembayaran. Diperbaiki; kredit ujian kini bertambah.
3. `reports` â CTE `ex` kurang kolom `question_set_id`/`question_set_version_id`
   (live detail), `COALESCE(cheating_status,'none')` untuk baris tanpa attempt
   (rekap & export).
4. `exams` â `recomputeScore` parameter `$2` tak terpakai; `regrade` menutup
   rows sebelum query lanjutan (conn busy); regrade kini **mempertahankan skor
   manual guru** (FR-8.3/8.4); placeholder uraian pakai `graded_by='auto'`
   agar `final_score_pending` akurat di submit/result/monitoring/grading.
5. `students` â GET /students/{id}: nil-pointer panic dihapus; ID tak-valid
   â 404 (AC-9).

## Tambahan 2026-11-20 (putaran 4 â Enterprise Design System per directive user)

Overhaul visual ke sistem enterprise Slate + Precision Blue sesuai directive:
- Token: slate scale (#f8fafc/#fff/slate-200/#0f172a; dark #0f172a/#1e293b/#334155),
  Precision Blue #2563eb (tombol) / #60a5fa (aksen dark), Emerald #059669, Amber
  #d97706, Crimson #dc2626; font-mono (JetBrains Mono/Fira Code) utk timer/kode/nomor.
- Anti-AI: nol rounded-2xl/3xl, border-first shadow-xs, radius md/lg saja.
- Engin ujian siswa: split-panel desktop (grid [1fr_360px]), header utilitas 56px
  (judul+kode mono, timer mono, fokus merah <=5 menit, badge sinkron, kontrol
  ukuran teks A-/A+, tema, pill profil), action bar 64px sticky (Sebelumnya Â·
  Ragu amber Â· Selanjutnya/Selesaikan), option card full-width (border-2 biru
  saat pilih, kotak huruf mono, 48px), peta soal .q-nav 40px (hijau-jawab,
  amber-ragu+â, abu-kosong, ring-biru-aktif), keyboard A-E/1-5/R/panah.
- Workspace guru: tabel dense sticky-header + toolbar count + sort ââ (Nama/
  Kelas/Tanggal/Nilai), batch pilih semua â Pindah Kelas/Hapus dgn progres,
  dashboard metric font-mono + tren (tanpa mengarang data), paket aktif
  highlight, badge soft semua status, modal/toast crisp, auth shells rapi.
- Mobile: nomor target sentuh 48px utk jawaban, tabel per kartu complete
  data-th, tanpa overflow di 375px, bottom nav + sheet peta soal.

Verifikasi: tsc/build/PWA lulus; smoke 53/53; grep nol rounded-2xl/3xl &
nol bg-primary text- non-token; dev server berjalan utk uji langsung.

## Tambahan 2026-11-20 (putaran 3 â audit UI/UX & keandalan penuh)

Audit menyeluruh oleh 2 auditor (UI/UX + keandalan): 25 + 34 temuan â diperbaiki.

**Desain & UX:**
- ToastProvider terpasang (semua toast kini benar-benar tampil); ErrorBoundary global
  (crash render â kartu pemulihan, bukan layar putih).
- Token warna WCAG AA diukur ulang untuk light/dark (muted 7.4:1, primary-fg dark 6.3:1,
  danger/success/warn naik di kedua tema); theme-color & manifest sinkron token.
- Sinkronisasi HTML soal: helper `renderSimpleHtml` dipindah ke `lib/sanitize.ts`,
  diterapkan di halaman ujian siswa & koreksi guru (anti-XSS).
- Tombol tabel â `.btn-sm` (36px), checkbox `accent-color`, focus-visible ring,
  modal fokus awal+restore, search `aria-label`+`type=search`, wizard `aria-current` +
  error inline + beforeunload, ekstra waktu guru jadi menit, bottom nav 5 slot + "Lainnya",
  safe-area iOS, status attempt lewat `attemptStatus`, busy state export, konfirmasi hapus
  wacana, riwayat siswa punya state error, start ujian progress jujur per tahap.

**Keandalan:**
- [KRITIS] Sesi siswa kini tersimpan (`persistSession`) â area siswa berfungsi dari login.
- [KRITIS] Validator sync menerima `violation` & `submit` â antrean offline tak macet.
- [KRITIS] Timer siswa: `deadline_at` normalisasi epoch ms + `server_offset_ms` (tahan
  jam perangkat melenceng); merge recovery menghormati event lokal belum-ACK.
- [KRITIS] Submit offline: event `join submit` diantrekan sebelum submitSafe; Done.tsx
  mem-flush tiap 5 dtk sampai ACK ("Menunggu sinkronisasi" â "Terkirim").
- [KRITIS] Foto proktor kini multipart asli (bukan FormData ter-JSON); 4xx â buang lokal.
- Keamanan: webhook Mayar HMAC-SHA256 + fail-closed produksi; rate limit refresh/
  verify/forgot/reset 5/menit; eviksi rate-limiter map; MaxBytesReader 5MB body JSON;
  wbek `ON CONFLICT` unique per-attempt (migrasi 0005, dedupe aman).
- Keandalan server: `/readyz` (ping kedua pool), recoverer JSON + req_id,
  WriteTimeout 0 (SSE hidup penuh), conn pool lifetime, nginx 25m, worker panic-recover
  per job + backoff email + SMTP opsional (`SMTP_HOST`).
- Klien: fetch timeout + retry GET + sesi kadaluarsa â login sesuai area; SSE token segar
  saat reconnect + cooldown retry; polling jeda saat SSE live.

Unit test baru: auth limiter, webhook HMAC/fail-closed, recoverer JSON, worker email.

## Tambahan 2026-11-20 (putaran 2)

- **SSE real-time (FR-9.3):** `GET /reports/live/stream?token=&exam_id=` â snapshot tiap 5 dtk,
  auth via query token (EventSource), auto-reconnect + batas sesi 30 mnt; frontend hook
  `useLiveStream` dengan fallback polling otomatis + indikator status "Real-time".
- **Export PDF (FR-9.11, FR-3.7):** paket `internal/pdfgen` (go-pdf/fpdf) â rekap nilai per
  ujian (`?format=pdf`) & track record siswa (`/students/{id}/track-record?format=pdf`);
  tombol XLSX/CSV/PDF di laporan + PDF di profil siswa.

## Tambahan 2026-11-20 (putaran 5 â Enterprise UI/UX directive)

- **Overhaul Slate + Precision Blue** (tanpa gradien purple/glow, radius ketat
  `rounded-md/lg`, border `slate-200/800` di atas shadow) di seluruh guru + siswa.
- **Font self-hosted:** Inter Variable untuk UI, JetBrains Mono Variable khusus kode
  ujian, token, nomor soal, timer & nilai (via `@fontsource-variable`).
- **Ikon SVG stroke set** (`components/icons.tsx`, ~45 ikon + LogoMark) â audit
  emoji = 0 di seluruh UI guru & siswa.
- **Surface rapi:** SearchBox berikon, badge status pill lembut, chips tipe soal,
  EmptyState ilustratif, PageHeader dengan ikon, auth split-brand 2 kolom.
- Smoke E2E 53/53 hijau; build PWA precache 22 entri.

## Tambahan 2026-11-21 (putaran 6 â "Portal Ujian" gaya ANBK/Pusmendik)

Audit UI/UX menyeluruh bermula dari referensi simulasi TKA Pusmendik (via snapshot arsip),
dengan palet khas FlowCBT (Slate + Precision Blue, aksen ink `#0f1e33` + garis aksen 3px).
Spesifikasi di `docs/DESIGN_SYSTEM.md`.

### Desain
- **Editor siswa (Attempt)**: appbar institusional + identity, strip peserta/timer/sinkron/
  font-size/fullscreen, split panel `soal | Daftar Soal` full-height (CSS `exam-main` flex),
  bar aksi bawah 48px (Kembali/Ragu/Lanjut bersifat teks di mobile), peta soal bottom-sheet.
- **AuthPortal siswa full-bleed** (login & tamu): split brand layar penuh di desktop.
- **Tabs** responsif (label pendek + padding adaptif â 4 tab muat di 375px), aksi tabel
  bergaya outline konsisten (`tbody .btn-quiet` + varian danger), StatCard label tuntas
  (tanpa truncasi), tombol merah destruktif hanya outline.
- Istilah Indonesia konsisten: PublishedâTerbit, DraftâDraf, UnpublishâTarik Terbit(an),
  PublishâTerbitkan; durasi live "7 j 46 mnt" (bukan "466 mnt").

### Perbaikan data/logika (hasil audit)
- **Resume attempt (FR-6.1/FR-7.8):** `/student/me/exams` mengembalikan
  `active_attempt_id`; attempt in_progress tetap bucket "open" meski kuota percobaan habis;
  dashboard siswa tombol "Lanjutkan" langsung ke runner; runner hidrat dari server
  (paket soal + jawaban) bila cache perangkat kosong / ganti browser.
- **Editor Bank Soal (KRITIS):** normalisasi tipe kanonik backend (mcq/mcq_complex/
  matching/short_answer/essay â pg/pg_kompleks/menjodohkan/isian/uraian), answer_key
  (correct/pairs/answers/rubric), options {id,text}; payload simpan kini valid â
  7/7 soal demo tersimpan 200 OK; toolbar format teks (B/I/U/daftar) untuk teks soal.
  Backend: rentang pasangan menjodohkan dilonggarkan 2â10 (sebelumnya 4â6 menolak data sah).
- **Pagination guru:** `next_cursor` numerik kini dikenali â "Muat lebih banyak" muncul
  (siswa 31, sebelumnya 25 terpotong).
- **Countdown badge "dilaporkan curang"** di laporan live: hanya bila status bukan
  none/kosong (sebelumnya semua baris berbadge).
- **Billing:** kartu paket menampilkan satuan harga benar (per bulan / sekali bayar /
  14 hari), kuota peserta (minâmaks siswa) dan kuota ujian; trial nonaktif utk dibeli;
  invoice kolom "Tanggal" (created_at) + modal "Detail transaksi" (link PDF internal
  dihapus â tidak pernah tersedia).
- **Nilai skala-100:** Riwayat siswa & halaman Done memakai final_score (80) bukan skor
  mentah (17); Done menampilkan skor mentah + penalti pelanggaran transparan (AC-8),
  status "Nilai sementara" bila uraian belum dinilai.
- **Statistik paket soal:** `question_count` (kontrak sebenarnya) â "Total soal" benar.

### Verifikasi
- `tsc` 0 error; build PWA OK (precache 22); smoke E2E API **53/53 PASS**;
  `go test ./internal/questionsets ./internal/grading` hijau.
- Playwright: 16 halaman guru Ã (1440/375) tanpa horizontal overflow & tanpa console
  error; alur siswa (login â dashboard â Lanjutkan â attempt) di 1440 & 375 OK;
  jendela demo DEMO01 diperpanjang 8 jam untuk pengujian.

## Tambahan 2026-11-21 (putaran 7 â teks soal jadi TEKS BIASA, tanpa HTML)

Keputusan produk: guru **tidak lagi** menulis tag HTML. Hint lama
"Boleh HTML sederhana: `<b> <i> <ul> <li> <table>`" + toolbar B/I/U/daftar
dihapus â guru SMP/SMA bingung dan tag bocor sebagai teks. Menggantikan rencana
TipTap/rich text (PRD Â§12 "sanitasi rich text") dengan pendekatan yang lebih
sederhana dan lebih aman: teks biasa masuk, HTML aman keluar saat render.

### Editor Bank Soal
- Kotak **Teks soal** & **Isi wacana** kini teks biasa. Tombol tinggal `1.` dan `â¢`
  (pasang/lepas penanda daftar di baris kursor) + pratinjau tampilan siswa.
- **Daftar otomatis:** Enter di butir daftar melanjutkan penomoran/butir
  (`1.` â `2.`, `â¢` â `â¢`, indentasi dipertahankan); Enter pada butir kosong
  mengakhiri daftar. Berlaku juga di opsi, pasangan menjodohkan, rubrik, pembahasan.
- **Huruf kapital otomatis** saat mengetik: awal teks, awal baris, dan setelah
  `.` `!` `?`. Angka tidak disentuh (`5 km` tetap kecil, `3.14` aman), penanda
  daftar (`1.`, `a.`, `ii.`, `-`) tidak diubah.
- Kursor dijaga dengan `flushSync` (bukan `requestAnimationFrame` â rAF sempat
  "mencuri" kursor saat mengetik cepat/paste; ditemukan lewat uji Playwright).

### Render (guru & siswa)
- `lib/sanitize.ts` ditulis ulang: `htmlToText()` (kompatibilitas data lama),
  `autoCapitalize()`, `renderText()` (paragraf + `<ol>/<ul>` + kapital),
  `renderInline()` (opsi/pasangan). Semua teks di-escape lebih dulu â tidak ada
  tag kiriman pengguna yang lolos (lebih ketat dari allowlist tag sebelumnya).
- Kelas CSS baru `.rich-text` mengembalikan gaya daftar/paragraf yang direset
  preflight Tailwind (butir, nomor, huruf `a)`/`A)`, `li::marker` muted).
- Data lama ber-`<p>/<br>/<li>` otomatis dikonversi ke teks biasa saat dibuka &
  disimpan ulang (isi tetap, `<b>` tebal hilang); soal tanpa tag tetap utuh.
- Normalisasi juga dipakai di pratinjau, halaman grading guru, layar ujian siswa,
  kartu wacana, dan opsi/pasangan (tidak ada lagi HTML mentah tampil sebagai teks).
- Logika Enter/penanda dipisah ke `guru/qsets/textEdit.ts` (fungsi murni) agar
  bisa diuji tanpa DOM.

### Verifikasi
- `tsc` 0 error; `npm run build` lulus (precache 22 entri).
- Uji perilaku di Chromium (Playwright): ketik butir bernomor dengan huruf kecil â
  nomor lanjut + kapital benar; Enter pada butir kosong keluar daftar; ketik di
  tengah teks tidak menggeser kursor; tombol `1.`/`â¢` bekerja; 0 error konsol.
- Uji renderer (node): paragraf, daftar angka/butir/huruf, `start` non-1,
  HTML lama (`<p>`, `<ul>`, `<li>`), entitas backend (`&lt;`), XSS (`<script>`,
  `<img onerror>`), teks kosong.

## Tambahan 2026-11-22 (putaran 8 â teks soal BERFORMAT ala Google Form)

Keputusan: putaran 7 (teks biasa) diganti editor WYSIWYG ringan. Guru **tidak**
menulis tag HTML; yang tersimpan hanya HTML dari allowlist.

### `frontend/src/components/RichEditor.tsx` (baru)
- `contentEditable` + toolbar B / I / U / daftar butir / daftar nomor / xÂ² / xâ /
  hapus format. `execCommand` dipakai hanya untuk format inline
  (`styleWithCSS=false` â menghasilkan `<b>/<i>/<u>`, bukan `<span style>`).
- **Daftar dibuat manual via DOM**, bukan `insertOrderedList`: Chromium menaruh
  `<ol>` di dalam `<p>` (HTML tidak sah) â ditemukan lewat uji Playwright.
- Enter di baris `1. â¦`/`- â¦` â butir daftar; Enter di butir kosong â keluar
  daftar (Chromium tidak keluar sendiri karena ada `<br>` pengisi).
- Penanda teks yang meniru nomor butir (`1. abc` di dalam `<li>`) dibuang sebelum
  Enter supaya tidak tampil ganda. `markerLen()` menghitung panjang penanda dari
  sisa teks (bug awal: `m[0].length` memakan seluruh baris).
- **Baris baru tidak mewarisi format** baris sebelumnya (`resetBlankBlock()` +
  `clearPendingStyle()` â Chromium menyimpan "typing style" walau DOM diganti).
- Ctrl+A + Delete yang menyisakan `<ol><li><br></li></ol>` dibersihkan jadi satu
  paragraf (`onInput`) agar ketikan berikutnya tidak jadi butir daftar.
- Tempel selalu teks biasa â `renderText()`; satu baris disisipkan inline,
  banyak baris jadi blok baru setelah paragraf kursor (`insertBlocksAfterCaret`).
- Kapital otomatis saat mengetik lewat `beforeinput`. Catatan: React memetakan
  event ini via polyfill `textInput` sehingga `inputType` **undefined** â
  penjagaan harus mengizinkan `inputType` kosong. NBSP (U+00A0) dari Chromium
  (spasi di ujung baris) dinormalkan agar aturan "setelah . ! ?" tetap berlaku.

### Penyimpanan & render
- `lib/sanitize.ts`: `sanitizeRich()` (tokenizer allowlist: `b/strongâb`,
  `i/emâi`, `u`, `s`, `sup`, `sub`, `br`, `p/div`, `ul/ol/li`; atribut dibuang;
  `<script>/<style>` beserta isinya dibuang), `renderRich()` (HTML â sanitasi,
  teks biasa â `renderText`), `tidyRich()` (buang `<br>` pengisi di ujung `<p>/<li>`).
- Entitas di segmen teks di-decode dulu sebelum di-escape: `innerHTML` Chromium
  menulis NBSP sebagai `&nbsp;`, dan escape mentah membuat `&amp;nbsp;` yang
  tampil harfiah (bug ditemukan saat uji simpanâmuat ulang).
- Badan soal & isi wacana memakai `RichEditor`; pratinjau, grading, dan layar
  siswa memakai `renderRich`. Opsi/pasangan tetap `renderInline`/`htmlToText`.
- Backend: allowlist `sanitizeHTML` ditambah `s` (coret) agar setara FE.

### Perbaikan bug non-format yang ketemu saat uji
- `PUT /api/v1/question-sets/{id}` â 500 `INTERNAL`: FE tidak mengirim
  `exam_code`, handler menulis `''` sehingga menabrak unique `(tenant_id,
  exam_code)` dan **menghapus kode ujian** paket. Kini `exam_code` kosong =
  pertahankan nilai lama. FE juga mengirim `level_tag` (string dipisah koma)
  sesuai kontrak backend, bukan `level_tags` (array) yang dulu diabaikan.
- `Modal`: efek berfokus ulang berjalan setiap render karena `onClose` selalu
  fungsi baru â fokus lompat keluar dari input saat mengetik (wacana/modal
  lain). `onClose` dipindah ke ref; efek hanya bergantung pada `open`.
- Salinan bantuan yang masih menyebut "tanpa kode HTML"/"teks biasa" diperbarui.

### Verifikasi
- `tsc -b --noEmit` 0 error, `npm run build` lulus, `go vet`/`go test ./...` hijau
  (termasuk kasus baru: daftar + `b/i/u/s/sup/sub` lolos `sanitizeHTML`).
- Playwright (Chromium, data lokal): ketik `1. â¦` â `<ol>` tanpa penanda ganda;
  Enter pada butir kosong keluar daftar; B/I/U via tombol & Ctrl+B; sup hanya
  pada karakter terpilih; baris setelah sup bersih; Ctrl+A+Delete lalu mengetik
  bersih; tempel multi-baris â `<p>/<ol>/<ul>` sah; simpan draft â muat ulang â
  format bertahan, tanpa atribut `style`/`class`, tanpa `&amp;amp;`; pratinjau
  merender daftar + format; layar siswa (`/s/attempt/...`) tetap normal; 375 px
  tanpa overflow horizontal; 0 error konsol.
- Catatan data uji: `&amp;nbsp;` yang terlanjur tersimpan dari uji putaran ini
  dibersihkan lewat SQL (`replace(..., '&amp;nbsp;', '&nbsp;')` di `questions`,
  `stimuli`).

## Tambahan 2026-11-22 (putaran 9 â Kartu Ujian gaya TKA + WhatsApp)

Permintaan: kartu peserta seperti **TKA asli** (template PDF dari Google Drive),
unduh PDF semua/per siswa, dan kirim otomatis lewat WhatsApp.

### Template & tata letak cetak
- Template TKA diunduh dari Drive (`1RqVpJBb7ETT1X4sJH4JyWw58fhPux6F4`, 8 hlm)
  lalu direplikasi dengan `fpdf` (`internal/cards/pdf.go`): **3 peserta per
  halaman A4**, tiap peserta **2 salinan** (PANITIA kiri, PESERTA kanan).
- Kepala halaman 3 baris (pemerintah/kementerian â satuan pendidikan), lalu
  tabel 4 baris: Nomor Peserta, Nama Peserta, Tmp & Tanggal Lahir, Asal Sekolah;
  bawah: kotak foto 3Ã4, tanda tangan "Kota, tanggal / Kepala Satuan Pendidikan,
  / nama / NIP", dan QR.
- Foto dibaca **hanya** dari media lokal (`/api/v1/media/{tenant}/{file}` â
  `UploadDir`); tanpa jaringan. Tanpa foto â kotak placeholder "FOTO 3x4".

### Nomor peserta
- Format TKA: `TA-{yy}-{region_code}-{school_code}-{urut:04d}-{check digit Luhn}`
  contoh `TA-26-03-10-0028-0001-2`.
- Disimpan stabil di tabel `exam_cards` (unique `exam_id+student_id` dan
  `exam_id+number`), ada `POST /exams/{id}/cards/renumber` untuk menata ulang.
- `region_code`/`school_code` diisi lewat modal **Identitas sekolah**
  (`GET/PUT /school-profile`), sekaligus untuk kepala kartu (kota, kepala
  sekolah, NIP).

### PDF & WhatsApp
- `GET /exams/{id}/cards/pdf` (semua peserta) dan
  `GET /exams/{id}/cards/{studentID}/pdf` (satu peserta).
- QR memakai `github.com/skip2/go-qrcode`, payload
  `FLOWCBT|{examCode}|{number}|{studentCode}`.
- Teks WhatsApp dibuat backend (nama, nomor peserta, kelas, TTL, ujian, jadwal
  WIB, durasi, token, tautan PDF) â FE hanya menyusun `https://wa.me/<62â¦>?text=`.
  `08xx` dinormalkan ke `628xx`; tautan PDF muncul bila `PUBLIC_BASE_URL` diisi
  (env baru, default kosong) dan **tetap** butuh login guru untuk mengunduh.

### File
- Backend baru: `internal/cards/{module,data,handlers,pdf}.go`; migrasi
  `0006_exam_cards.up.sql` (kolom tenants: address, city, principal_name,
  principal_nip, region_code, school_code; students: birth_place, birth_date,
  phone; tabel `exam_cards` + RLS + grant).
- Frontend baru: `guru/exams/cards.tsx` (statistik, tabel desktop + list mobile,
  unduh PDF semua/per siswa, tautan WA + salin teks, modal identitas sekolah),
  route `/exams/:id/cards`, tombol **Kartu Ujian** di detail ujian, ikon
  `IconPrint`/`IconPhone`.
- `students.tsx`: field tempat/tanggal lahir, HP siswa, HP orang tua; modal edit
  memuat detail dulu (list tak memuat data lahir/HP).

### Bug yang ketemu saat uji (diperbaiki)
- `GET /api/v1/students/{id}` **mengabaikan id**: `studentSelect` berakhir dengan
  klausa `JOIN ... ON`, lalu detail menambahkan `` ` AND s.id=$1` `` sehingga
  filter menempel ke ON dan **selalu mengembalikan siswa pertama tenant** (yang
  muncul: tamu "Tamu Satu"). Kini `studentDetailByID` memakai `WHERE`, dengan
  `scanStudentDetail` (15 kolom) â sekaligus menghapus query kontak kedua.
- Query kontak memilih 5 kolom tapi hanya 4 tujuan `Scan` â `parent_phone`
  bergeser ke `phone`, HP ortu hilang dan HP siswa selalu kosong.
- `students.tsx` mengirim `full_name` padahal API memakai `name` â simpan edit
  tidak berubah. Regresi dijaga `TestStudentDetailByIDFiltersInWhere` &
  `TestStudentDetailSelectFifteenColumns`.
- Kartu statistik "Jadwal" memotong tanggal di 375 px ("22 Nov 20â¦") â tanggal
  ringkas + tahun di baris keterangan.
- Catatan data uji: dua siswa demo (NIS 2001/2011) sempat berubah nama jadi
  "Tamu Satu" akibat bug di atas; sudah dikembalikan lewat SQL.

### Verifikasi
- `go vet ./...`, `go test ./...`, `tsc -b --noEmit`, `npm run build` hijau.
- PDF: 30 peserta â 10 halaman, 30Ã "Nomor Peserta"; per siswa â 1 halaman;
  render PNG dibandingkan dengan template TKA.
- Playwright (Chromium, data lokal): 30 baris kartu, nomor
  `TA-26-03-10-0028-0001-2`, href WA benar, unduh semua (`kartu-DEMO01.pdf`) &
  per siswa (`kartu-TA-26-â¦.pdf`), simpan identitas sekolah 200, form siswa
  simpanâmuat ulang bertahan, 375 px tanpa overflow, 0 error konsol.

## Tambahan 2026-11-22 (putaran 10 â kartu PDF dirapikan, identik dengan template TKA)

Template TKA dianalisis langsung dari PDF-nya (stream konten + `pdftotext -bbox`):
halaman 869Ã1229 unit (1u = 0,2417 mm), font 11u (â7,5pt) dengan baseline persis.

### Geometri yang kini ditiru apa adanya (`internal/cards/pdf.go`)
- Kepala halaman: 3 baris bold dipusatkan, baseline 53/65/77u â
  "KARTU PESERTA {ujian}" / "{sekolah}" / "TAHUN PELAJARAN {tahun}".
- Kartu 393Ã278u di x=42/443u dan y=88/374/660u (3 peserta Ã 2 salinan per halaman).
- Kotak kartu dengan garis horizontal di y=53/76/99/123/147u; garis vertikal x=339u
  **hanya pada baris pertama** â itulah kotak PANITIA/PESERTA (dulu salah: label
  peran menempel di kepala kartu).
- Lambang **Tut Wuri Handayani** diekstrak dari template (`pdfimages`) lalu
  disimpan sebagai **base64 di `internal/cards/emblem.go`** (tool push GitHub
  hanya bisa mengirim teks â PNG biner rusak bila dikirim mentah, karena itu
  tidak lagi memakai `go:embed assets/emblem.png`), di-decode saat init dan
  digambar 40Ã40u di (6,6) â menggantikan lingkaran inisial lama.
- Judul kartu 3 baris bold dipusatkan (baseline 19/31/43u).
- Tabel: label x=5,78u, kolon x=133,69u, nilai x=146,75u, baseline baris+16u,
  **tanpa garis vertikal antar kolom** (ciri khas template); nilai teks biasa
  (bukan bold) dan menjorok bila terlalu panjang.
- Bagian bawah: kotak foto 82Ã109u di (11,157); teks x=102,78u dengan baseline
  167 ("Purbalingga, 22 November 2026"), 179 ("Kepala Satuan Pendidikan,"),
  253 (nama kepala), 265 ("NIP. â¦"); QR 60Ã60u di (322,205).
- Area stempel/tanda tangan dibiarkan kosong (data per sekolah, tidak ada di
  template generik); foto tampil bila siswa mengunggah, selain itu kotak
  berlabel "FOTO 3x4".

### Verifikasi
- `go vet`/`go test ./...` hijau; PDF 30 peserta â 10 halaman; render PNG halaman 1
  dibandingkan berdampingan dengan template: posisi kotak, garis, lambang, peran
  PANITIA/PESERTA, dan QR sama.

## Tambahan 2026-11-22 (putaran 11 â login dari kartu: kode ujian + token + nomor peserta)

Pertanyaan user: "diberikan kartu ujian, login pakai apa? ada token? nomor pesertanya?
apakah nomor peserta otomatis terdeteksi?" Jawabannya kini: **ya**.

### Alur login dengan kartu
- Kartu kini juga memuat **kode ujian + token** (footer kecil di bawah kartu pada PDF,
  plus baris baru pada pesan WhatsApp: kode ujian, token, dan tautan masuk `/s/guest`).
- Form `/s/guest` (peserta tamu) kini punya field **Nomor peserta (dari kartu ujian)**.
  Setelah kode ujian + token + nomor terisi, frontend memanggil
  `POST /student/auth/card-lookup` (debounce 450ms) â bila kartu valid, identitas
  (nama, kelas, NIS, jenis kelamin) **terisi otomatis** dan field dikunci (readOnly)
  dengan lencana "Kartu valid". Nomor boleh diketik tanpa tanda hubung/spasi
  (`normalizeCardNumber` + `regexp_replace` di SQL menyamakan keduanya).
- Submit mengirim `card_number` ke `POST /student/auth/guest`; backend resolve
  siswa dari `exam_cards` (exam + nomor) â tanpa nama/JK manual pun tetap masuk dan
  `is_guest_matched=true` (sesi tetap dibuat sebagai siswa terdaftar pada kartu).
- Validasi lama dipertahankan: tanpa nomor kartu, nama + jenis kelamin tetap wajib.
  Nomor kartu salah â 404 `CARD_NOT_FOUND`; kode/token salah â 401 `TOKEN_INVALID`.
  Rate limit: lookup 30/menit per ip+kode, guest 20/menit (plus varian ":card").
- Bug lama ikut diperbaiki: form tamu dulu tidak mengirim `gender` padahal backend
  mewajibkannya â login tamu manual selalu 400. Kini ada select jenis kelamin.

### Berkas
- Backend: `internal/students/auth_student.go` (card-lookup, card_number di guest,
  findCardStudent, normalizeCardNumber + test), `students.go` (route baru),
  `internal/cards/data.go` (pesan WA memuat kode ujian + token + tautan masuk),
  `internal/cards/pdf.go` (footer halaman: kode ujian, token, alamat masuk).
- Frontend: `siswa/pages/Guest.tsx` (field nomor peserta + auto-lookup + JK),
  `siswa/lib/student-api.ts` (cardLookup, card_number di guestLogin).

### Verifikasi
- `go vet`/`go test ./...` (termasuk `TestNormalizeCardNumber`), `tsc -b --noEmit`,
  `npm run build` hijau.
- API: lookup valid (dengan/ tanpa tanda hubung) â 200 berisi nama/kelas/NIS/JK;
  nomor salah â 404; token salah â 401; guest login via kartu saja â sesi + identitas
  benar (mis. Bunga Lestari, NIS 2002, X-1).
- Playwright 375px: isi kode+token+nomor (huruf kecil, spasi) â nama/kelas/JK terisi
  otomatis, lencana "Kartu valid", submit â masuk ke `/s/exams` dan ujian DEMO01
  muncul; nomor salah â pesan "tidak terdaftar"; 0 error konsol (kecuali 404 uji sengaja).

## Tambahan 2026-11-22 (putaran 12 â /reports rusak, audit menyeluruh, insiden RCE dev server)

### 1. `/reports` tidak bisa diakses â halaman indeks dibuat
Route `/reports` memang belum pernah ada (hanya `/reports/live`,
`/reports/history`, `/reports/exams/:id`) sehingga publik melihat 404 SPA.
Kini ada hub **Laporan** (`frontend/src/guru/reports/index.tsx`): ringkasan
statistik, kartu **Pantauan Live** + **Riwayat Ujian**, daftar ujian berjalan
(attendance bar) dan arsip terbaru. Route ditambahkan di `App.tsx`
(`/reports` â `ReportsHome`), ikon `IconHistory` ditambahkan.

### 2. Bug hasil audit (ditemukan & diperbaiki)
- `guru/exams/grading.tsx`: memuat detail ujian dengan `send()` (default POST)
  â 405 Method Not Allowed. Diganti `api()` (GET).
- `siswa/db.ts`: store `queue` di IndexedDB **tidak pernah punya index
  `by_attempt`** padahal semua kode sync memakai `getAllFromIndex('queue',
  'by_attempt', â¦)` â `NotFoundError: index not found`, antrean jawaban tidak
  pernah terkirim dan sinkronisasi diam-diam gagal. DB dinaikkan ke **v2**
  dengan migrasi `upgrade(db, old, new, tx)` yang membuat index tersebut, plus
  jaring pengaman `getQueueFor()`/`eventsForAttempt()` (fallback `getAll` +
  filter) untuk DB lama. Diuji: DB v1 lama â otomatis jadi v2 + index dibuat,
  0 error.
- `siswa/pages/Start.tsx`: tombol **Mulai Ujian** aktif walau token kosong â
  server membalas `VALIDATION` mentah. Kini tombol nonaktif sampai token
  terisi (4â12 karakter), hint berubah sesuai keadaan, dan pesan validasi
  diterjemahkan ("Token tidak valid atau belum diisiâ¦").
- Token kini **terisi otomatis** di halaman Mulai: `rememberExamToken()` di
  `lib/util.ts` menyimpan token yang berhasil dipakai login tamu (sessionStorage)
  dan `Start.tsx` membacanya lewat `lastExamToken()` â peserta tidak perlu
  mengetik token dua kali.

### 3. Insiden keamanan: Vite dev server terbuka ke publik
Selama audit, Vite 5.4.0 (dev server) yang dijalankan `--host 0.0.0.0:5173`
menerima percobaan **RCE** lewat injeksi `import.meta.glob` (payload
`RCE_B64:QzA=` + `globalThis._oc=â¦`); overlay error-nya muncul di semua klien
(membuat uji Playwright gagal intermiten). Pemeriksaan sistem: tidak ada
persistensi (`authorized_keys` kosong, crontab normal, tidak ada proses/berkas
aneh, tidak ada koneksi keluar mencurigakan).
Mitigasi:
- dev server dimatikan; Vite di-upgrade `5.4.0` â **5.4.21**;
- `vite.config.ts` â `host: '127.0.0.1'` + `strictPort`, dengan komentar
  peringatan agar tidak diekspos;
- akses publik dilayani **server statis Go** baru `backend/cmd/webserve`
  (`-addr 0.0.0.0:5173 -dist frontend/dist -api http://127.0.0.1:8080`):
  menyajikan SPA + proxy `/api` (flush SSE untuk `/reports/live/stream`),
  `/healthz`, dan security headers (X-Content-Type-Options, Referrer-Policy,
  X-Frame-Options, CSP dasar).

### 4. Hasil audit (hijau)
- Playwright guru 1280 & 375: dashboard, kelas, siswa, bank soal, ujian, detail
  ujian, kartu, kecurangan, penilaian, **/reports + 3 sub-halaman**, billing,
  pengaturan â 0 error konsol, 0 HTTP â¥400, tidak ada halaman 404,
  tidak ada overflow horizontal.
- API smoke: auth/me, dashboard, classes, students(+detail/track-record/export/
  template), teachers, question-sets(+detail), exams(+detail/attempts/cheating/
  cards/cards-pdf), reports live/history/exam/item-analysis/export, billing,
  `/plans`, school-profile â 200; SSE live mengirim snapshot.
- **Alur peserta E2E** (Playwright, publik): login tamu (kode `DEMO01`, token
  `L4EJXB`, kartu `TA-26-03-10-0028-0004-9`) â identitas terisi otomatis â
  halaman Mulai (token sudah prefill, tombol terkunci sampai setuju) â runner â
  jawab 7 soal â review â **Selesai & Kirim** â `/done` "Jawaban berhasil
  diserahkan", nilai sementara 15. Di sisi guru, attempt muncul sebagai
  `submitted` dengan skor 3 (PG) dan uraian menunggu penilaian.
  0 error konsol, 0 HTTP â¥400.
- `go vet ./...`, `go test ./...`, `npx tsc -b --noEmit`, `npm run build` hijau.

### Berkas
- Baru: `frontend/src/guru/reports/index.tsx`, `backend/cmd/webserve/main.go`.
- Ubah: `App.tsx`, `components/icons.tsx`, `guru/exams/grading.tsx`,
  `siswa/db.ts`, `siswa/lib/queue.ts`, `siswa/lib/util.ts`,
  `siswa/pages/Guest.tsx`, `siswa/pages/Start.tsx`, `frontend/vite.config.ts`,
  `frontend/package.json` + lock (vite 5.4.21).

### Catatan operasional
- **Jangan** mengekspos `npm run dev` ke internet. Untuk publik:
  `cd frontend && npm run build`, lalu
  `go run ./cmd/webserve -addr 0.0.0.0:5173 -dist ../frontend/dist -api http://127.0.0.1:8080`.
- Vite dev tetap bisa dipakai lokal di `http://127.0.0.1:5173` (host default).

## Tambahan 2026-11-22 (putaran 13 â builder soal gaya Google Form)

### Masalah
Kartu soal di editor paket soal terlalu besar dan berlapis-lapis: tiap soal
setinggi **536â764 px** (header chip tipe + poin + status, kotak teks berbingkai
tebal dengan hint panjang, kotak opsi berbingkai per baris, field poin &
pembahasan selalu terbuka). Guru merasa pembuatan soal membingungkan.

### Perubahan (frontend saja)
- **Kartu soal baru gaya Google Form** (`guru/qsets/editor.tsx` + `styles.css`,
  kelas `.gf-*`): kartu putih bergaris tipis dengan aksen kiri biru, padding
  rapat, tanpa label "TEKS SOAL"/"OPSI JAWABAN".
  - Pertanyaan = kolom bergaris bawah (bukan kotak), placeholder "Pertanyaan",
    font 15 px; toolbar B/I/U/daftar/pangkat tetap ada tapi kecil (26 px).
  - **Dropdown tipe soal** di bawah pertanyaan (Pilihan Ganda, PG Kompleks,
    Menjodohkan, Isian Singkat, Uraian) â tipe bisa diganti tanpa kehilangan
    teks/poin/pembahasan; opsi ikut terbawa saat pindah PG â PG Kompleks.
  - Opsi jawaban = bulatan/kotak centang + teks bergaris bawah, "Tambah opsi"
    berupa tautan, tombol hapus muncul saat hover; petunjuk kecil
    "Bulatan kiri = kunci jawaban" / "Centang = jawaban benar".
  - Menjodohkan: dua kolom bergaris (kiri â kanan) langsung 2 baris.
  - Isian: baris kunci jawaban bergaris + "Tambah kunci".
  - Uraian: satu baris keterangan; rubrik pindah ke pengaturan.
  - **Pengaturan lanjutan** (poin, pembahasan, acak opsi, skoring, rubrik)
    dilipat per soal dan dibuka lewat tautan "Pengaturan" di baris tipe.
- **Payload lebih toleran** (`questionPayload`): baris opsi/pasangan/kunci yang
  kosong dibuang dan label AâE dirapatkan (perilaku Google Form), sehingga draft
  tidak lagi ditolak server dengan pesan mentah "opsi C: teks kosong".
- **Validasi ramah sebelum kirim** (`payloadProblem`): "Soal 2: isi minimal 2
  pilihan jawaban", "Soal 1: pilih kunci jawabanâ¦", "Soal 3: isi minimal 2
  pasanganâ¦", dst. Semua soal diperiksa dulu supaya tidak ada simpan separuh.
- Soal PG/PG Kompleks baru langsung berisi **2 opsi** (seperti Google Form) dengan
  tautan "Tambah opsi" sampai 5; soal menjodohkan baru langsung 2 pasangan
  (syarat minimum backend).
- Perbaikan bug: soal Isian baru tidak menampilkan baris kunci (karena
  `strArr([''])` menyaring string kosong) â kini selalu ada satu baris kunci.

### Hasil
- Tinggi kartu: **536â764 px â 229â331 px** (â55â65% lebih ringkas); kartu PG
  baru yang masih kosong = **278 px**, PG 2 opsi = 263 px, isian = 229 px,
  uraian = 189 px (pengaturan tertutup).
- Playwright: kelima tipe dibuat lewat modal, diisi, disimpan, halaman di-reload
  â tipe & kunci (PG A, PG kompleks A+C, pasangan IndonesiaâJakarta/JepangâTokyo,
  kunci isian 15, rubrik uraian) semuanya tersimpan; pratinjau siswa terbuka;
  0 error konsol, 0 HTTP â¥400; tanpa overflow di 375 px.
- Ganti tipe lewat dropdown (PG â Isian) mempertahankan teks soal, lalu tersimpan
  sebagai `short_answer` setelah reload.
- Audit guru 1280/375 tetap hijau; `tsc -b --noEmit` + `npm run build` hijau.

### Berkas
- `frontend/src/guru/qsets/editor.tsx` â kartu soal baru, `changeType`,
  `compactOptions`, `payloadProblem`.
- `frontend/src/styles.css` â blok CSS "BUILDER SOAL â kartu ringkas gaya Google
  Form" (`.gf-card`, `.gf-q`, `.gf-type`, `.gf-opt`, `.gf-line`, `.gf-add`,
  `.gf-more`).

## Tambahan 2026-11-22 (putaran 14 â bank soal + builder naik kelas "enterprise")

### Bank Soal (daftar paket) â dari tabel ke kartu
- Tabel datar diganti **kartu** gaya daftar Google Form/GDrive (`article.qcard`):
  badge status, waktu relatif ("3 jam lalu"), judul 2 baris + deskripsi 1 baris,
  chip meta (mapel Â· kode Â· jumlah soal), tombol "Buka editor" + aksi ikon
  (duplikat / export / arsip) di footer kartu.
- **Urutkan**: Terbaru diperbarui / Judul AâZ (seleksi di toolbar).
- Tab status, pencarian, KPI ringkasan, empty state, skeleton tetap dipertahankan.

### Editor (builder) â informasi yang membantu, tetap gaya Google Form
- KPI bertambah jadi 5: Jumlah soal, Total poin, **Estimasi waktu** (PG 1,5 Â·
  PG kompleks 2,5 Â· menjodohkan 2 Â· isian 1 Â· uraian 5 menit), Wacana,
  Siap publikasi.
- **Status simpan enterprise**: lencana kuning "Belum disimpan" muncul begitu
  isi berubah (signature kanonik = proyeksi payload server, jadi hasil
  muat-ulang dihitung sama), **Ctrl/Cmd+S** menyimpan cepat, setelah sukses
  tampil "Tersimpan HH:MM", dan `beforeunload` menjaga saat tab ditutup
  dengan perubahan belum tersimpan.
- **Daftar masalah bisa diklik**: setiap item ("#3 Kunci jawaban PG belum
  dipilih") menggulir + menyorot kartu soal terkait (ring biru `gf-flash`).
- **Wacana kini bisa ditempelkan per soal** lewat Pengaturan lanjutan
  (select "Wacana / stimulus"), tampil di kartu dengan label kecil "WACANA",
  dan tetap ada penjelasan kecil untuk guru.
- Kartu soal memakai `.gf-card` (aksen kiri biru ala Google Form) â sebelumnya
  masih memakai `.panel` tanpa aksen.

### Bug diperbaiki
- `addStimulus` menyimpan wacana dengan id `local-â¦` â soal yang menempel
  wacana BARU gagal divalidasi server (`stimulus_id` harus UUID). Kini id
  ASLI hasil `POST /stimuli` yang dipakai (verifikasi: tempel â simpan â
  reload â label WACANA + isi teks + select terisi UUID).
- `question.stimuli_id` vs `stimulus_id` tidak konsisten (wacana dari server
  tidak pernah tampil di kartu). Keduanya dinormalisasi saat muat.
- Signature kotor membandingkan mentahan objek â form tampak "belum
  disimpan" padahal tidak; kini membandingkan proyeksi kanonik + baseline
  di-reset saat data termuat.

### Verifikasi (Playwright)
- Bank soal: kartu termuat, chip meta 3/kartu, urut judul vs terbaru mengubah
  urutan, klik judul â editor, tanpa overflow 375 px.
- Editor: toast ramah "Soal 1: pilih kunci jawabanâ¦" tanpa HTTP â¥400 (divalidasi
  klien); klik masalah â kartu disorot; pilih kunci â "Belum disimpan" muncul â
  Ctrl+S â hilang + "Tersimpan 21:52"; wacana ditempel â simpan â reload:
  label WACANA + teks stimulus + select terisi UUID.
- Alur 5 tipe (buat â isi â simpan â reload) tetap hijau; audit guru 1280/375
  0 error konsol, 0 HTTP â¥400; `tsc -b`, `npm run build` hijau.

### Berkas
- `frontend/src/guru/qsets.tsx` â grid kartu, sort, waktu relatif.
- `frontend/src/guru/qsets/editor.tsx` â KPI estimasi, status simpan (sigRef),
  Ctrl+S, beforeunload, lompat masalah, wacana per soal, gf-card.
- `frontend/src/styles.css` â `.qcard`, `.dirty-dot`, `.qsaved`, `.gf-flash`.

## Tambahan 2026-11-22 (putaran 15 â de-slop: hapus aksen "garis tebal", rapikan kelas desain)

### Masalah
Beberapa aksen bergaris tebal membuat tampilan terlihat "template AI":
strip biru 3px di puncak app bar, aksen kiri 4px pada kartu soal, bar kiri 3px
pada kartu pilihan (choice) aktif, dan strip atas panel `rule-accent`.

### Perubahan (semua di `frontend/src/styles.css`, tanpa logika)
- **App bar**: strip biru 3px di atas dihapus â tinggal ink slate + hairline
  (`.appbar::before` dihapus).
- **Kartu soal (`.gf-card`)**: aksen kiri 4px dihapus â hairline seragam
  1px, radius 10px, `--shadow-xs` sehari-hari, `--shadow-sm` saat hover/fokus
  (fokus diberi `--c-primary-line` supaya posisi kursor tetap jelas).
- **Kartu pilihan (`.choice` aktif)**: bar kiri `inset 3px` dihapus â border
  `--c-primary-line` + latar `--c-primary-soft`.
- **`.rule-accent`** (header halaman Selesai peserta): tanpa strip warna.
- Radius kartu/panel diseragamkan 8px â **10px** (`.card`, `.panel`).
- Tab underline (`border-b-2`) & garis atas nav mobile dipertahankan â itu
  pola standar tab bar, bukan aksen dekoratif.

### Verifikasi
- Screenshot sebelum/sesudah: dashboard (strip atas hilang), builder 7 kartu
  (semua kartu tepi rata tanpa bar kiri), billing/kartu aktif (tanpa bar kiri),
  wizard ujian, kartu ujian, pengaturan, portal peserta.
- Playwright audit guru 1280/375 â 0 error konsol, 0 HTTP â¥400, tanpa 404,
  tanpa overflow; alur builder 5 tipe tetap hijau (simpan + reload); pratinjau
  modal jalan; `tsc -b` + `npm run build` hijau.

## Tambahan 2026-11-22 (putaran 16 â grafik progres peserta baru + tombol Track record asli)

**Masukan pengguna**: di `/reports` â Ujian Berjalan â detail live, panel
"Grafik Progres Peserta" jelek/kurang informatif, dan tombol "track record"
per siswa di tabel terlihat rusak.

### Grafik progres baru (`frontend/src/guru/reports/live-detail.tsx`)
- Donut tunggal diganti panel informasi bertumpuk:
  - `StatusStack` â bar horizontal selesai/mengerjakan/belum-mulai bersegmen
    per jumlah peserta (aria-label "Komposisi peserta").
  - `ProgressHistogram` â histogram 6 bucket progres (0, 1â25, 26â50, 51â75,
    76â99, 100%) dengan label jumlah per bucket, bar proporsional, baseline
    pudar untuk bucket kosong, `title` per bucket, transisi height 300ms.
  - Kartu mini di bawahnya: rata-rata progres, jumlah peserta sudah 100%,
    peserta progres tercepat; plus rata-rata progres per kelas
    (`ClassProgress`, tampil bila >1 kelas) â semua mengikuti filter kelas.
- Semua CSS murni (tanpa lib chart), `role="img"` + aria-label, warna dari
  token palet slate/blue/amber/green yang sudah ada.

### Housekeeping sinkronisasi remote (putaran 16)

- `backend/internal/cards/emblem.go`: const base64 emblem (91.760 char, awalnya
  satu baris 92KB) dipecah jadi 12 baris concat @8000 char â baris tunggal
  raksasa itulah penyebab emblem versi "geometri template TKA" tidak pernah
  berhasil di-push ke GitHub via API teks (read/push tool terpotong); decode
  PNG identik byte-for-byte (diverifikasi), `go build` + `go vet` hijau.

### Tombol Track record per siswa
- Diganti dari teks `btn-quiet !px-0` (tampak rusak) menjadi `Link` ghost
  dengan ikon riwayat + label "Track record" ke `/students/{student_id}`;
  badge "percobaan ke-n" bila attempt > 1; `attempt_no` dinormalisasi.
- `useNavigate` dihapus dari halaman (tinggal `Link` + `useParams`).

### Verifikasi (Playwright, data demo DEMO01)
- 30 link "Track record" di tabel; klik pertama â `/students/{id}`
  render "Profil Siswa"; 0 error konsol, 0 HTTP â¥400.
- Histogram terukur proporsional: 28 peserta â bar 108px, 2 peserta â 9px,
  bucket kosong â baseline 3px (opacity 0.35). StatusStack 2/3/25 = 7/10/83%.
- Mobile 375px: tanpa overflow horizontal; SSE live stream tetap jalan.
- Audit regresi 15 halaman guru + 4 halaman mobile + alur peserta: 0 error,
  0 HTTP â¥400, tanpa 404/overflow; `tsc -b` + `npm run build` hijau.

## Tambahan 2026-11-22 (putaran 16 â grafik progres peserta baru + tombol Track record asli)

**Masukan pengguna**: di `/reports` â Ujian Berjalan â detail live, panel
"Grafik Progres Peserta" jelek/kurang informatif, dan tombol "track record"
per siswa di tabel terlihat rusak.

### Grafik progres baru (`frontend/src/guru/reports/live-detail.tsx`)
- Donut tunggal diganti panel informasi bertumpuk:
  - `StatusStack` â bar horizontal selesai/mengerjakan/belum-mulai bersegmen
    per jumlah peserta (aria-label "Komposisi peserta").
  - `ProgressHistogram` â histogram 6 bucket progres (0, 1â25, 26â50, 51â75,
    76â99, 100%) dengan label jumlah per bucket, bar proporsional, baseline
    pudar untuk bucket kosong, `title` per bucket, transisi height 300ms.
  - Kartu mini di bawahnya: rata-rata progres, jumlah peserta sudah 100%,
    peserta progres tercepat; plus rata-rata progres per kelas
    (`ClassProgress`, tampil bila >1 kelas) â semua mengikuti filter kelas.
- Semua CSS murni (tanpa lib chart), `role="img"` + aria-label, warna dari
  token palet slate/blue/amber/green yang sudah ada.

### Housekeeping sinkronisasi remote (putaran 16)

- `backend/internal/cards/emblem.go`: const base64 emblem (91.760 char, awalnya
  satu baris 92KB) dipecah jadi 12 baris concat @8000 char â baris tunggal
  raksasa itulah penyebab emblem versi "geometri template TKA" tidak pernah
  berhasil di-push ke GitHub via API teks (read/push tool terpotong); decode
  PNG identik byte-for-byte (diverifikasi), `go build` + `go vet` hijau.

### Tombol Track record per siswa
- Diganti dari teks `btn-quiet !px-0` (tampak rusak) menjadi `Link` ghost
  dengan ikon riwayat + label "Track record" ke `/students/{student_id}`;
  badge "percobaan ke-n" bila attempt > 1; `attempt_no` dinormalisasi.
- `useNavigate` dihapus dari halaman (tinggal `Link` + `useParams`).

### Verifikasi (Playwright, data demo DEMO01)
- 30 link "Track record" di tabel; klik pertama â `/students/{id}`
  render "Profil Siswa"; 0 error konsol, 0 HTTP â¥400.
- Histogram terukur proporsional: 28 peserta â bar 108px, 2 peserta â 9px,
  bucket kosong â baseline 3px (opacity 0.35). StatusStack 2/3/25 = 7/10/83%.
- Mobile 375px: tanpa overflow horizontal; SSE live stream tetap jalan.
- Audit regresi 15 halaman guru + 4 halaman mobile + alur peserta: 0 error,
  0 HTTP â¥400, tanpa 404/overflow; `tsc -b` + `npm run build` hijau.

## Tambahan 2026-11-23 (putaran 17 â menu "Anti-Curang" + ringkasan lintas ujian)

**Masukan pengguna**: fitur anti-curang sudah ada tapi tidak terlihat di menu
(hanya bisa diakses lewat Detail Ujian). Diminta menu tersendiri.

### Yang dibuat
- **Backend** `GET /exams/cheating-summary` (`handlers_cheating_summary.go`):
  satu endpoint ringkas per ujian (peserta, pelanggar, pelanggaran, warned,
  flagged, poin penalti, flag anti-cheat aktif) + agregat jenis pelanggaran
  (tab_hidden/blur/fullscreen_exit/camera_off/...) + totals. Route statis
  chi didaftarkan sebelum `/{examID}` sehingga tidak bentrok.
- **Halaman baru** `/cheating` (`frontend/src/guru/cheating.tsx`): kartu totals
  (dilaporkan curang / diperingatkan / peristiwa / poin penalti â tone
  berubah hanya saat nilainya > 0), tabel "Perlu ditindak" per ujian dengan
  tombol ke laporan per-ujian, panel jenis pelanggaran (bar proporsional),
  daftar "Ujian tanpa temuan" + chip anti-curang aktif/mati.
- **Menu**: grup ANALITIK sidebar â "Anti-Curang" (IconShield); muncul juga
  di sheet "Lainnya" mobile; breadcrumb titleFor `Anti-Curang`; route
  `/cheating` di App.tsx.

### Verifikasi (Playwright, data demo DEMO01)
- Sidebar menampilkan menu Anti-Curang; klik â `/cheating` h1 "Anti-Curang";
  data live: 1 diperingatkan, 1 peristiwa, 5 penalti, "Tryout Numerasi #1"
  DEMO01 di tabel perlu-ditindak; klik "Laporan â" â halaman
  "Laporan Kecurangan" per ujian.
- Mobile 375px: tanpa overflow; sheet Lainnya menampilkan Anti-Curang.
- `go build` + `go vet` hijau; tsc hijau; audit regresi 15 halaman guru +
  mobile + peserta: 0 error konsol, 0 HTTP >=400.

## Tambahan 2026-11-23 (putaran 18 â halaman login estetik-profesional)

**Masukan pengguna**: halaman `/login` diminta estetik dan professional.

### Yang diubah
- **AuthShell** (dipakai login/register/forgot/reset): panel brand kini
  `auth-visual` â tekstur grid blueprint sangat halus (hairline 4%, masked
  fade) + glow biru lembut di pojok, eyebrow "CBT modern untuk sekolah
  unggulan", headline lebih besar, 4 poin produk jadi grid 2x2, footer
  tagline + toggle tema. Sisi formulir: card radius 10px + shadow-sm,
  eyebrow "Ruang Kerja Staf", heading 22px, footnote "Sesi dienkripsi Â·
  Data terisolasi per sekolah".
- **Login**: input email/password dengan ikon mail/lock inline, toggle
  lihat/sembunyikan password (IconEye/IconEyeOff baru di icons.tsx),
  deteksi Caps Lock (hint warna amber), error jadi alert box berikon
  (danger-soft/line) + `aria-invalid`, tombol dengan spinner saat
  memproses, link lupa/daftar dipisah hairline, tombol "Isi akun demo
  guru" (border-dashed; blok ditandai agar mudah dihapus untuk produksi).
- styles.css: token `.auth-visual` (grid + glow) & `.spinner` â tanpa
  aksen tebal; semua warna dari token sistem.

### Verifikasi (Playwright)
- Toggle password â `type=text` â; demo fill mengisi kredensial â;
  login salah â alert `role=alert` muncul â; login benar â `/dashboard`
  h1 "Dashboard" â.
- `/register` & `/forgot-password` tetap render dengan shell baru â.
- Mobile 375px tanpa overflow; dark mode render (`html.dark`,
  grid pattern aktif) â.
- Audit regresi 15 halaman guru + mobile + peserta: **0 error konsol,
  0 HTTP >=400**; `tsc` + `npm run build` hijau.

## Tambahan 2026-11-23 (putaran 19 â login mengikuti pola referensi tebar.app)

**Masukan pengguna**: desain putaran 18 dinilai "jelek norak"; jadikan
seperti `publish.tebar.app/login`, konten disesuaikan FlowCBT.

### Acuan yang diamati langsung dari referensi (Playwright)
Split `_1.1fr_1fr_`; panel kiri charcoal `oklch(0.18 0.004 286)` dengan
surface-texture 30% + judul 44px + mock percakapan produk (bubble user
rounded-2xl/rounded-br-md + kartu jawaban + strip ikon) + animasi rise
bertingkat; kanan TANPA card â formulir terbuka max-w-sm, input kompak
rounded-lg, toggle mata password, tombol utama penuh.

### Implementasi
- **styles.css**: `.auth-visual` diganti tekstur dot-matrix samar (mengganti
  grid blueprint), animasi `@keyframes rise` + `.animate-rise/.rise-1/2/3`
  (hormati `prefers-reduced-motion`), `.auth-input` (h-40px rounded-lg,
  focus ring lembut), `.auth-alt` (tombol sekunder full), `.auth-divider`
  (garis + teks "atau").
- **AuthShell**: pola tebar â panel kiri = eyebrow + headline 46px
  "Ujian sekolah, rapi terkendali." + paragraf + **mock percakapan
  FlowCBT** (permintaan guru â jawaban sistem: paket siap, jadwal 84
  peserta, kartu PDF) + 2 kartu statistik mini (pantauan live 28/84,
  sisa waktu) + strip fitur; kanan = logo + ThemeToggle, judul 28px,
  formulir tanpa card, footnote keamanan. Register/forgot/reset ikut
  naik kelas (auth-input/auth-label/tombol h-10).
- **Login**: tombol "Coba cepat â akun demo guru" ala tombol Google
  referensi â pembatas "atau masuk manual" â email/password (toggle mata
  kanan, Caps Lock, alert berikon, spinner) â "Belum punya akun? Daftar
  sekolah" + klausul kecil.

### Verifikasi (Playwright)
- Struktur terukur: aside tampil â¥lg; h1 kiri 46px; judul kanan 28px
  "Selamat datang kembali"; input 40px; bubble mock 422Ã58 /
  kartu 480Ã128; form TANPA card; toggle â `type=text`; demo fill;
  login salah â alert; login benar â Dashboard; mobile 375 tanpa
  overflow; dark mode hijau.
- Audit regresi 15 halaman guru + mobile + peserta: **0 error konsol,
  0 HTTP >=400**; `tsc` + `npm run build` hijau.

## Tambahan 2026-11-23 (putaran 20 â portal peserta disamakan ke pola login guru)

**Masukan pengguna**: `/s/login` (dan turunannya) disamakan ke tampilan
login guru bergaya tebar.app.

### Yang diubah
- **AuthPortal** (`frontend/src/siswa/components/AuthPortal.tsx`) ditulis
  ulang mengikuti AuthShell guru: split `1.1fr_1fr`, panel kiri
  `.auth-visual` (dot-texture + glow reuse dari styles.css), eyebrow
  "Portal Peserta Ujian", headline 46px **"Duduk, tenang, kerjakan."**,
  **mock kartu peserta ala TKA** (Tryout Numerasi #1 Â· chips kode/token/
  nomor peserta Â· nama+kelas), 2 kartu mini (sisa waktu 43:12 Â· tata
  tertib), strip fitur peserta; kanan formulir terbuka TANPA card
  (logo + judul 28px + children + link footer + catatan pengawas).
  API komponen tetap: title/subtitle/children/footer/guestLink â
  Login & Guest tanpa perombakan besar.
- **TextField** (`SiswaLayout.tsx`): `input .label` â `auth-input
  auth-label` (kompak 40px rounded-lg, ikon pl-10) â konsisten dengan
  guru; berdampak baik juga ke Start & Guest.

### Verifikasi (Playwright)
- Struktur terukur: h1 46px, input 40px, mock kartu "DEMO01" tampil,
  form tanpa card; `/s/login` & `/s/guest` 0 error, tanpa overflow
  (desktop & mobile 375).
- Alur tamu end-to-end: DEMO01 + L4EJXB + TA-26-03-10-0028-0001-2 â
  **"Kartu valid â identitas otomatis: Ahmad Fauzi Â· kelas X-1 Â·
  NIS 2001"**; lanjut konfirmasi jalan; 0 page error.
- Audit regresi 15 halaman guru + mobile + peserta: **0 error konsol,
  0 HTTP >=400**; `tsc` + `npm run build` hijau.

## Tambahan 2026-11-23 (putaran 21 â narasi login peserta diselaraskan dengan kartu ujian)

**Masukan pengguna**: panduan panel menyebut "kode dari kartu ujian atau
akun sekolah" sementara form meminta Username/NIS/Kode siswa + Kata sandi
â membingungkan; pastikan sesuai isi kartu ujian.

**Fakta sistem (dilacak ke backend & PDF kartu):** kartu ujian mencetak
Nomor Peserta, Nama, TTL, Sekolah + footer Kode ujian & Token + petunjuk
jalur tamu; KARTU TIDAK mencetak username/password. Backend login akun
siswa menerima username ATAU student_code ATAU NIS + kata sandi
(auth_student.go findStudentCandidates); jalur kartu = kode ujian +
token + nomor peserta (/s/guest).

### Perbaikan salinan (tanpa logika)
- **Panel AuthPortal**: paragraf campur-aduk diganti dua jalur bernomor:
  â  *Akun sekolah* â username, NIS, atau kode siswa + kata sandi.
  â¡ *Kartu ujian* â kode ujian + token + nomor peserta (masuk tamu).
  Mock kartu diberi label "JALUR KARTU UJIAN".
- **/s/login**: subtitle "Jalur 1 â pakai username, NIS, atau kode siswaâ¦";
  label "Username / NIS / Kode siswa" + hint "Diberikan sekolah â bukan
  nomor peserta kartu ujian."; catatan lupa sandi + "Nomor peserta kartu
  ujian dipakai di jalur tamu"; tautan tamu: "Hanya punya kartu ujian
  (tanpa akun)? Masuk sebagai tamu â kode ujian + token + nomor peserta".
- **/s/guest**: subtitle "Jalur 2 â isi kode ujian, token, dan nomor
  peserta yang tercetak di kartu; identitas terisi otomatis"; tautan
  balik "Punya akun sekolah (username / NIS / kode siswa)?".

### Verifikasi (Playwright)
- Narasi panel & kedua halaman terbaca tepat dua jalur; mock kartu
  "JALUR KARTU UJIAN" (KODE/DEMO01 Â· TOKEN/L4EJXB Â· NOMOR PESERTA).
- Alur tamu e2e tetap hijau ("identitas otomatis: Ahmad Fauzi Â· X-1");
  audit 15 halaman + mobile: 0 error, 0 HTTP >=400; tsc + build hijau.

## Tambahan 2026-11-23 (putaran 22 â dua jalur peserta jadi TAB berdampingan)

**Masukan pengguna**: harus klik dulu baru pindah ke halaman lain untuk
masuk pakai kartu â membingungkan; sediakan 2 tab berjejeran (akun vs
kartu ujian) dalam satu halaman.

### Yang dibuat
- **`/s/login`** kini satu halaman dengan **segmented tab** (role=tab,
  aria-selected, dua kolom berdampingan): tab **"Akun sekolah"** (form
  username/NIS/kode siswa + kata sandi) dan tab **"Kartu ujian"** (form
  kode ujian + token + nomor peserta dengan identitas-otomatis).
  Pilihan tab tersinkron ke URL (`?jalur=kartu`) agar bisa di-share,
  back/forward tetap benar; subtitle berubah mengikuti tab.
- **`GuestForm.tsx`** (baru): seluruh logika form tamu (lookup kartu
  debounced 450 dtk, auto-identitas, submit guest-login) diekstrak dari
  halaman Guest agar dipakai ulang di tab kartu.
- **`/s/guest` menjadi redirect** ke `/s/login?jalur=kartu` â kartu ujian
  PDF lama yang mencetak `/s/guest` tetap sampai tujuan.
- **Footer kartu PDF + teks WhatsApp** (cards/pdf.go, cards/data.go)
  diperbarui: "Masuk dengan Kartu Ujian: /s/login?jalur=kartu" (API
  Go di-rebuild & direstart; PDF digenerasi on-demand jadi otomatis
  memakai teks baru).

### Verifikasi (Playwright)
- Default `/s/login` â tab Akun aktif (form kartu tak dirender); klik
  tab Kartu â URL `?jalur=kartu` + form kartu; lookup e2e DEMO01 +
  L4EJXB + TA-26-â¦-0001-2 â "Kartu valid â identitas otomatis: Ahmad
  Fauzi Â· X-1 Â· NIS 2001" â; deep-link `?jalur=kartu` langsung tab
  kartu â; `/s/guest` â redirect â; akun salah â alert â; mobile 375
  tanpa overflow â; audit 15 halaman + peserta: **0 error konsol,
  0 HTTP >=400**; `tsc` + build FE + build Go hijau.

## Tambahan 2026-11-23 (putaran 23 â Kartu Ujian jadi tab default sebelah kiri)

**Masukan pengguna**: kartu ujian jadikan tab default dan posisinya di kiri.

### Yang diubah
- `/s/login`: urutan tab dibalik â **"Kartu ujian" di kiri & aktif
  secara default** (tanpa parameter URL); "Akun sekolah" di kanan dan
  tersinkron lewat `?jalur=akun`. `?jalur=kartu` tetap dihormati agar
  kartu PDF lama (footer mencetak URL tersebut) tidak rusak.
- `/s/guest` cukup redirect ke `/s/login` (tab default sudah kartu).

### Verifikasi (Playwright)
- Default: tab pertama = "Kartu ujian", aria-selected true, form kartu
  langsung tersedia; lookup e2e DEMO01+L4EJXB+TA-26-â¦-0001-2 â
  "Kartu valid â identitas otomatis: Ahmad Fauzi" â.
- `?jalur=akun` â tab akun â; `?jalur=kartu` â tab kartu (backward
  compat) â; `/s/guest` â `/s/login` default kartu â; mobile 375
  tanpa overflow â; audit 15 halaman + peserta: **0 error, 0 HTTP
  >=400**; `tsc` + build hijau.

## Tambahan 2026-11-23 (putaran 24 â nomor peserta pendek tapi aman)

**Masukan pengguna**: nomor peserta terlalu panjang; buat lebih sederhana
namun tetap aman.

### Format lama â baru
- **Lama**: `TA-26-03-10-0028-0001-2` (22 char) â wilayah+sekolah+urutan
  sekuensial 4 digit; kartu tercetak memanjang dan urutan nomor mudah
  ditebak antar peserta.
- **Baru**: **`TS26-NWY0-G`** (11 char) â `TS<yy>` tahun + **4 karakter
  ACAK** alfabet Crockford base32 (tanpa I/L/O/U anti salah baca;
  32â´ â 1,05 juta kombinasi, tidak sekuensial) + **1 karakter cek**
  Luhn-32 berbobot ganjil [1,3,5,7,9,11,13,15] â bobot koprima dengan
  32 sehingga substitusi satu karakter PASTI terdeteksi (dibuktikan
  unit test tamper; implementasi awal berbobot 2/1 lolos delta Â±16
  pada posisi berbobot 2 â ditemukan oleh test, lalu diperbaiki).
- Keamanan berlapis tetap utuh: token ujian (rahasia per-ujian) +
  rate-limit lookup + nomor acak + pencocokan eksak di DB. Karakter
  cek hanya UX (pesan typo jelas), bukan satu-satunya pengaman.
- **Kompabilitas**: nomor lama `TA-â¦` tetap sah (exact-match di DB);
  input siswa tetap bebas strip/spasi/kapital (`normalizeCardNumber`).

### Perubahan kode
- `cards/data.go`: buildNumber baru (crypto/rand), `checkChar32`,
  `ValidateParticipantNumber` (exported), `ensureNumbers` tanpa sekuens
  (retry 16Ã bila tabrakan acak), legacy sequence/luhn tetap utk nomor
  lama yang sudah tersimpan.
- `students/auth_student.go`: cardLookup & guestLogin memberi pesan
  spesifik `CARD_TYPO` ("Periksa penulisan nomor peserta â satu
  karakter salah") bila check char tidak cocok â sebelum "tidak
  terdaftar" (membingungkan).
- `cards/number_test.go` (baru): format 2000 sampel + validitas check,
  tamper semua substitusi tertangkap, nomor lama ditolak validator TS.
- FE: placeholder & mock kartu contoh `TS26-7K4Q-9`.
- DEMO01 **renumber** â 30 kartu baru (Ahmad Fauzi = TS26-NWY0-G, dst).

### Verifikasi
- `go test ./internal/cards` PASS (3/3). Lookup API e2e: nomor baru â;
  input tanpa strip â; typo check â CARD_TYPO â; PDF kartu 200 (121KB)
  â; UI /s/login (tab kartu default) â "Kartu valid â identitas
  otomatis: Ahmad Fauzi" â; pesan typo tampil di UI â.
- Audit 15 halaman + peserta: **0 error, 0 HTTP >=400**; tsc + build
  FE + build Go hijau; API direstart.

## Tambahan 2026-11-23 (putaran 25 â hardening P0: supervisi, backup, secret, worker, CI)

**Tindak lanjut audit sistem** (putaran 24): P0 diperbaiki step-by-step.

### Perbaikan yang dikerjakan (bukti per langkah)
1. **Fakta lingkungan**: DB produksi = container `flowcbt-pg`
   (postgres:16-alpine, volume persisten, 127.0.0.1:5433) dengan
   **restart=no**; embedded-postgres 55432 (dir `/tmp/flowcbt-pg`) sisa
   setup lama hidup tanpa pemakai; API/webserve berjalan via `setsid`
   dari /tmp tanpa supervisi & tanpa rotasi log.
2. **Guard secret** (`internal/config`): `Config.FailFast()` â API & worker
   menolak start di `APP_ENV=production` bila `JWT_SECRET` masih default
   (`dev-secret-change-me-in-production`), `SEED_SUPERADMIN_PASS` default
   (`Admin#12345`), atau DSN DB masih password default
   (`flowcbt_dev`/`app_user_dev`). 3 unit test; terbukti live: start
   manual dengan default â `ERROR tolak start` + daftar masalah.
3. **Rotasi kredensial**: password DB `flowcbt` & `flowcbt_app` diganti
   (openssl rand) via ALTER ROLE; JWT_SECRET baru 64-hex;
   SEED_SUPERADMIN_PASS baru (catatan di `/root/flowcbt-secrets-note.txt`,
   600). Semua di `/opt/flowcbt/flowcbt.env` (600, root). Backup DB diambil
   SEBELUM rotasi (`/tmp/db-before-rotate.sql.gz`, 52 KB, valid).
4. **systemd** (	unit didefinisikan dan dijalankan):
   `flowcbt-api.service`, `flowcbt-webserve.service`,
   `flowcbt-worker.service`, `flowcbt-backup.service` + `.timer`
   (OnCalendar 02:30, Persistent). Semua `active` + `enabled` (nyala
   setelah reboot). **Crash test**: `kill -9` API â systemd menaikkan
   ulang (PID baru) â `/healthz` 200 dalam 4 detik.
5. **Binary keluar dari /tmp**: dibangun ke `/opt/flowcbt/bin/`
   (`flowcbt-api`, `flowcbt-webserve`, `flowcbt-worker`), plus
   `backup-db.sh` (pg_dump via `docker exec`, gzip 600, retensi 14).
   Backup manual dijalankan: `flowcbt-20261123-070617.sql.gz` (52 KB).
   Restore: `gunzip -c | docker exec -i flowcbt-pg psql -U flowcbt -d flowcbt`.
6. **Worker kini hidup**: `journalctl -u flowcbt-worker` â "worker
   berjalan interval=60s" â retensi tenant, queue email (retry
   eksponensial), pembersih snapshot proktor aktif untuk pertama kalinya.
7. **Docker restart policy** `flowcbt-pg` â `unless-stopped` (reboot host
   tidak lagi mematikan DB diam-diam). Embedded-postgres 55432
   diberhentikan (SIGTERM; 0 koneksi aktif sebelumnya; datadir memang di
   /tmp).
8. **CI GitHub Actions** `.github/workflows/ci.yml`: backend
   (gofmt+vet+test ./...) dan frontend (npm ci + tsc -b + build) pada
   push/PR. Perintah diuji setara lokal: vet 0, **test ./... PASS 11/11
   paket**, tsc & build hijau.
9. **Dokumentasi**: README bagian "Operasional Server Produksi"
   (systemd/backup/restore/FailFast); unit & script backup disalin ke
   `deploy/systemd/` + `deploy/backup-db.sh` agar reproducible.

### Verifikasi pasca-hardening
- Login guru â JWT baru, `/exams` 200, `/exams/cheating-summary` 200.
- Audit regresi Playwright 15 halaman + mobile + peserta: **0 error, 0
  HTTP >=400** (dijalankan setelah semua layanan pindah ke systemd).

## Tambahan 2026-11-23 (putaran 26 â hardening P1: SSE ticket, rate-limit, cookie refresh, watchdog)

**Lanjutan audit** (P1 dari putaran 24-25), dikerjakan step-by-step.

### 1. SSE tak lagi membocorkan JWT ke URL/log (P1-6)
- **Backend** `reports/stream_ticket.go`: endpoint baru
  `POST /reports/live/stream-ticket` (auth header staf) mengeluarkan tiket
  64-hex **sekali pakai, umur 30 detik**, menyimpan klaim staf; middleware
  `requireStreamTicket` memvalidasi tiket lalu menyuntik klaim ke context.
  `GET /live/stream` kini HANYA menerima `?ticket=` â query `token=` tidak
  lagi diterima.
- **FE** `lib/useLiveStream.ts`: tiap (re)koneksi minta tiket via POST
  (header) lalu buka EventSource `?ticket=â¦`; gagal minta tiket dihitung
  error dengan fallback polling yang sudah ada.
- Verifikasi Playwright: URL SSE `?ticket=â¦` â, **"masih ada token di
  query: TIDAK"** â, halaman live-detail render tanpa error, badge
  PANTAUAN REAL-TIME muncul, 0 page error.

### 2. Rate-limit endpoint ujian (P1-9)
- `exams`: guard `m.a.RL.Allow` per attempt SEBELUM proses â
  `answers:sync` 90/menit, `submit` 12/menit, `violations` 30/menit,
  `snapshots` 15/menit (interval proktor 30-90 dtk sangat longgar).
  Response `429 RATE_LIMITED` dari `httpx.ErrRateLimited`.
- `go test ./internal/exams` tetap PASS (alur normal tak terganggu).

### 3. Refresh token staf â cookie httpOnly (P1-10)
- `users/handlers_auth.go`: login & refresh meng-set cookie
  `flowcbt_rt` (HttpOnly, SameSite=Lax, Path=/api/v1/auth, Max-Age 30
  hari) dan **menghapus refresh dari body respons** (`refresh_in_cookie:
  true`); refresh menerima cookie ATAU body (kompatibel); logout
  mencabut token dari cookie & menghapus cookie. Area siswa
  (offline-first) TIDAK diubah.
- `lib/api.ts`: `setTokens(access, refresh?)` â tanpa refresh â hapus
  refresh lama dari localStorage; tryRefresh `credentials:'same-origin'`
  & body opsional. Guru layout logout tetap memanggil POST /auth/logout.
- Verifikasi: setelah login UI â localStorage refresh **KOSONG**,
  cookie `flowcbt_rt` HttpOnly tersimpan, POST /auth/refresh tanpa body
  â 200 access baru, logout menghapus cookie.

### 4. CORS dari env (P1-5)
- `config.CORSAllowedOrigins` dari `CORS_ALLOWED_ORIGINS` (koma; default
  "*" untuk dev); `api/router.go` memakainya. env produksi diset
  `http://129.226.92.76:5173`.

### 5. Watchdog monitoring (P1-8)
- `deploy/watchdog.sh` + `flowcbt-watchdog.{service,timer}` (tiap 5
  menit): cek /readyz, frontend, container flowcbt-pg, berikut is-active
  api/webserve/worker; status â /opt/flowcbt/status.txt; WARNING ke
  journald; webhook opsional `WATCH_WEBHOOK_URL`. Manual run: status ok.

### Verifikasi keseluruhan
- `go build` + vet + **test ./... PASS 11/11**; tsc + build FE hijau.
- API live-detail halaman live tanpa error; audit regresi 15 halaman +
  mobile + peserta: **0 error konsol, 0 HTTP >=400**.
- Layanan via systemd tetap aktif setelah deploy binary baru.

## Remaining backlog (P1/P2, tidak memblokir MVP)

- E2E PWA offline di browser nyata (Playwright), uji beban k6.
- Integrasi Mayar/Midtrans produksi (butuh kredensial merchant).
- Email SMTP nyata (butuh kredensial SMTP; job queue & template sudah siap).
- Snapshot expiry cleanup worker â verifikasi berkala.
- OpenAPI spec export + dokumentasi deploy lanjutan.

## Putaran 27 â P2 hardening tahap 2 (2026-11-23)

Lanjutan backlog P2; semua dideploy ke VPS & diverifikasi.

### 1. Rate-limit penerbitan ticket SSE (P2-#1)
- `reports/stream_ticket.go`: `Allow("sseticket:"+tenant, 60)`/menit â
  tiket satu-pakai per koneksi; reconnect normal << 60; spam
  minta-tiket kini 429. Stream utama TIDAK dibatasi (monitoring legal).

### 2. Cookie Secure otomatis (P2-#2)
- `users/handlers_auth.go`: `rtCookie` jadi method `*Module` â flag
  `Secure=true` otomatis bila `PUBLIC_BASE_URL` diawali `https://`
  (VPS uji masih `http://IP`, jadi tetap Lax tanpa Secure; belakangan
  cukup ganti env, tanpa rebuild).
- `setRTCookie`/`clearRTCookie` juga method; logout memakainya.

### 2b. BUG FIX logout tidak mencabut cookie (ditemukan saat verifikasi)
- logout lama hanya membaca body â sejak token pindah ke cookie, logout
  di browser TIDAK mencabut refresh 30-hari (sesi mati hanya lewat
  kedaluwarsa). Patch: logout membaca body ATAU cookie â UPDATE
  refresh_tokens SET revoked â clear cookie. Bukti: replay cookie
  lama setelah logout â 401 TOKEN_INVALID; cookie jar terhapus.

### 3. Snapshot proktor terenkripsi at-rest (P2-#3)
- `config`: `SNAPSHOT_ENCRYPTION_KEY` (64 hex/32 byte); FailFast
  produksi MENOLAK start tanpa key / key invalid (test ditambah).
- `exams/snapshot_crypto.go`: AES-256-GCM, format `FCBTE1\0`+nonce+ct;
  berkas legacy (pra-enkripsi) passthrough â migrasi tanpa konversi
  massal; file baru mode **0600** (dulu 0644).
- Unit test 5 skenario PASS: roundtrip, passthrough legacy (Â±key),
  tampered â gagal GCM, encrypted-without-key â error jelas, key
  format salah ditolak.
- Bukti e2e (ujian demo dibuka sementara lalu dikembalikan): upload
  JPEG 44B â disk = 79B terawali `FCBTE1\x00`, marker plaintext
  TIDAK ditemukan di file; serve staf â JPEG identik byte-per-byte
  (cmp OK); mode `-rw-------`.

### 4. OpenAPI parsial (P2-#4)
- `deploy/openapi.yaml`: endpoint inti (auth staf login/refresh/logout,
  student-auth guest/card-lookup, exams CRUD/publish/attempts, attempts
  sync/submit/violations/snapshots, cards list/pdf/renumber, reports
  live/stream-ticket/SSE/analisis butir) â ditandai "spesifikasi
  parsial, diperluas bertahap"; skema respons auth flat sesuai nyata.
  YAML tervalidasi (python-yaml).

### 5. Uji beban k6 (P2-#5)
- `deploy/loadtest/k6-smoke.js`: guru monitoring (login via setup,
  GET /exams, /reports/live, /reports/history) ramp 30 VU + student
  card-lookup 1 VU; threshold p95<1.5s, err<1%.
- Hasil (VPS, internal): **2411 req, 0 gagal, p95 3.37ms, checks
  100%**. k6 v0.54 terpasang /usr/local/bin.

### Verifikasi keseluruhan
- gofmt clean, vet OK, `go test ./...` **PASS 11/11**; audit 15 halaman
  guru + mobile + siswa: **0 error, 0 HTTP>=400**; healthz/readyz ok;
  api+worker aktif; env key termuat di kedua proses (verifikasi
  /proc/environ); jendela demo dikembalikan ke nilai semula.

## Putaran 28 â perbaikan temuan audit UI/UX 2026-11-24 (docs/AUDIT_UIUX_2026-11-24.md)

Semua temuan mayor + sebagian minor diperbaiki & diverifikasi (audit ulang 47 halaman).

### 1. Target sentuh minimum 24px (WCAG 2.5.8) â dari 177 â 0
- `styles.css`: checkbox/radio 18px â **24px**; `button/[role=button]/[role=tab]`
  min-height **24px** + min-width 24px (memperbaiki sort header 16px, drag handle
  editor 19px, tombol nama baris 20px); link di sel tabel & link sekunder
  (`a.lnk`, `a.auth-label`) jadi inline-flex min-height 24px.
- Link sekunder auth (`Lupa password?`, `Daftar sekolah`, `Masuk`, `Kembali ke masuk`,
  `laporan kecurangan`, `Pantauan Live`) diberi kelas `lnk`.

### 2. Format tanggal konsisten Indonesia
- Input `datetime-local` (detail ujian & wizard) kini punya hint live
  "Tampil: 22 Nov 2026, 18.00" tepat di bawah field â input native tetap
  en-US (browser), tapi guru langsung melihat format Indonesia.

### 3. Simbol panah teks â ikon SVG
- `IconSort` baru di icons.tsx; `SortHeader` (ui.tsx) pakai IconChevronUp/Down/IconSort.
- `â` menjodohkan (editor & QuestionView siswa) â `IconSwap`; `â` pada
  "Laporan" (cheating), ringkasan bukaâtutup (wizard), "profil" (reports exam) â `IconRight`.
- Hasil audit ulang: **0 simbol panah/emoji tersisa di seluruh UI**.

### 4. Warna hardcode dihapus
- Timer darurat runner `text-[#FCA5A5]` â kelas token `.text-onink-danger` di styles.css.

### Verifikasi (bukti)
- `tsc -b --noEmit` 0 error; `npm run build` lulus (PWA 22 entri); webserve menyajikan
  build baru tanpa restart.
- Audit ulang Playwright **47 halaman** (1440 & 375, publik+guru+siswa penuh incl. runner):
  **0 console error, 0 HTTPâ¥400, 0 overflow-x, 0 target <24px, 0 input tanpa label,
  0 simbol/emoji di UI, semua halaman ber-h1, kontras terendah 5.11:1 (AA)**.
- Screenshot bukti: `/tmp/rt/audit2/shots/fixed-*.png` (jadwal tampil Indo, checkbox 24px,
  ikon sort, editor, cheating, login).
- Data demo dikembalikan (reset attempt, jendela DEMO01 restore; counts 3/2).
