import test from 'node:test'
import assert from 'node:assert/strict'
import {
  canReplayTwoFAConfirm,
  classifyTwoFAConfirmError,
  parseTwoFAConfirmResponse,
} from './twoFAConfirm.ts'

const codes = ['ABCD-2345', 'EFGH-6789']

test('confirm baru dan legacy hanya diterima dengan backup codes lengkap', () => {
  assert.deepEqual(parseTwoFAConfirmResponse({
    enabled: true,
    replay: false,
    confirm_status: 'confirmed',
    backup_codes_status: 'returned_once',
    backup_codes: codes,
  }), { status: 'confirmed', codes })
  assert.deepEqual(parseTwoFAConfirmResponse({ enabled: true, backup_codes: codes }), {
    status: 'confirmed', codes,
  })
  for (const response of [
    { enabled: false, backup_codes: codes },
    { enabled: true, replay: false, confirm_status: 'confirmed', backup_codes_status: 'returned_once', backup_codes: [] },
    { enabled: true, replay: false, confirm_status: 'confirmed', backup_codes: codes },
    { enabled: true, backup_codes: ['salah'] },
  ]) {
    assert.deepEqual(parseTwoFAConfirmResponse(response), { status: 'invalid' })
  }
})

test('replay already_confirmed tidak pernah dianggap sebagai kode baru', () => {
  assert.deepEqual(parseTwoFAConfirmResponse({
    enabled: true,
    replay: true,
    confirm_status: 'already_confirmed',
    backup_codes_status: 'not_recoverable',
    backup_codes: [],
  }), { status: 'already-confirmed', codes: [] })
  for (const response of [
    { enabled: true, replay: true, confirm_status: 'already_confirmed', backup_codes_status: 'not_recoverable', backup_codes: codes },
    { enabled: true, replay: true, confirm_status: 'confirmed', backup_codes_status: 'not_recoverable', backup_codes: [] },
    { enabled: true, replay: true, confirm_status: 'already_confirmed', backup_codes: [] },
  ]) {
    assert.deepEqual(parseTwoFAConfirmResponse(response), { status: 'invalid' })
  }
})

test('guard replay terkunci setelah committed atau bila key/kode tidak lengkap', () => {
  assert.equal(canReplayTwoFAConfirm(false, 'uuid-key', '123456'), true)
  assert.equal(canReplayTwoFAConfirm(true, 'uuid-key', '123456'), false)
  assert.equal(canReplayTwoFAConfirm(false, '', '123456'), false)
  assert.equal(canReplayTwoFAConfirm(false, 'uuid-key', '123'), false)
})

test('hanya rejection pre-update yang pasti boleh retry; error lain ambiguous', () => {
  assert.equal(classifyTwoFAConfirmError({ status: 400, code: 'CODE_INVALID' }), 'rejected')
  assert.equal(classifyTwoFAConfirmError({ status: 400, code: 'VALIDATION' }), 'rejected')
  assert.equal(classifyTwoFAConfirmError({ status: 400, code: 'IDEMPOTENCY_KEY_INVALID' }), 'invalid-key')
  for (const error of [
    { status: 0, code: 'NETWORK' },
    { status: 500, code: 'ERROR' },
    { status: 409, code: 'IDEMPOTENCY_CONFLICT' },
    { status: 409, code: 'TOTP_ALREADY_ENABLED' },
    new Error('respons hilang'),
  ]) {
    assert.equal(classifyTwoFAConfirmError(error), 'ambiguous')
  }
})
