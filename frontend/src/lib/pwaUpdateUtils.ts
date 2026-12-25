export type PWAAttemptRow = {
  attempt_id?: string | null
  status?: string | null
  submit_event_id?: string | null
  submit_phase?: string | null
  submit_result?: { status?: unknown } | null
  submit_transport?: string | null
  submit_envelope?: {
    attempt_id?: string | null
    client_event_id?: string | null
    transport?: string | null
  } | null
  submit_reconciled_at?: number | null
  submit_queue_reconciled_at?: number | null
}

export type PWAQueueRow = {
  attempt_id?: string | null
  client_event_id?: string | null
  type?: string | null
  dead_letter?: boolean | null
  resolved_at?: number | null
  rejected_at?: number | null
}

export type PWAAttemptState = {
  rows: PWAAttemptRow[]
  queue: PWAQueueRow[]
  deadLetters: PWAQueueRow[]
  isFinal: (status: string | undefined | null) => boolean
}
export type PWAAttemptLoader = () => Promise<PWAAttemptState>

export class PWAUpdateDeferredError extends Error {
  constructor() {
    super('Update ditunda karena attempt/submission masih unresolved.')
    this.name = 'PWAUpdateDeferredError'
  }
}

export function isAttemptPath(pathname: string): boolean {
  return pathname.startsWith('/s/attempt/')
}

/** Helper status lama untuk kompatibilitas; consent memakai hasUnresolvedPWAWork. */
export function hasUnfinishedAttempt(
  rows: PWAAttemptRow[],
  isFinal: (status: string | undefined | null) => boolean,
): boolean {
  return rows.some(row => !isFinal(row.status))
}

function text(value: unknown): string {
  return typeof value === 'string' ? value.trim() : ''
}

function timestamp(value: unknown): number {
  return typeof value === 'number' && Number.isFinite(value) && value > 0 ? value : 0
}

function successfulFinal(status: string): boolean {
  return status === 'submitted' || status === 'graded'
}

function validSubmitMetadata(row: PWAAttemptRow, attemptId: string): boolean {
  const status = text(row.status)
  const eventId = text(row.submit_event_id)
  const phase = text(row.submit_phase)
  const transport = text(row.submit_transport)
  const envelope = row.submit_envelope ?? null
  const envelopeTransport = text(envelope?.transport)
  const resultStatus = text(row.submit_result?.status)

  if (envelope) {
    if (text(envelope.attempt_id) !== attemptId || !eventId ||
      text(envelope.client_event_id) !== eventId) return false
  }
  if ((eventId && !phase) || (phase && !eventId) || (transport && !eventId)) return false
  if (resultStatus && resultStatus !== status) return false
  if (transport && envelopeTransport && transport !== envelopeTransport) return false
  if ((transport === 'direct' || envelopeTransport === 'direct') &&
    (!envelope || envelopeTransport !== 'direct')) return false

  const hasSubmitMetadata = Boolean(eventId || phase || transport || envelope || resultStatus)
  if (successfulFinal(status) || hasSubmitMetadata) {
    if (!eventId || (phase !== 'acked' && phase !== 'reconciled')) return false
    if (timestamp(row.submit_queue_reconciled_at) <= 0) return false
  }
  if (phase === 'reconciled' && timestamp(row.submit_reconciled_at) <= 0) return false
  return true
}

/** Semua bukti lokal harus selesai dan dapat dikorelasikan sebelum consent.
 * Data hilang/tidak konsisten fail-closed; resolved audit tidak dianggap aktif. */
export function hasUnresolvedPWAWork(state: PWAAttemptState): boolean {
  if (!Array.isArray(state.rows) || !Array.isArray(state.queue) || !Array.isArray(state.deadLetters)) {
    return true
  }
  const attempts = new Map<string, { reconciledAt: number }>()
  for (const row of state.rows) {
    const attemptId = text(row.attempt_id)
    if (!attemptId || attempts.has(attemptId) || !state.isFinal(row.status) ||
      !validSubmitMetadata(row, attemptId)) return true
    attempts.set(attemptId, { reconciledAt: timestamp(row.submit_queue_reconciled_at) })
  }

  for (const [source, rows] of [['queue', state.queue], ['deadLetters', state.deadLetters]] as const) {
    for (const row of rows) {
      const attemptId = text(row.attempt_id)
      const attempt = attempts.get(attemptId)
      // Orphan/missing attempt ID tidak boleh dianggap milik attempt yang selesai.
      if (!attempt) return true
      const dead = source === 'deadLetters' || row.dead_letter === true
      if (!dead) return true
      const resolvedAt = timestamp(row.resolved_at)
      const rejectedAt = timestamp(row.rejected_at)
      if (resolvedAt <= 0 || attempt.reconciledAt <= 0) return true
      if (attempt.reconciledAt < resolvedAt ||
        (rejectedAt > 0 && attempt.reconciledAt < rejectedAt)) return true
    }
  }
  return false
}

async function loadStudentAttemptState(): Promise<PWAAttemptState> {
  const [{ openDb }, { isFinalAttemptStatus }] = await Promise.all([
    import('../siswa/db.ts'),
    import('../siswa/lib/offline-utils.ts'),
  ])
  const db = await openDb()
  const [rows, queue, deadLetters] = await Promise.all([
    db.getAll('attempts'),
    db.getAll('queue'),
    db.getAll('deadLetters'),
  ])
  return { rows, queue, deadLetters, isFinal: isFinalAttemptStatus }
}

/** Update ditunda pada route attempt, submission unresolved, atau DB tidak lengkap. */
export async function shouldDeferPWAUpdate(
  pathname: string,
  load: PWAAttemptLoader = loadStudentAttemptState,
): Promise<boolean> {
  if (isAttemptPath(pathname)) return true
  try {
    return hasUnresolvedPWAWork(await load())
  } catch {
    return true
  }
}
