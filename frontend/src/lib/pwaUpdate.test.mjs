import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createPWAUpdateController, preparePWAUpdateReopen } from './pwaRegister.ts'
import { PWA_CLEANUP_PHASE, PWA_REOPEN_INSTRUCTION } from './pwaLifecycle.ts'
import {
  PWAUpdateDeferredError,
  hasUnfinishedAttempt,
  hasUnresolvedPWAWork,
  shouldDeferPWAUpdate,
} from './pwaUpdateUtils.ts'
import { isFinalAttemptStatus } from '../siswa/lib/offline-utils.ts'

function eventTarget(extra = {}) {
  const listeners = new Map()
  return Object.assign(extra, {
    addEventListener(type, callback) {
      const values = listeners.get(type) ?? new Set()
      values.add(callback)
      listeners.set(type, values)
    },
    removeEventListener(type, callback) { listeners.get(type)?.delete(callback) },
    dispatch(type) { for (const callback of [...(listeners.get(type) ?? [])]) callback() },
  })
}

function worker(id) {
  return eventTarget({
    id,
    state: 'installing',
    messages: [],
    postMessage(value) { this.messages.push(value) },
  })
}

test('deploy B hanya menunggu natural; tidak ada message aktivasi atau controllerchange reload', async () => {
  const container = eventTarget({ controller: worker('client-A') })
  const registration = eventTarget({ installing: null, waiting: null })
  const events = []
  const controller = createPWAUpdateController({
    container,
    registration,
    onNeedRefresh: () => events.push('need-refresh'),
  })
  const workerB = worker('worker-B')
  registration.installing = workerB
  registration.dispatch('updatefound')
  workerB.state = 'installed'
  registration.waiting = workerB
  workerB.dispatch('statechange')
  assert.deepEqual(events, ['need-refresh'])
  assert.equal(controller.hasWaiting(), true)

  container.dispatch('controllerchange')
  assert.deepEqual(events, ['need-refresh'])
  assert.equal(await preparePWAUpdateReopen(undefined, controller), PWA_REOPEN_INSTRUCTION)
  assert.deepEqual(workerB.messages, [])
  container.controller = workerB
  container.dispatch('controllerchange')
  assert.deepEqual(events, ['need-refresh'])
  assert.deepEqual(workerB.messages, [])
  controller.dispose()
})

test('first install bukan update dan instruksi natural tidak mengklaim update aktif', () => {
  const container = eventTarget({ controller: null })
  const registration = eventTarget({ installing: null, waiting: null })
  let prompts = 0
  const controller = createPWAUpdateController({
    container, registration, onNeedRefresh: () => { prompts += 1 },
  })
  const firstWorker = worker('first')
  registration.installing = firstWorker
  registration.dispatch('updatefound')
  firstWorker.state = 'installed'
  firstWorker.dispatch('statechange')
  assert.equal(prompts, 0)
  controller.dispose()

  assert.equal(PWA_CLEANUP_PHASE, 'natural-activate')
  assert.match(PWA_REOPEN_INSTRUCTION, /Versi baru belum aktif/)
  assert.match(PWA_REOPEN_INSTRUCTION, /tutup SEMUA tab FlowCBT/)
  assert.match(PWA_REOPEN_INSTRUCTION, /semua jawaban terkirim/)
})

const pwaAttempt = (patch = {}) => ({
  attempt_id: 'a1',
  status: 'submitted',
  submit_event_id: 'submit-a1',
  submit_phase: 'acked',
  submit_queue_reconciled_at: 100,
  ...patch,
})
const pwaState = (rows, queue = [], deadLetters = []) => ({
  rows, queue, deadLetters, isFinal: isFinalAttemptStatus,
})

test('attempt aktif, metadata tidak lengkap, dan DB error menunda update', async () => {
  assert.equal(hasUnfinishedAttempt([
    { status: 'submitted' }, { status: 'graded' }, { status: 'expired' }, { status: 'disqualified' },
  ], isFinalAttemptStatus), false)
  for (const status of ['in_progress', 'pending_sync', 'status-baru']) {
    assert.equal(hasUnfinishedAttempt([{ status }], isFinalAttemptStatus), true)
  }
  let loaded = false
  assert.equal(await shouldDeferPWAUpdate('/s/attempt/a-1', async () => {
    loaded = true
    throw new Error('tidak boleh dibaca pada route attempt')
  }), true)
  assert.equal(loaded, false)
  assert.equal(await shouldDeferPWAUpdate('/s/exams', async () => pwaState([
    { attempt_id: 'a1', status: 'in_progress' },
  ])), true)
  assert.equal(await shouldDeferPWAUpdate('/s/exams', async () => pwaState([
    { attempt_id: 'a1', status: 'submitted' },
  ])), true, 'status final tanpa metadata submit tidak cukup')
  assert.equal(await shouldDeferPWAUpdate('/s/exams', async () => pwaState([pwaAttempt()])), false)
  assert.equal(await shouldDeferPWAUpdate('/s/exams', async () => ({
    rows: [pwaAttempt()], isFinal: isFinalAttemptStatus,
  })), true, 'queue/dead-letter yang tidak dibaca fail-closed')
  assert.equal(await shouldDeferPWAUpdate('/s/exams', async () => { throw new Error('IndexedDB blocked') }), true)
})

test('PWA guard memeriksa attempt ID, envelope, queue/dead-letter, dan reconciliation time', () => {
  assert.equal(hasUnresolvedPWAWork(pwaState([pwaAttempt()])), false)
  assert.equal(hasUnresolvedPWAWork(pwaState([pwaAttempt({ attempt_id: '' })])), true)
  assert.equal(hasUnresolvedPWAWork(pwaState([pwaAttempt(), pwaAttempt()])), true)
  assert.equal(hasUnresolvedPWAWork(pwaState([pwaAttempt({
    submit_envelope: { attempt_id: 'lain', client_event_id: 'submit-a1', transport: 'answers:sync' },
  })])), true)
  assert.equal(hasUnresolvedPWAWork(pwaState([pwaAttempt({
    submit_transport: 'direct',
  })])), true, 'direct tanpa envelope asli tidak aman untuk update')
  assert.equal(hasUnresolvedPWAWork(pwaState([pwaAttempt()], [
    { attempt_id: 'a1', client_event_id: 'answer-1', type: 'answer', dead_letter: false },
  ])), true)
  assert.equal(hasUnresolvedPWAWork(pwaState([pwaAttempt()], [], [
    { attempt_id: 'a1', client_event_id: 'answer-1', type: 'answer', dead_letter: true },
  ])), true)
  assert.equal(hasUnresolvedPWAWork(pwaState([pwaAttempt()], [
    { attempt_id: 'orphan', client_event_id: 'answer-1', type: 'answer', dead_letter: true, resolved_at: 100 },
  ])), true)
  assert.equal(hasUnresolvedPWAWork(pwaState([pwaAttempt()], [], [
    { attempt_id: 'a1', client_event_id: 'answer-1', type: 'answer', dead_letter: true, resolved_at: 100 },
  ])), false, 'resolved audit tidak memblokir update')
  assert.equal(hasUnresolvedPWAWork(pwaState([pwaAttempt({ submit_queue_reconciled_at: 99 })], [], [
    { attempt_id: 'a1', client_event_id: 'answer-1', type: 'answer', dead_letter: true, resolved_at: 100 },
  ])), true, 'reconciliation yang lebih lama daripada resolusi adalah stale')
  assert.equal(hasUnresolvedPWAWork(pwaState([
    { attempt_id: 'expired-1', status: 'expired' },
  ])), false, 'terminal tanpa submit/queue tidak mempunyai kerja unresolved')
  assert.equal(hasUnresolvedPWAWork(pwaState([
    { attempt_id: 'expired-1', status: 'expired' },
  ], [], [
    { attempt_id: 'expired-1', client_event_id: 'answer-1', dead_letter: true, resolved_at: 100 },
  ])), true, 'queue terminal tetap memerlukan reconciliation timestamp')
})

test('queue baru setelah recheck tetap tidak menghasilkan aktivasi atau reload', async () => {
  const events = []
  const container = eventTarget({ controller: worker('client-A') })
  const registration = eventTarget({ installing: null, waiting: null })
  const controller = createPWAUpdateController({
    container,
    registration,
    onNeedRefresh: () => events.push('need-refresh'),
  })
  const workerB = worker('worker-B')
  registration.waiting = workerB
  let state = pwaState([pwaAttempt()])
  await assert.rejects(preparePWAUpdateReopen(async () => {
    state = pwaState([pwaAttempt()], [
      { attempt_id: 'a1', client_event_id: 'answer-new', type: 'answer', dead_letter: false },
    ])
    if (await shouldDeferPWAUpdate('/s/exams', async () => state)) throw new PWAUpdateDeferredError()
  }, controller), PWAUpdateDeferredError)
  assert.deepEqual(workerB.messages, [])

  // Queue dapat muncul SETELAH guard sukses. Tidak ada consent kepada worker
  // sehingga race ini tidak dapat mengaktifkan/menghapus/memuat ulang client.
  state = pwaState([pwaAttempt()])
  const instruction = await preparePWAUpdateReopen(async () => {
    if (await shouldDeferPWAUpdate('/s/exams', async () => state)) throw new PWAUpdateDeferredError()
    state = pwaState([pwaAttempt()], [
      { attempt_id: 'a1', client_event_id: 'answer-after-guard', type: 'answer', dead_letter: false },
    ])
  }, controller)
  assert.equal(instruction, PWA_REOPEN_INSTRUCTION)
  assert.deepEqual(workerB.messages, [])
  container.controller = workerB
  container.dispatch('controllerchange')
  assert.deepEqual(events, [])
  assert.deepEqual(workerB.messages, [])
  controller.dispose()
})

test('source SW/client tidak mempunyai aktivasi, claim, reload, atau purge legacy paksa', () => {
  const sw = readFileSync(new URL('../sw.ts', import.meta.url), 'utf8')
  const register = readFileSync(new URL('./pwaRegister.ts', import.meta.url), 'utf8')
  const lifecycle = readFileSync(new URL('./pwaLifecycle.ts', import.meta.url), 'utf8')
  const vite = readFileSync(new URL('../../vite.config.ts', import.meta.url), 'utf8')
  assert.equal(sw.includes("addEventListener('install'"), false)
  assert.equal(sw.includes("addEventListener('activate'"), false)
  assert.equal(sw.includes("addEventListener('message'"), false)
  assert.ok(sw.includes('cleanupOutdatedCaches()'), 'cleanup precache hanya pada aktivasi natural Workbox')
  for (const forbidden of ['self.skipWaiting', 'self.clients.claim', 'purgeLegacyApiCaches']) {
    assert.equal(sw.includes(forbidden), false, forbidden)
  }
  for (const forbidden of ["addEventListener('controllerchange'", 'window.location.reload', '.postMessage(']) {
    assert.equal(register.includes(forbidden), false, forbidden)
  }
  assert.match(lifecycle, /Coordinated-deploy gate|coordinated-deploy gate/)
  assert.match(vite, /registerType:\s*'prompt'/)
  assert.match(vite, /injectRegister:\s*false/)
  assert.doesNotMatch(vite, /registerType:\s*'autoUpdate'/)
})
