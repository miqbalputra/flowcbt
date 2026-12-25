// API client — Bearer JWT + scope-aware auto refresh (PRD FR-1.6).
//
// Staf dan siswa memakai credential yang berbeda. Refresh staf memakai cookie
// httpOnly, dengan token legacy ber-binding akun hanya sebagai fallback body;
// refresh siswa memakai coordinator dan token terpisah. Respons API tetap dikembalikan apa adanya
// agar pemanggil staf yang sudah ada tetap kompatibel; klien siswa men-normal-
// kan envelope flat/{data} di student-api.ts.
import { backoffDelay } from '@/siswa/lib/offline-utils'
import type { StudentSessionBinding } from '@/siswa/lib/remediation-utils'
import {
  STAFF_SESSION_STORAGE_KEY, staffSessionGeneration, withStaffSessionLock,
  type StaffGenerationSnapshot,
} from './staffSession'
import { logoutRequestWithAllCredentials, normalizeLogoutError, shouldRetryLogout, type LogoutResult } from './logout'

export const API_BASE = import.meta.env.VITE_API_URL || '/api/v1'
const BASE = API_BASE

export type AuthScope = 'staff' | 'student'
export type StudentRequestBinding = StudentSessionBinding & { authNonce?: string }
export type RequestSessionBinding = StaffGenerationSnapshot | StudentRequestBinding
export type ApiError = { status: number; code: string; message: string; details?: unknown }

function isStudentRequestBinding(value: RequestSessionBinding | null | undefined): value is StudentRequestBinding {
  return Boolean(value && 'scope' in value && value.scope === 'student')
}

const STAFF_ACCESS_KEY = 'flowcbt.staff.access'
const STAFF_REFRESH_KEY = 'flowcbt.staff.refresh'
const STAFF_REFRESH_ACCOUNT_KEY = 'flowcbt.staff.refresh.account'
const LEGACY_STAFF_REFRESH_ACCOUNT_KEY = 'flowcbt.legacy.staff.refresh.account'
const STUDENT_ACCESS_KEY = 'flowcbt.student.access'
const STUDENT_REFRESH_KEY = 'flowcbt.student.refresh'
const STUDENT_ACCOUNT_KEY = 'flowcbt.student.account'
const LEGACY_ACCESS_KEY = 'flowcbt.access'
const LEGACY_REFRESH_KEY = 'flowcbt.refresh'
const AUTH_SCOPE_KEY = 'flowcbt.auth.scope'

function storage(): Storage | null {
  try { return typeof localStorage === 'undefined' ? null : localStorage } catch { return null }
}
function read(key: string): string {
  try { return storage()?.getItem(key) || '' } catch { return '' }
}
function write(key: string, value: string): void {
  try {
    if (value) storage()?.setItem(key, value)
    else storage()?.removeItem(key)
  } catch { /* storage can be blocked; the in-memory request still works */ }
}
function remove(key: string): void {
  try { storage()?.removeItem(key) } catch { /* ignore */ }
}
function pathName(): string {
  try { return typeof location === 'undefined' ? '' : location.pathname } catch { return '' }
}

export function inferAuthScope(path = ''): AuthScope {
  const clean = path.split('?')[0]
  if (clean.startsWith('/student/')) return 'student'
  if (clean.startsWith('/auth/')) return 'staff'
  return pathName().startsWith('/s/') ? 'student' : 'staff'
}

function tokenPayload(token: string): Record<string, unknown> | null {
  const part = token.split('.')[1]
  if (!part) return null
  try {
    const normalized = part.replace(/-/g, '+').replace(/_/g, '/')
    const padded = normalized + '='.repeat((4 - normalized.length % 4) % 4)
    const binary = atob(padded)
    const bytes = Uint8Array.from(binary, c => c.charCodeAt(0))
    const value = JSON.parse(new TextDecoder().decode(bytes)) as unknown
    return value && typeof value === 'object' ? value as Record<string, unknown> : null
  } catch {
    return null
  }
}

export function tokenAuthScope(token: string): AuthScope | null {
  const p = tokenPayload(token)
  if (!p) return null
  if (p.typ === 'student' || p.role === 'student') return 'student'
  if (p.typ === 'staff' || ['owner', 'teacher', 'superadmin'].includes(String(p.role ?? ''))) return 'staff'
  return null
}

/** Read the student id from a JWT without treating the JWT as a trust boundary.
 * It is only a local partition key; the server remains the authority. */
export function accountIdFromToken(token: string): string {
  const p = tokenPayload(token)
  if (!p || (tokenAuthScope(token) && tokenAuthScope(token) !== 'student')) return ''
  const id = p.sid ?? p.sub ?? p.user_id
  return typeof id === 'string' ? id : ''
}

function legacyTokenFor(scope: AuthScope): string {
  const token = read(LEGACY_ACCESS_KEY)
  if (!token) return ''
  const actual = tokenAuthScope(token)
  if (actual) return actual === scope ? token : ''
  // Tokens issued by older versions did not always have typ/role readable by
  // this client. The recorded scope/path is the safest backwards-compatible
  // fallback; a token explicitly belonging to the other scope is never used.
  const recorded = read(AUTH_SCOPE_KEY)
  return (recorded ? recorded === scope : inferAuthScope() === scope) ? token : ''
}

function readAccess(scope: AuthScope): string {
  return read(scope === 'student' ? STUDENT_ACCESS_KEY : STAFF_ACCESS_KEY) || legacyTokenFor(scope)
}

export function getAccessToken(scope: AuthScope = inferAuthScope()): string {
  return readAccess(scope)
}

function staffAccountIdFromToken(token: string): string {
  const payload = tokenPayload(token)
  return typeof payload?.sub === 'string' ? payload.sub : ''
}

export function getStaffGeneration(): StaffGenerationSnapshot {
  return staffSessionGeneration.capture(staffAccountIdFromToken(getAccessToken('staff')))
}

function sessionSuperseded(): ApiError {
  return { status: 409, code: 'SESSION_SUPERSEDED', message: 'Sesi telah diganti oleh login yang lebih baru.' }
}

/** Generation dan akun pada token harus sama-sama masih milik pemulai. */
function staffSnapshotMatchesToken(snapshot: StaffGenerationSnapshot): boolean {
  if (!staffSessionGeneration.isCurrent(snapshot)) return false
  const tokenAccount = staffAccountIdFromToken(readAccess('staff'))
  return !tokenAccount || tokenAccount === snapshot.accountId
}

function legacyStaffRefreshOwner(): AuthScope | null {
  const scope = tokenAuthScope(read(LEGACY_ACCESS_KEY)) || read(AUTH_SCOPE_KEY)
  return scope === 'staff' || scope === 'student' ? scope : null
}

function legacyStaffRefreshAccount(): string {
  return read(LEGACY_STAFF_REFRESH_ACCOUNT_KEY).trim() || staffAccountIdFromToken(read(LEGACY_ACCESS_KEY))
}

export function getRefreshToken(scope: AuthScope = inferAuthScope()): string {
  if (scope === 'staff') {
    const currentAccount = staffAccountIdFromToken(getAccessToken('staff')) || staffSessionGeneration.current().accountId
    if (!currentAccount) return ''
    const dedicated = read(STAFF_REFRESH_KEY)
    if (dedicated) {
      // Token tanpa binding atau milik akun lain tidak pernah dikirim.
      return read(STAFF_REFRESH_ACCOUNT_KEY) === currentAccount ? dedicated : ''
    }
    const legacy = read(LEGACY_REFRESH_KEY)
    if (!legacy || legacyStaffRefreshOwner() !== 'staff') return ''
    const legacyAccount = legacyStaffRefreshAccount()
    if (!legacyAccount || legacyAccount !== currentAccount) return ''
    // Read path tidak boleh memigrasi/menulis token: storage event tab lama dapat
    // otherwise menimpa dedicated token pemenang setelah commit tab lain. Refresh/
    // logout yang memegang lock memakai fallback ini lalu membersihkan legacy pada
    // commit yang ter-binding akun. Cookie httpOnly tetap credential utama.
    return legacy
  }
  const current = read(STUDENT_REFRESH_KEY)
  if (current) return current
  const legacy = read(LEGACY_REFRESH_KEY)
  if (!legacy) return ''
  const owner = tokenAuthScope(read(LEGACY_ACCESS_KEY)) || read(AUTH_SCOPE_KEY)
  const currentAccount = getStudentAccountId()
  const legacyAccount = getLegacyStudentAccountId()
  // Legacy siswa juga wajib ter-binding akun. Jangan menebak pemilik dari path
  // aktif dan jangan menulis hasil migrasi pada read/storage-event path.
  if ((owner === 'student' || !owner) && currentAccount && legacyAccount &&
    currentAccount === legacyAccount) return legacy
  return ''
}

export type StaffTabBinding = StaffGenerationSnapshot & { accessToken: string }
let staffTabBinding: StaffTabBinding | null = null

/** Capture hanya pada boot atau commit lokal tab ini. Jangan panggil dari click
 * handler/effect untuk "menyegarkan" binding dari localStorage milik tab lain. */
export function captureStaffTabBinding(): StaffTabBinding {
  const snapshot = getStaffGeneration()
  staffTabBinding = { ...snapshot, accessToken: getAccessToken('staff') }
  return { ...staffTabBinding }
}

export function getStaffTabBinding(): StaffTabBinding {
  if (!staffTabBinding) throw new Error('Binding tab staf belum diinisialisasi.')
  return { ...staffTabBinding }
}

function staffExpectedBindingMatches(snapshot: StaffGenerationSnapshot): boolean {
  if (!staffSnapshotMatchesToken(snapshot)) return false
  if ('accessToken' in snapshot && typeof snapshot.accessToken === 'string') {
    return getAccessToken('staff') === snapshot.accessToken
  }
  return true
}

export function isStaffTabBindingCurrent(snapshot: StaffGenerationSnapshot): boolean {
  return staffExpectedBindingMatches(snapshot)
}

// Modul dievaluasi sekali per JavaScript tab. Tab lain mempunyai variabel
// sendiri dan tidak dapat mengganti snapshot ini melalui storage event.
captureStaffTabBinding()

export function getStudentAccountId(): string {
  const saved = read(STUDENT_ACCOUNT_KEY)
  if (saved) return saved
  return accountIdFromToken(read(STUDENT_ACCESS_KEY) || legacyTokenFor('student'))
}

/** Account proven by the pre-partition legacy access token. Used only to
 * migrate that account's old offline DB; a different account never inherits it. */
export function getLegacyStudentAccountId(): string {
  const token = read(LEGACY_ACCESS_KEY)
  const scope = tokenAuthScope(token) || read(AUTH_SCOPE_KEY)
  return scope === 'student' ? accountIdFromToken(token) : ''
}

export function setStudentAccount(accountId: string): void {
  write(STUDENT_ACCOUNT_KEY, accountId.trim())
}

export function clearStudentAccount(): void {
  remove(STUDENT_ACCOUNT_KEY)
}

/** The optional third argument preserves the old two-argument staff call while
 * allowing the student client to select its partition explicitly. Staff writers
 * yang berada di bawah Web Lock juga mengisi expectedGeneration. */
export function setTokens(
  access: string,
  refresh = '',
  scope: AuthScope = inferAuthScope(),
  expectedGeneration?: StaffGenerationSnapshot | null,
): void {
  if (scope === 'staff') {
    if (expectedGeneration && !staffExpectedBindingMatches(expectedGeneration)) throw sessionSuperseded()
    const nextAccount = staffAccountIdFromToken(access)
    const legacyOwner = legacyStaffRefreshOwner()
    const legacyAccount = legacyStaffRefreshAccount()
    write(STAFF_ACCESS_KEY, access)
    if (refresh) {
      write(STAFF_REFRESH_KEY, refresh)
      write(STAFF_REFRESH_ACCOUNT_KEY, nextAccount)
    } else {
      // Commit login/refresh yang sah menggantikan token dedicated lama. Response
      // stale tidak sampai sini karena expectedGeneration diperiksa di atas.
      remove(STAFF_REFRESH_KEY)
      remove(STAFF_REFRESH_ACCOUNT_KEY)
    }
    // Salinan legacy hanya dibersihkan bila scope dan akun pemiliknya cocok.
    if (nextAccount && legacyOwner === 'staff' && legacyAccount === nextAccount) {
      remove(LEGACY_REFRESH_KEY)
      remove(LEGACY_STAFF_REFRESH_ACCOUNT_KEY)
    }
    write(LEGACY_ACCESS_KEY, access)
    write(AUTH_SCOPE_KEY, 'staff')
    staffSessionGeneration.advance(nextAccount)
    // Login/token baru tidak boleh mewarisi promise refresh milik sesi lama.
    refreshing.staff = null
    captureStaffTabBinding()
    return
  }
  const preserveStaffLegacy = legacyStaffRefreshOwner() === 'staff' && Boolean(read(LEGACY_REFRESH_KEY))
  write(STUDENT_ACCESS_KEY, access)
  write(STUDENT_REFRESH_KEY, refresh)
  write(LEGACY_ACCESS_KEY, access)
  if (!preserveStaffLegacy) remove(LEGACY_REFRESH_KEY)
  write(AUTH_SCOPE_KEY, 'student')
}

/** Clear only the selected scope by default. Calling without a scope retains
 * the old "clear everything" behavior for explicit shared-device logout. */
export function clearTokens(
  scope?: AuthScope,
  expectedGeneration?: StaffGenerationSnapshot | null,
  advanceGeneration = true,
): void {
  if (!scope) {
    if (expectedGeneration && !staffExpectedBindingMatches(expectedGeneration)) return
    staffSessionGeneration.advance('')
    refreshing.staff = null
    const account = getStudentAccountId()
    for (const key of [
      STAFF_ACCESS_KEY, STAFF_REFRESH_KEY, STAFF_REFRESH_ACCOUNT_KEY,
      STUDENT_ACCESS_KEY, STUDENT_REFRESH_KEY, LEGACY_ACCESS_KEY, LEGACY_REFRESH_KEY,
      LEGACY_STAFF_REFRESH_ACCOUNT_KEY, AUTH_SCOPE_KEY, STUDENT_ACCOUNT_KEY,
    ]) remove(key)
    // Preserve the account key just long enough for asynchronous partition
    // cleanup, then remove it as well.
    if (account) setStudentAccount(account)
    void runSessionCleanup('student', 'logout').finally(() => clearStudentAccount())
    void runSessionCleanup('staff', 'logout')
    return
  }
  if (scope === 'staff') {
    if (expectedGeneration && !staffExpectedBindingMatches(expectedGeneration)) return
    const account = expectedGeneration?.accountId || staffAccountIdFromToken(readAccess('staff')) || staffSessionGeneration.current().accountId
    const legacyOwner = legacyStaffRefreshOwner()
    const legacyAccount = legacyStaffRefreshAccount()
    const dedicatedAccount = read(STAFF_REFRESH_ACCOUNT_KEY)
    const preserveStudentLegacy = legacyOwner === 'student' || (!legacyOwner && read(AUTH_SCOPE_KEY) === 'student')
    remove(STAFF_ACCESS_KEY)
    // Binding yang berbeda menandakan token pemenang/account lain: jangan hapus.
    if (account && dedicatedAccount === account) {
      remove(STAFF_REFRESH_KEY)
      remove(STAFF_REFRESH_ACCOUNT_KEY)
    }
    if (account && legacyOwner === 'staff' && legacyAccount === account) {
      remove(LEGACY_REFRESH_KEY)
      remove(LEGACY_STAFF_REFRESH_ACCOUNT_KEY)
    }
    if (!preserveStudentLegacy) {
      remove(LEGACY_ACCESS_KEY)
      remove(AUTH_SCOPE_KEY)
      // Refresh tanpa binding akun sengaja dipertahankan (fail-closed), bukan
      // ditebak sebagai milik sesi yang sedang logout.
      if (!read(LEGACY_REFRESH_KEY)) remove(LEGACY_STAFF_REFRESH_ACCOUNT_KEY)
    }
    if (advanceGeneration) staffSessionGeneration.advance('')
    refreshing.staff = null
    return
  }
  const legacyScope = tokenAuthScope(read(LEGACY_ACCESS_KEY))
  const preserveStaffLegacy = legacyScope ? legacyScope === 'staff' : read(AUTH_SCOPE_KEY) === 'staff'
  remove(STUDENT_ACCESS_KEY)
  remove(STUDENT_REFRESH_KEY)
  if (!preserveStaffLegacy) {
    remove(LEGACY_ACCESS_KEY)
    remove(LEGACY_REFRESH_KEY)
    remove(LEGACY_STAFF_REFRESH_ACCOUNT_KEY)
    remove(AUTH_SCOPE_KEY)
  }
}

/** Strict student credential removal for explicit shared-device logout. The
 * operation is bound to the complete caller snapshot and rolls back partial
 * removals when storage fails, so retry keeps the same immutable binding.
 * Staff-owned legacy credentials and every student IndexedDB partition are
 * deliberately outside this helper. */
export function clearStudentCredentialsStrict(captured: StudentSessionBinding): void {
  const store = storage()
  if (!store) throw new Error('Penyimpanan lokal tidak tersedia; credential siswa tidak dapat dibersihkan.')
  if (getStudentAccountId() !== captured.account ||
    getAccessToken('student') !== captured.accessToken ||
    getRefreshToken('student') !== captured.refreshToken) {
    throw sessionSuperseded()
  }

  const preserveStaffLegacy = (() => {
    const legacyScope = tokenAuthScope(read(LEGACY_ACCESS_KEY))
    return legacyScope ? legacyScope === 'staff' : read(AUTH_SCOPE_KEY) === 'staff'
  })()
  const touched = [STUDENT_ACCESS_KEY, STUDENT_REFRESH_KEY, STUDENT_ACCOUNT_KEY]
  if (!preserveStaffLegacy) {
    touched.push(LEGACY_ACCESS_KEY, LEGACY_REFRESH_KEY, LEGACY_STAFF_REFRESH_ACCOUNT_KEY, AUTH_SCOPE_KEY)
  }
  const watched = [...new Set([
    ...touched, LEGACY_ACCESS_KEY, LEGACY_REFRESH_KEY,
    LEGACY_STAFF_REFRESH_ACCOUNT_KEY, AUTH_SCOPE_KEY,
  ])]
  const previous = new Map(watched.map(key => [key, store.getItem(key)]))
  const generationKey = 'flowcbt.student.generation'
  const expectedCleanupGeneration = String(captured.generation + 1)

  try {
    for (const key of touched) store.removeItem(key)
    for (const key of watched) {
      const expected = touched.includes(key) ? null : previous.get(key) ?? null
      if (store.getItem(key) !== expected) {
        throw new Error(`Readback credential siswa gagal pada ${key}.`)
      }
    }
  } catch (cause) {
    // Jangan mengembalikan token bila tab lain sudah commit generation baru.
    if (store.getItem(generationKey) !== expectedCleanupGeneration) throw sessionSuperseded()
    let restoreFailed = false
    for (const key of touched) {
      try {
        const value = previous.get(key) ?? null
        if (value === null) store.removeItem(key)
        else store.setItem(key, value)
        if (store.getItem(key) !== value) restoreFailed = true
      } catch {
        restoreFailed = true
      }
    }
    const detail = cause instanceof Error ? cause.message : String(cause)
    throw new Error(restoreFailed
      ? `Credential sesi lokal masih tersisa dan rollback gagal: ${detail}`
      : `Credential sesi lokal masih tersisa setelah cleanup; snapshot lokal dipulihkan untuk retry: ${detail}`)
  }
}

export type SessionCleanupReason = 'logout' | 'session-expired'
export type SessionCleanup = (scope: AuthScope, reason: SessionCleanupReason) => void | Promise<void>
const cleanupHandlers = new Set<SessionCleanup>()

export function registerSessionCleanup(cb: SessionCleanup): () => void {
  cleanupHandlers.add(cb)
  return () => cleanupHandlers.delete(cb)
}

export async function runSessionCleanup(
  scope: AuthScope,
  reason: SessionCleanupReason = 'logout',
  strict = false,
): Promise<void> {
  await Promise.all([...cleanupHandlers].map(async cb => {
    if (strict) {
      await cb(scope, reason)
      return
    }
    try { await cb(scope, reason) } catch { /* kompatibilitas redirect non-explicit */ }
  }))
}

const refreshing: { staff: Promise<string> | null } = { staff: null }

function envelope<T>(value: unknown): T {
  if (value && typeof value === 'object' && 'data' in (value as Record<string, unknown>)) {
    return ((value as Record<string, unknown>).data ?? null) as T
  }
  return value as T
}

export async function responseError(res: Response): Promise<ApiError> {
  try {
    const j = await res.json() as Record<string, unknown>
    const nested = j.data && typeof j.data === 'object' ? j.data as Record<string, unknown> : {}
    return {
      status: res.status,
      code: String(j.code ?? nested.code ?? 'ERROR'),
      message: String(j.message ?? nested.message ?? `Kesalahan ${res.status}`),
      details: j.details ?? nested.details,
    }
  } catch {
    return { status: res.status, code: 'ERROR', message: `Kesalahan ${res.status}` }
  }
}

/** Refresh staf diserialisasi lintas tab sampai cookie/token selesai dirotasi. */
async function refreshStaffSession(expectedGeneration?: StaffGenerationSnapshot | null): Promise<string> {
  const existing = refreshing.staff
  if (existing) return existing
  const requested = expectedGeneration ?? getStaffTabBinding()
  const promise = (async () => await withStaffSessionLock(async () => {
    // Tab yang menunggu rotasi tab lain tidak perlu memutar cookie kedua kali.
    // Adoption hanya untuk SATU generation pada AKUN SAMA: login commit menaikkan
    // generation dua kali (clear+set), dan akun berbeda tidak pernah dipakai untuk
    // replay request lama (mencegah confused-deputy lintas akun).
    if (!staffExpectedBindingMatches(requested)) {
      const current = staffSessionGeneration.current()
      const winner = getAccessToken('staff')
      const winnerAccount = staffAccountIdFromToken(winner)
      if (winner && requested.accountId && current.accountId === requested.accountId &&
          winnerAccount === requested.accountId && current.generation === requested.generation + 1) {
        // Adoption adalah commit rotasi yang sah pada account+generation berikutnya.
        // Tanpa capture ini tab yang menunggu tetap memakai binding/token lama pada
        // replay berikutnya dan keliru menganggap dirinya stale.
        captureStaffTabBinding()
        return winner
      }
      throw sessionSuperseded()
    }
    const started = requested
    const rt = getRefreshToken('staff')
    const res = await fetch(`${BASE}/auth/refresh`, {
      method: 'POST',
      headers: {
        Accept: 'application/json',
        ...(rt ? { 'Content-Type': 'application/json' } : {}),
      },
      // JS tidak dapat memeriksa cookie httpOnly. Kirim hanya token legacy yang
      // terbukti milik akun ini; server wajib cookie-first, body sebagai fallback.
      body: rt ? JSON.stringify({ refresh_token: rt }) : undefined,
      credentials: 'same-origin',
    })
    // Respons lama tidak boleh membersihkan atau menimpa sesi yang baru login.
    if (!staffExpectedBindingMatches(started)) throw sessionSuperseded()
    if (!res.ok) {
      const error = await responseError(res)
      if (!staffExpectedBindingMatches(started)) throw sessionSuperseded()
      if (res.status === 400 && error.code === 'REFRESH_REQUIRED') {
        await endStaffSessionLocked(started, true, 'session-expired')
      }
      throw error
    }
    const payload = envelope<Record<string, unknown>>(await res.json())
    if (!staffExpectedBindingMatches(started)) throw sessionSuperseded()
    const access = typeof payload?.access_token === 'string' ? payload.access_token : ''
    if (!access) throw { status: res.status, code: 'BAD_RESPONSE', message: 'Balasan refresh tidak valid' } as ApiError
    const nextAccount = staffAccountIdFromToken(access)
    if (started.accountId && nextAccount && started.accountId !== nextAccount) {
      if (staffExpectedBindingMatches(started)) await endStaffSessionLocked(started, true, 'session-expired')
      throw { status: 409, code: 'ACCOUNT_CHANGED', message: 'Akun staf berubah — silakan masuk kembali.' } as ApiError
    }
    if (!staffExpectedBindingMatches(started)) throw sessionSuperseded()
    // setTokens menaikkan generation sekali dan memverifikasi snapshot lagi.
    setTokens(access, '', 'staff', started)
    return access
  }))()
  refreshing.staff = promise
  try { return await promise } finally {
    if (refreshing.staff === promise) refreshing.staff = null
  }
}

/** Refresh one scope, with one in-flight request per independent coordinator. */
export async function refreshSession(
  scope: AuthScope = inferAuthScope(),
  expectedGeneration?: RequestSessionBinding | null,
): Promise<string> {
  if (scope === 'staff') {
    if (isStudentRequestBinding(expectedGeneration)) throw sessionSuperseded()
    return await refreshStaffSession(expectedGeneration)
  }
  if (expectedGeneration && !isStudentRequestBinding(expectedGeneration)) throw sessionSuperseded()
  // Binding caller dipertahankan melintasi dynamic import dan lock. Tanpa binding
  // eksplisit, capture dilakukan sekali pada coordinator saat fungsi dipanggil.
  const { refreshStudentSession, getStudentTabBinding } = await import('@/siswa/lib/session')
  try {
    return await refreshStudentSession(expectedGeneration ?? getStudentTabBinding())
  } catch (error) {
    if ((error as ApiError | null)?.code === 'STALE_SESSION') throw sessionSuperseded()
    throw error
  }
}

function isRefreshExcluded(path: string): boolean {
  const p = path.split('?')[0]
  return [
    '/auth/login', '/auth/register', '/auth/refresh', '/auth/logout',
    '/auth/verify-email', '/auth/forgot-password', '/auth/reset-password',
    '/student/auth/login', '/student/auth/guest',
    '/student/auth/refresh', '/student/auth/logout',
  ].includes(p)
}

function isPublicAuthPath(path: string): boolean {
  const p = path.split('?')[0]
  return isRefreshExcluded(p) && !p.endsWith('/logout')
}

function isLogoutPath(path: string): boolean {
  const p = path.split('?')[0]
  return p === '/auth/logout' || p === '/student/auth/logout'
}

function redirectFor(scope: AuthScope): void {
  try {
    if (typeof location === 'undefined') return
    const target = scope === 'student' ? '/s/login' : '/login'
    if (location.pathname !== target) location.assign(target)
  } catch { /* non-browser test environment */ }
}

async function endStaffSessionLocked(
  expected: StaffGenerationSnapshot,
  redirect: boolean,
  reason: SessionCleanupReason,
): Promise<boolean> {
  if (!staffExpectedBindingMatches(expected)) return false
  clearTokens('staff', expected)
  const cleared = staffSessionGeneration.current()
  await runSessionCleanup('staff', reason)
  // Cleanup async tidak boleh menavigasi/menimpa sesi yang masuk di tengah await.
  if (!staffSessionGeneration.isCurrent(cleared)) return false
  if (redirect) redirectFor('staff')
  return true
}

async function endSession(
  scope: AuthScope,
  redirect = true,
  expectedGeneration?: RequestSessionBinding | null,
): Promise<boolean> {
  if (scope === 'staff') {
    if (isStudentRequestBinding(expectedGeneration)) return false
    const expected = expectedGeneration ?? getStaffTabBinding()
    return await withStaffSessionLock(async () => await endStaffSessionLocked(expected, redirect, 'session-expired'))
  }
  if (expectedGeneration && !isStudentRequestBinding(expectedGeneration)) throw sessionSuperseded()
  const {
    expireStudentSession, getStudentTabBinding, getStudentAuthNonce,
  } = await import('@/siswa/lib/session')
  const expected = expectedGeneration ?? getStudentTabBinding()
  const authNonce = typeof expected.authNonce === 'string'
    ? expected.authNonce
    : getStudentAuthNonce()
  const applied = await expireStudentSession(expected, authNonce)
  if (applied && redirect) redirectFor(scope)
  return applied
}

// Kept for callers that used the old internal behaviour through a 401. The
// explicit student logout below additionally calls the server endpoint.
async function logoutBersih(scope: AuthScope, expectedGeneration?: RequestSessionBinding | null): Promise<boolean> {
  return await endSession(scope, true, expectedGeneration)
}

/** Dipakai helper blob agar cleanup 401/refresh melewati guard generation yang sama. */
export async function expireSession(
  scope: AuthScope,
  expectedGeneration?: RequestSessionBinding | null,
): Promise<boolean> {
  return await endSession(scope, true, expectedGeneration)
}

/** Clear staf lokal melalui lock yang sama dengan login/refresh/logout server. */
export async function clearStaffSession(
  expectedGeneration?: StaffGenerationSnapshot | null,
  redirect = false,
): Promise<boolean> {
  const expected = expectedGeneration ?? getStaffTabBinding()
  return await withStaffSessionLock(async () => await endStaffSessionLocked(expected, redirect, 'logout'))
}

async function commitStaffLoginLocked(
  access: string,
  refresh: string,
  expectedGeneration: StaffGenerationSnapshot,
): Promise<StaffGenerationSnapshot> {
  if (!staffExpectedBindingMatches(expectedGeneration)) throw sessionSuperseded()
  clearTokens('staff', expectedGeneration)
  const cleared = staffSessionGeneration.current()
  await runSessionCleanup('staff', 'logout')
  if (!staffSessionGeneration.isCurrent(cleared)) throw sessionSuperseded()
  setTokens(access, refresh, 'staff', cleared)
  return staffSessionGeneration.current()
}

/** Commit login hanya jika sesi pemulai request masih aktif setelah cleanup. */
export async function commitStaffLogin(
  access: string,
  refresh: string,
  expectedGeneration: StaffGenerationSnapshot,
): Promise<StaffGenerationSnapshot> {
  return await withStaffSessionLock(async () =>
    await commitStaffLoginLocked(access, refresh, expectedGeneration))
}

export type StaffAuthCommit = (access: string, refresh: string) => Promise<StaffGenerationSnapshot>

/** Menjalankan fetch login/2FA SAMPAI commit dalam lock yang sama dengan logout.
 * Mixed-version deploy tetap coordinated gate: client lama yang fetch di luar
 * lock harus drained dan dibuktikan old/new E2E sebelum rolling deploy diklaim aman. */
export async function runStaffAuth<T>(
  expectedGeneration: StaffGenerationSnapshot,
  operation: (context: { commit: StaffAuthCommit }) => Promise<T>,
): Promise<T> {
  return await withStaffSessionLock(async () => {
    // Recheck dilakukan setelah lock diperoleh dan sebelum operation/fetch.
    if (!staffExpectedBindingMatches(expectedGeneration)) throw sessionSuperseded()
    let committed = false
    const result = await operation({
      commit: async (access, refresh) => {
        const binding = await commitStaffLoginLocked(access, refresh, expectedGeneration)
        committed = true
        return binding
      },
    })
    // Respons requires_2fa tidak boleh memajukan UI bila generation berubah.
    if (!committed && !staffExpectedBindingMatches(expectedGeneration)) throw sessionSuperseded()
    return result
  })
}

export type StaffLogoutCredential = {
  refreshToken: string
  accessToken?: string
  sessionBinding?: StaffGenerationSnapshot
}

export async function staffLogoutRequest(credential: StaffLogoutCredential): Promise<unknown> {
  return await logoutRequestWithAllCredentials(credential, init => api('/auth/logout', {
    method: 'POST',
    scope: 'staff',
    refresh: false,
    redirectOnUnauthorized: false,
    sessionBinding: credential.sessionBinding ?? getStaffTabBinding(),
    ...init,
  }))
}

const STAFF_CREDENTIAL_KEYS = [
  STAFF_ACCESS_KEY, STAFF_REFRESH_KEY, STAFF_REFRESH_ACCOUNT_KEY,
  LEGACY_ACCESS_KEY, LEGACY_REFRESH_KEY, LEGACY_STAFF_REFRESH_ACCOUNT_KEY, AUTH_SCOPE_KEY,
] as const

type StaffCredentialSnapshot = Map<string, string | null>

function readStaffGenerationStrict(): StaffGenerationSnapshot {
  const store = storage()
  if (!store) throw new Error('Penyimpanan generation staf tidak tersedia.')
  const raw = store.getItem(STAFF_SESSION_STORAGE_KEY)
  if (!raw) throw new Error('Generation staf tidak dapat diverifikasi.')
  const value = JSON.parse(raw) as Record<string, unknown>
  if (value.version !== 1 || typeof value.accountId !== 'string' ||
    typeof value.generation !== 'number' || !Number.isSafeInteger(value.generation) || value.generation < 0) {
    throw new Error('Generation staf tidak valid.')
  }
  return { generation: value.generation, accountId: value.accountId }
}

function writeStaffGenerationStrict(snapshot: StaffGenerationSnapshot): void {
  const store = storage()
  if (!store) throw new Error('Penyimpanan generation staf tidak tersedia.')
  store.setItem(STAFF_SESSION_STORAGE_KEY, JSON.stringify({ version: 1, ...snapshot }))
  const verified = readStaffGenerationStrict()
  staffSessionGeneration.current()
  if (verified.generation !== snapshot.generation || verified.accountId !== snapshot.accountId ||
    !staffSessionGeneration.isCurrent(snapshot)) {
    throw new Error('Readback generation staf gagal.')
  }
}

function sameStaffGeneration(a: StaffGenerationSnapshot, b: StaffGenerationSnapshot): boolean {
  return a.generation === b.generation && a.accountId === b.accountId
}

function snapshotStaffCredentials(): StaffCredentialSnapshot {
  const store = storage()
  if (!store) throw new Error('Penyimpanan credential staf tidak tersedia.')
  return new Map(STAFF_CREDENTIAL_KEYS.map(key => [key, store.getItem(key)]))
}

function restoreStaffCredentials(snapshot: StaffCredentialSnapshot): void {
  const store = storage()
  if (!store) throw new Error('Penyimpanan credential staf tidak tersedia.')
  // Nilai baru yang bukan hasil penghapusan parsial milik cleanup ini adalah
  // pemenang lain; jangan ditimpa oleh rollback.
  for (const [key, previous] of snapshot) {
    const current = store.getItem(key)
    if (current !== null && current !== previous) throw sessionSuperseded()
  }
  for (const [key, previous] of snapshot) {
    if (previous === null) store.removeItem(key)
    else store.setItem(key, previous)
  }
  for (const [key, previous] of snapshot) {
    if (store.getItem(key) !== previous) throw new Error(`Rollback credential staf gagal pada ${key}.`)
  }
}

function staffCredentialReadbackError(): string {
  const store = storage()
  if (!store) return 'Penyimpanan credential staf tidak dapat dibaca ulang.'
  const value = (key: string) => store.getItem(key) ?? ''
  const remaining: string[] = []
  if (value(STAFF_ACCESS_KEY)) remaining.push(STAFF_ACCESS_KEY)
  if (value(STAFF_REFRESH_KEY) || value(STAFF_REFRESH_ACCOUNT_KEY)) remaining.push(STAFF_REFRESH_KEY)
  const legacyAccess = value(LEGACY_ACCESS_KEY)
  const legacyScope = tokenAuthScope(legacyAccess) || value(AUTH_SCOPE_KEY)
  if (legacyAccess && legacyScope !== 'student') remaining.push(LEGACY_ACCESS_KEY)
  if (value(LEGACY_REFRESH_KEY) && legacyScope !== 'student') remaining.push(LEGACY_REFRESH_KEY)
  if (value(AUTH_SCOPE_KEY) === 'staff') remaining.push(AUTH_SCOPE_KEY)
  return remaining.length ? `Credential staf masih tersisa: ${[...new Set(remaining)].join(', ')}` : ''
}

/** Logout staff dengan credential captured sebelum await dan hasil yang eksplisit.
 * Error ambigu tidak menghapus credential kecuali forceLocal dipilih pengguna. */
export async function logoutStaffSession(
  expectedGeneration: StaffGenerationSnapshot,
  serverLogout: (credential: StaffLogoutCredential) => Promise<unknown>,
  afterCleanup?: (result: LogoutResult) => void,
  options: { forceLocal?: boolean } = {},
): Promise<LogoutResult> {
  return await withStaffSessionLock(async () => {
    if (!staffExpectedBindingMatches(expectedGeneration)) {
      return {
        status: 'stale', confirmed: false, applied: false, retryRequired: false,
        error: normalizeLogoutError({ status: 409, code: 'STALE_SESSION', message: 'Sesi staf telah diganti sebelum logout.' }),
      }
    }
    // Capture di dalam lock sebelum request. Cookie, body, dan access ter-binding
    // pada generation/account ini dikirim bersama agar tidak ada yang terabaikan.
    const refreshToken = getRefreshToken('staff')
    const accessToken = getAccessToken('staff')
    let confirmed = false
    let failure: ReturnType<typeof normalizeLogoutError> | undefined
    try {
      await serverLogout({ refreshToken, accessToken, sessionBinding: expectedGeneration })
      confirmed = true
    } catch (error) {
      failure = normalizeLogoutError(error)
    }
    if (!staffExpectedBindingMatches(expectedGeneration)) {
      return {
        status: 'stale', confirmed, applied: false, retryRequired: false,
        error: normalizeLogoutError({ status: 409, code: 'STALE_SESSION', message: 'Sesi staf berubah selama logout; cleanup lama dibatalkan.' }),
      }
    }
    if (!confirmed && !options.forceLocal) {
      return {
        status: 'unconfirmed', confirmed: false, applied: false,
        retryRequired: failure ? shouldRetryLogout(failure) : false,
        ...(failure ? { error: failure } : {}),
      }
    }

    let previous: StaffGenerationSnapshot
    let credentialSnapshot: StaffCredentialSnapshot
    try {
      previous = readStaffGenerationStrict()
      credentialSnapshot = snapshotStaffCredentials()
    } catch (error) {
      return {
        status: confirmed ? 'confirmed' : 'unconfirmed', confirmed,
        applied: false, retryRequired: true, dataMayRemain: true,
        cleanupError: normalizeLogoutError({
          status: 500, code: 'LOCAL_CLEANUP_FAILED',
          message: `Snapshot cleanup staf tidak dapat diverifikasi: ${error instanceof Error ? error.message : String(error)}`,
        }),
        ...(failure ? { error: failure } : {}),
      }
    }
    if (!sameStaffGeneration(previous, expectedGeneration)) {
      return {
        status: 'stale', confirmed, applied: false, retryRequired: false,
        error: normalizeLogoutError({ status: 409, code: 'STALE_SESSION', message: 'Generation persisten tidak sesuai binding logout.' }),
      }
    }
    const cleanupGeneration = { generation: previous.generation + 1, accountId: '' }
    let cleanupFailure: unknown = null
    let rollbackFailure: unknown = null
    try {
      // Tombstone lebih dulu mematikan response request lama. Seluruh issuance
      // staf lain menunggu Web Lock yang sama; generation persisten di-readback.
      writeStaffGenerationStrict(cleanupGeneration)
      await runSessionCleanup('staff', confirmed ? 'logout' : 'session-expired', true)
      if (!sameStaffGeneration(readStaffGenerationStrict(), cleanupGeneration)) {
        return {
          status: 'stale', confirmed, applied: false, retryRequired: false,
          error: normalizeLogoutError({ status: 409, code: 'STALE_SESSION', message: 'Sesi staf berubah selama cleanup; navigasi logout dibatalkan.' }),
        }
      }
      // Expected lama sengaja tidak dipakai di sini karena tombstone sudah aktif;
      // lock + readback cleanupGeneration di atas adalah guard penggantinya.
      clearTokens('staff', null, false)
      const remaining = staffCredentialReadbackError()
      if (remaining) throw new Error(remaining)
      if (!sameStaffGeneration(readStaffGenerationStrict(), cleanupGeneration)) {
        return {
          status: 'stale', confirmed, applied: false, retryRequired: false,
          error: normalizeLogoutError({ status: 409, code: 'STALE_SESSION', message: 'Sesi staf berubah sebelum readback akhir.' }),
        }
      }
    } catch (error) {
      cleanupFailure = error
      try {
        const currentGeneration = readStaffGenerationStrict()
        if (sameStaffGeneration(currentGeneration, previous)) {
          // Tombstone belum pernah ter-commit; credential juga belum disentuh.
        } else if (sameStaffGeneration(currentGeneration, cleanupGeneration)) {
          // Credential dipulihkan sebelum generation agar request lama tidak pernah
          // melihat binding valid dengan credential yang baru terhapus sebagian.
          restoreStaffCredentials(credentialSnapshot)
          writeStaffGenerationStrict(previous)
        } else {
          return {
            status: 'stale', confirmed, applied: false, retryRequired: false,
            error: normalizeLogoutError({ status: 409, code: 'STALE_SESSION', message: 'Sesi baru sudah commit; rollback cleanup lama dilarang.' }),
          }
        }
      } catch (rollbackError) {
        rollbackFailure = rollbackError
      }
    }
    if (cleanupFailure) {
      const reason = cleanupFailure instanceof Error ? cleanupFailure.message : String(cleanupFailure)
      const rollback = rollbackFailure
        ? ` Rollback juga gagal: ${rollbackFailure instanceof Error ? rollbackFailure.message : String(rollbackFailure)}`
        : ' Snapshot lokal dipulihkan; retry eksplisit memakai binding yang sama.'
      return {
        status: confirmed ? 'confirmed' : 'unconfirmed',
        confirmed,
        applied: false,
        retryRequired: !rollbackFailure,
        dataMayRemain: true,
        cleanupError: normalizeLogoutError({
          status: 500, code: 'LOCAL_CLEANUP_FAILED', message: `${reason}.${rollback}`,
        }),
        ...(failure ? { error: failure } : {}),
      }
    }
    const result: LogoutResult = {
      status: confirmed ? 'confirmed' : 'unconfirmed',
      confirmed,
      applied: true,
      retryRequired: false,
      ...(failure ? { error: failure } : {}),
    }
    afterCleanup?.(result)
    return result
  })
}

export type Opts = Omit<RequestInit, 'body'> & {
  body?: unknown
  raw?: boolean
  auth?: boolean
  timeoutMs?: number
  scope?: AuthScope
  /** Set false for logout/refresh calls to prevent a refresh loop. */
  refresh?: boolean
  redirectOnUnauthorized?: boolean
  retry?: boolean
  /** Binding immutable caller; diverifikasi sebelum fetch/retry dan setelah respons. */
  sessionBinding?: RequestSessionBinding
}

const sleep = (ms: number) => new Promise(resolve => setTimeout(resolve, ms))

function networkError(e: unknown): ApiError {
  const name = (e as { name?: string } | null)?.name
  if (name === 'AbortError') {
    return { status: 0, code: 'TIMEOUT', message: 'Koneksi lambat — periksa jaringan lalu coba lagi.' }
  }
  return { status: 0, code: 'NETWORK', message: 'Tidak ada koneksi — periksa internet lalu coba lagi.' }
}

export async function api<T = any>(path: string, opts: Opts = {}): Promise<T> {
  const {
    method = 'GET', body, headers = {}, timeoutMs = 20_000, raw = false,
    auth = true, scope: requestedScope, refresh = true,
    redirectOnUnauthorized = true, retry = true, signal: externalSignal,
    credentials = 'same-origin', sessionBinding, ...rest
  } = opts
  const scope = requestedScope ?? inferAuthScope(path)
  if (scope === 'staff' && isStudentRequestBinding(sessionBinding)) throw sessionSuperseded()
  if (scope === 'student' && sessionBinding && !isStudentRequestBinding(sessionBinding)) {
    throw sessionSuperseded()
  }
  const upperMethod = method.toUpperCase()
  const capturedSessionBinding = sessionBinding
  const publicAuth = isPublicAuthPath(path)
  // Logout boleh menyelesaikan parsing respons setelah account-switch, tetapi
  // coordinator tetap wajib recheck sebelum cleanup. Ini membedakan HTTP 200
  // yang sudah terjadi dari applied=true; tidak ada data respons dipakai Shell.
  const logoutResponse = isLogoutPath(path)
  const studentCoordinator = scope === 'student' && (!publicAuth || capturedSessionBinding)
    ? await import('@/siswa/lib/session')
    : null
  let staffBinding: StaffGenerationSnapshot | null = scope === 'staff' && (!publicAuth || capturedSessionBinding)
    ? (capturedSessionBinding && !isStudentRequestBinding(capturedSessionBinding)
      ? capturedSessionBinding
      : getStaffTabBinding())
    : null
  let studentBinding: StudentRequestBinding | null = scope === 'student' && studentCoordinator
    ? (capturedSessionBinding && isStudentRequestBinding(capturedSessionBinding)
      ? capturedSessionBinding
      : studentCoordinator.getStudentTabBinding())
    : null
  const studentAuthNonce = studentBinding && typeof studentBinding.authNonce === 'string'
    ? studentBinding.authNonce
    : studentCoordinator?.getStudentAuthNonce() ?? ''

  const assertCurrent = () => {
    if (staffBinding && !staffExpectedBindingMatches(staffBinding)) throw sessionSuperseded()
    if (studentCoordinator && studentBinding) {
      const latest = studentCoordinator.getStudentSessionSnapshot()
      if (latest.account !== studentBinding.account ||
        latest.generation !== studentBinding.generation ||
        latest.accessToken !== studentBinding.accessToken ||
        latest.refreshToken !== studentBinding.refreshToken ||
        studentCoordinator.getStudentAuthNonce() !== studentAuthNonce) {
        throw sessionSuperseded()
      }
    }
  }
  const requestBinding = (): RequestSessionBinding | null =>
    scope === 'staff' ? staffBinding : studentBinding
  const isSuperseded = (error: unknown) =>
    (error as ApiError | null)?.code === 'SESSION_SUPERSEDED'

  // capturedSessionBinding dibekukan sebelum dynamic import. Account-switch
  // selama import membuat assert ini gagal sebelum credential baru dipakai.
  assertCurrent()
  const doFetch = async (token: string | null): Promise<Response> => {
    assertCurrent()
    const h = new Headers(headers as HeadersInit)
    if (!h.has('Content-Type') && body !== undefined) h.set('Content-Type', 'application/json')
    if (h.has('Authorization') && !auth) h.delete('Authorization')
    if (auth && token && !h.has('Authorization')) h.set('Authorization', `Bearer ${token}`)
    if (sessionBinding && token && h.get('Authorization') !== `Bearer ${token}`) {
      throw sessionSuperseded()
    }
    const controller = new AbortController()
    const onExternalAbort = () => controller.abort()
    if (externalSignal) {
      if (externalSignal.aborted) controller.abort()
      else externalSignal.addEventListener('abort', onExternalAbort, { once: true })
    }
    const timer = setTimeout(() => controller.abort(), timeoutMs)
    try {
      const response = await fetch(`${BASE}${path}`, {
        method: upperMethod,
        headers: h,
        body: body !== undefined ? JSON.stringify(body) : undefined,
        signal: controller.signal,
        credentials,
        ...rest,
      })
      if (!logoutResponse) assertCurrent()
      return response
    } finally {
      clearTimeout(timer)
      externalSignal?.removeEventListener('abort', onExternalAbort)
    }
  }

  let token = auth
    ? staffBinding && 'accessToken' in staffBinding && typeof staffBinding.accessToken === 'string'
      ? staffBinding.accessToken
      : studentBinding?.accessToken ?? getAccessToken(scope)
    : ''
  let res: Response
  try {
    res = await doFetch(token || null)
  } catch (e) {
    if (isSuperseded(e)) throw e
    if (upperMethod === 'GET' && retry && !isPublicAuthPath(path)) {
      await sleep(Math.min(1500, backoffDelay(1)))
      assertCurrent()
      try { res = await doFetch(token || null) } catch (e2) {
        if (isSuperseded(e2)) throw e2
        throw networkError(e2)
      }
    } else throw networkError(e)
  }

  // /auth/me tetap dapat refresh bila caller tidak mematikan refresh. Binding
  // hasil refresh dibaca dari commit lokal, bukan current account tab lain.
  if (res.status === 401 && auth && refresh && !isRefreshExcluded(path)) {
    assertCurrent()
    try {
      if (scope === 'staff') {
        token = await refreshSession(scope, staffBinding)
        staffBinding = getStaffTabBinding()
      } else {
        const previous = studentBinding
        token = await refreshSession(scope, previous)
        const latest = studentCoordinator?.getStudentSessionSnapshot()
        if (!previous || !latest || latest.account !== previous.account ||
          latest.generation !== previous.generation || latest.accessToken !== token) {
          throw sessionSuperseded()
        }
        studentBinding = { ...latest, authNonce: studentAuthNonce }
      }
      res = await doFetch(token)
    } catch (e) {
      if (isSuperseded(e)) throw e
      const status = (e as ApiError)?.status ?? 0
      if (status === 401 || status === 403) {
        if (redirectOnUnauthorized) await logoutBersih(scope, requestBinding())
        throw { status: 401, code: 'SESSION_EXPIRED', message: 'Sesi berakhir — silakan masuk kembali.' } as ApiError
      }
      throw e
    }
  }

  if (!res.ok) {
    const err = await responseError(res)
    if (!logoutResponse) assertCurrent()
    if (res.status === 401 && redirectOnUnauthorized && !isPublicAuthPath(path)) {
      await logoutBersih(scope, requestBinding())
    }
    throw err
  }
  if (!logoutResponse) assertCurrent()
  if (raw) return res as T
  if (res.status === 204) return undefined as T
  try {
    const payload = await res.json() as T
    if (!logoutResponse) assertCurrent()
    return payload
  } catch (error) {
    if (isSuperseded(error)) throw error
    throw { status: res.status, code: 'BAD_RESPONSE', message: 'Balasan server tidak valid' } as ApiError
  }
}

export type StudentLogoutOptions = {
  forceLocal?: boolean
  expectedBinding?: StudentRequestBinding & { authNonce: string }
}

/** Legacy helper didelegasikan ke coordinator siswa agar header, body legacy,
 * Web Lock, dan status ambigu tidak mempunyai implementasi kedua. */
export async function logoutStudentWithResult(options: StudentLogoutOptions = {}): Promise<LogoutResult> {
  const { logoutStudentSession } = await import('@/siswa/lib/session')
  return await logoutStudentSession(options)
}

export async function logoutStudent(options: StudentLogoutOptions = {}): Promise<boolean> {
  const result = await logoutStudentWithResult(options)
  return result.confirmed && result.applied
}

export function onOnline(cb: () => void) {
  window.addEventListener('online', cb)
  return () => window.removeEventListener('online', cb)
}
