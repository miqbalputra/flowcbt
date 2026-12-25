import test from 'node:test'
import assert from 'node:assert/strict'
import {
  cleanVerifyEmailToken,
  parseVerifyEmailContext,
  resolveVerifyEmailContext,
  responseVerifyEmailContext,
  verifyEmailDestination,
  verifyEmailSuccessMessage,
} from './verifyEmailUtils.ts'

test('token query/manual dinormalisasi tanpa mengubah isi token', () => {
  assert.equal(cleanVerifyEmailToken('  AbC-123_xyz  '), 'AbC-123_xyz')
  assert.equal(cleanVerifyEmailToken(''), '')
  assert.equal(cleanVerifyEmailToken(null), '')
  assert.equal(cleanVerifyEmailToken(123), '')
})

test('konteks eksplisit mendukung aktivasi dan pending_new_email', () => {
  assert.equal(parseVerifyEmailContext('activation'), 'activation')
  assert.equal(parseVerifyEmailContext('register'), 'activation')
  assert.equal(parseVerifyEmailContext('change_email'), 'change-email')
  assert.equal(parseVerifyEmailContext('pending_new_email'), 'change-email')
  assert.equal(parseVerifyEmailContext('tidak-dikenal'), undefined)
})

test('link register lama menang sebagai aktivasi walaupun ada sesi staf', () => {
  assert.equal(resolveVerifyEmailContext({
    override: 'activation',
    query: 'change-email',
    hasStaffSession: true,
  }), 'activation')
  assert.equal(verifyEmailDestination('activation'), '/login')
})

test('metadata respons pending_new_email mengalahkan tebakan konteks sesi', () => {
  assert.equal(responseVerifyEmailContext({ data: { pending_new_email: 'baru@sekolah.id' } }), 'change-email')
  assert.equal(responseVerifyEmailContext({ verified_new_email: true }), 'change-email')
  assert.equal(responseVerifyEmailContext({ data: { context: 'change-email' } }), 'change-email')
  assert.equal(responseVerifyEmailContext({ account_activated: true }), 'activation')
  assert.equal(resolveVerifyEmailContext({
    override: 'activation',
    response: { pending_new_email: true },
    hasStaffSession: false,
  }), 'change-email')
  assert.equal(verifyEmailDestination('change-email'), '/settings')
})

test('tanpa purpose eksplisit hasil undefined dan sesi staf tidak pernah ditebak', () => {
  assert.equal(resolveVerifyEmailContext({ hasStaffSession: false }), undefined)
  assert.equal(resolveVerifyEmailContext({ hasStaffSession: true }), undefined)
  assert.equal(resolveVerifyEmailContext({ response: { message: 'ok' }, hasStaffSession: true }), undefined)
  assert.equal(resolveVerifyEmailContext({ query: 'activation', hasStaffSession: true }), 'activation')
  assert.equal(resolveVerifyEmailContext({ query: 'change-email', hasStaffSession: false }), 'change-email')
  assert.equal(responseVerifyEmailContext({ purpose: 'register', context: 'activation', account_activated: true }), 'activation')
  assert.match(verifyEmailSuccessMessage('activation'), /Silakan masuk/)
  assert.match(verifyEmailSuccessMessage('change-email'), /Email baru terverifikasi/)
})
