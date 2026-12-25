import { COPY } from './messageCatalog'

export const LOGOUT_CSRF_HEADER = 'X-FlowCBT-Logout'
export const LOGOUT_CSRF_VALUE = '1'

export type LogoutFailure = { status: number; code: string; message: string }
export type LogoutResult = {
  status: 'confirmed' | 'unconfirmed' | 'stale'
  /** HTTP 200 dari endpoint; bukan bukti cleanup lokal atau session binding baru. */
  confirmed: boolean
  /** Cleanup lokal benar-benar diterapkan pada binding yang sama. */
  applied: boolean
  /** Credential lokal dipertahankan dan retry eksplisit disarankan. */
  retryRequired: boolean
  error?: LogoutFailure
  /** Kegagalan wipe IndexedDB/cache/profile; bukan kegagalan HTTP logout. */
  cleanupError?: LogoutFailure
  /** Benar bila cleanup lokal belum selesai dan data mungkin masih tersisa. */
  dataMayRemain?: boolean
}

export function logoutCredentialInit(refreshToken: string, accessToken = ''): {
  headers: Record<string, string>
  body?: { refresh_token: string }
  auth: boolean
} {
  const captured = refreshToken.trim()
  const capturedAccess = accessToken.trim()
  return {
    headers: {
      [LOGOUT_CSRF_HEADER]: LOGOUT_CSRF_VALUE,
      ...(capturedAccess ? { Authorization: `Bearer ${capturedAccess}` } : {}),
    },
    ...(captured ? { body: { refresh_token: captured } } : {}),
    auth: Boolean(capturedAccess),
  }
}

export type LogoutCredential = { refreshToken: string; accessToken?: string }
export type LogoutRequestInit = ReturnType<typeof logoutCredentialInit>

/** Kirim SEMUA credential captured dalam SATU request. Cookie httpOnly tetap
 * otomatis melalui credentials same-origin; body dan Authorization tidak boleh
 * saling menutupi. Backend kontrak baru memproses semuanya dalam satu transaksi.
 * Tidak ada retry otomatis untuk required, network, 5xx, atau respons ambigu. */
export async function logoutRequestWithAllCredentials(
  credential: LogoutCredential,
  request: (init: LogoutRequestInit) => Promise<unknown>,
): Promise<unknown> {
  return await request(logoutCredentialInit(
    credential.refreshToken,
    credential.accessToken ?? '',
  ))
}

export function normalizeLogoutError(error: unknown): LogoutFailure {
  const candidate = error && typeof error === 'object' ? error as Record<string, unknown> : {}
  const rawStatus = Number(candidate.status ?? 0)
  const status = Number.isFinite(rawStatus) ? rawStatus : 0
  const code = String(candidate.code ?? '').trim() || (status === 0 ? 'NETWORK' : 'LOGOUT_UNCONFIRMED')
  const message = String(candidate.message ?? '').trim() || 'Keluar dari akun belum terkonfirmasi.'
  return { status, code, message }
}

export function shouldRetryLogout(error: LogoutFailure): boolean {
  return error.status === 0 || error.status >= 500 || error.code === 'LOGOUT_CREDENTIAL_REQUIRED'
}

/** Pesan utama bahasa pengguna; detail teknis tersedia lewat logoutErrorDetail. */
export function logoutErrorMessage(error: LogoutFailure): string {
  if (error.code === 'LOCAL_CLEANUP_FAILED') return COPY.logout.localCleanupFailed
  if (error.code === 'LOGOUT_CREDENTIAL_REQUIRED') return COPY.logout.localRetained
  if (error.status === 0 || error.status >= 500) return COPY.logout.localRetained
  return COPY.logout.localNotConfirmed
}

/** Ringkasan teknis (kode + pesan asli) untuk panel "Detail teknis". */
export function logoutErrorDetail(error: LogoutFailure | undefined): string {
  if (!error) return ''
  return error.message ? `${error.code} · ${error.message}` : error.code
}
