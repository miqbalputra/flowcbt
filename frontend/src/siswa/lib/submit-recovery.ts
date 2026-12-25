/** Shared submit recovery for Attempt, Review, and Done.
 *
 * AttemptRecord owns submit identity, final elapsed, phase, result, and the
 * exact transport envelope. The queue is only transport. Server-final status
 * never by itself means a fully successful submission: every non-submit row
 * must be flushed or resolved into a visible partial audit first.
 */
import {
  getDurableSubmitState, ensureDurableSubmit, commitSubmitResult,
  resolveNonSubmitRowsAfterFinal,
  type DurableSubmitState,
} from '../db'
import type { AttemptRecord } from '../types'
import {
  deterministicSubmitEventId, directSubmitIdentityIssue, isDirectSubmitTransport,
  normalizeSubmitElapsed, planSubmitRecovery,
} from './remediation-utils'
import {
  isFinalAttemptStatus, isSuccessfulSubmitStatus, isTerminalUnsuccessfulStatus,
} from './offline-utils'
import { getAttemptStatus, submitAttempt, type SubmitResult } from './student-api'
import { flushAndWait, getQueueSnapshot, type QueueSnapshot } from './sync'

export type SubmitRecoveryOutcome = 'accepted' | 'terminal' | 'partial' | 'pending'

export interface SubmitRecoveryResult {
  /** A durable server-final status exists. This is not a success boolean. */
  final: boolean
  /** No active or unresolved queue row remains after final reconciliation. */
  reconciled: boolean
  /** Full success: accepted submit AND final queue reconciliation without partial rows. */
  accepted: boolean
  /** The server status itself is submitted/graded, independent of local partial rows. */
  submitAccepted: boolean
  terminal: boolean
  partial: boolean
  outcome: SubmitRecoveryOutcome
  record?: AttemptRecord
  result?: Record<string, unknown>
  message: string
  pending: number
  deadLetters: number
  resolvedDeadLetters: number
  rejected: number
  nonSubmitRejected: number
  audit: { pending: number; resolvedRejected: number; rejected: number }
}

function online(): boolean {
  return typeof navigator === 'undefined' ? true : navigator.onLine
}

function finalRecord(record: AttemptRecord): boolean {
  return isFinalAttemptStatus(record.status) &&
    (record.submit_phase === 'acked' || record.submit_phase === 'reconciled')
}

function emptySnapshot(): QueueSnapshot {
  return { pending: 0, deadLetters: 0, resolvedDeadLetters: 0, rejected: 0, rows: [] }
}

async function resultFor(record: AttemptRecord | undefined, message: string): Promise<SubmitRecoveryResult> {
  const snapshot = record ? await getQueueSnapshot(record.attempt_id) : emptySnapshot()
  const final = Boolean(record && finalRecord(record))
  const submitAccepted = Boolean(record && final && isSuccessfulSubmitStatus(record.status))
  const terminal = Boolean(record && final && isTerminalUnsuccessfulStatus(record.status))
  const reconciled = Boolean(record && final && snapshot.pending === 0 && snapshot.deadLetters === 0)
  const nonSubmitRejected = snapshot.rows.filter(row => row.type !== 'submit' && row.dead_letter).length
  const partial = final && (!reconciled || nonSubmitRejected > 0)
  const outcome: SubmitRecoveryOutcome = !final ? 'pending'
    : partial ? 'partial'
      : submitAccepted ? 'accepted' : terminal ? 'terminal' : 'partial'
  const accepted = outcome === 'accepted'
  const status = record?.status ?? ''
  let text = message
  if (final && !reconciled) {
    text = `Status ${status} ditemukan, tetapi ${snapshot.pending} event aktif dan ${snapshot.deadLetters} penolakan belum selesai direkonsiliasi. Belum dinyatakan berhasil.`
  } else if (final && partial) {
    text = submitAccepted
      ? `Submit diterima server, tetapi pengiriman bersifat partial: ${nonSubmitRejected} event non-submit tersimpan sebagai audit resolved. Periksa Done.`
      : `Ujian berakhir dengan status ${status} dan data partial: ${nonSubmitRejected} event non-submit diaudit sebagai resolved. Ini bukan submit berhasil.`
  } else if (outcome === 'accepted') {
    text = 'Jawaban berhasil dikonfirmasi server.'
  } else if (outcome === 'terminal') {
    text = `Ujian berakhir dengan status ${status}. Status terminal ini bukan konfirmasi submit berhasil.`
  }
  return {
    final,
    reconciled,
    accepted,
    submitAccepted,
    terminal,
    partial,
    outcome,
    record,
    result: record?.submit_result,
    message: text,
    pending: snapshot.pending,
    deadLetters: snapshot.deadLetters,
    resolvedDeadLetters: snapshot.resolvedDeadLetters,
    rejected: snapshot.rejected,
    nonSubmitRejected,
    audit: {
      pending: snapshot.pending,
      resolvedRejected: snapshot.resolvedDeadLetters,
      rejected: snapshot.rejected,
    },
  }
}

/** Flush every remaining non-submit row, then resolve anything unacknowledged
 * into durable partial audit. Live claims owned by another tab remain pending
 * and therefore prevent a success claim until a later pass. */
async function reconcileStoredFinal(state: DurableSubmitState): Promise<SubmitRecoveryResult> {
  const attemptId = state.attempt.attempt_id
  if (!finalRecord(state.attempt)) return resultFor(state.attempt, 'Status final belum tersimpan durabel.')
  try { await flushAndWait(attemptId) } catch { /* resolver below records the partial outcome */ }
  await resolveNonSubmitRowsAfterFinal(attemptId)
  const latest = await getDurableSubmitState(attemptId)
  return resultFor(latest?.attempt ?? state.attempt, '')
}

async function commitFinalStatus(
  attemptId: string,
  status: string,
  eventId?: string,
  result: Record<string, unknown> = {},
  phase: 'acked' | 'reconciled' = 'reconciled',
): Promise<SubmitRecoveryResult> {
  const state = await getDurableSubmitState(attemptId)
  if (!state) return resultFor(undefined, 'Attempt tidak ditemukan di perangkat ini.')
  const id = eventId || state.eventId || deterministicSubmitEventId(attemptId)
  const record = await commitSubmitResult(attemptId, id, {
    attempt_id: attemptId,
    ...result,
    status,
    reconciled: phase === 'reconciled' ? true : result.reconciled,
  }, phase)
  // Retire submit transport first so flush cannot replay it, then reconcile ALL
  // non-submit rows before returning an accepted/terminal/partial outcome.
  return reconcileStoredFinal({ ...state, attempt: record })
}

function isDirectTransport(state: DurableSubmitState): boolean {
  return isDirectSubmitTransport(state.attempt)
}

function directIdentityIssue(attemptId: string, state: DurableSubmitState): 'missing' | 'mismatch' | null {
  return directSubmitIdentityIssue(attemptId, {
    attempt_id: state.attempt.attempt_id,
    submit_event_id: state.attempt.submit_event_id,
    submit_client_elapsed_ms: state.attempt.submit_client_elapsed_ms,
    queue_submit_event_id: state.row?.client_event_id,
    queue_submit_attempt_id: state.row?.attempt_id,
    queue_submit_elapsed_ms: state.row?.payload.client_elapsed_ms,
    submit_transport: state.attempt.submit_transport,
    submit_envelope: state.attempt.submit_envelope,
  })
}

async function rejectInvalidDirect(attemptId: string, state: DurableSubmitState): Promise<SubmitRecoveryResult | null> {
  const issue = directIdentityIssue(attemptId, state)
  if (!issue) return null
  const message = issue === 'mismatch'
    ? 'Identitas attempt/submit_event_id/envelope/queue direct tidak sama. Conflict dipertahankan untuk rekonsiliasi; tidak ada ID, envelope, elapsed, /submit, atau answers:sync baru.'
    : 'Metadata direct tidak lengkap. Hanya rekonsiliasi status yang aman; deterministic ID, envelope/elapsed baru, /submit, dan answers:sync dilarang.'
  const base = await resultFor(state.attempt, message)
  // resultFor menormalisasi pesan success untuk record final. Guard identitas
  // harus tetap partial/conflict dan tidak boleh berubah menjadi accepted hanya
  // karena status lokal submitted/acked.
  return {
    ...base,
    reconciled: false,
    accepted: false,
    partial: true,
    outcome: 'partial',
    message,
  }
}

function storedSubmitElapsed(state: DurableSubmitState): number | undefined {
  const candidates = [
    state.attempt.submit_client_elapsed_ms,
    state.attempt.submit_envelope?.payload.client_elapsed_ms,
    state.row?.payload.client_elapsed_ms,
  ]
  for (const candidate of candidates) {
    const value = normalizeSubmitElapsed(candidate)
    if (value !== undefined) return value
  }
  return undefined
}

/** Direct retry is exclusively for a record explicitly owned by the direct
 * contract. Queue-originated submits never enter this function. */
async function storedDirectSubmit(state: DurableSubmitState): Promise<SubmitRecoveryResult> {
  const attemptId = state.attempt.attempt_id
  const eventId = state.eventId
  if (!isDirectTransport(state)) {
    return resultFor(state.attempt, 'Submit berasal dari answers:sync; direct /submit tidak boleh dipakai untuk replay.')
  }
  const invalid = await rejectInvalidDirect(attemptId, state)
  if (invalid) return invalid
  if (!state.eventId || state.eventId !== state.attempt.submit_event_id) {
    return resultFor(state.attempt, 'ID direct pada state tidak sama dengan submit_event_id; replay dihentikan.')
  }
  const clientElapsedMs = storedSubmitElapsed(state)
  if (clientElapsedMs === undefined) {
    return resultFor(
      state.attempt,
      'Elapsed submit asli tidak ditemukan atau tidak valid; direct replay dihentikan agar payload idempotency tidak berubah. Rekonsiliasi status server diperlukan.',
    )
  }
  try {
    const stored = await submitAttempt(attemptId, eventId, clientElapsedMs)
    if (isFinalAttemptStatus(stored.status)) {
      return commitFinalStatus(attemptId, stored.status as string, eventId, stored as Record<string, unknown>, 'acked')
    }
    const status = await getAttemptStatus(attemptId)
    if (isFinalAttemptStatus(status.status)) {
      return commitFinalStatus(attemptId, status.status, eventId, stored as Record<string, unknown>, 'acked')
    }
    return resultFor(state.attempt, 'Server belum mengonfirmasi status final; ID direct dan elapsed asli akan dipakai saat retry.')
  } catch (error) {
    try {
      const status = await getAttemptStatus(attemptId)
      if (isFinalAttemptStatus(status.status)) return commitFinalStatus(attemptId, status.status, eventId)
    } catch { /* preserve the actionable original error below */ }
    const err = error as { message?: string }
    return resultFor(state.attempt, `${err?.message || 'Submit belum dikonfirmasi'}. ID direct dan elapsed tersimpan tidak akan diganti.`)
  }
}

function finalElapsed(state: DurableSubmitState): number {
  const stored = storedSubmitElapsed(state)
  if (stored !== undefined) return stored
  const started = state.attempt.started_at
  return started > 0 ? Math.max(0, Date.now() - started) : 0
}

/** Reconcile, flush/replay only the original sync envelope, and persist the
 * stored result. Bounded passes prevent a corrupt/missing queue spinning. */
export async function recoverSubmit(attemptId: string): Promise<SubmitRecoveryResult> {
  let state = await getDurableSubmitState(attemptId)
  if (!state) return resultFor(undefined, 'Attempt tidak ditemukan di perangkat ini.')
  const initialInvalidDirect = await rejectInvalidDirect(attemptId, state)
  if (initialInvalidDirect) return initialInvalidDirect

  if (!online()) {
    if (finalRecord(state.attempt)) return resultFor(state.attempt, '')
    if (!state.row && (state.attempt.submit_phase === 'send_attempted' ||
      state.attempt.submit_phase === 'acked' || state.attempt.submit_phase === 'rejected')) {
      return resultFor(state.attempt, 'Submit mungkin sudah mencapai server. Menunggu koneksi untuk rekonsiliasi dengan ID/envelope tersimpan.')
    }
    if (isDirectTransport(state)) {
      return resultFor(state.attempt, 'Direct menunggu koneksi; ID, envelope byte-for-byte, dan elapsed asli dipertahankan tanpa replay sync atau metadata baru.')
    }
    state = await ensureDurableSubmit(attemptId, {
      client_elapsed_ms: finalElapsed(state), offline: true,
    })
    return resultFor(state.attempt, 'Jawaban, elapsed final, envelope, dan ID submit tersimpan offline; menunggu koneksi serta ACK server.')
  }

  for (let pass = 0; pass < 3; pass++) {
    state = await getDurableSubmitState(attemptId)
    if (!state) return resultFor(undefined, 'Attempt tidak ditemukan di perangkat ini.')
    const invalidDirect = await rejectInvalidDirect(attemptId, state)
    if (invalidDirect) return invalidDirect
    const locallyFinal = finalRecord(state.attempt)

    let serverStatus = ''
    try {
      // Even a locally-final record revalidates the lightweight server status:
      // another tab/device may have advanced submitted -> graded/terminal.
      const status = await getAttemptStatus(attemptId)
      serverStatus = status.status
      if (isFinalAttemptStatus(serverStatus)) {
        if (!locallyFinal || serverStatus !== state.attempt.status || !state.attempt.submit_queue_reconciled_at) {
          return commitFinalStatus(attemptId, serverStatus, state.eventId)
        }
        return reconcileStoredFinal(state)
      }
      if (locallyFinal) {
        const base = await resultFor(state.attempt, '')
        return {
          ...base,
          reconciled: false,
          accepted: false,
          partial: true,
          outcome: 'partial',
          message: `Status server ${serverStatus || 'tidak final'} bertentangan dengan status final lokal ${state.attempt.status}; tidak dinyatakan berhasil.`,
        }
      }
    } catch (error) {
      // Stored final remains useful for queue reconciliation during a status
      // endpoint outage; flush/resolver will still avoid a false full success.
      if (locallyFinal) return reconcileStoredFinal(state)
      if (!state.row && !state.attempt.submit_envelope) {
        const err = error as { message?: string }
        return resultFor(state.attempt, `${err?.message || 'Status server belum dapat dibaca'}; tidak ada envelope/event baru yang dibuat.`)
      }
    }

    if (state.duplicates.length) {
      return resultFor(state.attempt, 'Beberapa ID submit ditemukan. Pengiriman dihentikan agar tidak ada event final baru; hubungi pengawas.')
    }
    const plan = planSubmitRecovery(attemptId, {
      attempt_id: state.attempt.attempt_id,
      status: state.attempt.status,
      submit_event_id: state.attempt.submit_event_id,
      submit_phase: state.attempt.submit_phase,
      submit_client_elapsed_ms: state.attempt.submit_client_elapsed_ms,
      queue_submit_event_id: state.row?.client_event_id,
      queue_submit_attempt_id: state.row?.attempt_id,
      queue_submit_elapsed_ms: state.row?.payload.client_elapsed_ms,
      submit_transport: state.attempt.submit_transport,
      submit_envelope: state.attempt.submit_envelope,
    }, serverStatus)
    if (plan.action === 'conflict') {
      return resultFor(state.attempt, 'Status server bertentangan dengan ACK lokal. ID/envelope submit dipertahankan untuk pemeriksaan pengawas.')
    }
    if (plan.action === 'reconcile-only') {
      return resultFor(state.attempt, 'ID submit lama ditemukan tanpa envelope asli. Hanya rekonsiliasi status yang aman; tidak ada direct retry atau envelope baru yang dibuat.')
    }
    if (plan.action === 'use-stored-result') {
      return resultFor(state.attempt, 'Result tersimpan belum mempunyai status final yang dapat diverifikasi.')
    }
    if (plan.action === 'create-deterministic' || plan.action === 'flush-same-id') {
      state = await ensureDurableSubmit(attemptId, { client_elapsed_ms: finalElapsed(state) })
    } else if (plan.eventId !== state.eventId) {
      return resultFor(state.attempt, 'ID submit berubah saat recovery; pengiriman dihentikan.')
    }

    state = await getDurableSubmitState(attemptId) ?? state
    const invalidDirectAfterWrite = await rejectInvalidDirect(attemptId, state)
    if (invalidDirectAfterWrite) return invalidDirectAfterWrite
    if (finalRecord(state.attempt)) return reconcileStoredFinal(state)
    const before = await getQueueSnapshot(attemptId)
    if (before.deadLetters > 0) {
      const submitRejected = before.rows.some(row => row.type === 'submit' && row.dead_letter && !row.resolved_at)
      if (submitRejected) continue // attempt_final commonly means another tab won; re-read server.
      return resultFor(state.attempt, `${before.deadLetters} event ditolak server dan memerlukan pemeriksaan pengawas.`)
    }

    // Row direct wajib ada untuk validasi identitas, tetapi tidak pernah boleh
    // masuk flush answers:sync. Replay direct memakai envelope aslinya sendiri.
    if (isDirectTransport(state)) return storedDirectSubmit(state)

    if (before.pending > 0) {
      const clean = await flushAndWait(attemptId)
      state = await getDurableSubmitState(attemptId) ?? state
      if (finalRecord(state.attempt)) return reconcileStoredFinal(state)
      if (!clean) {
        const after = await getQueueSnapshot(attemptId)
        const finalRejected = after.rows.some(row => row.type === 'submit' && row.reject_reason === 'attempt_final')
        if (finalRejected) continue
        return resultFor(state.attempt, `Pengiriman menunggu ACK (${after.pending} event, ${after.deadLetters} ditolak). ID/envelope submit tetap tersimpan.`)
      }
      // A clean sync is not permission to call direct /submit. Loop back to
      // lightweight server status; only an explicitly direct record may retry.
      continue
    }

    return resultFor(state.attempt, 'Belum ada status final server. Replay sync memerlukan row/envelope asli; direct /submit tidak digunakan.')
  }

  return resultFor(state.attempt, 'Recovery submit belum mencapai kondisi final. ID/envelope tersimpan akan dipakai pada retry berikutnya.')
}

/** Stored-result retry has the same semantics as first recovery: retained
 * SubmitResult, original transport, and complete non-submit reconciliation. */
export async function retryStoredSubmit(attemptId: string): Promise<SubmitRecoveryResult> {
  const state = await getDurableSubmitState(attemptId)
  if (!state) return resultFor(undefined, 'Attempt tidak ditemukan di perangkat ini.')
  // recoverSubmit retains the stored result but still revalidates a newer
  // server status and reconciles any non-submit rows before returning.
  return recoverSubmit(attemptId)
}

export type { SubmitResult }
