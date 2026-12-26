# Nilayku — Brand & Domain Switch Checklist

- **Nama produk:** Nilayku
- **Tagline:** Ujian tenang, nilai jelas.
- **Domain target:** `nilayku.com` (belum dibeli; untuk sementara tetap memakai domain deployment saat ini)
- **Aplikasi Android:** Nilayku Ujian (`id.flowcbt.exam`, label tampilan Nilayku Ujian)

## Identifier yang sengaja dipertahankan

Agar sesi, data offline (IndexedDB), cookie, dan update APK yang sudah terpasang
tidak rusak, identifier internal berikut **tidak diganti**:

- Key penyimpanan browser `flowcbt.*`, database `flowcbt`, Nama cache `flowcbt-*`
- Header internal `X-FlowCBT-Logout`, `X-FlowCBT-Client`
- Jembatan native `window.FlowCBTNative`
- Penanda User-Agent aplikasi `FlowCBTAndroid/<versi>`
- Package Android `id.flowcbt.exam` (harus sama agar update APK mulus; keystore sama)
- Modul Go/DB internal `flowcbt`

## Saat `nilayku.com` dibeli

1. **DNS & TLS:** arahkan `nilayku.com` (dan `www.nilayku.com`) ke VPS, pasang
   router Traefik + sertifikat Let's Encrypt, redirect HTTP → HTTPS.
2. **Env web/API:** ubah `PUBLIC_BASE_URL` dan `CORS_ALLOWED_ORIGINS` ke
   `https://nilayku.com` (atau subdomain app bila dipakai), restart API & webserve.
3. **APK:** build ulang release dengan base URL baru memakai keystore yang sama:
   ```bash
   ./gradlew assembleRelease -PflowcbtBaseUrl=https://nilayku.com
   ```
   naikkan `versionCode`/`versionName`, lalu publish ke `/download/android`.
4. **Transisi origin:** cookie/IndexedDB/service worker terikat origin lama.
   Jangan pindahkan peserta saat ujian aktif; biarkan origin lama tetap hidup
   sampai antrean offline selesai, beri tahu pengguna untuk login ulang setelahnya.
5. **Komunikasi:** perbarui tautan email, bantuan, kebijakan privasi, dan sosial
   media. Cek merek di DJKI sebelum pengumuman komersial.
