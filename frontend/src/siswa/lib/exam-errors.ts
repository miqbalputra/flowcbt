/** Mapping error exam siswa ke pesan yang dapat ditindaklanjuti peserta. */
import { userFacingErrorMessage } from '../../lib/messageCatalog.ts'

export interface ExamErrorShape {
  code?: string
  message?: string
}

export function examErrorCode(error: unknown): string {
  return String((error as ExamErrorShape | null)?.code ?? '')
}

export function examErrorMessage(error: unknown, isGuest = false): string {
  const code = examErrorCode(error)
  switch (code) {
    case 'NOT_OPEN':
      return 'Ujian belum dibuka atau belum dipublikasikan. Periksa jadwal dengan pengawas lalu muat ulang halaman ini.'
    case 'EXAM_CLOSED':
      return 'Waktu ujian sudah ditutup. Hubungi pengawas jika Anda memerlukan kebijakan perpanjangan atau pengiriman khusus.'
    case 'NOT_ASSIGNED':
      return isGuest
        ? 'Sesi tamu anonim ini tidak terdaftar untuk ujian tersebut. Kembali ke login tamu dan masukkan kode serta token ujian yang benar agar sesi dan pendaftaran baru dibuat untuk ujian ini.'
        : 'Anda tidak terdaftar pada ujian ini. Hubungi pengawas untuk memeriksa penugasan akun atau kelas Anda.'
    case 'TOKEN_INVALID':
      return 'Token ujian salah atau sudah dinonaktifkan. Periksa token dari pengawas lalu coba lagi.'
    case 'EXAM_PAUSED':
      return 'Ujian sedang dijeda pengawas. Tunggu instruksi sebelum melanjutkan.'
    case 'ACCOUNT_LOGIN_REQUIRED':
    case 'GUEST_NOT_ALLOWED':
      return 'Ujian ini memerlukan login akun sekolah. Pilih tab Akun sekolah dan gunakan kredensial Anda.'
    case 'ACCOUNT_LINKING_DISABLED':
      return 'Penautan identitas pada jalur tamu dinonaktifkan. Masuk sebagai tamu anonim tanpa NIS/kartu, atau gunakan login akun sekolah.'
    case 'ANDROID_APP_REQUIRED':
      return 'Ujian ini wajib dibuka melalui aplikasi Android FlowCBT di ponsel. Pasang aplikasi melalui halaman unduhan, lalu buka ujian dari aplikasi tersebut.'
    case 'DEVICE_NOT_READY':
      return 'Status perangkat belum memenuhi syarat ujian. Buka aplikasi Android FlowCBT, lengkapi Persiapan Ujian → Status Perangkat, lalu coba mulai lagi.'
    case 'VALIDATION':
      return userFacingErrorMessage(error, 'Data yang dikirim belum lengkap. Periksa kembali isian Anda.')
    default:
      return userFacingErrorMessage(error, 'Ujian belum dapat dimuat. Periksa koneksi lalu coba lagi.')
  }
}
