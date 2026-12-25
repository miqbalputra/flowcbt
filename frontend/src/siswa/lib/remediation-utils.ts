/** Pure recovery, polling, and session-binding rules for regression tests. */
import type { AttemptRecord } from '../types'
import { isFinalAttemptStatus, isSuccessfulSubmitStatus } from './offline-utils.ts'

export interface SubmitRecoveryState {
  attempt_id?: string
  status?: AttemptRecord['status']
  submit_event_id?: string
  submit_phase?: AttemptRecord['submit_phase']
  submit_client_elapsed_ms?: number
  queue_submit_event_id?: string
  queue_submit_attempt_id?: string
  queue_submit_elapsed_ms?: unknown
  submit_transport?: AttemptRecord['submit_transport']
  submit_envelope?: AttemptRecord['submit_envelope']
}

export type SubmitRecoveryAction =
  | 'complete-final'
  | 'use-stored-result'
  | 'flush-same-id'
  | 'retry-same-id'
  | 'reconcile-only'
  | 'create-deterministic'
  | 'conflict'

export interface SubmitRecoveryPlan {
  action: SubmitRecoveryAction
  eventId: string
}

/** Deterministic and within the backend's 64-character client_event_id limit. */
export function deterministicSubmitEventId(attemptId: string): string {
  const id = attemptId.trim()
  if (!id) throw new Error('attempt_id wajib untuk submit')
  const direct = `submit-${id}`
  if (direct.length <= 64) return direct
  let hash = 2166136261
  for (let i = 0; i < id.length; i++) {
    hash ^= id.charCodeAt(i)
    hash = Math.imul(hash, 16777619)
  }
  return `submit-${(hash >>> 0).toString(36)}-${id.slice(-24)}`.slice(0, 64)
}

/** Normalize elapsed exactly once at the transport boundary. Invalid, boolean,
 * null, empty, negative, and unsafe-integer values are rejected rather than
 * silently becoming zero and changing an idempotent replay payload. */
export function normalizeSubmitElapsed(value: unknown): number | undefined {
  if (typeof value !== 'number' && typeof value !== 'string') return undefined
  if (typeof value === 'string' && !value.trim()) return undefined
  const numeric = Number(value)
  if (!Number.isFinite(numeric) || numeric < 0) return undefined
  const rounded = Math.round(numeric)
  return Number.isSafeInteger(rounded) ? Math.max(0, rounded) : undefined
}

export function isDirectSubmitTransport(state: Pick<SubmitRecoveryState, 'submit_transport' | 'submit_envelope'>): boolean {
  return state.submit_transport === 'direct' || state.submit_envelope?.transport === 'direct'
}

/** Direct replay/commit mempunyai kontrak identitas yang lebih ketat daripada
 * sync. Missing metadata memerlukan rekonsiliasi; mismatch adalah conflict.
 * Tidak ada fallback deterministic atau elapsed baru pada kedua kasus. */
export function directSubmitIdentityIssue(
  attemptId: string,
  state: SubmitRecoveryState,
): 'missing' | 'mismatch' | null {
  if (!isDirectSubmitTransport(state)) return null
  const envelope = state.submit_envelope
  const required = [
    attemptId.trim(), state.attempt_id?.trim(), state.submit_event_id?.trim(),
    state.submit_transport?.trim(), envelope?.client_event_id?.trim(),
    envelope?.attempt_id?.trim(), envelope?.transport?.trim(),
    state.queue_submit_event_id?.trim(), state.queue_submit_attempt_id?.trim(),
  ]
  if (required.some(value => !value)) return 'missing'
  if (!envelope) return 'missing'
  if (state.attempt_id !== attemptId || envelope.attempt_id !== attemptId ||
    state.queue_submit_attempt_id !== attemptId ||
    envelope.client_event_id !== state.submit_event_id ||
    state.queue_submit_event_id !== state.submit_event_id ||
    state.submit_transport !== 'direct' || envelope.transport !== 'direct') {
    return 'mismatch'
  }

  const rawEnvelopeElapsed = envelope.payload.client_elapsed_ms
  if (rawEnvelopeElapsed === undefined || rawEnvelopeElapsed === null || rawEnvelopeElapsed === '') return 'missing'
  const envelopeElapsed = normalizeSubmitElapsed(rawEnvelopeElapsed)
  if (envelopeElapsed === undefined) return 'mismatch'
  const otherElapsed = [state.submit_client_elapsed_ms, state.queue_submit_elapsed_ms]
    .filter(value => value !== undefined && value !== null && value !== '')
    .map(normalizeSubmitElapsed)
  if (otherElapsed.some(value => value === undefined || value !== envelopeElapsed)) return 'mismatch'
  return null
}

/** Queue absence never selects a new ID. A final server status always wins and
 * completes without enqueueing another event. */
export function planSubmitRecovery(
  attemptId: string,
  state: SubmitRecoveryState,
  serverStatus = '',
): SubmitRecoveryPlan {
  const directIssue = directSubmitIdentityIssue(attemptId, state)
  if (directIssue) {
    return {
      action: directIssue === 'mismatch' ? 'conflict' : 'reconcile-only',
      eventId: state.submit_event_id || state.submit_envelope?.client_event_id ||
        state.queue_submit_event_id || '',
    }
  }
  const direct = isDirectSubmitTransport(state)
  const storedId = state.submit_event_id || state.queue_submit_event_id || ''
  // Deterministic ID hanya untuk submit sync yang benar-benar baru. Direct
  // tanpa identitas lengkap tidak pernah mencapai fallback ini.
  const eventId = storedId || (direct ? '' : deterministicSubmitEventId(attemptId))
  if (isFinalAttemptStatus(serverStatus)) return { action: 'complete-final', eventId }
  if (state.submit_phase === 'acked' || state.submit_phase === 'reconciled') {
    return { action: serverStatus ? 'conflict' : 'use-stored-result', eventId }
  }
  if (storedId) {
    if (direct) return { action: 'retry-same-id', eventId }
    if (state.queue_submit_event_id) return { action: 'flush-same-id', eventId }
    if (state.submit_envelope?.transport === 'answers:sync') {
      return { action: 'flush-same-id', eventId }
    }
    // A legacy stored ID without its original envelope cannot be replayed
    // safely. Reconcile server state; never invent a new envelope or guess that
    // the old request belonged to direct /submit.
    return { action: 'reconcile-only', eventId }
  }
  return { action: 'create-deterministic', eventId }
}

const SUBMIT_FIELDS = [
  'submit_event_id', 'submit_phase', 'submit_result', 'submit_version',
  'submit_updated_at', 'submit_reject_reason', 'submit_reconciled_at',
  'submit_client_elapsed_ms', 'submit_transport', 'submit_envelope',
  'submit_partial', 'submit_rejected_count', 'submit_queue_reconciled_at',
] as const

/** Prevent a stale whole-record save in another tab from erasing newer durable
 * submit state or downgrading a final status to pending/in_progress. */
export function mergeAttemptRecord<T extends AttemptRecord>(existing: T | undefined, incoming: T): T {
  if (!existing) return incoming
  const merged = { ...incoming }
  const existingVersion = existing.submit_version ?? 0
  const incomingVersion = incoming.submit_version ?? 0
  const preserveSubmit = Boolean(existing.submit_event_id) &&
    (!incoming.submit_event_id || incomingVersion <= existingVersion)
  if (preserveSubmit) {
    for (const key of SUBMIT_FIELDS) {
      const value = existing[key]
      if (value === undefined) delete merged[key]
      else (merged[key] as unknown) = value
    }
  }
  if (isFinalAttemptStatus(existing.status)) {
    const incomingHasNewerFinal = isFinalAttemptStatus(incoming.status) && incomingVersion > existingVersion
    if (!incomingHasNewerFinal) merged.status = existing.status
  }
  return merged
}

export function isScoreHiddenError(error: unknown): boolean {
  const err = error as { status?: number; code?: string } | null
  return err?.status === 403 && err?.code === 'SCORE_HIDDEN'
}

export function hasDefinitiveReleasedResult(result: Record<string, unknown> | null | undefined): boolean {
  if (!result || result.final_score_pending === true || result.show_score === false) return false
  return typeof result.final_score === 'number' || typeof result.score === 'number'
}

/** Server-final pada device baru tanpa record lokal adalah bukti terminal yang
 * cukup untuk masuk polling hasil. Ini bukan alasan membuat submit/event lokal. */
export function serverOnlyFinalView(
  local: AttemptRecord | null | undefined,
  status: string,
): { view: 'done' | 'terminal'; message: string } | null {
  if (local || !isFinalAttemptStatus(status)) return null
  if (isSuccessfulSubmitStatus(status)) {
    return {
      view: 'done',
      message: 'Status pengiriman dikonfirmasi server pada device ini. Melanjutkan polling hasil…',
    }
  }
  return {
    view: 'terminal',
    message: `Ujian berakhir dengan status ${status} pada server; ini bukan submit berhasil. Memuat hasil…`,
  }
}

/** Submission ACK is not the terminal condition for score polling. */
export function shouldStopDonePolling(
  status: string,
  result: Record<string, unknown> | null | undefined,
): boolean {
  // Expired/disqualified are terminal even when no score will ever be released.
  // Graded still polls while a score is pending/hidden; submitted is never a
  // terminal score-polling condition.
  if (status === 'expired' || status === 'disqualified') return true
  return status === 'graded' && hasDefinitiveReleasedResult(result)
}

export interface StudentSessionBinding {
  scope: 'student'
  account: string
  generation: number
  accessToken: string
  refreshToken: string
}

export function sameSessionBinding(a: StudentSessionBinding, b: StudentSessionBinding): boolean {
  return a.scope === b.scope && a.account === b.account &&
    a.generation === b.generation && a.refreshToken === b.refreshToken
}

export function sameSessionCleanupBinding(a: StudentSessionBinding, b: StudentSessionBinding): boolean {
  return sameSessionBinding(a, b) && a.accessToken === b.accessToken
}

export type RefreshDecision = 'refresh' | 'use-current' | 'stale'

/** Re-read under the cross-tab lock before deciding whether to rotate. */
export function refreshDecision(
  captured: StudentSessionBinding,
  current: StudentSessionBinding,
): RefreshDecision {
  if (captured.scope !== current.scope || captured.account !== current.account ||
    captured.generation !== current.generation) return 'stale'
  if (captured.refreshToken === current.refreshToken) return 'refresh'
  return current.accessToken ? 'use-current' : 'stale'
}
