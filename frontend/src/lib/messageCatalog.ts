// Katalog pesan UI terpusat (Rencana 26 — UX-01).
// Prinsip: lapisan utama memakai bahasa hasil + tindakan; istilah teknis
// hanya boleh muncul di panel "Detail teknis".
// Modul ini murni (tanpa React/browser) agar dapat diuji dengan node:test.

export const FORBIDDEN_UI_TERMS = [
  'binding',
  'payload',
  'ack',
  'idempotency',
  'uuid',
  'replay',
  'commit',
  'revokasi',
  'cleanup',
] as const

const FORBIDDEN_UI_PATTERN =
  /\b(bindings?|payloads?|acks?|idempotency|uuids?|replays?|commits?|revokasi|cleanups?)\b/i

/** True bila teks mengandung istilah internal yang tidak boleh tampil di UI utama. */
export function containsInternalTerm(text: string): boolean {
  return FORBIDDEN_UI_PATTERN.test(String(text ?? ''))
}

export const COPY = {
  logout: {
    serverUnconfirmed:
      'Data di perangkat ini sudah dibersihkan. Kami belum bisa memastikan akun sudah keluar dari server. Coba lagi atau keluar dari perangkat ini.',
    localCleanupFailed:
      'Data di perangkat ini belum selesai dibersihkan. Jangan berikan perangkat ini ke orang lain. Muat ulang halaman lalu coba lagi.',
    localRetained:
      'Kami belum bisa memastikan akun sudah keluar dari server. Sesi di perangkat ini masih tersimpan agar Anda bisa mencoba lagi dengan aman.',
    localNotConfirmed: 'Kami belum bisa memastikan akun sudah keluar dari server. Sesi di perangkat ini masih dipertahankan.',
    staleTab: 'Tab ini sudah memakai sesi yang lebih baru. Muat ulang halaman untuk melanjutkan.',
    newTabSession: 'Sesi sudah berganti di tab lain. Silakan masuk kembali dengan akun Anda.',
    retryLogout: 'Coba keluar lagi',
    logoutLocal: 'Keluar dari perangkat ini',
    retryCleanup: 'Ulangi pembersihan data',
    reload: 'Muat ulang halaman',
    cancel: 'Batal',
    acknowledge: 'Saya mengerti, lanjut ke halaman masuk',
    technicalSummary: 'Detail teknis',
    staleUpdated: 'Sesi di tab ini sudah diperbarui. Halaman akan dimuat ulang agar Anda memakai sesi terbaru.',
  },
  student: {
    saved: 'Tersimpan di perangkat',
    sending: 'Sedang dikirim',
    received: 'Sudah diterima server',
    failed: 'Gagal terkirim — coba lagi',
    waitingSend: 'Jawaban masih tersimpan di perangkat dan akan dikirim otomatis.',
    waitingServer: 'Jawaban tersimpan di perangkat dan menunggu dikirim.',
    sendingFinal: 'Jawaban sedang dikirim. Jangan tutup halaman ini.',
    receivedFinal: 'Jawaban sudah diterima server.',
    pendingCount: (n: number) => `${n} jawaban masih menunggu dikirim.`,
    rejectedCount: (n: number) => `${n} jawaban belum bisa dikirim dan perlu dicoba lagi.`,
    offline: 'Tidak ada internet. Jawabanmu tetap tersimpan di perangkat ini dan akan dikirim otomatis.',
    keepOpen: 'Jangan tutup atau hapus data peramban sebelum pengiriman selesai.',
    statusTitle: 'Status jawaban',
    lastSaved: 'Terakhir tersimpan',
    lastSent: 'Terakhir terkirim',
  },
  twoFA: {
    setupInvalid: 'Data pengaturan 2FA belum lengkap. Coba muat ulang halaman lalu ulangi.',
    statusInvalid: 'Status 2FA belum dapat dibaca. Muat ulang halaman lalu coba lagi.',
    ambiguousStart:
      'Verifikasi 2FA belum selesai. Selesaikan dengan kode yang sama atau periksa status terbaru sebelum memulai pengaturan baru.',
    codeRequired: 'Masukkan kode 6 digit dari aplikasi authenticator.',
    alreadyActive:
      '2FA sudah aktif, tetapi kode cadangan tidak dapat ditampilkan ulang. Buat ulang kode cadangan atau nonaktifkan 2FA.',
    sessionExpired:
      'Sesi pengaturan 2FA sudah tidak berlaku. Tutup dialog lalu mulai ulang pengaturan.',
    ambiguous:
      'Kami belum bisa memastikan verifikasi 2FA sudah tersimpan. Jangan mulai ulang pengaturan; coba lagi dengan kode yang sama atau periksa status terbaru.',
    ambiguousRejected: 'Kode yang dimasukkan salah atau sudah kedaluwarsa. Periksa kode lalu coba lagi.',
    statusInactive: '2FA belum aktif. Anda bisa mencoba lagi dengan kode yang sama.',
    statusActive:
      '2FA sudah aktif. Kode cadangan dari proses sebelumnya tidak dapat ditampilkan ulang; buat ulang kode cadangan bila perlu.',
    retrySame: 'Coba lagi dengan kode yang sama',
    checkStatus: 'Periksa status terbaru',
    regenCodes: 'Buat ulang kode cadangan',
    disable: 'Nonaktifkan 2FA',
    disabled: '2FA dinonaktifkan',
    enabled: '2FA aktif — simpan kode cadangan Anda',
    codesRegenerated: 'Kode cadangan baru dibuat; kode lama tidak berlaku lagi.',
    recoveryTitle: 'Verifikasi 2FA belum selesai',
    technicalSummary: 'Detail teknis',
    statusLoading: 'Memuat status 2FA…',
  },
  pwa: {
    title: 'Versi baru FlowCBT tersedia',
    checking: 'Memeriksa apakah masih ada ujian yang sedang dikerjakan…',
    ready:
      'Versi baru sudah tersedia. Selesaikan ujian, lalu tutup semua tab FlowCBT dan buka kembali untuk memakai versi terbaru.',
    deferred:
      'Masih ada ujian yang sedang dikerjakan atau jawaban yang belum terkirim. Tetap gunakan versi ini sampai ujian selesai dan jawaban terkirim.',
    confirming: 'Memeriksa sekali lagi apakah aman memperbarui sekarang…',
    later: 'Nanti',
    confirm: 'Saya akan menutup semua tab',
    failed: 'Pembaruan belum dapat diperiksa. Coba lagi nanti.',
  },
  importStudents: {
    unfinished:
      'Import belum selesai disimpan. Jangan tutup tab ini; coba kirim ulang dengan data yang sama.',
    committedUnsaved:
      'Import sudah selesai, tetapi kartu login belum tersimpan di tab ini. Salin dan bagikan sekarang, lalu jangan ulangi proses import.',
    rowsSaved: (n: number) =>
      `Data ${n} siswa masih tersimpan dan aman untuk dikirim ulang. Jangan unggah file baru setelah koneksi terputus.`,
    retry: 'Coba kirim lagi',
    importAction: 'Import',
  },
  error: {
    generic: 'Terjadi kesalahan. Coba lagi.',
    offline: 'Tidak ada koneksi internet. Periksa jaringan lalu coba lagi.',
    timeout: 'Koneksi lambat. Periksa jaringan lalu coba lagi.',
    sessionExpired: 'Sesi berakhir. Silakan masuk kembali.',
    validation: 'Isian belum lengkap atau tidak valid. Periksa kembali lalu coba lagi.',
    forbidden: 'Anda tidak memiliki akses untuk tindakan ini.',
    notFound: 'Data tidak ditemukan. Muat ulang halaman lalu coba lagi.',
    conflict: 'Permintaan ini sudah diproses atau sedang diproses. Muat ulang data untuk melihat hasil terbaru.',
    quota: 'Kuota ujian sudah habis. Periksa paket langganan Anda.',
    rateLimited: 'Terlalu banyak percobaan. Tunggu sebentar lalu coba lagi.',
    duplicate: 'Data dengan nilai yang sama sudah ada.',
    server: 'Server sedang mengalami kendala. Coba lagi beberapa saat lagi.',
  },
  dashboard: {
    startHere: 'Mulai dari sini',
    startHereDesc: 'Ikuti langkah berurutan; tanda centang muncul otomatis dari data sekolah Anda.',
    nextTitle: 'Saran berikutnya',
    dismiss: 'Tutup panduan',
    done: 'Selesai',
    progress: (done: number, total: number) => `${done} dari ${total} langkah selesai`,
  },
  common: {
    technicalSummary: 'Detail teknis',
    retry: 'Coba lagi',
    loading: 'Memuat…',
  },
} as const

const CODE_MESSAGES: Record<string, string> = {
  NETWORK: COPY.error.offline,
  TIMEOUT: COPY.error.timeout,
  SESSION_EXPIRED: COPY.error.sessionExpired,
  UNAUTHORIZED: COPY.error.sessionExpired,
  SESSION_SUPERSEDED: COPY.error.sessionExpired,
  VALIDATION: COPY.error.validation,
  VALIDATION_ERROR: COPY.error.validation,
  FORBIDDEN: COPY.error.forbidden,
  NOT_FOUND: COPY.error.notFound,
  CONFLICT: COPY.error.conflict,
  IDEMPOTENT_REPLAY: COPY.error.conflict,
  IDEMPOTENCY_CONFLICT: COPY.error.conflict,
  QUOTA_EXCEEDED: COPY.error.quota,
  RATE_LIMITED: COPY.error.rateLimited,
  INTERNAL: COPY.error.server,
}

function looksInternal(message: string): boolean {
  if (!message) return false
  if (containsInternalTerm(message)) return true
  // field_name / snake_case / kode error internal pada lapisan utama
  return /\b(client_event_id|request_hash|submit_phase|student_id|exam_id|tenant_id)\b/i.test(message) ||
    /\b[a-z]+_[a-z_]+\b/.test(message)
}

/** Pesan error yang aman untuk pengguna; kode teknis tetap tersedia di detail. */
export function userFacingErrorMessage(error: unknown, fallback: string = COPY.error.generic): string {
  const e = (error && typeof error === 'object' ? error : {}) as { code?: unknown; message?: unknown }
  const code = String(e.code ?? '').trim().toUpperCase()
  const raw = typeof e.message === 'string' ? e.message.trim() : ''
  if (code && CODE_MESSAGES[code]) return CODE_MESSAGES[code]
  if (raw && !looksInternal(raw)) return raw
  return fallback
}

/** Ringkasan teknis yang hanya boleh ditampilkan di balik "Detail teknis". */
export function technicalDetail(error: unknown): string {
  const e = (error && typeof error === 'object' ? error : {}) as {
    code?: unknown
    message?: unknown
    request_id?: unknown
    requestId?: unknown
  }
  const parts = [
    e.code ? `Kode: ${String(e.code)}` : '',
    e.message ? String(e.message) : '',
    (e.request_id ?? e.requestId) ? `ID permintaan: ${String(e.request_id ?? e.requestId)}` : '',
  ].filter(Boolean)
  return parts.join(' · ')
}

/** Status jawaban siswa yang selalu memakai tiga keadaan manusiawi. */
export type StudentAnswerState = 'saved' | 'sending' | 'received' | 'failed'
export function studentAnswerLabel(state: StudentAnswerState): string {
  switch (state) {
    case 'saved': return COPY.student.saved
    case 'sending': return COPY.student.sending
    case 'received': return COPY.student.received
    case 'failed': return COPY.student.failed
  }
}

export interface SubmitOutcomeShape {
  final?: boolean
  reconciled?: boolean
  partial?: boolean
  outcome?: string
  pending?: number
  deadLetters?: number
  submitAccepted?: boolean
}

/** Pesan utama untuk hasil pengiriman jawaban siswa (tanpa istilah internal). */
export function submitOutcomeCopy(outcome: SubmitOutcomeShape): string {
  const pending = Math.max(0, Number(outcome.pending ?? 0))
  const dead = Math.max(0, Number(outcome.deadLetters ?? 0))
  if (!outcome.final) {
    return pending > 0
      ? COPY.student.pendingCount(pending)
      : 'Status pengiriman jawaban belum dapat dipastikan. Kami akan mencoba lagi otomatis.'
  }
  if (!outcome.reconciled) {
    return `Jawaban sudah tersimpan, tetapi masih ada ${pending + dead} jawaban yang menunggu atau perlu dicoba lagi.`
  }
  if (outcome.partial) {
    return outcome.submitAccepted
      ? 'Jawaban sudah diterima server. Sebagian catatan pengawasan belum terkirim dan akan membantu pengawas bila dicoba lagi.'
      : 'Ujian berakhir, tetapi sebagian catatan belum terkirim. Ini belum dihitung sebagai pengiriman jawaban yang berhasil.'
  }
  if (outcome.outcome === 'accepted') return COPY.student.receivedFinal
  if (outcome.outcome === 'terminal') return 'Ujian sudah berakhir dan ini bukan pengiriman jawaban yang berhasil.'
  return COPY.student.waitingServer
}

export function humanFinalStatus(status: string | undefined | null): string {
  switch (String(status ?? '')) {
    case 'submitted':
    case 'graded': return 'selesai'
    case 'expired': return 'waktu habis'
    case 'disqualified': return 'didiskualifikasi'
    case 'pending_sync': return 'menunggu dikirim'
    default: return 'tidak selesai'
  }
}
