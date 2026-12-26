import test from 'node:test'
import assert from 'node:assert/strict'
import { examErrorCode, examErrorMessage } from './exam-errors.ts'

test('schedule errors are actionable and distinct', () => {
  assert.equal(examErrorCode({ code: 'NOT_OPEN' }), 'NOT_OPEN')
  assert.match(examErrorMessage({ code: 'NOT_OPEN' }), /belum dibuka|belum dipublikasikan/)
  assert.match(examErrorMessage({ code: 'EXAM_CLOSED' }), /sudah ditutup/)
})

test('assignment error directs anonymous guests to a newly enrolled session', () => {
  const message = examErrorMessage({ code: 'NOT_ASSIGNED' }, true)
  assert.match(message, /tamu anonim/)
  assert.match(message, /pendaftaran baru/)
  assert.match(message, /kode serta token ujian yang benar/)
  assert.match(examErrorMessage({ code: 'NOT_ASSIGNED' }, false), /penugasan akun atau kelas/)
})

test('login-mode and token errors remain clear', () => {
  assert.match(examErrorMessage({ code: 'ACCOUNT_LOGIN_REQUIRED' }), /Akun sekolah/)
  assert.match(examErrorMessage({ code: 'TOKEN_INVALID' }), /Token ujian/)
})

test('android app requirement errors are actionable', () => {
  assert.match(examErrorMessage({ code: 'ANDROID_APP_REQUIRED' }), /aplikasi Android Nilayku/)
  assert.match(examErrorMessage({ code: 'ANDROID_APP_REQUIRED' }), /halaman unduhan/)
  assert.match(examErrorMessage({ code: 'DEVICE_NOT_READY' }), /Status Perangkat/)
})
