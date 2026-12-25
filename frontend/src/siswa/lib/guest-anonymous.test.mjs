import test from 'node:test'
import assert from 'node:assert/strict'
import { buildGuestLoginBody, isAnonymousGuestResponse } from './guest-utils.ts'
import {
  GUEST_IDEMPOTENCY_HEADER,
  GUEST_IDEMPOTENCY_PREFIX,
  sha256Hex,
  canonicalGuestIdentity,
  guestIdentityFingerprint,
  guestIdempotencyStorageKey,
  guestExamScopeFromStudent,
  prepareGuestIdempotency,
  completeGuestIdempotency,
  cleanupGuestIdempotency,
} from './guest-idempotency.ts'

function memoryStorage() {
  const values = new Map()
  return {
    get length() { return values.size },
    key: index => [...values.keys()][index] ?? null,
    getItem: key => values.get(key) ?? null,
    setItem: (key, value) => values.set(key, String(value)),
    removeItem: key => values.delete(key),
    values,
  }
}

const UUID_1 = '11111111-1111-4111-8111-111111111111'
const UUID_2 = '22222222-2222-4222-8222-222222222222'
const UUID_3 = '33333333-3333-4333-8333-333333333333'
const guest = (patch = {}) => ({
  exam_code: ' demo01 ', token: 'EXAM-TOKEN-SECRET', name: ' Budi ', gender: 'l', class_name: ' X-1 ', ...patch,
})

test('guest payload is allowlisted and never forwards identity-linking fields', () => {
  const legacyCardField = 'card' + '_number'
  const body = buildGuestLoginBody({
    exam_code: ' demo01 ',
    token: ' abc123 ',
    name: '  Budi  ',
    gender: 'L',
    class_name: ' X-1 ',
    nis: '2001',
    [legacyCardField]: 'TS26-TEST-1',
    student_code: 'REGISTERED',
  })
  assert.deepEqual(body, {
    exam_code: 'demo01',
    token: 'abc123',
    name: 'Budi',
    gender: 'L',
    class_name: 'X-1',
  })
  assert.equal('nis' in body, false)
  assert.equal(legacyCardField in body, false)
  assert.equal('student_code' in body, false)
})

test('empty class snapshot is omitted', () => {
  const body = buildGuestLoginBody({ exam_code: 'E', token: 'T', name: 'A B', gender: 'P', class_name: '   ' })
  assert.equal('class_name' in body, false)
})

test('only a new unmatched guest identity is accepted', () => {
  assert.equal(isAnonymousGuestResponse({ is_guest_matched: false, student: { id: 'new', is_guest: true } }), true)
  assert.equal(isAnonymousGuestResponse({ is_guest_matched: true, student: { id: 'registered', is_guest: false } }), false)
  assert.equal(isAnonymousGuestResponse({ is_guest_matched: false, student: { id: 'registered', is_guest: false } }), false)
  assert.equal(isAnonymousGuestResponse({ student: { id: 'missing-flag' } }), false)
})

test('idempotency fingerprint is SHA-256 and excludes every token', () => {
  assert.equal(sha256Hex('abc'), 'ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad')
  const input = guest()
  const canonical = canonicalGuestIdentity(input)
  assert.equal(canonical.includes('EXAM-TOKEN-SECRET'), false)
  assert.equal(canonical.includes('token'), false)
  assert.equal(guestIdentityFingerprint(input), guestIdentityFingerprint(guest({ token: 'DIFFERENT-TOKEN' })))
  assert.equal(GUEST_IDEMPOTENCY_HEADER, 'Idempotency-Key')
})

test('guest key is stable across retry, double-submit, and reload without leaking tokens', async () => {
  const storage = memoryStorage()
  const first = prepareGuestIdempotency(storage, guest(), {
    generation: 4, authNonce: 'auth-a', now: 1, uuid: () => UUID_1,
  })
  assert.equal(first.created, true)
  assert.equal(first.key, UUID_1)
  const storedBeforeRequest = storage.getItem(`${GUEST_IDEMPOTENCY_PREFIX}${first.fingerprint}`)
  assert.ok(storedBeforeRequest, 'key must be persisted before fetch')

  const doubleSubmit = await Promise.all([
    Promise.resolve().then(() => prepareGuestIdempotency(storage, guest({ token: 'TIMEOUT-RETRY-TOKEN' }), {
      generation: 4, authNonce: 'auth-b', now: 2, uuid: () => UUID_2,
    })),
    Promise.resolve().then(() => prepareGuestIdempotency(storage, guest(), {
      generation: 4, authNonce: 'auth-c', now: 3, uuid: () => UUID_3,
    })),
  ])
  assert.deepEqual(doubleSubmit.map(item => item.key), [UUID_1, UUID_1])
  assert.deepEqual(doubleSubmit.map(item => item.created), [false, false])

  // A fresh helper call with the same storage models a full page reload.
  const reloaded = prepareGuestIdempotency(storage, guest(), {
    generation: 4, authNonce: 'auth-after-reload', now: 4, uuid: () => UUID_2,
  })
  assert.equal(reloaded.key, UUID_1)
  assert.equal(reloaded.created, false)
  const completed = completeGuestIdempotency(storage, first.fingerprint, 'auth-b', {
    generation: 5, account: 'guest-account', tenantId: 'tenant-a', examId: 'exam-a',
  }, 5, 4)
  assert.equal(completed.key, UUID_1, 'double-submit completion keeps the same key')
  assert.equal(completed.state, 'succeeded')
  const afterSuccess = prepareGuestIdempotency(storage, guest(), {
    generation: 6, authNonce: 'auth-after-success', now: 6, uuid: () => UUID_2,
  })
  assert.equal(afterSuccess.key, UUID_1, 'success/generation increment never rotates the retry key')
  assert.equal(afterSuccess.created, false)

  for (const [key, value] of storage.values) {
    assert.equal(key.includes('EXAM-TOKEN-SECRET'), false)
    assert.equal(key.includes('TIMEOUT-RETRY-TOKEN'), false)
    assert.equal(String(value).includes('EXAM-TOKEN-SECRET'), false)
    assert.equal(String(value).includes('TIMEOUT-RETRY-TOKEN'), false)
    assert.equal(String(value).includes('access_token'), false)
    assert.equal(String(value).includes('refresh_token'), false)
  }
})

test('different identity payload or explicit forceNew never reuses the old key', () => {
  const storage = memoryStorage()
  const original = prepareGuestIdempotency(storage, guest(), {
    generation: 2, authNonce: 'auth-a', uuid: () => UUID_1,
  })
  const differentName = prepareGuestIdempotency(storage, guest({ name: 'Sari' }), {
    generation: 2, authNonce: 'auth-b', uuid: () => UUID_2,
  })
  assert.notEqual(differentName.fingerprint, original.fingerprint)
  assert.equal(differentName.key, UUID_2)
  assert.notEqual(differentName.key, original.key)

  const differentClass = prepareGuestIdempotency(storage, guest({ class_name: 'X-2' }), {
    generation: 2, authNonce: 'auth-c', uuid: () => UUID_3,
  })
  assert.notEqual(differentClass.fingerprint, original.fingerprint)
  assert.equal(differentClass.key, UUID_3)

  const forced = prepareGuestIdempotency(storage, guest(), {
    generation: 2, authNonce: 'auth-explicit', forceNew: true, uuid: () => UUID_2,
  })
  assert.equal(forced.key, UUID_2)
  assert.notEqual(forced.key, original.key)
})

test('success preserves key and cleanup deletes only the captured generation/account', () => {
  const storage = memoryStorage()
  const first = prepareGuestIdempotency(storage, guest(), {
    generation: 4, authNonce: 'auth-a', uuid: () => UUID_1,
  })
  const completed = completeGuestIdempotency(storage, first.fingerprint, 'auth-a', {
    generation: 5, account: 'guest-account-a', tenantId: 'tenant-a', examId: 'exam-a',
  }, 10)
  assert.equal(completed.key, UUID_1)
  assert.equal(completed.state, 'succeeded')
  assert.equal(completed.generation, 5)
  assert.equal(completed.account_id, 'guest-account-a')

  const second = prepareGuestIdempotency(storage, guest({ name: 'Sari' }), {
    generation: 6, authNonce: 'auth-b', uuid: () => UUID_2,
  })
  completeGuestIdempotency(storage, second.fingerprint, 'auth-b', {
    generation: 6, account: 'guest-account-b', tenantId: 'tenant-a', examId: 'exam-b',
  }, 11)

  const firstKey = guestIdempotencyStorageKey(first.fingerprint, { tenantId: 'tenant-a', examId: 'exam-a' })
  const secondKey = guestIdempotencyStorageKey(second.fingerprint, { tenantId: 'tenant-a', examId: 'exam-b' })
  const deleted = cleanupGuestIdempotency(storage, { generation: 5, accountId: 'guest-account-a' })
  assert.deepEqual(deleted, [firstKey])
  assert.ok(storage.getItem(secondKey), 'new login record must survive late cleanup')
  assert.deepEqual(cleanupGuestIdempotency(storage, { generation: 4, accountId: 'guest-account-a' }), [])
  assert.ok(storage.getItem(secondKey))
})

test('guest response scope is explicit and mandatory', () => {
  assert.deepEqual(guestExamScopeFromStudent({ tenant_id: ' Tenant-A ', exam_id: ' Exam-A ' }), {
    tenantId: 'tenant-a', examId: 'exam-a',
  })
  assert.throws(() => guestExamScopeFromStudent({ tenant_id: 'tenant-a' }), /tenant_id dan exam_id/)
  assert.throws(() => guestExamScopeFromStudent({ exam_id: 'exam-a' }), /tenant_id dan exam_id/)
})

test('completion partitions identical identity fingerprints by tenant+exam without tokens', () => {
  const storage = memoryStorage()
  const first = prepareGuestIdempotency(storage, guest(), {
    generation: 4, authNonce: 'auth-a', now: 1, uuid: () => UUID_1,
  })
  const scopeA = { tenantId: 'tenant-a', examId: 'exam-a' }
  const scopeB = { tenantId: 'tenant-a', examId: 'exam-b' }
  completeGuestIdempotency(storage, first.fingerprint, 'auth-a', {
    generation: 5,
    account: 'guest-account',
    ...scopeA,
    accessToken: 'RAW-ACCESS-SECRET',
    refreshToken: 'RAW-REFRESH-SECRET',
    access_token: 'RAW-ACCESS-SECRET',
    refresh_token: 'RAW-REFRESH-SECRET',
  }, 5, 4)
  const keyA = guestIdempotencyStorageKey(first.fingerprint, scopeA)
  const keyB = guestIdempotencyStorageKey(first.fingerprint, scopeB)
  const pendingKey = guestIdempotencyStorageKey(first.fingerprint)
  const rawA = storage.getItem(keyA)
  assert.ok(rawA)
  assert.equal(storage.getItem(pendingKey), null)
  assert.notEqual(keyA, keyB)

  const second = prepareGuestIdempotency(storage, guest({ token: 'ROTATED-VALID-TOKEN' }), {
    generation: 5, authNonce: 'auth-b', now: 6, uuid: () => UUID_2,
  })
  assert.equal(second.key, UUID_1, 'backend scope allows the same UUID on another exam')
  assert.equal(second.created, false)
  assert.equal(storage.getItem(keyA), rawA, 'prepare must not mutate exam A completion')
  assert.ok(storage.getItem(pendingKey), 'a new pending attempt is durable before fetch')

  completeGuestIdempotency(storage, first.fingerprint, 'auth-b', {
    generation: 6, account: 'guest-account', ...scopeB,
  }, 7, 5)
  assert.equal(storage.getItem(keyA), rawA, 'exam B completion must not overwrite exam A')
  assert.ok(storage.getItem(keyB))
  assert.equal(storage.getItem(pendingKey), null)
  assert.equal(JSON.parse(storage.getItem(keyA)).exam_id, 'exam-a')
  assert.equal(JSON.parse(storage.getItem(keyB)).exam_id, 'exam-b')

  const rawB = storage.getItem(keyB)
  const replay = prepareGuestIdempotency(storage, guest(), {
    generation: 6, authNonce: 'auth-c', now: 8, uuid: () => UUID_3,
  })
  assert.equal(replay.key, UUID_1)
  assert.equal(storage.getItem(keyA), rawA)
  assert.equal(storage.getItem(keyB), rawB)

  for (const [key, value] of storage.values) {
    const serialized = String(value)
    assert.equal(key.includes('RAW-ACCESS-SECRET'), false)
    assert.equal(key.includes('RAW-REFRESH-SECRET'), false)
    assert.equal(serialized.includes('RAW-ACCESS-SECRET'), false)
    assert.equal(serialized.includes('RAW-REFRESH-SECRET'), false)
    assert.equal(serialized.includes('access_token'), false)
    assert.equal(serialized.includes('refresh_token'), false)
    assert.equal(serialized.includes('EXAM-TOKEN-SECRET'), false)
    assert.equal(serialized.includes('ROTATED-VALID-TOKEN'), false)
  }
})

test('missing completion scope leaves the pending key retryable', () => {
  const storage = memoryStorage()
  const first = prepareGuestIdempotency(storage, guest(), {
    generation: 2, authNonce: 'auth-a', uuid: () => UUID_1,
  })
  const pendingKey = guestIdempotencyStorageKey(first.fingerprint)
  const before = storage.getItem(pendingKey)
  assert.throws(() => completeGuestIdempotency(storage, first.fingerprint, 'auth-a', {
    generation: 3, account: 'guest-account', tenantId: 'tenant-a', examId: '',
  }, 3, 2), /tenant_id dan exam_id/)
  assert.equal(storage.getItem(pendingKey), before)
  const retry = prepareGuestIdempotency(storage, guest(), {
    generation: 2, authNonce: 'auth-retry', uuid: () => UUID_2,
  })
  assert.equal(retry.key, UUID_1)
})
