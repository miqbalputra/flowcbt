import test from 'node:test'
import assert from 'node:assert/strict'
import {
  deterministicSubmitEventId,
  normalizeSubmitElapsed,
  planSubmitRecovery,
  mergeAttemptRecord,
  isScoreHiddenError,
  shouldStopDonePolling,
  serverOnlyFinalView,
  sameSessionBinding,
  sameSessionCleanupBinding,
  refreshDecision,
} from './remediation-utils.ts'
import {
  claimQueueRow,
  canApplyQueueReceipt,
  releaseQueueClaim,
  QUEUE_CLAIM_LEASE_MS,
} from './queue-utils.ts'
import { findCoalescibleEvent } from './offline-utils.ts'

const attempt = (patch = {}) => ({
  attempt_id: 'a1', exam_name: 'Ujian', questions: [], deadline_at: 0,
  server_offset: 0, started_at: 1, status: 'in_progress', ...patch,
})

const directState = (patch = {}) => ({
  attempt_id: 'a1',
  status: 'pending_sync',
  submit_event_id: 'direct-a1',
  submit_phase: 'send_attempted',
  submit_client_elapsed_ms: 1234,
  queue_submit_event_id: 'direct-a1',
  queue_submit_attempt_id: 'a1',
  queue_submit_elapsed_ms: 1234,
  submit_transport: 'direct',
  submit_envelope: {
    client_event_id: 'direct-a1', attempt_id: 'a1', type: 'submit',
    payload: { client_elapsed_ms: 1234 }, client_ts: 10, seq: 2, transport: 'direct',
  },
  ...patch,
})

test('submit elapsed normalization is nonnegative, rounded, and fail-closed', () => {
  assert.equal(normalizeSubmitElapsed(1234), 1234)
  assert.equal(normalizeSubmitElapsed(1234.4), 1234)
  assert.equal(normalizeSubmitElapsed('1234.6'), 1235)
  assert.equal(normalizeSubmitElapsed(0), 0)
  assert.equal(normalizeSubmitElapsed(-0), 0)
  for (const value of [undefined, null, '', ' ', false, true, -1, Infinity, NaN, Number.MAX_SAFE_INTEGER + 1]) {
    assert.equal(normalizeSubmitElapsed(value), undefined, String(value))
  }
})

test('ACKed submit with missing queue completes from server without a new event', () => {
  const state = {
    status: 'pending_sync', submit_event_id: 'submit-a1', submit_phase: 'send_attempted',
    queue_submit_event_id: undefined,
  }
  assert.deepEqual(planSubmitRecovery('a1', state, 'submitted'), {
    action: 'complete-final', eventId: 'submit-a1',
  })
  assert.deepEqual(planSubmitRecovery('a1', state, 'graded'), {
    action: 'complete-final', eventId: 'submit-a1',
  })
})

test('missing queue after ambiguous legacy send is reconcile-only, never a guessed direct retry', () => {
  const plan = planSubmitRecovery('a1', {
    status: 'pending_sync', submit_event_id: 'submit-a1', submit_phase: 'send_attempted',
  }, 'in_progress')
  assert.deepEqual(plan, { action: 'reconcile-only', eventId: 'submit-a1' })
  assert.notEqual(plan.eventId, deterministicSubmitEventId('another-attempt'))
})

test('only the original sync envelope or a fully bound direct record may be retried', () => {
  const envelope = {
    client_event_id: 'submit-a1', attempt_id: 'a1', type: 'submit',
    payload: { client_elapsed_ms: 1234 }, client_ts: 10, seq: 2, transport: 'answers:sync',
  }
  assert.deepEqual(planSubmitRecovery('a1', {
    status: 'pending_sync', submit_event_id: 'submit-a1', submit_phase: 'send_attempted',
    submit_envelope: envelope,
  }, 'in_progress'), { action: 'flush-same-id', eventId: 'submit-a1' })
  assert.deepEqual(planSubmitRecovery('a1', directState(), 'in_progress'), {
    action: 'retry-same-id', eventId: 'direct-a1',
  })
  assert.deepEqual(planSubmitRecovery('a1', directState(), 'submitted'), {
    action: 'complete-final', eventId: 'direct-a1',
  })
})

test('direct envelope tanpa submit_event_id adalah reconcile-only bahkan saat server final', () => {
  const state = directState({ submit_event_id: undefined })
  for (const serverStatus of ['in_progress', 'submitted']) {
    assert.deepEqual(planSubmitRecovery('a1', state, serverStatus), {
      action: 'reconcile-only', eventId: 'direct-a1',
    })
  }
  assert.deepEqual(planSubmitRecovery('a1', { submit_transport: 'direct' }, 'submitted'), {
    action: 'reconcile-only', eventId: '',
  })
})

test('direct mismatch attempt/envelope/row/elapsed adalah conflict tanpa ID baru', () => {
  const cases = [
    directState({ attempt_id: 'attempt-lain' }),
    directState({ queue_submit_attempt_id: 'attempt-lain' }),
    directState({ queue_submit_event_id: 'row-lain' }),
    directState({ queue_submit_elapsed_ms: 9999 }),
    directState({
      submit_envelope: {
        client_event_id: 'envelope-lain', attempt_id: 'a1', type: 'submit',
        payload: { client_elapsed_ms: 1234 }, client_ts: 10, seq: 2, transport: 'direct',
      },
    }),
    directState({
      submit_envelope: {
        client_event_id: 'direct-a1', attempt_id: 'attempt-lain', type: 'submit',
        payload: { client_elapsed_ms: 1234 }, client_ts: 10, seq: 2, transport: 'direct',
      },
    }),
  ]
  for (const state of cases) {
    const plan = planSubmitRecovery('a1', state, 'submitted')
    assert.equal(plan.action, 'conflict')
    assert.notEqual(plan.eventId, deterministicSubmitEventId('a1'))
  }
})

test('two tabs without local state derive the same bounded deterministic ID', () => {
  const left = planSubmitRecovery('a1', {}, 'in_progress')
  const right = planSubmitRecovery('a1', {}, 'in_progress')
  assert.equal(left.action, 'create-deterministic')
  assert.equal(left.eventId, right.eventId)
  assert.equal(deterministicSubmitEventId('x'.repeat(200)).length <= 64, true)
})

test('stale whole-record save cannot erase submit ACK or downgrade final status', () => {
  const existing = attempt({
    status: 'submitted', submit_event_id: 'submit-a1', submit_phase: 'acked',
    submit_result: { status: 'submitted', final_score: 90 }, submit_version: 4,
  })
  const stale = attempt({ status: 'pending_sync', submit_version: 2 })
  const merged = mergeAttemptRecord(existing, stale)
  assert.equal(merged.status, 'submitted')
  assert.equal(merged.submit_event_id, 'submit-a1')
  assert.equal(merged.submit_phase, 'acked')
  assert.deepEqual(merged.submit_result, { status: 'submitted', final_score: 90 })
  assert.equal(merged.submit_version, 4)
})

test('Done keeps polling submitted, pending manual score, and hidden score', () => {
  const released = { status: 'graded', final_score: 88, final_score_pending: false, show_score: true }
  assert.equal(shouldStopDonePolling('submitted', released), false)
  assert.equal(shouldStopDonePolling('graded', { ...released, final_score_pending: true }), false)
  assert.equal(shouldStopDonePolling('graded', null), false)
  assert.equal(shouldStopDonePolling('graded', { ...released, show_score: false }), false)
  assert.equal(shouldStopDonePolling('graded', released), true)
  assert.equal(shouldStopDonePolling('disqualified', released), true)
  assert.equal(shouldStopDonePolling('disqualified', null), true)
  assert.equal(shouldStopDonePolling('expired', released), true)
  assert.equal(shouldStopDonePolling('expired', null), true)
})

test('Done server-final tanpa record lokal menjadi terminal tanpa recovery/event palsu', () => {
  assert.deepEqual(serverOnlyFinalView(null, 'submitted'), {
    view: 'done',
    message: 'Status pengiriman dikonfirmasi server pada device ini. Melanjutkan polling hasil…',
  })
  assert.equal(serverOnlyFinalView(undefined, 'graded')?.view, 'done')
  assert.equal(serverOnlyFinalView(null, 'expired')?.view, 'terminal')
  assert.equal(serverOnlyFinalView(null, 'disqualified')?.view, 'terminal')
  assert.equal(serverOnlyFinalView(null, 'in_progress'), null)
  assert.equal(serverOnlyFinalView(null, 'status-baru'), null)
  assert.equal(serverOnlyFinalView(attempt({ status: 'in_progress' }), 'submitted'), null,
    'record lokal tetap memakai jalur recovery/reconciliation existing')
})

test('only 403 SCORE_HIDDEN maps to null; other failures remain errors', () => {
  assert.equal(isScoreHiddenError({ status: 403, code: 'SCORE_HIDDEN' }), true)
  assert.equal(isScoreHiddenError({ status: 403, code: 'FORBIDDEN' }), false)
  assert.equal(isScoreHiddenError({ status: 401, code: 'SCORE_HIDDEN' }), false)
  assert.equal(isScoreHiddenError({ status: 404, code: 'NOT_FOUND' }), false)
  assert.equal(isScoreHiddenError({ status: 500, code: 'ERROR' }), false)
})

const session = (patch = {}) => ({
  scope: 'student', account: 'account-a', generation: 3,
  accessToken: 'access-a', refreshToken: 'refresh-a', ...patch,
})

test('stale refresh response is bound to account, generation, and refresh token', () => {
  const captured = session()
  assert.equal(sameSessionBinding(captured, session()), true)
  assert.equal(sameSessionBinding(captured, session({ generation: 4 })), false)
  assert.equal(sameSessionBinding(captured, session({ account: 'account-b' })), false)
  assert.equal(sameSessionBinding(captured, session({ refreshToken: 'refresh-b' })), false)
  assert.equal(refreshDecision(captured, session({ refreshToken: 'refresh-b', accessToken: 'access-b' })), 'use-current')
  assert.equal(refreshDecision(captured, session({ generation: 4 })), 'stale')
  assert.equal(refreshDecision(captured, session()), 'refresh')
})

test('old logout cleanup cannot clear a newer session or account key', () => {
  const old = session()
  assert.equal(sameSessionCleanupBinding(old, session()), true)
  assert.equal(sameSessionCleanupBinding(old, session({ accessToken: 'new-access' })), false)
  assert.equal(sameSessionCleanupBinding(old, session({ account: 'new-account' })), false)
  assert.equal(sameSessionCleanupBinding(old, session({ generation: 4 })), false)
  assert.equal(sameSessionCleanupBinding(old, session({ refreshToken: 'new-refresh' })), false)
})

function modelRow(id, answer, seq, writer) {
  return {
    client_event_id: id, attempt_id: 'a1', question_id: 'q1', type: 'answer',
    payload: { answer }, client_ts: seq, seq, writer_id: writer,
  }
}

test('browser-model: tab B v2 cannot reuse tab A ID after claim and ACK v1 cannot delete v2', () => {
  const now = 1000
  const tabARead = modelRow('tab-a-v1', 'v1', 1, 'tab-a')
  const claimedA = claimQueueRow(tabARead, 'claim-a', now)
  assert.equal(claimedA.send_attempted, true)
  assert.equal(claimedA.claim_id, 'claim-a')

  // A different writer always receives a new ID; it never mutates claimed v1.
  const tabBRow = modelRow('tab-b-v2', 'v2', 2, 'tab-b')
  assert.notEqual(tabBRow.client_event_id, claimedA.client_event_id)
  assert.equal(findCoalescibleEvent([claimedA], {
    question_id: 'q1', type: 'answer', writer_id: 'tab-b',
  }), undefined)
  let rows = [claimedA, tabBRow]

  // A competing claim cannot send the same live row.
  assert.equal(claimQueueRow(claimedA, 'claim-b', now + 1), null)
  const ackV1Valid = canApplyQueueReceipt(rows[0], claimedA, 'claim-a')
  assert.equal(ackV1Valid, true)
  rows = rows.filter(row => !(row.client_event_id === 'tab-a-v1' && ackV1Valid))
  assert.deepEqual(rows.map(row => [row.client_event_id, row.payload.answer]), [['tab-b-v2', 'v2']])
})

test('browser-model: stale claim/read cannot send v1 after v2 commit', () => {
  const now = 5000
  const staleRead = modelRow('tab-a-v1', 'v1', 1, 'tab-a')
  const v2 = modelRow('tab-b-v2', 'v2', 2, 'tab-b')
  // The transaction claims the latest row, not the stale array held by tab A.
  const latest = [v2]
  const claimed = latest.map(row => claimQueueRow(row, 'claim-a', now)).filter(Boolean)
  assert.equal(claimed.length, 1)
  assert.equal(claimed[0].payload.answer, 'v2')
  assert.equal(canApplyQueueReceipt(staleRead, staleRead, 'claim-a'), false)
  assert.equal(canApplyQueueReceipt(v2, staleRead, 'claim-a'), false)
})

test('browser-model: only the same writer may coalesce an unclaimed row', () => {
  const row = modelRow('tab-a-v1', 'v1', 1, 'tab-a')
  assert.equal(findCoalescibleEvent([row], {
    question_id: 'q1', type: 'answer', writer_id: 'tab-a',
  })?.client_event_id, 'tab-a-v1')
  assert.equal(findCoalescibleEvent([row], {
    question_id: 'q1', type: 'answer', writer_id: 'tab-b',
  }), undefined)
})

test('browser-model: claim lease expires but send_attempted remains protected', () => {
  const row = modelRow('event-1', 'v1', 1, 'tab-a')
  const claimed = claimQueueRow(row, 'claim-a', 1000, QUEUE_CLAIM_LEASE_MS)
  assert.equal(claimQueueRow(claimed, 'claim-b', 1000 + QUEUE_CLAIM_LEASE_MS - 1), null)
  const stolen = claimQueueRow(claimed, 'claim-b', 1000 + QUEUE_CLAIM_LEASE_MS + 1)
  assert.equal(stolen.claim_id, 'claim-b')
  assert.equal(stolen.send_attempted, true)
  const released = releaseQueueClaim(stolen, 'claim-b')
  assert.equal(released.claim_id, undefined)
  assert.equal(released.send_attempted, true)
  assert.equal(releaseQueueClaim(released, 'another-claim'), released)
})

test('browser-model: ACK with wrong claim or changed payload never deletes a row', () => {
  const claimed = claimQueueRow(modelRow('event-1', 'v1', 1, 'tab-a'), 'claim-a', 1000)
  const newerSameId = { ...claimed, payload: { answer: 'v2' }, seq: 2, client_ts: 2 }
  assert.equal(canApplyQueueReceipt(newerSameId, claimed, 'claim-a'), false)
  assert.equal(canApplyQueueReceipt(claimed, claimed, 'claim-b'), false)
  assert.equal(canApplyQueueReceipt(claimed, claimed, 'claim-a'), true)
})
