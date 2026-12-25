export const PWA_CLEANUP_PHASE = 'natural-activate'

export const PWA_REOPEN_INSTRUCTION =
  'Versi baru belum aktif. Jangan tutup tab ini sebelum ujian selesai dan semua jawaban terkirim. Setelah itu, tutup SEMUA tab FlowCBT lalu buka kembali; versi baru akan aktif otomatis setelah semua tab lama ditutup.'

// Mixed-version deploy tetap coordinated-deploy gate. Worker lama yang masih
// mempunyai aktivasi paksa harus drained dan diuji old/new E2E sebelum rolling
// deploy dinyatakan aman; lifecycle natural di sini bukan sertifikasi rolling deploy.
