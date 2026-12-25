// Helper kecil bersama Area Siswa. Profil dan token ujian juga dipartisi per
// akun agar shared-device tidak mewarisi identitas/credential peserta lain.
import { getStudentAccountId } from '@/lib/api'
import { fmtClock, fmtDateTime, type StudentProfile } from '../types'
import { userFacingErrorMessage } from '../../lib/messageCatalog'

export { fmtClock, fmtDateTime }

const LEGACY_PROFILE_KEY = 'flowcbt.profile'
const PROFILE_PREFIX = 'flowcbt.profile.'
const LEGACY_TOKEN_KEY = 'cbt.last_exam_token'
const TOKEN_PREFIX = 'cbt.last_exam_token.'

function storage(): Storage | null {
  try { return typeof localStorage === 'undefined' ? null : localStorage } catch { return null }
}
function sessionStorageSafe(): Storage | null {
  try { return typeof sessionStorage === 'undefined' ? null : sessionStorage } catch { return null }
}
function accountPart(): string {
  const account = getStudentAccountId()
  return account ? encodeURIComponent(account) : ''
}
function profileKey(): string {
  const part = accountPart()
  return part ? `${PROFILE_PREFIX}${part}` : LEGACY_PROFILE_KEY
}
function tokenKey(): string {
  const part = accountPart()
  return part ? `${TOKEN_PREFIX}${part}` : LEGACY_TOKEN_KEY
}

export function saveLocalProfile(raw: unknown): void {
  try {
    const o = (raw ?? {}) as Record<string, unknown>
    const name = typeof o.name === 'string' && o.name.trim() ? o.name.trim() : 'Siswa'
    const sid = typeof o.sid === 'string' ? o.sid
      : typeof o.nis === 'string' ? o.nis
        : typeof o.username === 'string' ? o.username : ''
    const p: StudentProfile & { account_id?: string } = {
      id: typeof o.id === 'string' ? o.id : undefined,
      name,
      sid,
      isGuest: Boolean(o.isGuest ?? o.is_guest),
      account_id: getStudentAccountId() || undefined,
    }
    storage()?.setItem(profileKey(), JSON.stringify(p))
  } catch { /* penyimpanan tak tersedia — pill tampil generik */ }
}

export function getProfile(): StudentProfile {
  try {
    const store = storage()
    const scoped = store?.getItem(profileKey())
    // Jangan fallback ke profil legacy ketika akun sudah diketahui: profil
    // lama tidak mempunyai bukti kepemilikan yang aman untuk shared-device.
    const value = scoped || (!getStudentAccountId() ? store?.getItem(LEGACY_PROFILE_KEY) : null)
    if (value) {
      const p = JSON.parse(value) as StudentProfile
      if (p && typeof p.name === 'string' && p.name) return p
    }
  } catch { /* fallback di bawah */ }
  return { name: 'Siswa' }
}

export function clearLocalProfile(accountId?: string): boolean {
  try {
    const store = storage()
    // Non-browser tests/environments have no profile to clear. A present but
    // blocked store fails closed for explicit shared-device cleanup.
    if (!store) return typeof localStorage === 'undefined'
    if (accountId !== undefined) {
      // Session cleanup is bound to one old account; never sweep profiles that
      // may already belong to a newer login in another tab.
      const key = accountId ? `${PROFILE_PREFIX}${encodeURIComponent(accountId)}` : LEGACY_PROFILE_KEY
      store.removeItem(key)
      return store.getItem(key) === null
    }
    const keys: string[] = []
    for (let i = 0; i < store.length; i++) {
      const key = store.key(i)
      if (key && (key === LEGACY_PROFILE_KEY || key.startsWith(PROFILE_PREFIX))) keys.push(key)
    }
    keys.forEach(key => store.removeItem(key))
    for (let i = 0; i < store.length; i++) {
      const key = store.key(i)
      if (key && (key === LEGACY_PROFILE_KEY || key.startsWith(PROFILE_PREFIX))) return false
    }
    return true
  } catch { return false }
}

/** UUID v4 — identitas per event/attempt (idempotensi AC-3). */
export function uuid(): string {
  if (typeof crypto !== 'undefined' && 'randomUUID' in crypto) return crypto.randomUUID()
  return `${Date.now().toString(16)}-${Math.random().toString(16).slice(2, 10)}-${Math.random().toString(16).slice(2, 10)}`
}

/** Pesan ramah dari exception api()/fetch — dipakai halaman. */
export function errMessage(e: unknown): string {
  const err = e as { message?: string; code?: string }
  if (err?.code === 'NETWORK' || err?.message?.includes('Failed to fetch')) {
    return 'Tidak ada koneksi internet. Periksa jaringanmu lalu coba lagi.'
  }
  return userFacingErrorMessage(e, 'Terjadi kesalahan. Coba lagi.')
}

/** Unwrap {data: ...} dari respons API agar toleran perubahan backend. */
export function unwrap<T>(r: unknown): T | null {
  if (r && typeof r === 'object' && 'data' in (r as Record<string, unknown>)) {
    return ((r as { data?: unknown }).data ?? null) as T | null
  }
  return (r ?? null) as T | null
}

/** Token ujian terakhir disimpan per akun dan per tab/session. */
export function rememberExamToken(t: string): void {
  try {
    const value = t.trim().toUpperCase()
    if (value) sessionStorageSafe()?.setItem(tokenKey(), value)
  } catch { /* storage penuh/diblokir — abaikan */ }
}

export function lastExamToken(): string {
  try {
    const store = sessionStorageSafe()
    const scoped = store?.getItem(tokenKey())
    return scoped || (!getStudentAccountId() ? store?.getItem(LEGACY_TOKEN_KEY) : '') || ''
  } catch { return '' }
}

export function clearRememberedExamToken(accountId?: string): boolean {
  try {
    const store = sessionStorageSafe()
    if (!store) return typeof sessionStorage === 'undefined'
    if (accountId !== undefined) {
      const key = accountId ? `${TOKEN_PREFIX}${encodeURIComponent(accountId)}` : LEGACY_TOKEN_KEY
      store.removeItem(key)
      return store.getItem(key) === null
    }
    const keys: string[] = []
    for (let i = 0; i < store.length; i++) {
      const key = store.key(i)
      if (key && (key === LEGACY_TOKEN_KEY || key.startsWith(TOKEN_PREFIX))) keys.push(key)
    }
    keys.forEach(key => store.removeItem(key))
    for (let i = 0; i < store.length; i++) {
      const key = store.key(i)
      if (key && (key === LEGACY_TOKEN_KEY || key.startsWith(TOKEN_PREFIX))) return false
    }
    return true
  } catch { return false }
}

/** Strict shared-device identity wipe. Hanya legacy dan scoped key milik akun
 * yang di-binding yang dihapus; scoped key akun lain tidak boleh tersapu.
 * Kedua storage diperiksa karena versi lama/baru dapat menaruh profil/token di
 * localStorage atau sessionStorage. Semua penghapusan diverifikasi dengan readback. */
export function clearStudentIdentityStorage(accountId: string): boolean {
  const local = storage()
  const session = sessionStorageSafe()
  const hasLocal = typeof localStorage !== 'undefined'
  const hasSession = typeof sessionStorage !== 'undefined'
  if ((hasLocal && !local) || (hasSession && !session)) return false
  if (!local && !session) return true
  const part = encodeURIComponent(accountId)
  const keys = accountId ? [
    LEGACY_PROFILE_KEY, LEGACY_TOKEN_KEY,
    `${PROFILE_PREFIX}${part}`, `${TOKEN_PREFIX}${part}`,
  ] : [LEGACY_PROFILE_KEY, LEGACY_TOKEN_KEY]
  try {
    for (const store of [local, session]) {
      if (!store) continue
      for (const key of keys) store.removeItem(key)
    }
    return [local, session].every(store => !store || keys.every(key => store.getItem(key) === null))
  } catch {
    return false
  }
}
