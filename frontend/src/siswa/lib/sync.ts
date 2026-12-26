/** Sync engine Area Siswa (FR-7.4, AC-2..AC-4).
 *
 * Local answer/flag writes are atomic with their queue rows. Batches are
 * single-flight per attempt and only explicit ACKs remove rows. Rejections are
 * retained as visible dead letters instead of being silently discarded.
 */
import { studentRequest, registerStudentSessionCleanup } from './session'
import {
  enqueueRow, persistAnswerEvent, getQueueFor, getPendingPhotos, deletePhoto,
  trimQueue, reconcileAnswerDirty, isActiveQueueRow, isPendingDeadLetter,
  getDurableSubmitState, ensureDurableSubmit, claimQueueBatch, releaseQueueClaims, applySyncReceipt,
  type QueueRow,
} from '../db'
import { postSnapshotForm } from './student-api'
import {
  backoffDelay, normalizeSyncResponse, shouldDeletePhotoAfterResponse,
} from './offline-utils'
import { userFacingErrorMessage } from '../../lib/messageCatalog'
import { trackEvent } from '../../lib/telemetry'

export interface EngineState {
  online: boolean
  syncing: boolean
  /** Active (not dead-letter) events for the registered attempt. */
  pending: number
  deadLetters: number
  lastError?: string
  lastAckedAt?: number
}

let state: EngineState = { online: navigatorOnLine(), syncing: false, pending: 0, deadLetters: 0 }

/** UUID v4 — identitas unik per event (idempotensi, AC-3). */
export function uuid(): string {
  if (typeof crypto !== 'undefined' && 'randomUUID' in crypto) return crypto.randomUUID()
  return `${Date.now().toString(16)}-${Math.random().toString(16).slice(2, 10)}-${Math.random()
    .toString(16).slice(2, 10)}-${Math.random().toString(16).slice(2, 8)}`
}

function navigatorOnLine(): boolean {
  return typeof navigator === 'undefined' ? true : navigator.onLine
}

let currentAttempt = ''
let attemptStartEpoch = 0
let generation = 0
let flushTimer: ReturnType<typeof setInterval> | undefined
let photoTimer: ReturnType<typeof setInterval> | undefined
let listenersAttached = false
const retryTimers = new Map<string, ReturnType<typeof setTimeout>>()
const debounceTimers = new Map<string, ReturnType<typeof setTimeout>>()
const flushes = new Map<string, Promise<boolean>>()
const photoFlushes = new Map<string, Promise<void>>()
const inFlight = new Map<string, Set<string>>()
const failures = new Map<string, number>()
const registeredAttempts = new Set<string>()
const CLIENT_WRITER_ID = `tab-${uuid()}`

const listeners = new Set<(s: EngineState) => void>()

function setState(patch: Partial<EngineState>): void {
  state = { ...state, ...patch }
  listeners.forEach(cb => cb(getEngineState()))
}

export function getEngineState(): EngineState {
  return { ...state, online: navigatorOnLine() }
}

export function subscribeSync(cb: (s: EngineState) => void): () => void {
  listeners.add(cb)
  cb(getEngineState())
  return () => listeners.delete(cb)
}

function protectedIds(attemptId: string): ReadonlySet<string> {
  return inFlight.get(attemptId) ?? new Set<string>()
}

async function refreshState(attemptId: string, atGeneration = generation): Promise<void> {
  try {
    const rows = await getQueueFor(attemptId)
    if (atGeneration !== generation || currentAttempt !== attemptId) return
    setState({
      pending: rows.filter(isActiveQueueRow).length,
      deadLetters: rows.filter(isPendingDeadLetter).length,
    })
  } catch (e) {
    if (atGeneration === generation && currentAttempt === attemptId) setState({ lastError: errMessage(e) })
  }
}

function attachListeners(): void {
  if (listenersAttached || typeof window === 'undefined') return
  window.addEventListener('online', onOnline)
  window.addEventListener('offline', onOffline)
  listenersAttached = true
}

function detachListeners(): void {
  if (!listenersAttached || typeof window === 'undefined') return
  window.removeEventListener('online', onOnline)
  window.removeEventListener('offline', onOffline)
  listenersAttached = false
}

/** Sambungkan attempt aktif. Pemanggilan berulang tidak menambah listener atau
 * timer; unregister selalu melepas keduanya. */
export function registerAttempt(attemptId: string): void {
  if (!attemptId) return
  const previous = currentAttempt
  if (previous && previous !== attemptId) {
    registeredAttempts.delete(previous)
    const retry = retryTimers.get(previous)
    if (retry) { clearTimeout(retry); retryTimers.delete(previous) }
    const debounce = debounceTimers.get(previous)
    if (debounce) { clearTimeout(debounce); debounceTimers.delete(previous) }
  }
  currentAttempt = attemptId
  generation += 1
  registeredAttempts.add(attemptId)
  attachListeners()
  if (!flushTimer) flushTimer = setInterval(() => {
    if (currentAttempt) void flush(currentAttempt)
  }, 5000)
  if (!photoTimer) photoTimer = setInterval(() => {
    if (currentAttempt) void drainPhotos(currentAttempt)
  }, 30000)
  void refreshState(attemptId)
  scheduleFlush(attemptId, 0)
}

/** Lepas attempt aktif + hentikan semua timer/listener. ID opsional mencegah
 * cleanup effect lama mematikan attempt yang lebih baru. */
export function unregisterAttempt(attemptId?: string): void {
  if (attemptId && currentAttempt !== attemptId) return
  const old = currentAttempt
  currentAttempt = ''
  generation += 1
  if (old) registeredAttempts.delete(old)
  detachListeners()
  stopTimers()
  failures.clear()
  setState({ syncing: flushes.size > 0, pending: 0, deadLetters: 0, lastError: undefined })
}

function stopTimers(): void {
  if (flushTimer) { clearInterval(flushTimer); flushTimer = undefined }
  if (photoTimer) { clearInterval(photoTimer); photoTimer = undefined }
  for (const timer of retryTimers.values()) clearTimeout(timer)
  retryTimers.clear()
  for (const timer of debounceTimers.values()) clearTimeout(timer)
  debounceTimers.clear()
}

/** Simpan waktu mulai attempt (basis client_elapsed_ms FR-7.5). */
export function setAttemptStart(t: number): void {
  attemptStartEpoch = t
}

/** Tambah event secara durabel, lalu jadwalkan flush dengan debounce singkat.
 * Answer/flag memakai transaksi atomik dan coalescing yang melindungi row
 * in-flight; event lain tetap memakai seq atomik per attempt. */
export async function enqueue(evt: QueueRow): Promise<QueueRow> {
  const value: QueueRow = {
    ...evt,
    writer_id: evt.writer_id ?? CLIENT_WRITER_ID,
    client_ts: evt.client_ts || Date.now(),
  }
  const row = value.type === 'answer' || value.type === 'flag'
    ? await persistAnswerEvent(value, protectedIds(value.attempt_id))
    : await enqueueRow(value)
  await trimQueue(row.attempt_id)
  await refreshState(row.attempt_id)
  scheduleFlush(row.attempt_id, 120)
  return row
}

/** Durable compatibility primitive. UI recovery must reconcile server status
 * before calling this; queue absence never causes a fresh random ID. */
export async function enqueueSubmit(attemptId: string): Promise<string> {
  const existing = await getDurableSubmitState(attemptId)
  if (existing?.attempt.submit_phase === 'acked' || existing?.attempt.submit_phase === 'reconciled') {
    return existing.eventId
  }
  const state = await ensureDurableSubmit(attemptId, { client_elapsed_ms: elapsedMs() })
  if (state.duplicates.length) {
    throw { status: 409, code: 'DUPLICATE_SUBMIT', message: 'Beberapa ID submit ditemukan; rekonsiliasi server diperlukan.' }
  }
  if (state.row) {
    await trimQueue(attemptId)
    await refreshState(attemptId)
    scheduleFlush(attemptId, 120)
  }
  return state.eventId
}

/** Pemicu manual — halaman dapat memanggil setelah aksi penting. */
export function kick(): void {
  if (currentAttempt) void flush(currentAttempt)
}

function scheduleFlush(attemptId: string, delay = 120): void {
  if (!attemptId || !registeredAttempts.has(attemptId)) return
  const old = debounceTimers.get(attemptId)
  if (old) clearTimeout(old)
  const timer = setTimeout(() => {
    debounceTimers.delete(attemptId)
    if (registeredAttempts.has(attemptId)) void flush(attemptId)
  }, delay)
  debounceTimers.set(attemptId, timer)
}

/** Single-flight flush. Semua pemanggil untuk attempt yang sama menerima
 * promise yang sama, termasuk polling Done dan timer engine. */
export function flush(attemptId = currentAttempt): Promise<boolean> {
  if (!attemptId) return Promise.resolve(false)
  const existing = flushes.get(attemptId)
  if (existing) return existing
  if (!navigatorOnLine()) {
    void refreshState(attemptId)
    return Promise.resolve(false)
  }
  const atGeneration = generation
  const promise = Promise.resolve().then(() => flushInternal(attemptId, atGeneration))
  const tracked = promise.then(
    result => {
      flushes.delete(attemptId)
      setState({ syncing: flushes.size > 0 })
      return result
    },
    () => {
      flushes.delete(attemptId)
      setState({ syncing: flushes.size > 0 })
      return false
    },
  )
  flushes.set(attemptId, tracked)
  setState({ syncing: true })
  return tracked
}

async function flushInternal(attemptId: string, atGeneration: number): Promise<boolean> {
  try {
    // A finite bound prevents a producer that continuously types from keeping
    // finish() in an endless loop. The next scheduled flush picks up the rest.
    for (let batchNo = 0; batchNo < 20; batchNo++) {
      const claimId = `${CLIENT_WRITER_ID}:claim-${uuid()}`
      // Claim+readback is one IndexedDB readwrite transaction. Never send the
      // stale array read before another tab had a chance to write v2.
      const rows = await claimQueueBatch(attemptId, claimId, 50)
      if (!rows.length) {
        const all = await getQueueFor(attemptId)
        const active = all.filter(isActiveQueueRow)
        const dead = all.filter(isPendingDeadLetter)
        if (active.length) {
          throw { status: 0, code: 'SYNC_CLAIMED_ELSEWHERE', message: 'Event sedang diproses tab lain; akan dicoba lagi.' }
        }
        await reconcileAnswerDirty(attemptId)
        if (!dead.length) await drainPhotos(attemptId)
        await refreshState(attemptId, atGeneration)
        if (atGeneration === generation && currentAttempt === attemptId) {
          setState({ pending: 0, deadLetters: dead.length, lastError: dead.length ? 'Ada event yang ditolak server.' : undefined })
        }
        return dead.length === 0
      }

      const sentIds = new Set(rows.map(row => row.client_event_id))
      const protectedSet = inFlight.get(attemptId) ?? new Set<string>()
      for (const id of sentIds) protectedSet.add(id)
      inFlight.set(attemptId, protectedSet)
      try {
        const raw = await studentRequest<unknown>(`/attempts/${attemptId}/answers:sync`, {
          method: 'POST',
          scope: 'student',
          body: { events: rows.map(wireEvent), client_elapsed_ms: batchElapsedMs(rows) },
        })
        const response = normalizeSyncResponse(raw)
        if (!response) {
          throw { status: 0, code: 'BAD_RESPONSE', message: 'Balasan sinkronisasi tidak memuat acked/rejected.' }
        }
        const acked = response.acked.filter(id => sentIds.has(id))
        const rejected = response.rejected.filter(item => sentIds.has(item.client_event_id))
        const applied = await applySyncReceipt(
          attemptId, claimId, rows, acked, rejected, response.status ?? '',
        )
        await reconcileAnswerDirty(attemptId)
        trackEvent('sync.batch_sent', {
          durationMs: batchElapsedMs(rows),
          props: { count: applied.acked.length, page: '/s/attempt/:id' },
        })
        if (applied.acked.length) {
          trackEvent('funnel.answer_saved_ack', { props: { count: applied.acked.length } })
        }
        if (applied.rejected.length) {
          trackEvent('sync.dead_letter', {
            outcome: 'error',
            props: { count: applied.rejected.length, page: '/s/attempt/:id' },
          })
        }
        if (applied.acked.length && atGeneration === generation && currentAttempt === attemptId) {
          setState({ lastAckedAt: Date.now() })
        }
        const handled = new Set([...applied.acked, ...applied.rejected])
        const unhandled = rows.filter(row => !handled.has(row.client_event_id))
        if (unhandled.length) {
          throw { status: 0, code: 'INCOMPLETE_SYNC', message: 'Sebagian event belum dikonfirmasi untuk claim/version ini.' }
        }
      } finally {
        // Release only this claim. send_attempted remains durably set so a new
        // payload can never reuse the idempotency key after timeout/error.
        await releaseQueueClaims(attemptId, claimId)
        for (const id of sentIds) protectedSet.delete(id)
        if (!protectedSet.size) inFlight.delete(attemptId)
      }
    }
    throw { status: 0, code: 'SYNC_BUSY', message: 'Antrean masih berubah — coba kirim lagi.' }
  } catch (e) {
    const err = e as { status?: number; code?: string; message?: string }
    if (atGeneration === generation && currentAttempt === attemptId) {
      setState({ lastError: errMessage(e) })
    }
    if (err?.status === 401 || err?.code === 'SESSION_EXPIRED') {
      stopTimers()
      return false
    }
    const count = (failures.get(attemptId) ?? 0) + 1
    failures.set(attemptId, count)
    trackEvent('sync.retry', {
      outcome: 'error', errorCode: err?.code, props: { retry_count: count, page: '/s/attempt/:id' },
    })
    scheduleRetry(attemptId, count)
    await refreshState(attemptId, atGeneration)
    return false
  }
}

/** Wait for a flush and re-read the queue. A second pass handles an event that
 * was enqueued while an earlier request was in flight. */
export async function flushAndWait(attemptId: string): Promise<boolean> {
  const first = await flush(attemptId)
  if (!first) return false
  const rows = await getQueueFor(attemptId)
  if (rows.some(isActiveQueueRow)) {
    const second = await flush(attemptId)
    if (!second) return false
  }
  const finalRows = await getQueueFor(attemptId)
  const clean = !finalRows.some(isActiveQueueRow) && !finalRows.some(isPendingDeadLetter)
  await refreshState(attemptId)
  return clean
}

export interface QueueSnapshot {
  pending: number
  deadLetters: number
  resolvedDeadLetters: number
  rejected: number
  rows: QueueRow[]
}

export async function getQueueSnapshot(attemptId: string): Promise<QueueSnapshot> {
  const rows = await getQueueFor(attemptId)
  const dead = rows.filter(row => row.dead_letter)
  return {
    rows,
    pending: rows.filter(isActiveQueueRow).length,
    deadLetters: rows.filter(isPendingDeadLetter).length,
    resolvedDeadLetters: dead.filter(row => Boolean(row.resolved_at)).length,
    rejected: dead.length,
  }
}

/** Kirim foto setelah antrean jawaban bersih. Hanya 4xx definitif yang boleh
 * menghapus foto; sesi expired, timeout, rate-limit dan 5xx tetap di-retry. */
export function drainPhotos(attemptId: string): Promise<void> {
  const existing = photoFlushes.get(attemptId)
  if (existing) return existing
  const promise = drainPhotosInternal(attemptId)
  const tracked = promise.finally(() => photoFlushes.delete(attemptId))
  photoFlushes.set(attemptId, tracked)
  return tracked
}

async function drainPhotosInternal(attemptId: string): Promise<void> {
  const pending = await getPendingPhotos(attemptId)
  for (const photo of pending) {
    const blob = dataUrlToBlob(photo.data_url)
    if (!blob) {
      // A malformed local data URL can never succeed; this is not an HTTP
      // transient failure and is safe to discard.
      await deletePhoto(photo.id)
      continue
    }
    const form = new FormData()
    form.append('photo', blob, `${photo.id}.jpg`)
    try {
      const res = await postSnapshotForm(attemptId, form, 30_000)
      if (res.ok) {
        await deletePhoto(photo.id)
        continue
      }
      if (shouldDeletePhotoAfterResponse(res.status)) {
        await deletePhoto(photo.id)
        continue
      }
      if (currentAttempt === attemptId) {
        setState({ lastError: `Foto belum terkirim (HTTP ${res.status}); akan dicoba lagi.` })
      }
      break
    } catch (e) {
      if (currentAttempt === attemptId) setState({ lastError: `Foto belum terkirim: ${errMessage(e)}` })
      break
    }
  }
}

/** Pesan ramah (bahasa siswa) dari exception api()/fetch. */
export function errMessage(e: unknown): string {
  const err = e as { message?: string; code?: string }
  if (err?.code === 'NETWORK' || err?.message?.includes('Failed to fetch')) {
    return 'Tidak ada koneksi internet — jawaban tersimpan di perangkat.'
  }
  return userFacingErrorMessage(e, 'Terjadi kesalahan. Coba lagi.')
}

/* ------------------------------ internal ------------------------------ */

function onOnline(): void {
  setState({ online: true })
  if (currentAttempt) void flush(currentAttempt)
}

function onOffline(): void {
  setState({ online: false })
}

function elapsedMs(): number {
  return attemptStartEpoch > 0 ? Math.max(0, Date.now() - attemptStartEpoch) : 0
}

/** Submit elapsed is part of its immutable envelope. Never replace it with the
 * time at which a later retry happens to run. Non-submit batches retain the
 * existing attempt-elapsed behavior. */
function batchElapsedMs(rows: QueueRow[]): number {
  const submit = rows.find(row => row.type === 'submit')
  if (!submit) return elapsedMs()
  const value = Number(submit.payload.client_elapsed_ms)
  return Number.isFinite(value) && value >= 0 ? Math.round(value) : 0
}

function scheduleRetry(attemptId: string, count: number): void {
  if (!registeredAttempts.has(attemptId) || !navigatorOnLine()) return
  const old = retryTimers.get(attemptId)
  if (old) clearTimeout(old)
  const timer = setTimeout(() => {
    retryTimers.delete(attemptId)
    if (registeredAttempts.has(attemptId)) void flush(attemptId)
  }, backoffDelay(count))
  retryTimers.set(attemptId, timer)
}

function wireEvent(row: QueueRow): Record<string, unknown> {
  // Jangan bocorkan status lokal/dead-letter ke kontrak API backend.
  return {
    client_event_id: row.client_event_id,
    attempt_id: row.attempt_id,
    type: row.type,
    ...(row.question_id ? { question_id: row.question_id } : {}),
    payload: row.payload,
    client_ts: row.client_ts,
    seq: row.seq,
  }
}

function dataUrlToBlob(dataUrl: string): Blob | null {
  try {
    const [head, b64] = dataUrl.split(',')
    if (!head || !b64) return null
    const mime = head.match(/:(.*?);/)?.[1] || 'image/jpeg'
    const binary = atob(b64)
    const bytes = new Uint8Array(binary.length)
    for (let i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i)
    return new Blob([bytes], { type: mime })
  } catch { return null }
}

// Session expiration/logout must not leave timers or listeners running with a
// previous account's attempt id.
registerStudentSessionCleanup(session => {
  if (session.scope === 'student') unregisterAttempt()
})
