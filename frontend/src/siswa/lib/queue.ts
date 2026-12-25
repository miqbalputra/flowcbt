// Thin compatibility wrapper around the IndexedDB queue. New code should use
// db.ts directly when it needs atomic answer+queue writes.
import {
  openDb, bumpSeq, enqueueRow, getQueueFor,
  removeAcked as removeAckedRows,
  type QueueRow,
} from '../db'
import type { QueueEvent } from '../types'

export { bumpSeq }

export async function getSeqCurrent(attemptId: string): Promise<number> {
  const db = await openDb()
  const value = await db.get('meta', `seq:${attemptId}`)
  return typeof value === 'number' ? value : 0
}

/** Tulis event ke antrean (client_event_id = kunci idempotensi server). */
export async function appendEvent(evt: QueueEvent): Promise<void> {
  await enqueueRow({ ...evt } as QueueRow)
}

/** Semua event antrean milik satu attempt, urut seq naik. */
export async function eventsForAttempt(attemptId: string): Promise<QueueEvent[]> {
  return await getQueueFor(attemptId) as QueueEvent[]
}

/** Hapus baris yang secara eksplisit di-ACK; versi yang berubah saat in-flight
 * tetap dipertahankan. */
export async function removeAcked(clientEventIds: string[], expected?: QueueRow[]): Promise<void> {
  await removeAckedRows(clientEventIds, expected)
}
