/** Generation-bound student session coordinator.
 *
 * api.ts is shared with staff and is intentionally not modified here. Student
 * requests disable its automatic refresh/redirect and use this wrapper instead.
 * Web Locks coordinate rotation/cleanup across tabs; storage is re-read before
 * every commit so stale responses cannot overwrite a newer account session.
 */
import {
  api, API_BASE, setTokens, clearTokens, clearStudentCredentialsStrict, getAccessToken, getRefreshToken,
  getStudentAccountId, setStudentAccount, clearStudentAccount,
  accountIdFromToken, getLegacyStudentAccountId,
  type Opts,
} from '@/lib/api'
import {
  prepareStudentAccount, resetStudentData, clearStudentCaches, clearStudentMediaCache,
} from '../db'
import {
  logoutRequestWithAllCredentials, normalizeLogoutError, shouldRetryLogout, type LogoutResult,
} from '@/lib/logout'
import { clearLocalProfile, clearRememberedExamToken, clearStudentIdentityStorage } from './util'
import {
  sameSessionBinding, sameSessionCleanupBinding, refreshDecision,
  type StudentSessionBinding,
} from './remediation-utils'
import {
  completeGuestIdempotency, cleanupGuestIdempotency, guestExamScopeFromStudent,
} from './guest-idempotency'

const GENERATION_KEY = 'flowcbt.student.generation'
const AUTH_NONCE_KEY = 'flowcbt.student.auth_nonce'
const LOCK_NAME = 'flowcbt-student-session'
const SESSION_STORAGE_KEYS = new Set([
  GENERATION_KEY,
  'flowcbt.student.account', 'flowcbt.student.access', 'flowcbt.student.refresh',
  'flowcbt.access', 'flowcbt.refresh', 'flowcbt.auth.scope', AUTH_NONCE_KEY,
])

export interface StudentAuthAttempt {
  nonce: string
  generation: number
  guestFingerprint?: string
}

export interface StudentAuthResponse {
  access_token: string
  refresh_token?: string
  student?: { id?: string; is_guest?: boolean; tenant_id?: string; exam_id?: string; [key: string]: unknown }
  [key: string]: unknown
}

export type StudentCleanupReason = 'logout' | 'session-expired'
export type StudentCleanup = (
  session: StudentSessionBinding,
  reason: StudentCleanupReason,
) => void | Promise<void>

const cleanupHandlers = new Set<StudentCleanup>()
const refreshes = new Map<string, Promise<string>>()
let fallbackLock: Promise<void> = Promise.resolve()
let observedSession: StudentSessionBinding | null = null

function storage(): Storage | null {
  try { return typeof localStorage === 'undefined' ? null : localStorage } catch { return null }
}

function read(key: string): string {
  try { return storage()?.getItem(key) ?? '' } catch { return '' }
}

function write(key: string, value: string): void {
  try {
    if (value) storage()?.setItem(key, value)
    else storage()?.removeItem(key)
  } catch { /* verified by the caller after commit */ }
}

function generation(): number {
  const value = Number(read(GENERATION_KEY))
  return Number.isSafeInteger(value) && value >= 0 ? value : 0
}

function nonce(): string {
  if (typeof crypto !== 'undefined' && 'randomUUID' in crypto) return crypto.randomUUID()
  return `${Date.now().toString(36)}-${Math.random().toString(36).slice(2)}`
}

function error(code: string, message: string, status = 409): never {
  throw { status, code, message }
}

export function getStudentSessionSnapshot(): StudentSessionBinding {
  return {
    scope: 'student',
    account: getStudentAccountId(),
    generation: generation(),
    accessToken: getAccessToken('student'),
    refreshToken: getRefreshToken('student'),
  }
}

export function getStudentAuthNonce(): string {
  return read(AUTH_NONCE_KEY)
}

export type StudentTabBinding = StudentSessionBinding & { authNonce: string }
let studentTabBinding: StudentTabBinding | null = null

/** Capture hanya pada boot atau commit lokal. Snapshot tidak pernah di-refresh
 * dari localStorage pada click/effect karena tab lain dapat sudah commit akun B. */
export function captureStudentTabBinding(): StudentTabBinding {
  studentTabBinding = { ...getStudentSessionSnapshot(), authNonce: read(AUTH_NONCE_KEY) }
  return { ...studentTabBinding }
}

export function getStudentTabBinding(): StudentTabBinding {
  if (!studentTabBinding) throw new Error('Binding tab siswa belum diinisialisasi.')
  return { ...studentTabBinding }
}

export function isStudentTabBindingCurrent(expected: StudentTabBinding): boolean {
  return sameSessionCleanupBinding(expected, getStudentSessionSnapshot()) &&
    read(AUTH_NONCE_KEY) === expected.authNonce
}

captureStudentTabBinding()

export function isCurrentStudentSession(expected: StudentSessionBinding): boolean {
  return sameSessionBinding(expected, getStudentSessionSnapshot())
}

export async function withStudentSessionLock<T>(operation: () => Promise<T>): Promise<T> {
  const nav = typeof navigator === 'undefined' ? undefined : navigator as Navigator & {
    locks?: { request<T>(name: string, callback: () => Promise<T>): Promise<T> }
  }
  const locks = nav?.locks
  if (locks?.request) return locks.request(LOCK_NAME, operation)
  // FALLBACK LIMITATION: this promise serializes only calls in this JS module
  // instance/tab. It is NOT cross-tab coordination and must never be used to
  // claim safe concurrent auth issuance. Issuance/refresh uses requireCrossTabLock;
  // fallback ini hanya untuk operasi non-rotasi yang tetap memvalidasi binding.
  const result = fallbackLock.then(operation, operation)
  fallbackLock = result.then(() => undefined, () => undefined)
  return result
}

function hasCrossTabStudentLock(): boolean {
  if (typeof navigator === 'undefined') return false
  const locks = (navigator as Navigator & { locks?: { request?: unknown } }).locks
  return typeof locks?.request === 'function'
}

async function requireCrossTabStudentLock<T>(operation: () => Promise<T>): Promise<T> {
  if (!hasCrossTabStudentLock()) {
    error('WEB_LOCKS_REQUIRED', 'Peramban tidak menyediakan Web Locks. Refresh/login siswa dihentikan agar rotasi lintas tab tidak saling merevokasi; gunakan peramban yang mendukung Web Locks.', 500)
  }
  return withStudentSessionLock(operation)
}

export function registerStudentSessionCleanup(callback: StudentCleanup): () => void {
  cleanupHandlers.add(callback)
  return () => cleanupHandlers.delete(callback)
}

async function beginStudentAuthLocked(context: { guestFingerprint?: string } = {}): Promise<StudentAuthAttempt> {
  const attempt: StudentAuthAttempt = {
    nonce: nonce(),
    generation: generation(),
    guestFingerprint: context.guestFingerprint,
  }
  write(AUTH_NONCE_KEY, attempt.nonce)
  if (read(AUTH_NONCE_KEY) !== attempt.nonce) {
    error('STORAGE_UNAVAILABLE', 'Penyimpanan sesi tidak tersedia. Aktifkan penyimpanan peramban.', 500)
  }
  return attempt
}

/** Compatibility wrapper for one begin operation. Concurrent issuance must use
 * runStudentAuth so begin+fetch+persist share one cross-tab critical section. */
export async function beginStudentAuth(context: { guestFingerprint?: string } = {}): Promise<StudentAuthAttempt> {
  return requireCrossTabStudentLock(() => beginStudentAuthLocked(context))
}

/** Caller must already hold the student session lock. Never call the public
 * locking wrapper from inside this variant: Web Locks are not reentrant. */
async function persistStudentSessionLocked(
  response: StudentAuthResponse,
  auth?: StudentAuthAttempt,
): Promise<StudentSessionBinding> {
  const access = response.access_token?.trim() ?? ''
  if (!access) error('BAD_RESPONSE', 'Server tidak mengembalikan access token siswa.', 500)
  const nextAccount = String(response.student?.id ?? '') || accountIdFromToken(access)
  if (!nextAccount) error('BAD_RESPONSE', 'Identitas akun siswa tidak tersedia; sesi tidak disimpan.', 500)

  if (auth && read(AUTH_NONCE_KEY) !== auth.nonce) {
    error('STALE_SESSION', 'Respons login lama diabaikan karena sesi/auth yang lebih baru sudah aktif.')
  }
  // Validasi scope sebelum generation, cleanup, database, atau credential diubah.
  const guestScope = auth?.guestFingerprint ? guestExamScopeFromStudent(response.student) : null
  const previous = getStudentSessionSnapshot()
  const nextGeneration = previous.generation + 1
  const hadSession = Boolean(previous.account || previous.accessToken || previous.refreshToken)
  let credentialsReplaced = false
  try {
    if (hadSession) {
      // Invalidate old requests and stop this tab's timers before partition or
      // credential replacement. Other tabs receive the generation via storage.
      write(GENERATION_KEY, String(nextGeneration))
      let handlerFailure: unknown = null
      for (const handler of [...cleanupHandlers]) {
        try { await handler(previous, 'session-expired') } catch (e) { handlerFailure ??= e }
      }
      if (handlerFailure) throw handlerFailure
    }
    await prepareStudentAccount(nextAccount, getLegacyStudentAccountId())
    if (previous.account && previous.account !== nextAccount) {
      clearLocalProfile(previous.account)
      clearRememberedExamToken(previous.account)
    }
    write(GENERATION_KEY, String(nextGeneration))
    credentialsReplaced = true
    clearTokens('student')
    setTokens(access, response.refresh_token ?? '', 'student')
    setStudentAccount(nextAccount)
    const current = getStudentSessionSnapshot()
    if (current.account !== nextAccount || current.generation !== nextGeneration ||
      current.accessToken !== access || current.refreshToken !== (response.refresh_token ?? '')) {
      error('STORAGE_UNAVAILABLE', 'Sesi siswa tidak dapat dibind ke akun/generation. Sesi tidak dilanjutkan.', 500)
    }
    const store = storage()
    if (auth?.guestFingerprint) {
      if (!store || !guestScope) error('STORAGE_UNAVAILABLE', 'Record idempotency tamu tidak dapat diselesaikan.', 500)
      completeGuestIdempotency(store, auth.guestFingerprint, auth.nonce, {
        generation: current.generation,
        account: current.account,
        tenantId: guestScope.tenantId,
        examId: guestScope.examId,
      }, Date.now(), auth.generation)
    }
    if (store && previous.account && previous.account !== nextAccount) {
      cleanupGuestIdempotency(store, {
        generation: previous.generation,
        accountId: previous.account,
      })
    }
    write(AUTH_NONCE_KEY, '')
    // Binding sesi mempertahankan nonce pasca-commit (kosong untuk sesi yang
    // sudah selesai login), bukan nonce attempt yang baru saja dihapus.
    captureStudentTabBinding()
    return current
  } catch (e) {
    // If preparation fails before credentials change, restore the old
    // generation so retry keeps both the old session binding and guest key.
    // Never roll back after credential replacement has started.
    if (hadSession && !credentialsReplaced && read(GENERATION_KEY) === String(nextGeneration)) {
      write(GENERATION_KEY, String(previous.generation))
    }
    throw e
  }
}

/** Commit a login/guest response only if no newer auth/account transition won. */
export async function persistStudentSession(
  response: StudentAuthResponse,
  auth?: StudentAuthAttempt,
): Promise<StudentSessionBinding> {
  return requireCrossTabStudentLock(() => persistStudentSessionLocked(response, auth))
}

/** Serialize the WHOLE auth issuance across tabs. In particular, tab B cannot
 * persist a new refresh family while tab A's guest fetch/issuance is pending.
 * Without native Web Locks this fails closed; the module-local fallback lock is
 * deliberately not presented as equivalent cross-tab protection. */
export async function runStudentAuth<T extends StudentAuthResponse>(
  context: { guestFingerprint?: string },
  issue: (auth: StudentAuthAttempt) => Promise<T>,
): Promise<T> {
  return requireCrossTabStudentLock(async () => {
    const auth = await beginStudentAuthLocked(context)
    const response = await issue(auth)
    await persistStudentSessionLocked(response, auth)
    return response
  })
}

/** Refresh with scope+account+generation+refresh-token binding and cross-tab
 * re-read. A tab that waited for another tab's rotation reuses the new token. */
export function refreshStudentSession(
  captured: StudentSessionBinding & { authNonce?: string } = getStudentTabBinding(),
): Promise<string> {
  const key = `${captured.account}:${captured.generation}:${captured.refreshToken}`
  const existing = refreshes.get(key)
  if (existing) return existing
  const promise = requireCrossTabStudentLock(async () => {
    const current = getStudentSessionSnapshot()
    const capturedNonce = 'authNonce' in captured && typeof captured.authNonce === 'string'
      ? captured.authNonce
      : undefined
    if (capturedNonce !== undefined && read(AUTH_NONCE_KEY) !== capturedNonce) {
      error('STALE_SESSION', 'Auth nonce sesi telah berubah sebelum refresh.')
    }
    const decision = refreshDecision(captured, current)
    if (decision === 'use-current') {
      // Rotasi token pada account+generation yang sama boleh diadopsi setelah
      // lock dimenangkan tab lain. Login akun/generation baru tetap stale.
      captureStudentTabBinding()
      return current.accessToken
    }
    if (decision === 'stale') error('STALE_SESSION', 'Respons refresh berasal dari sesi yang sudah berubah.')
    if (!current.refreshToken) error('SESSION_EXPIRED', 'Sesi siswa berakhir', 401)

    const res = await fetch(`${API_BASE}/student/auth/refresh`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
      body: JSON.stringify({ refresh_token: current.refreshToken }),
      credentials: 'same-origin',
    })
    if (!res.ok) {
      let payload: Record<string, unknown> = {}
      try { payload = await res.json() as Record<string, unknown> } catch { /* status below */ }
      error(String(payload.code ?? 'REFRESH_FAILED'), String(payload.message ?? `Refresh gagal (${res.status})`), res.status)
    }
    const raw = await res.json() as Record<string, unknown>
    const payload = (raw.data && typeof raw.data === 'object' ? raw.data : raw) as Record<string, unknown>
    const access = typeof payload.access_token === 'string' ? payload.access_token : ''
    if (!access) error('BAD_RESPONSE', 'Balasan refresh tidak valid', 500)

    // Bind the response to the exact pre-request generation/account/refresh
    // token. If logout/account-switch won meanwhile, discard this response.
    const after = getStudentSessionSnapshot()
    if (!sameSessionBinding(current, after)) {
      error('STALE_SESSION', 'Respons refresh stale diabaikan; token sesi baru tidak diubah.')
    }
    const student = payload.student && typeof payload.student === 'object'
      ? payload.student as Record<string, unknown> : null
    const responseAccount = String(student?.id ?? '') || accountIdFromToken(access)
    if (!current.account || (responseAccount && responseAccount !== current.account)) {
      error('ACCOUNT_CHANGED', 'Akun pada respons refresh tidak sesuai dengan sesi.', 401)
    }
    const refresh = typeof payload.refresh_token === 'string' ? payload.refresh_token : current.refreshToken
    clearTokens('student')
    setTokens(access, refresh, 'student')
    setStudentAccount(current.account)
    const committed = getStudentSessionSnapshot()
    if (committed.account !== current.account || committed.generation !== current.generation ||
      committed.accessToken !== access || committed.refreshToken !== refresh) {
      error('STALE_SESSION', 'Token refresh tidak dapat di-commit karena sesi berubah.', 409)
    }
    captureStudentTabBinding()
    return access
  })
  refreshes.set(key, promise)
  void promise.finally(() => {
    if (refreshes.get(key) === promise) refreshes.delete(key)
  }).catch(() => {})
  return promise
}

function restoreGenerationAfterFailedExplicitCleanup(
  captured: StudentSessionBinding,
  previousGeneration: number,
  nextGeneration: number,
  authNonce?: string,
): void {
  const current = getStudentSessionSnapshot()
  // Rollback hanya bila belum ada credential/account/auth attempt baru. Ini
  // membuat retry eksplisit memakai binding immutable yang sama, bukan membaca
  // generation "current" yang dapat milik tab lain.
  if (current.generation !== nextGeneration ||
    current.account !== captured.account ||
    current.accessToken !== captured.accessToken ||
    current.refreshToken !== captured.refreshToken ||
    (authNonce !== undefined && read(AUTH_NONCE_KEY) !== authNonce)) return
  write(GENERATION_KEY, String(previousGeneration))
}

async function cleanupStudentSessionLocked(
  captured: StudentSessionBinding,
  reason: StudentCleanupReason,
  authNonce?: string,
  explicitLogout = false,
): Promise<boolean> {
  const current = getStudentSessionSnapshot()
  // A new login/auth attempt invalidates an older logout/401 cleanup even if
  // it still has the same generation and tokens.
  if (authNonce !== undefined && read(AUTH_NONCE_KEY) !== authNonce) return false
  // Full access+refresh binding is required for destructive cleanup. A stale
  // logout/401 must not clear a newer profile, account key, or DB partition.
  if (!sameSessionCleanupBinding(captured, current)) return false
  const nextGeneration = current.generation + 1
  write(GENERATION_KEY, String(nextGeneration))
  let failure: unknown = null
  for (const handler of [...cleanupHandlers]) {
    try { await handler(captured, reason) } catch (e) { failure ??= e }
  }
  // Generation sengaja sudah naik untuk menginvalidasi request lama. Setelah
  // await handler, pastikan kenaikan itu masih milik cleanup ini dan account/
  // access/refresh/auth-nonce belum digantikan sebelum destructive clearTokens.
  const afterHandlers = getStudentSessionSnapshot()
  if (afterHandlers.generation !== nextGeneration ||
    afterHandlers.account !== captured.account ||
    afterHandlers.accessToken !== captured.accessToken ||
    afterHandlers.refreshToken !== captured.refreshToken ||
    (authNonce !== undefined && read(AUTH_NONCE_KEY) !== authNonce)) return false
  // Explicit shared-device logout menjanjikan wipe. Bila handler gagal, jangan
  // clear credential/profile atau navigasi seolah seluruh data sudah terhapus.
  // Generation di-rollback hanya bila binding lama masih utuh agar retry eksplisit
  // memakai snapshot immutable yang sama; respons tab lain tetap membuatnya stale.
  if (failure && explicitLogout) {
    restoreGenerationAfterFailedExplicitCleanup(captured, captured.generation, nextGeneration, authNonce)
    throw failure
  }
  if (explicitLogout) {
    const store = storage()
    if (store) cleanupGuestIdempotency(store, {
      generation: captured.generation,
      accountId: captured.account,
    })
  }
  const identityCleared = explicitLogout
    ? clearStudentIdentityStorage(captured.account)
    : clearLocalProfile(captured.account) && clearRememberedExamToken(captured.account)
  if (explicitLogout && !identityCleared) {
    // Dilakukan sebelum clearTokens agar kegagalan storage tidak membuang
    // credential yang masih diperlukan untuk retry wipe eksplisit.
    restoreGenerationAfterFailedExplicitCleanup(captured, captured.generation, nextGeneration, authNonce)
    throw new Error('Profil/token ujian lokal tidak dapat dibersihkan; credential sesi dipertahankan untuk retry.')
  }
  try {
    if (explicitLogout) clearStudentCredentialsStrict(captured)
    else clearTokens('student')
  } catch (cause) {
    if (explicitLogout) {
      restoreGenerationAfterFailedExplicitCleanup(captured, captured.generation, nextGeneration, authNonce)
    }
    throw cause
  }
  const after = getStudentSessionSnapshot()
  // The shared scoped clearTokens leaves the account key for partition
  // cleanup; remove that old key only if no newer session appeared.
  if (after.account === captured.account && after.generation === nextGeneration) {
    clearStudentAccount()
  }
  if (failure) throw failure
  const final = getStudentSessionSnapshot()
  if (final.generation !== nextGeneration ||
    (authNonce !== undefined && read(AUTH_NONCE_KEY) !== authNonce)) return false
  const replaced = Boolean(
    (final.account && final.account !== captured.account) ||
    (final.accessToken && final.accessToken !== captured.accessToken) ||
    (final.refreshToken && final.refreshToken !== captured.refreshToken),
  )
  // Jangan mengubah binding baru menjadi error/retry wipe milik sesi lama.
  if (replaced) return false
  if (final.account || final.accessToken || final.refreshToken) {
    if (explicitLogout) {
      restoreGenerationAfterFailedExplicitCleanup(captured, captured.generation, nextGeneration, authNonce)
      throw new Error('Credential sesi lokal masih tersisa setelah cleanup; navigasi dibatalkan untuk retry eksplisit.')
    }
    return false
  }
  return true
}

async function cleanupStudentSession(
  captured: StudentSessionBinding,
  reason: StudentCleanupReason,
  authNonce?: string,
  explicitLogout = false,
): Promise<boolean> {
  return withStudentSessionLock(() => cleanupStudentSessionLocked(captured, reason, authNonce, explicitLogout))
}

export async function expireStudentSession(
  captured: StudentSessionBinding = getStudentTabBinding(),
  authNonce?: string,
): Promise<boolean> {
  const nonce = authNonce ?? ('authNonce' in captured && typeof captured.authNonce === 'string'
    ? captured.authNonce
    : getStudentAuthNonce())
  return cleanupStudentSession(captured, 'session-expired', nonce)
}

export async function logoutStudentSession(
  options: { forceLocal?: boolean; expectedBinding?: StudentTabBinding } = {},
): Promise<LogoutResult> {
  // Binding immutable tab captured pada boot/login, bukan current account pada klik.
  const captured = options.expectedBinding ?? getStudentTabBinding()
  const authNonce = captured.authNonce
  return withStudentSessionLock(async () => {
    const isCapturedCurrent = () =>
      (authNonce === undefined || read(AUTH_NONCE_KEY) === authNonce) &&
      sameSessionCleanupBinding(captured, getStudentSessionSnapshot())
    if (!isCapturedCurrent()) {
      return {
        status: 'stale', confirmed: false, applied: false, retryRequired: false,
        error: normalizeLogoutError({ status: 409, code: 'STALE_SESSION', message: 'Sesi siswa telah diganti sebelum logout.' }),
      }
    }

    let confirmed = false
    let failure: ReturnType<typeof normalizeLogoutError> | undefined
    try {
      await logoutRequestWithAllCredentials(captured, init => api('/student/auth/logout', {
        method: 'POST', scope: 'student', refresh: false, redirectOnUnauthorized: false,
        sessionBinding: { ...captured, authNonce },
        ...init,
      }))
      confirmed = true
    } catch (error) {
      failure = normalizeLogoutError(error)
    }
    if (!isCapturedCurrent()) {
      return {
        status: 'stale', confirmed, applied: false, retryRequired: false,
        error: normalizeLogoutError({ status: 409, code: 'STALE_SESSION', message: 'Sesi siswa berubah selama logout; cleanup lama dibatalkan.' }),
      }
    }
    if (!confirmed && !options.forceLocal) {
      return {
        status: 'unconfirmed', confirmed: false, applied: false,
        retryRequired: failure ? shouldRetryLogout(failure) : false,
        ...(failure ? { error: failure } : {}),
      }
    }

    // Lock masih dipegang; variant Locked menghindari deadlock non-reentrant.
    // Semua path di fungsi ini adalah logout eksplisit, termasuk forceLocal:
    // reason logout memastikan partition attempt/cache benar-benar di-reset,
    // bukan sekadar media/cache seperti pada session-expired.
    let applied: boolean
    try {
      applied = await cleanupStudentSessionLocked(captured, 'logout', authNonce, true)
    } catch (error) {
      const candidate = error && typeof error === 'object'
        ? error as { message?: unknown }
        : null
      const message = String(candidate?.message ?? '').trim() ||
        'Data lokal siswa tidak dapat dibersihkan.'
      return {
        status: confirmed ? 'confirmed' : 'unconfirmed',
        confirmed,
        applied: false,
        retryRequired: true,
        dataMayRemain: true,
        cleanupError: normalizeLogoutError({
          status: 500,
          code: 'LOCAL_CLEANUP_FAILED',
          message,
        }),
        ...(failure ? { error: failure } : {}),
      }
    }
    if (!applied) {
      return {
        status: 'stale', confirmed, applied: false, retryRequired: false,
        error: normalizeLogoutError({ status: 409, code: 'STALE_SESSION', message: 'Binding siswa berubah sebelum cleanup.' }),
      }
    }
    return {
      status: confirmed ? 'confirmed' : 'unconfirmed',
      confirmed,
      applied: true,
      retryRequired: false,
      ...(failure ? { error: failure } : {}),
    }
  })
}

/** Student request wrapper. Generic api auto-refresh and redirect are disabled;
 * every response is checked against the captured session before callers apply it. */
export async function studentRequest<T>(path: string, opts: Opts = {}): Promise<T> {
  const tabBinding = getStudentTabBinding()
  const captured: StudentSessionBinding = { ...tabBinding }
  const authNonce = tabBinding.authNonce
  const requestOpts: Opts = {
    ...opts,
    scope: 'student',
    refresh: false,
    redirectOnUnauthorized: false,
    sessionBinding: { ...captured, authNonce },
  }
  const ensureCurrent = (binding: StudentSessionBinding, phase: string) => {
    if (!isCurrentStudentSession(binding)) {
      error('STALE_SESSION', `Respons ${phase} siswa stale diabaikan karena sesi telah berubah.`)
    }
  }

  // Fase 1: response request awal. Jangan gabungkan catch ini dengan refresh
  // atau retry; 403 dari endpoint bisnis bukan bukti refresh gagal.
  let initialError: unknown
  try {
    const response = await api<T>(path, requestOpts)
    ensureCurrent(captured, 'API')
    return response
  } catch (e) {
    ensureCurrent(captured, 'API')
    initialError = e
  }
  const initialStatus = (initialError as { status?: number })?.status ?? 0
  if (initialStatus !== 401 || opts.auth === false) throw initialError

  // Fase 2: hanya refresh yang boleh membersihkan binding awal pada 401/403.
  // `captured` tidak pernah diganti dengan snapshot latest setelah await.
  try {
    await refreshStudentSession({ ...captured, authNonce })
  } catch (refreshError) {
    ensureCurrent(captured, 'refresh')
    const refreshStatus = (refreshError as { status?: number })?.status ?? 0
    if (refreshStatus === 401 || refreshStatus === 403) {
      const applied = await expireStudentSession(captured, authNonce)
      if (!applied) error('STALE_SESSION', 'Cleanup refresh stale tidak diterapkan ke sesi baru.')
    }
    throw refreshError
  }

  // Refresh memutar token dan memperbarui binding tab ini secara atomik di bawah
  // lock. Account/generation/auth-nonce tetap harus sama dengan request awal.
  const retryTabBinding = getStudentTabBinding()
  const retryBinding: StudentSessionBinding = { ...retryTabBinding }
  if (retryBinding.scope !== captured.scope || retryBinding.account !== captured.account ||
    retryBinding.generation !== captured.generation || !retryBinding.accessToken ||
    retryTabBinding.authNonce !== authNonce) {
    error('STALE_SESSION', 'Sesi berubah antara refresh dan retry; request tidak dilanjutkan.')
  }

  // Fase 3: response retry mempunyai catch sendiri. SCORE_HIDDEN/403 lain tidak
  // pernah masuk catch refresh. Cleanup 401 memakai retryBinding yang di-capture
  // sebelum fetch, dan expireStudentSession memvalidasi ulang di bawah Web Lock.
  try {
    const retry = await api<T>(path, {
      ...requestOpts,
      sessionBinding: { ...retryBinding, authNonce },
    })
    ensureCurrent(retryBinding, 'retry')
    return retry
  } catch (retryError) {
    ensureCurrent(retryBinding, 'retry')
    const retryStatus = (retryError as { status?: number })?.status ?? 0
    if (retryStatus === 401) {
      const applied = await expireStudentSession(retryBinding, authNonce)
      if (!applied) error('STALE_SESSION', 'Cleanup retry stale tidak diterapkan ke sesi baru.')
    }
    throw retryError
  }
}

/** Register the DB/cache cleanup owned by student-api without importing it here
 * (avoids a module cycle). Kept as a small explicit registration helper. */
export async function runStudentDataCleanup(
  session: StudentSessionBinding,
  reason: StudentCleanupReason,
): Promise<void> {
  if (reason === 'logout') await resetStudentData(session.account, true)
  else {
    await clearStudentMediaCache(session.account)
    await clearStudentCaches()
  }
}

// Native storage events do not fire in the source tab (handled explicitly
// above), but they let every other tab stop old-attempt timers immediately.
// Token rotation within one account+generation is deliberately not a cleanup.
if (typeof window !== 'undefined') {
  observedSession = getStudentSessionSnapshot()
  window.addEventListener('storage', event => {
    if (event.key && !SESSION_STORAGE_KEYS.has(event.key)) return
    const next = getStudentSessionSnapshot()
    const previous = observedSession ?? next
    observedSession = next
    if (previous.account === next.account && previous.generation === next.generation) return
    for (const handler of [...cleanupHandlers]) {
      try {
        void Promise.resolve(handler(previous, 'session-expired')).catch(() => {})
      } catch { /* storage cleanup in another tab is best-effort */ }
    }
  })
}
