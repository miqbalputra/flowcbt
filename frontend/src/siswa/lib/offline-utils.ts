/** Pure reliability rules shared by the student offline client.
 *
 * Keep this module free of browser and API imports so the rules can be tested
 * with Node's built-in test runner (without changing the package manifest).
 */

export interface SyncRejection {
  client_event_id: string
  reason: string
}

export interface NormalizedSyncResponse {
  acked: string[]
  rejected: SyncRejection[]
  status?: string
  server_time?: string
}

/** Accept both the old flat student responses and the standard {data: ...}
 * envelope. No caller should have to guess which shape a endpoint uses. */
export function unwrapData<T>(value: unknown): T {
  if (value && typeof value === 'object' && 'data' in (value as Record<string, unknown>)) {
    return ((value as Record<string, unknown>).data ?? null) as T
  }
  return value as T
}

/** Normalize a sync response, returning null for a malformed response.  A
 * malformed response must never be interpreted as an ACK for the whole batch. */
export function normalizeSyncResponse(value: unknown): NormalizedSyncResponse | null {
  const data = unwrapData<unknown>(value)
  if (!data || typeof data !== 'object') return null
  const row = data as Record<string, unknown>
  if (!Array.isArray(row.acked) || !Array.isArray(row.rejected)) return null

  const acked = row.acked.filter((id): id is string => typeof id === 'string' && id.length > 0)
  const rejected: SyncRejection[] = []
  for (const item of row.rejected) {
    if (typeof item === 'string' && item) {
      rejected.push({ client_event_id: item, reason: 'rejected_by_server' })
      continue
    }
    if (!item || typeof item !== 'object') continue
    const r = item as Record<string, unknown>
    const id = typeof r.client_event_id === 'string'
      ? r.client_event_id
      : typeof r.clientEventId === 'string' ? r.clientEventId : ''
    if (!id) continue
    rejected.push({
      client_event_id: id,
      reason: typeof r.reason === 'string' && r.reason ? r.reason : 'rejected_by_server',
    })
  }
  return {
    acked,
    rejected,
    status: typeof row.status === 'string' ? row.status : undefined,
    server_time: typeof row.server_time === 'string' ? row.server_time : undefined,
  }
}

/** Responses for which a photo must remain queued for a later attempt. */
export function isTransientPhotoStatus(status: number): boolean {
  return status === 0 || status === 401 || status === 408 || status === 429 || status >= 500
}

/** Only a definitive, non-retryable 4xx may discard a photo.  In particular,
 * 401/408/429/5xx are deliberately excluded. */
export function shouldDeletePhotoAfterResponse(status: number): boolean {
  return status >= 400 && status < 500 && !isTransientPhotoStatus(status)
}

export function isFinalAttemptStatus(status: string | undefined | null): boolean {
  return Boolean(status && ['submitted', 'graded', 'expired', 'disqualified'].includes(status))
}

/** Accepted means the server accepted the student's submission. Expiration and
 * disqualification are terminal outcomes, not successful submits. */
export function isSuccessfulSubmitStatus(status: string | undefined | null): boolean {
  return status === 'submitted' || status === 'graded'
}

export function isTerminalUnsuccessfulStatus(status: string | undefined | null): boolean {
  return status === 'expired' || status === 'disqualified'
}

export type SubmitStatusKind = 'accepted' | 'terminal' | 'pending'

export function classifySubmitStatus(status: string | undefined | null): SubmitStatusKind {
  if (isSuccessfulSubmitStatus(status)) return 'accepted'
  if (isTerminalUnsuccessfulStatus(status)) return 'terminal'
  return 'pending'
}

/** Exponential backoff with full-ish jitter.  The random source is injectable
 * for deterministic tests; the cap applies after jitter as well. */
export function backoffDelay(failures: number, random: () => number = Math.random): number {
  const n = Math.max(1, Math.floor(failures || 1))
  const base = 1000 * 2 ** Math.min(n - 1, 5)
  const sample = Math.min(1, Math.max(0, random()))
  const jitter = 0.5 + sample // 0.5..1.5 times the exponential delay
  return Math.min(30_000, Math.max(250, Math.round(base * jitter)))
}

export interface CoalescibleEvent {
  client_event_id: string
  question_id?: string
  type: string
  seq: number
  dead_letter?: boolean
  send_attempted?: boolean
  writer_id?: string
  claim_id?: string
  claim_expires_at?: number
}

/** Find the newest safe row to coalesce.  Rows currently present in an HTTP
 * request are protected: mutating one could make its ACK delete a newer local
 * edit. Rows with send_attempted are also excluded because a timeout may have
 * reached the server already. Such rows are left untouched and a new event is
 * appended instead. */
export function findCoalescibleEvent<T extends CoalescibleEvent>(
  rows: T[],
  candidate: { question_id?: string; type: string; writer_id?: string },
  protectedIds: ReadonlySet<string> = new Set(),
): T | undefined {
  if (!candidate.question_id) return undefined
  return rows
    .filter(row =>
      row.type === candidate.type &&
      row.question_id === candidate.question_id &&
      !row.dead_letter &&
      !row.send_attempted &&
      !row.claim_id &&
      !protectedIds.has(row.client_event_id) &&
      // Once writers are identified, coalescing is tab-local. A different tab
      // must append a new idempotency key instead of mutating this row.
      (!candidate.writer_id || row.writer_id === candidate.writer_id),
    )
    .sort((a, b) => b.seq - a.seq)[0]
}
