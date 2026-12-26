# Nilayku Ujian — Aplikasi Android

> **Nilayku — Ujian tenang, nilai jelas.**

Aplikasi peserta Android (Kotlin + Jetpack Compose + WebView aman) untuk Nilayku.
Aplikasi membungkus halaman siswa Nilayku melalui HTTPS dan menambahkan
pemeriksaan perangkat native sebelum ujian dimulai.

## Fitur

- Layar **Persiapan Ujian → Status Perangkat** dengan status:
  - Permission Monitoring (Usage Access)
  - Mode Jangan Ganggu (DND)
  - Bluetooth (opsional)
  - Lokasi dan Lokasi/GPS
  - Auto Rotate (peringatan)
  - Mode Senyap/Getar (peringatan)
  - Status Root Device
- Syarat wajib default: Usage Access, DND, izin Lokasi, GPS aktif, dan tidak root.
- Jembatan JavaScript `window.FlowCBTNative`:
  - `getDeviceStatus()` → JSON status boolean perangkat
  - `openDeviceCheck()` → buka layar Persiapan Ujian
  - `getAppVersion()`
- WebView hanya mengizinkan navigasi HTTPS ke domain Nilayku yang dikonfigurasi,
  menolak SSL error, file access dimatikan, dan debugging WebView dimatikan.
- `FLAG_SECURE` (blokir screenshot/rekaman), portrait, keep screen on.
- Izin kamera untuk proktor snapshot lewat `WebChromeClient.onPermissionRequest`.
- Event `blur`/`focus` dikirim ke halaman saat aplikasi masuk/keluar background
  agar anti-cheat server tetap menerima sinyal.

## Privasi

Status perangkat dikirim ke endpoint `POST /api/v1/student/device-readiness`
hanya berupa boolean/alasan (tanpa koordinat GPS, tanpa daftar aplikasi, tanpa
nama perangkat). Server menghitung sendiri status `ready` berdasarkan syarat
wajib. Data disimpan di tabel `student_device_checks` (tenant-scoped RLS).

## Build lokal

Prasyarat: JDK 17, Android SDK platform 35 + build-tools 35.0.0.

```bash
export ANDROID_HOME=/path/to/android-sdk
cd android
./gradlew assembleDebug
# APK: app/build/outputs/apk/debug/app-debug.apk
```

URL Nilayku dapat dioverride saat build (mis. setelah domain `nilayku.com` aktif):

```bash
./gradlew assembleDebug -PflowcbtBaseUrl=https://nilayku.com
```

## Build release bertanda tangan

Siapkan keystore release (jangan pernah commit ke repository), lalu:

```bash
./gradlew assembleRelease \
  -PflowcbtReleaseStoreFile=/path/keystore.jks \
  -PflowcbtReleaseStorePassword=... \
  -PflowcbtReleaseKeyAlias=... \
  -PflowcbtReleaseKeyPassword=...
```

Atau gunakan secrets GitHub Actions:
`ANDROID_KEYSTORE_BASE64`, `ANDROID_STORE_PASSWORD`, `ANDROID_KEY_ALIAS`,
`ANDROID_KEY_PASSWORD` pada workflow `.github/workflows/android.yml`.

## Distribusi APK

1. Salin APK release/debug ke `frontend/dist/downloads/nilayku-android.apk`
   (halaman unduhan: `/download/android`).
2. Verifikasi checksum:
   ```bash
   sha256sum frontend/dist/downloads/nilayku-android.apk
   ```
3. Untuk distribusi luas, gunakan Google Play Internal Testing / Managed Google
   Play; root detection heuristik bukan jaminan anti-tamper. Play Integrity API
   dapat ditambahkan kemudian setelah aplikasi terdaftar di Play Console.

## Catatan keamanan

- APK membungkus halaman web yang sama; keputusan mulai ujian, penilaian, dan
  validasi tetap di server.
- Pembatasan header/User-Agent (`FlowCBTAndroid/...` (identifier teknis dipertahankan)) dapat dipalsukan klien
  lain; untuk keamanan tinggi gunakan Play Integrity / atestasi perangkat.
- Mode kiosk penuh (blokir home/notifikasi) memerlukan Device Owner/MDM.

## Catatan rebranding

Nama tampilan produk sudah **Nilayku** (tagline **“Ujian tenang, nilai jelas.”**).
Identifier teknis internal (`id.flowcbt.exam`, `FlowCBTNative`, `FlowCBTAndroid/`,
key penyimpanan `flowcbt.*`) dipertahankan agar update APK dan sesi pengguna lama
tidak rusak. Saat domain `nilayku.com` aktif, build ulang APK dengan
`-PflowcbtBaseUrl=https://nilayku.com` memakai keystore yang sama.
