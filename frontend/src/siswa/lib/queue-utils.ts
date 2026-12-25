/** Pure queue claim/receipt rules shared by IndexedDB and browser-model tests. */

export interface ClaimableQueueRow {
  client_event_id: string
  seq: number
  client_ts: number
  payload: Record<string, unknown>
  dead_letter?: boolean
  send_attempted?: boolean
  claim_id?: string
  claim_expires_at?: number
}

export const QUEUE_CLAIM_LEASE_MS = 60_000

export function sameQueueVersion(
  row: ClaimableQueueRow | undefined,
  expected: ClaimableQueueRow | undefined,
): boolean {
  if (!row || !expected || row.client_event_id !== expected.client_event_id) return false
  return row.seq === expected.seq && row.client_ts === expected.client_ts &&
    JSON.stringify(row.payload) === JSON.stringify(expected.payload)
}

export function isQueueClaimCurrent(row: ClaimableQueueRow, now = Date.now()): boolean {
  return Boolean(row.claim_id && (row.claim_expires_at ?? 0) > now)
}

/** Return the exact row version that may be sent, or null when another tab has
 * a live claim. The caller must persist this value and read it back before fetch. */
export function claimQueueRow<T extends ClaimableQueueRow>(
  row: T,
  claimId: string,
  now = Date.now(),
  leaseMs = QUEUE_CLAIM_LEASE_MS,
): T | null {
  if (row.dead_letter) return null
  if (row.claim_id && row.claim_id !== claimId && isQueueClaimCurrent(row, now)) return null
  return {
    ...row,
    send_attempted: true,
    claim_id: claimId,
    claim_expires_at: now + Math.max(1000, leaseMs),
  }
}

/** A receipt is valid only for the exact claimed version. In particular, an
 * ACK for v1 can never delete a v2 row, even if a legacy client reused its ID. */
export function canApplyQueueReceipt(
  row: ClaimableQueueRow | undefined,
  expected: ClaimableQueueRow | undefined,
  claimId: string,
): boolean {
  return Boolean(row && row.claim_id === claimId && sameQueueVersion(row, expected))
}

export function releaseQueueClaim<T extends ClaimableQueueRow>(row: T, claimId: string): T {
  if (row.claim_id !== claimId) return row
  return { ...row, claim_id: undefined, claim_expires_at: undefined }
}
