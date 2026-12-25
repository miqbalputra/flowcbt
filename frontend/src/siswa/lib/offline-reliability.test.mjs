import test from 'node:test'
import assert from 'node:assert/strict'
import {
  unwrapData,
  normalizeSyncResponse,
  shouldDeletePhotoAfterResponse,
  isSuccessfulSubmitStatus,
  backoffDelay,
  findCoalescibleEvent,
} from './offline-utils.ts'

test('student envelopes normalize flat and nested data consistently', () => {
  assert.deepEqual(unwrapData({ data: { violations: 2, should_auto_submit: true } }), {
    violations: 2,
    should_auto_submit: true,
  })
  assert.deepEqual(unwrapData({ attempt_id: 'a1' }), { attempt_id: 'a1' })
  const sync = normalizeSyncResponse({
    data: {
      acked: ['a1'],
      rejected: [{ client_event_id: 'r1', reason: 'late_after_deadline' }],
      status: 'submitted',
    },
  })
  assert.deepEqual(sync?.acked, ['a1'])
  assert.deepEqual(sync?.rejected, [{ client_event_id: 'r1', reason: 'late_after_deadline' }])
  assert.equal(sync?.status, 'submitted')
  assert.equal(normalizeSyncResponse({ data: { acked: ['a1'] } }), null)
})

test('transient photo responses never delete the local photo', () => {
  for (const status of [0, 401, 408, 429, 500, 502, 503]) {
    assert.equal(shouldDeletePhotoAfterResponse(status), false, `HTTP ${status}`)
  }
  for (const status of [400, 403, 404, 409, 410, 422]) {
    assert.equal(shouldDeletePhotoAfterResponse(status), true, `HTTP ${status}`)
  }
  assert.equal(shouldDeletePhotoAfterResponse(200), false)
})

test('only submitted/graded are accepted; terminal and legacy empty status are not success', () => {
  assert.equal(isSuccessfulSubmitStatus('submitted'), true)
  assert.equal(isSuccessfulSubmitStatus('graded'), true)
  assert.equal(isSuccessfulSubmitStatus('in_progress'), false)
  assert.equal(isSuccessfulSubmitStatus('pending_sync'), false)
  assert.equal(isSuccessfulSubmitStatus('expired'), false)
  assert.equal(isSuccessfulSubmitStatus('disqualified'), false)
  // A legacy 2xx without status needs independent status reconciliation; it is
  // not evidence of accepted submit. api() throws for HTTP 409/410.
  assert.equal(isSuccessfulSubmitStatus(undefined), false)
  assert.equal(isSuccessfulSubmitStatus(null), false)
})

test('backoff is exponential, jittered, and capped', () => {
  assert.equal(backoffDelay(1, () => 0), 500)
  assert.equal(backoffDelay(2, () => 0), 1000)
  assert.equal(backoffDelay(3, () => 0), 2000)
  assert.equal(backoffDelay(1, () => 1), 1500)
  assert.equal(backoffDelay(99, () => 1), 30000)
  assert.notEqual(backoffDelay(4, () => 0.25), backoffDelay(4, () => 0.75))
})

test('coalescing protects in-flight and dead-letter rows', () => {
  const rows = [
    { client_event_id: 'old', question_id: 'q1', type: 'answer', seq: 1 },
    { client_event_id: 'new', question_id: 'q1', type: 'answer', seq: 2 },
    { client_event_id: 'other', question_id: 'q2', type: 'answer', seq: 3 },
    { client_event_id: 'dead', question_id: 'q1', type: 'answer', seq: 4, dead_letter: true },
    { client_event_id: 'sent', question_id: 'q1', type: 'answer', seq: 5, send_attempted: true },
  ]
  assert.equal(findCoalescibleEvent(rows, { question_id: 'q1', type: 'answer' })?.client_event_id, 'new')
  assert.equal(findCoalescibleEvent(rows, { question_id: 'q1', type: 'answer' }, new Set(['new']))?.client_event_id, 'old')
  assert.equal(findCoalescibleEvent(rows, { question_id: 'q1', type: 'flag' }), undefined)
  assert.equal(findCoalescibleEvent(rows, { type: 'answer' }), undefined)
  assert.equal(findCoalescibleEvent([rows[4]], { question_id: 'q1', type: 'answer' }), undefined)
})
