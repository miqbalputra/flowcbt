import test from 'node:test'
import assert from 'node:assert/strict'
import {
  attentionReasons,
  buildAttentionList,
  filterLiveStudents,
  liveStudentKey,
} from './liveControl.ts'

const NOW = Date.parse('2026-12-26T10:00:00+07:00')
const OPEN = '2026-12-26T09:30:00+07:00'

test('alasan perhatian mencakup terputus, pelanggaran, belum mulai, dan nilai tertunda', () => {
  const offline = { attempt_id: 'a1', name: 'Budi', status: 'in_progress', online: false, answered: 3, total: 10 }
  assert.deepEqual(attentionReasons(offline, { nowMs: NOW, openAt: OPEN }).map(r => r.code), ['offline'])

  const flagged = {
    attempt_id: 'a2', name: 'Siti', status: 'in_progress', online: true, violations: 4,
    cheating: 'flagged', answered: 5, total: 10,
  }
  assert.deepEqual(attentionReasons(flagged, { nowMs: NOW, openAt: OPEN }).map(r => r.code), ['flagged', 'violations'])

  const notStarted = { student_id: 's3', attempt_no: 1, name: 'Andi', status: 'not_started' }
  assert.deepEqual(attentionReasons(notStarted, { nowMs: NOW, openAt: OPEN }).map(r => r.code), ['not_started'])
  assert.deepEqual(attentionReasons(notStarted, { nowMs: Date.parse(OPEN) + 60_000, openAt: OPEN }), [])

  const pendingSync = { attempt_id: 'a4', name: 'Dewi', status: 'pending_sync', online: false }
  assert.deepEqual(attentionReasons(pendingSync, { nowMs: NOW, openAt: OPEN }).map(r => r.code), ['pending_sync'])

  const scorePending = { attempt_id: 'a5', name: 'Eko', status: 'submitted', online: true, score: null, final_score: null }
  assert.deepEqual(attentionReasons(scorePending, { nowMs: NOW, openAt: OPEN }).map(r => r.code), ['score_pending'])

  const healthy = { attempt_id: 'a6', name: 'Fajar', status: 'in_progress', online: true, answered: 4, total: 10 }
  assert.deepEqual(attentionReasons(healthy, { nowMs: NOW, openAt: OPEN }), [])
})

test('daftar perhatian diurutkan berdasarkan dampak bukan abjad', () => {
  const rows = [
    { student_id: 's1', attempt_no: 1, name: 'Aaa', status: 'not_started' },
    { attempt_id: 'a2', name: 'Zzz', status: 'in_progress', online: false },
    { attempt_id: 'a3', name: 'Mmm', status: 'in_progress', online: true, violations: 2, cheating: 'flagged' },
  ]
  const list = buildAttentionList(rows, { nowMs: NOW, openAt: OPEN })
  assert.deepEqual(list.map(item => item.student.name), ['Mmm', 'Zzz', 'Aaa'])
  assert.equal(list[0].reasons[0].code, 'flagged')
})

test('filter peserta berdasarkan kelas, pencarian, status, dan perhatian', () => {
  const rows = [
    { attempt_id: 'a1', name: 'Budi', class_id: 'c1', status: 'in_progress', online: false },
    { attempt_id: 'a2', name: 'Siti', class_id: 'c2', status: 'submitted', online: true, score: 80, final_score: 80 },
    { student_id: 's3', attempt_no: 1, name: 'Andi', class_id: 'c1', status: 'not_started' },
  ]
  assert.deepEqual(filterLiveStudents(rows, { classId: 'c1' }).map(r => r.name), ['Budi', 'Andi'])
  assert.deepEqual(filterLiveStudents(rows, { search: 'sit' }).map(r => r.name), ['Siti'])
  assert.deepEqual(filterLiveStudents(rows, { status: 'done' }).map(r => r.name), ['Siti'])
  assert.deepEqual(filterLiveStudents(rows, { status: 'working' }).map(r => r.name), ['Budi'])
  assert.deepEqual(filterLiveStudents(rows, { status: 'offline' }).map(r => r.name), ['Budi'])
  const attentionKeys = new Set(['a1'])
  assert.deepEqual(filterLiveStudents(rows, { status: 'attention', attentionKeys }).map(r => r.name), ['Budi'])
  assert.equal(liveStudentKey(rows[2]), 's3-1')
})
