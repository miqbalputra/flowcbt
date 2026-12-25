import test from 'node:test'
import assert from 'node:assert/strict'
import { nextAction, setupProgress, setupSteps } from './dashboardGuide.ts'

test('panduan memakai data nyata dan menghitung progres', () => {
  const empty = setupSteps({})
  assert.deepEqual(empty.map(step => step.done), [false, false, false, false])
  assert.deepEqual(setupProgress(empty), { done: 0, total: 4, percent: 0 })

  const partial = setupSteps({ classes_count: 2, students_count: 30, question_sets_count: 0, exams_total: 0 })
  assert.deepEqual(partial.map(step => step.done), [true, true, false, false])
  assert.deepEqual(setupProgress(partial), { done: 2, total: 4, percent: 50 })

  const complete = setupSteps({ classes_count: '2', students_count: 30, question_sets_count: 1, exams_total: 1 })
  assert.deepEqual(complete.map(step => step.done), [true, true, true, true])
  assert.deepEqual(setupProgress(complete), { done: 4, total: 4, percent: 100 })

  // Draf saja belum dianggap selesai: langkah terakhir menunggu ujian terbit.
  const draftOnly = setupSteps({
    classes_count: 2, students_count: 30, question_sets_count: 1,
    exams_total: 1, exams_draft_count: 1, exams_published_count: 0,
  })
  assert.deepEqual(draftOnly.map(step => step.done), [true, true, true, false])
  const published = setupSteps({
    classes_count: 2, students_count: 30, question_sets_count: 1,
    exams_total: 2, exams_draft_count: 1, exams_published_count: 1,
  })
  assert.deepEqual(published.map(step => step.done), [true, true, true, true])
})

test('saran berikutnya mendahulukan ujian berjalan lalu draf', () => {
  const running = nextAction({ exams_running: 2, exams_draft_count: 3, students_count: 30 })
  assert.equal(running.to, '/reports/live')
  assert.match(running.title, /2 ujian sedang berjalan/)

  const draft = nextAction({ exams_running: 0, exams_draft_count: 2, students_count: 30 })
  assert.equal(draft.to, '/exams')
  assert.match(draft.title, /2 ujian masih berupa draf/)
  assert.equal(draft.tone, 'warn')
})

test('saran berikutnya mengikuti urutan persiapan saat data belum lengkap', () => {
  assert.equal(nextAction({ students_count: 0 }).to, '/students?import=1')
  assert.equal(nextAction({ students_count: 30, question_sets_count: 0 }).to, '/question-sets/new/edit')
  assert.equal(nextAction({ students_count: 30, question_sets_count: 1, exams_total: 0 }).to, '/exams/new')
  assert.equal(nextAction({ students_count: 30, question_sets_count: 1, exams_total: 1, exams_scheduled: 2 }).to, '/exams')
  assert.equal(nextAction({ students_count: 30, question_sets_count: 1, exams_total: 1 }).to, '/reports')
})
