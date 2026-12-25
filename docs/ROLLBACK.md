# Rollback Rilis FlowCBT

Panduan ini melengkapi `deploy/RUNBOOK.md` §6 (controlled cutover dan rollback).
Jangan menjalankan rollback destruktif tanpa memahami migrasi database yang sudah
berjalan.

## 1. Kapan rollback

Rollback bila setelah rilis terjadi salah satu:

- kenaikan 5xx > 1% atau kegagalan sinkronisasi jawaban yang signifikan;
- guru/siswa tidak bisa login, memulai ujian, atau mengirim jawaban;
- laporan live tidak memperbarui data saat ujian aktif;
- kebocoran data/otorisasi yang disebabkan rilis terakhir.

Untuk gangguan yang hanya memengaruhi satu fitur baru, matikan feature flag lebih
dulu sebelum rollback seluruh aplikasi.

## 2. Prasyarat

- Tag/SHA rilis sebelumnya diketahui dan artefaknya masih tersedia.
- Backup terbaru lulus `gzip -t` dan memiliki marker `.complete`.
- Status ujian aktif diketahui. Bila ada ujian berjalan, tunda restart yang tidak
  perlu; auto-submit dapat tertunda saat worker/API dimatikan.
- Satu orang memimpin, satu orang memverifikasi setiap perintah.

## 3. Urutan aman

1. **Umumkan dan bekukan deploy** agar tidak ada rilis lain yang masuk.
2. **Matikan fitur baru** melalui flag/konfigurasi bila memungkinkan.
3. **Rollback aplikasi** ke image/SHA sebelumnya (API, webserve, worker).
4. **Jalankan migrasi `down` hanya bila** migrasi rilis tersebut memang reversible,
   sudah diuji di staging, dan tidak menghapus data yang dibutuhkan. Migrasi yang
   menambah kolom/tabel sebaiknya dibiarkan dan kode lama dibuat kompatibel.
5. **Verifikasi:** `/livez`, `/readyz`, login guru/siswa, mulai ujian, sinkronisasi
   jawaban, laporan live, dan pemeriksaan antrean.
6. **Monitor** minimal 30 menit; catat hasil di dokumen insiden.

## 4. Data yang tidak boleh hilang

- Jawaban siswa di `attempt_answers`, `attempt_events`, dan antrean IndexedDB.
- Kredensial siswa yang baru dibuat saat impor.
- Pembayaran dan kuota ujian.

Bila rollback melibatkan restore database, ikuti `deploy/RUNBOOK.md` §5 dan minta
konfirmasi kedua. Jangan menimpa database produksi secara langsung.

## 5. Setelah pulih

- Pastikan tidak ada job/berkas sementara yang tertinggal.
- Perbarui `docs/SLO.md` bila budget terdampak.
- Tulis postmortem dengan `docs/INCIDENT-TEMPLATE.md`.
- Tambahkan test regresi sebelum merilis ulang perbaikan.
