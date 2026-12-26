import test from 'node:test'
import assert from 'node:assert/strict'
import { fmtDateTime, fmtDateTimeLong, toWibInput, wibInputToIso } from '../time.ts'
import {
  applyExamTemplate,
  emptyWizardState,
  examPayload,
  EXAM_TEMPLATES,
  freshExamForm,
  loadWizardState,
  matchingQuestionSet,
  saveWizardState,
  studentSelectionProblem,
  verifiedStudentChoices,
  validateExamForm,
} from './wizardState.ts'

const SET_ID = '11111111-1111-4111-8111-111111111111'
const CLASS_ID = '22222222-2222-4222-8222-222222222222'

function validForm() {
  return {
    ...freshExamForm(),
    name: 'PTS Matematika',
    question_set_id: SET_ID,
    class_ids: [CLASS_ID],
    open_at: '2026-11-22T18:00',
    close_at: '2026-11-22T20:00',
  }
}

test('datetime-local WIB konversi dua arah dan tidak memakai zona perangkat', () => {
  const iso = wibInputToIso('2026-11-22T18:00')
  assert.equal(iso, '2026-11-22T11:00:00.000Z')
  assert.equal(toWibInput(iso), '2026-11-22T18:00')
  assert.equal(fmtDateTime('2026-11-22T18:00'), fmtDateTime(iso))
  assert.match(fmtDateTime(iso), /18[.:]00/)
  const long = fmtDateTimeLong(iso)
  // 22 Nov 2026 jatuh pada hari Minggu.
  assert.match(long, /Minggu/)
  assert.match(long, /22 Nov 2026/)
  assert.match(long, /18[.:]00 WIB/)
  assert.equal(wibInputToIso('2026-02-30T10:00'), undefined)
  assert.equal(wibInputToIso('2026-11-22T25:00'), undefined)
})

test('payload wizard memakai kontrak backend dan tidak mengirim field lama yang diabaikan', () => {
  const form = {
    ...validForm(),
    score_policy: 'avg',
    close_policy: 'hard_close',
    login_mode: 'guest',
    anti_cheat_camera: true,
    anti_cheat_require_android_app: true,
  }
  const payload = examPayload(form)
  assert.equal(payload.open_at, '2026-11-22T11:00:00.000Z')
  assert.equal(payload.close_at, '2026-11-22T13:00:00.000Z')
  assert.equal(payload.time_style, 'hard_close')
  assert.equal(payload.score_policy, 'avg')
  assert.equal(payload.show_score_immediately, true)
  assert.equal(payload.login_mode, 'guest')
  assert.equal(payload.passing_score, 70)
  assert.equal(payload.anti_cheat.enabled, true)
  assert.equal(payload.anti_cheat.camera_enabled, true)
  assert.equal(payload.anti_cheat.camera_mode, 'strict')
  assert.equal(payload.anti_cheat.require_android_app, true)
  for (const oldKey of ['close_policy', 'show_score', 'kkm_score', 'anti_cheat_enabled', 'anti_cheat_camera']) {
    assert.equal(Object.hasOwn(payload, oldKey), false, oldKey)
  }
})

test('validasi publish menunggu paket, peserta, jadwal, dan aturan anti-cheat valid', () => {
  const form = validForm()
  assert.deepEqual(validateExamForm(form, {
    publish: true,
    questionSet: { status: 'published', question_count: 10 },
  }), [])

  const noParticipants = { ...form, class_ids: [], student_ids: [] }
  assert.equal(validateExamForm(noParticipants).some(problem => problem.step === 1), true)
  assert.deepEqual(validateExamForm({ ...noParticipants, login_mode: 'guest' }), [])

  const notPublished = validateExamForm(form, {
    publish: true,
    questionSet: { status: 'draft', question_count: 10 },
  })
  assert.equal(notPublished.some(problem => problem.step === 0), true)

  const invalidRules = {
    ...form,
    close_at: '2026-11-22T17:00',
    anti_cheat_penalty_points: 20,
    anti_cheat_max_penalty: 10,
  }
  const problems = validateExamForm(invalidRules)
  assert.equal(problems.some(problem => problem.step === 2), true)
  assert.equal(problems.some(problem => problem.step === 3), true)
})

test('template ujian hanya mengisi default dan mempertahankan isian pengguna', () => {
  const form = {
    ...validForm(),
    name: 'Ujian Saya',
    duration_minutes: 60,
    max_attempts: 1,
    shuffle_questions: false,
  }
  const tryout = applyExamTemplate(form, 'tryout')
  assert.equal(tryout.name, 'Ujian Saya')
  assert.equal(tryout.question_set_id, SET_ID)
  assert.deepEqual(tryout.class_ids, [CLASS_ID])
  assert.equal(tryout.duration_minutes, 120)
  assert.equal(tryout.shuffle_questions, true)
  assert.equal(tryout.shuffle_options, true)
  assert.equal(tryout.kkm_score, 75)
  const remedial = applyExamTemplate(form, 'remedial')
  assert.equal(remedial.duration_minutes, 45)
  assert.equal(remedial.max_attempts, 2)
  assert.equal(applyExamTemplate(form, 'tidak-ada'), form)
  assert.equal(EXAM_TEMPLATES.length, 3)
})

test('state, langkah, exam ID, dan idempotency key round-trip serta tahan storage rusak', () => {
  const values = new Map()
  const storage = {
    getItem: key => values.get(key) ?? null,
    setItem: (key, value) => values.set(key, value),
    removeItem: key => values.delete(key),
  }
  const state = {
    ...emptyWizardState(),
    form: validForm(),
    step: 4,
    examId: 'exam-123',
    assignmentsSaved: true,
    idempotencyKey: 'fixed-idempotency-key',
  }
  saveWizardState(storage, 'wizard-key', state)
  const loaded = loadWizardState(storage, 'wizard-key')
  assert.equal(loaded.step, 4)
  assert.equal(loaded.examId, 'exam-123')
  assert.equal(loaded.assignmentsSaved, true)
  assert.equal(loaded.idempotencyKey, 'fixed-idempotency-key')
  assert.deepEqual(loaded.form, state.form)

  values.set('wizard-key', '{rusak')
  const fallback = loadWizardState(storage, 'wizard-key')
  assert.equal(fallback.step, 0)
  assert.equal(fallback.examId, '')
  assert.equal(fallback.form.name, '')
})

test('picker menolak detail usang yang ID-nya tidak cocok dengan pilihan aktif', () => {
  const loaded = { id: SET_ID, title: 'Paket dimuat' }
  assert.equal(matchingQuestionSet(loaded, { id: 'stale', title: 'Lama' }, SET_ID), loaded)
  const detail = { id: SET_ID, title: 'Detail aktif' }
  assert.equal(matchingQuestionSet(undefined, detail, SET_ID), detail)
  assert.equal(matchingQuestionSet(undefined, { id: 'stale', title: 'Lama' }, SET_ID), null)
  assert.equal(matchingQuestionSet(undefined, detail, ''), null)
  assert.equal(matchingQuestionSet(undefined, null, SET_ID), null)
})

test('picker siswa mempertahankan pilihan lama tetapi menolak detail stale/tidak diminta', () => {
  const selected = ['student-a', 'student-b', 'student-c', 'student-d']
  const rows = verifiedStudentChoices(
    selected,
    [{ id: 'student-a', name: 'A' }, { id: 'student-a', name: 'Duplikat' }],
    {
      'student-b': { id: 'student-b', name: 'B lama tetap valid' },
      'student-c': { id: 'respons-stale', name: 'Tidak boleh dipakai' },
      'student-d': { id: 'student-d', name: 'Di luar request aktif' },
    },
    ['student-b', 'student-c'],
  )
  assert.deepEqual(rows.map(row => row.id), ['student-a', 'student-b'])
  assert.equal(rows[0].name, 'A')
  assert.match(studentSelectionProblem(selected, rows.map(row => row.id), false), /2 siswa/)
  assert.match(studentSelectionProblem(selected, rows.map(row => row.id), true), /Memverifikasi 2/)
  assert.equal(studentSelectionProblem(selected, selected, false), '')

  const guestWithStaleId = { ...validForm(), login_mode: 'guest', class_ids: [], student_ids: ['student-c'] }
  assert.equal(validateExamForm(guestWithStaleId).some(problem => problem.step === 1), false)
  assert.equal(validateExamForm(guestWithStaleId, { studentProblem: 'Detail stale' }).some(
    problem => problem.step === 1 && problem.message === 'Detail stale',
  ), true)
})
