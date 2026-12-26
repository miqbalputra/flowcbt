// Wrapper API khusus Area Siswa. Semua respons dinormalisasi dari bentuk flat
// lama maupun envelope {data: ...}; token dan partition sesi dikelola terpisah
// dari staf melalui lib/api.ts.
import { api, API_BASE } from '@/lib/api'
import type { LogoutResult } from '@/lib/logout'
import {
  persistStudentSession, runStudentAuth, studentRequest, logoutStudentSession,
  registerStudentSessionCleanup, runStudentDataCleanup, getStudentSessionSnapshot,
  refreshStudentSession, isCurrentStudentSession,
  type StudentAuthAttempt, type StudentTabBinding,
} from './session'
import {
  GUEST_IDEMPOTENCY_HEADER, guestIdentityFingerprint, guestExamScopeFromStudent,
  prepareGuestIdempotency,
} from './guest-idempotency'
import {
  unwrapData, isSuccessfulSubmitStatus, isFinalAttemptStatus,
} from './offline-utils'
import { buildGuestLoginBody, isAnonymousGuestResponse, type GuestLoginInput } from './guest-utils'
import { isScoreHiddenError, normalizeSubmitElapsed } from './remediation-utils'
import type { FetchedQuestion, McqOption, StudentExam } from '../types'
import type { NativeDeviceStatus } from './device-bridge'

export type { GuestLoginInput } from './guest-utils'

export { unwrapData } from './offline-utils'

/** Normalisasi soal matching dari options mentah backend ke left/right. */
export function normalizeQuestions(qs: FetchedQuestion[] | undefined | null): FetchedQuestion[] {
  if (!Array.isArray(qs)) return []
  return qs.map(q => {
    if (q.type !== 'matching') return q
    if (Array.isArray(q.left) && Array.isArray(q.right)) return q
    const o = q.options as unknown as { left?: unknown[]; right?: unknown[] } | undefined
    const toItems = (arr: unknown[] | undefined, prefix: string): McqOption[] =>
      (arr ?? []).map((v, i) => {
        if (typeof v === 'string') return { id: v, text: v }
        const d = (v ?? {}) as Record<string, unknown>
        return { id: String(d.id ?? `${prefix}${i + 1}`), text: String(d.text ?? '') }
      })
    return { ...q, left: toItems(o?.left, 'L'), right: toItems(o?.right, 'R') }
  })
}

export interface LoginResponse {
  access_token: string
  refresh_token?: string
  expires_at?: string
  student?: {
    id: string
    name?: string
    username?: string
    class_id?: string
    class_name?: string
    nis?: string
    is_guest?: boolean
    tenant_id?: string
    exam_id?: string
    [k: string]: unknown
  }
  [k: string]: unknown
}

export interface MeExams {
  upcoming: StudentExam[]
  open: StudentExam[]
  done: StudentExam[]
}

/** Compatibility wrapper; the coordinator binds auth response, account,
 * generation, and both tokens before committing the session. */
export async function persistSession(
  r: Pick<LoginResponse, 'access_token' | 'refresh_token' | 'student'>,
  auth?: StudentAuthAttempt,
): Promise<void> {
  await persistStudentSession(r, auth)
}

/** Login siswa dengan akun: username / NIS / kode siswa + password. */
export async function studentLogin(username: string, password: string): Promise<LoginResponse> {
  return runStudentAuth({}, async () => {
    const raw = await api<unknown>('/student/auth/login', {
      method: 'POST', body: { username, password }, scope: 'student', auth: false,
      refresh: false, redirectOnUnauthorized: false,
    })
    return unwrapData<LoginResponse>(raw)
  })
}

/** Login tamu anonim. Payload disusun field-per-field agar NIS atau nomor
 * kartu dari klien lama tidak pernah ikut terkirim. Respons yang menautkan akun
 * terdaftar ditolak sebelum token disimpan. */
export async function guestLogin(input: GuestLoginInput): Promise<LoginResponse> {
  const requestInput = { ...input }
  const fingerprint = guestIdentityFingerprint(requestInput)
  return runStudentAuth({ guestFingerprint: fingerprint }, async auth => {
    let store: Storage | null = null
    try { store = typeof localStorage === 'undefined' ? null : localStorage } catch { /* handled below */ }
    if (!store) throw new Error('Penyimpanan peramban diperlukan untuk idempotency tamu.')
    // This synchronous durable write and the fetch both remain inside the same
    // cross-tab auth lock as begin+persist. Retry reuses the persisted UUID.
    const idempotency = prepareGuestIdempotency(store, requestInput, {
      generation: auth.generation,
      authNonce: auth.nonce,
    })
    const body = buildGuestLoginBody(requestInput)
    const raw = await api<unknown>('/student/auth/guest', {
      method: 'POST', body, scope: 'student', auth: false,
      refresh: false, redirectOnUnauthorized: false,
      headers: { [GUEST_IDEMPOTENCY_HEADER]: idempotency.key },
    })
    const r = unwrapData<LoginResponse>(raw)
    if (!isAnonymousGuestResponse(r)) {
      throw new Error('Server tidak mengembalikan sesi tamu anonim yang valid. Gunakan login akun sekolah atau hubungi pengawas.')
    }
    // Scope diverifikasi sebelum runStudentAuth dapat mengcommit credential.
    guestExamScopeFromStudent(r.student)
    return r
  })
}

/** Daftar ujian siswa: GET /student/me/exams. */
export async function myExams(): Promise<MeExams> {
  const raw = await studentRequest<unknown>('/student/me/exams', { scope: 'student' })
  const d = unwrapData<Partial<MeExams>>(raw) ?? {}
  return { upcoming: d.upcoming ?? [], open: d.open ?? [], done: d.done ?? [] }
}

export async function examDetail(examId: string): Promise<Record<string, unknown> | null> {
  const raw = await studentRequest<unknown>(`/student/exams/${examId}`, { scope: 'student' })
  return unwrapData<Record<string, unknown> | null>(raw)
}

export interface DeviceReadinessResult {
  ready: boolean
  checked_at?: string
}

/** Kirim status kesiapan perangkat dari jembatan native Android (boolean saja). */
export async function reportDeviceReadiness(status: NativeDeviceStatus): Promise<DeviceReadinessResult> {
  const raw = await studentRequest<unknown>('/student/device-readiness', {
    method: 'POST',
    scope: 'student',
    body: {
      app_version: status.app_version,
      usage_access: status.usage_access,
      dnd_access: status.dnd_access,
      location_permission: status.location_permission,
      gps_enabled: status.gps_enabled,
      bluetooth_enabled: status.bluetooth_enabled,
      auto_rotate_enabled: status.auto_rotate_enabled,
      silent_or_vibrate: status.silent_or_vibrate,
      root_detected: status.root_detected,
      mock_location: status.mock_location,
    },
  })
  const data = unwrapData<Partial<DeviceReadinessResult>>(raw) ?? {}
  return { ready: data.ready === true, checked_at: typeof data.checked_at === 'string' ? data.checked_at : undefined }
}

/* ---------------------- normalisasi waktu server ---------------------- */

export function toEpochMs(v: unknown): number {
  if (typeof v === 'number' && Number.isFinite(v)) return v < 1e12 ? Math.round(v * 1000) : Math.round(v)
  if (typeof v === 'string' && v.trim() !== '') {
    const parsed = Date.parse(v)
    if (Number.isFinite(parsed)) return parsed
    const n = Number(v)
    if (Number.isFinite(n) && n > 0) return n < 1e12 ? Math.round(n * 1000) : Math.round(n)
  }
  return 0
}

export interface StartExamResult {
  attempt_id: string
  deadline_at: number
  started_at: number
  server_offset_ms: number
  package: Record<string, unknown>
}

export async function startExam(examId: string, token: string): Promise<StartExamResult> {
  const raw = await studentRequest<unknown>(`/student/exams/${examId}/start`, {
    method: 'POST', body: { token }, scope: 'student',
  })
  const r = unwrapData<Record<string, unknown>>(raw) ?? {}
  const attemptId = typeof r.attempt_id === 'string' ? r.attempt_id : ''
  if (!attemptId) throw new Error('Server tidak mengembalikan attempt_id; ujian belum dimulai.')
  const serverNow = toEpochMs(r.server_time)
  const pkg = r.package && typeof r.package === 'object' ? r.package as Record<string, unknown> : {}
  return {
    attempt_id: attemptId,
    deadline_at: toEpochMs(r.deadline_at),
    started_at: toEpochMs(r.started_at) || Date.now(),
    server_offset_ms: serverNow ? serverNow - Date.now() : 0,
    package: pkg,
  }
}

export interface SubmitResult {
  attempt_id?: string
  status?: string
  score?: number
  final_score?: number
  final_score_pending?: boolean
  show_score?: boolean
  submitted_at?: string
  [k: string]: unknown
}

/** POST /attempts/{id}/submit — idempoten via ID dan elapsed immutable.
 * Default zero mempertahankan signature lama untuk submit baru; replay lama
 * harus memberikan elapsed tersimpan secara eksplisit agar payload tidak berubah. */
export async function submitAttempt(
  attemptId: string,
  clientEventId: string,
  clientElapsedMs = 0,
): Promise<SubmitResult> {
  const elapsed = normalizeSubmitElapsed(clientElapsedMs)
  if (elapsed === undefined) {
    throw new Error('client_elapsed_ms harus berupa angka nonnegatif yang aman.')
  }
  const raw = await studentRequest<unknown>(`/attempts/${attemptId}/submit`, {
    method: 'POST',
    body: { client_event_id: clientEventId, client_elapsed_ms: elapsed },
    scope: 'student',
  })
  return unwrapData<SubmitResult>(raw) ?? { attempt_id: attemptId }
}

export interface ViolationResult {
  violations?: number
  warn_left?: number
  should_auto_submit?: boolean
  cheating_status?: string
  [k: string]: unknown
}

/** Pelanggaran langsung; kegagalan transient dikembalikan undefined agar
 * pemanggil dapat menyimpan event di queue offline. */
export async function reportViolation(
  attemptId: string,
  payload: { type: string; started_at: string; duration_ms: number; client_event_id: string },
): Promise<ViolationResult | undefined> {
  try {
    const raw = await studentRequest<unknown>(`/attempts/${attemptId}/violations`, {
      method: 'POST', body: payload, scope: 'student',
    })
    return unwrapData<ViolationResult>(raw) ?? {}
  } catch (e) {
    const err = e as { status?: number }
    const status = err?.status ?? 0
    if (status === 401 || status === 403 || (status >= 400 && status < 500 && status !== 408 && status !== 429)) throw e
    return undefined
  }
}

/** Multipart snapshot with the same session binding as JSON requests. */
export async function postSnapshotForm(attemptId: string, fd: FormData, timeoutMs = 30_000): Promise<Response> {
  let session = getStudentSessionSnapshot()
  const send = async (token: string): Promise<Response> => {
    const controller = new AbortController()
    const timer = setTimeout(() => controller.abort(), timeoutMs)
    try {
      return await fetch(`${API_BASE}/attempts/${attemptId}/snapshots`, {
        method: 'POST',
        headers: token ? { Authorization: `Bearer ${token}`, Accept: 'application/json' } : { Accept: 'application/json' },
        body: fd,
        signal: controller.signal,
        credentials: 'same-origin',
      })
    } finally { clearTimeout(timer) }
  }
  let response = await send(session.accessToken)
  if (response.status === 401) {
    await refreshStudentSession(session)
    session = getStudentSessionSnapshot()
    response = await send(session.accessToken)
  }
  if (!isCurrentStudentSession(session)) {
    throw { status: 409, code: 'STALE_SESSION', message: 'Respons foto stale diabaikan.' }
  }
  return response
}

export async function uploadSnapshot(attemptId: string, formData: FormData): Promise<void> {
  const res = await postSnapshotForm(attemptId, formData)
  if (!res.ok) throw { status: res.status, code: 'UPLOAD_FAILED', message: `Gagal unggah snapshot (${res.status})` }
}

/** Hasil pengerjaan. Hanya 403 SCORE_HIDDEN yang berarti nilai belum dirilis;
 * 403 lain, 404, gangguan jaringan, dan 5xx tetap diteruskan ke polling. */
export async function getMyResult(attemptId: string): Promise<Record<string, unknown> | null> {
  try {
    const raw = await studentRequest<unknown>(`/attempts/${attemptId}/result`, { scope: 'student' })
    return unwrapData<Record<string, unknown> | null>(raw)
  } catch (e) {
    if (isScoreHiddenError(e)) return null
    throw e
  }
}

export interface ServerAttemptView {
  attempt?: {
    id?: string
    status?: string
    started_at?: number
    deadline_at?: number
    exam_name?: string
    exam_code?: string
    [k: string]: unknown
  }
  answers?: Record<string, unknown>
  flags?: Record<string, boolean>
  rules?: Record<string, unknown>
  package?: { questions?: unknown[]; explain_visible?: boolean }
  server_offset_ms: number
  [k: string]: unknown
}

export async function getServerAttempt(attemptId: string): Promise<ServerAttemptView> {
  const raw = await studentRequest<unknown>(`/attempts/${attemptId}`, { scope: 'student' })
  const v = unwrapData<Record<string, unknown>>(raw) ?? {}
  const rawAttempt = (v.attempt ?? {}) as Record<string, unknown>
  const attempt: ServerAttemptView['attempt'] = {
    ...rawAttempt,
    status: typeof rawAttempt.status === 'string' ? rawAttempt.status : undefined,
    started_at: toEpochMs(rawAttempt.started_at) || undefined,
    deadline_at: toEpochMs(rawAttempt.deadline_at) || undefined,
  }
  const serverNow = toEpochMs(v.server_time)
  return {
    ...v,
    attempt,
    answers: (v.answers ?? {}) as Record<string, unknown>,
    flags: (v.flags ?? {}) as Record<string, boolean>,
    server_offset_ms: serverNow ? serverNow - Date.now() : 0,
  }
}

/* ---------------------- status ringan untuk Done ---------------------- */

export interface AttemptStatusView {
  status: string
  attempt?: ServerAttemptView['attempt']
  exam_name?: string
  exam_code?: string
  question_count?: number
  /** Hanya terisi bila backend lama memaksa fallback view penuh. */
  view?: ServerAttemptView
  light: boolean
}

type StatusMode = 'top' | 'student' | 'result' | 'full'
const statusModes = new Map<string, StatusMode>()
const STATUS_PATHS: Record<Exclude<StatusMode, 'full'>, (id: string) => string> = {
  top: id => `/attempts/${id}/status`,
  student: id => `/student/attempts/${id}/status`,
  result: id => `/attempts/${id}/result`,
}

function statusFromPayload(payload: unknown): AttemptStatusView {
  const value = unwrapData<Record<string, unknown>>(payload) ?? {}
  const nestedAttempt = value.attempt && typeof value.attempt === 'object'
    ? value.attempt as Record<string, unknown> : {}
  const status = String(value.status ?? nestedAttempt.status ?? '')
  const count = Number(value.question_count ?? value.total_questions ?? nestedAttempt.question_count ?? 0)
  return {
    status,
    attempt: Object.keys(nestedAttempt).length ? nestedAttempt as ServerAttemptView['attempt'] : undefined,
    exam_name: typeof value.exam_name === 'string' ? value.exam_name : typeof nestedAttempt.exam_name === 'string' ? nestedAttempt.exam_name : undefined,
    exam_code: typeof value.exam_code === 'string' ? value.exam_code : typeof nestedAttempt.exam_code === 'string' ? nestedAttempt.exam_code : undefined,
    question_count: Number.isFinite(count) && count > 0 ? count : undefined,
    light: true,
  }
}

/** Gunakan endpoint status/result ringan bila tersedia. Fallback view penuh
 * hanya untuk backend lama yang belum mempunyai endpoint ringan; mode yang
 * berhasil di-cache agar polling berikutnya tidak mengunduh paket berulang. */
export async function getAttemptStatus(attemptId: string): Promise<AttemptStatusView> {
  const cached = statusModes.get(attemptId)
  const modes: StatusMode[] = cached
    ? [cached, ...(['top', 'student', 'result', 'full'] as StatusMode[]).filter(mode => mode !== cached)]
    : ['top', 'student', 'result', 'full']
  let lastError: unknown = null
  for (const mode of modes) {
    try {
      if (mode === 'full') {
        const view = await getServerAttempt(attemptId)
        statusModes.set(attemptId, mode)
        return {
          status: view.attempt?.status ?? '',
          attempt: view.attempt,
          exam_name: view.attempt?.exam_name,
          exam_code: view.attempt?.exam_code,
          question_count: view.package?.questions?.length,
          view,
          light: false,
        }
      }
      const raw = await studentRequest<unknown>(STATUS_PATHS[mode](attemptId), { scope: 'student' })
      const result = statusFromPayload(raw)
      if (!result.status) throw { status: 0, code: 'BAD_RESPONSE', message: 'Status attempt tidak tersedia.' }
      statusModes.set(attemptId, mode)
      return result
    } catch (e) {
      lastError = e
      const err = e as { status?: number; code?: string }
      const status = err?.status ?? 0
      // Network/server errors must be retried, not hidden by a second full
      // download. Only an absent/unsupported light endpoint falls through.
      if (status === 0 || status === 401 || status === 408 || status === 429 || status >= 500) throw e
      if (mode !== 'full' && (status === 404 || status === 405 || status === 501 ||
        (mode === 'result' && status === 403 && err?.code === 'SCORE_HIDDEN'))) continue
      throw e
    }
  }
  throw lastError instanceof Error ? lastError : new Error('Status attempt tidak dapat dimuat.')
}

/** Direct-contract-only helper. The caller must supply the ID and exact elapsed
 * from a record explicitly created for direct /submit; never pass a queue/sync
 * event ID. Only submitted/graded are accepted. A legacy two-argument call
 * fails closed instead of silently replaying the same ID with elapsed zero. */
export async function submitSafe(
  attemptId: string,
  clientEventId: string,
  clientElapsedMs?: number,
): Promise<boolean> {
  if (clientElapsedMs === undefined) return false
  try {
    const result = await submitAttempt(attemptId, clientEventId, clientElapsedMs)
    return isSuccessfulSubmitStatus(result.status)
  } catch {
    return false
  }
}

export async function studentLogoutWithResult(
  options: { forceLocal?: boolean; expectedBinding?: StudentTabBinding } = {},
): Promise<LogoutResult> {
  return await logoutStudentSession(options)
}

/** Explicit logout returns true only when server confirmation and local cleanup
 * both applied to the same session. A stale response never clears a new login. */
export async function studentLogout(
  options: { forceLocal?: boolean; expectedBinding?: StudentTabBinding } = {},
): Promise<boolean> {
  const result = await studentLogoutWithResult(options)
  return result.confirmed && result.applied
}

registerStudentSessionCleanup(async (session, reason) => {
  statusModes.clear()
  await runStudentDataCleanup(session, reason)
})

// Keep this import in the module's public type surface for older callers that
// used isFinalAttemptStatus through student-api.
export { isFinalAttemptStatus }
