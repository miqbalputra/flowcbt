import test from 'node:test'
import assert from 'node:assert/strict'
import {
  EDITOR_TYPES,
  QUESTION_EXAMPLES,
  changeQuestionType,
  duplicateQuestion,
  fromServerQuestion,
  infoProblem,
  keyProblem,
  newQuestion,
  payloadProblem,
  questionPayload,
} from './editorLogic.ts'

test('newQuestion membuat default tiap tipe AKM yang valid untuk diisi', () => {
  const pg = newQuestion('pg')
  assert.equal(pg.type, 'pg')
  assert.equal(pg.options.length, 2)
  assert.equal(pg.key, '')
  const kompleks = newQuestion('pg_kompleks')
  assert.deepEqual(kompleks.correct, [])
  assert.equal(kompleks.scoring, 'all')
  const match = newQuestion('menjodohkan')
  assert.equal(match.pairs.length, 2)
  const isian = newQuestion('isian')
  assert.deepEqual(isian.keys, [''])
  const uraian = newQuestion('uraian')
  assert.equal(uraian.rubric, '')
  const dup = duplicateQuestion(pg)
  assert.equal(dup.id, undefined)
  assert.notEqual(dup._uid, pg._uid)
})

test('contoh singkat tersedia untuk semua tipe soal', () => {
  for (const type of EDITOR_TYPES) {
    assert.ok(QUESTION_EXAMPLES[type].length > 20, type)
    assert.match(QUESTION_EXAMPLES[type], /Contoh:/)
  }
})

test('payload PG memadatkan opsi kosong dan memetakan label kunci', () => {
  const q = {
    ...newQuestion('pg'),
    body: 'Hasil 12 × 8 adalah ...',
    options: [
      { label: 'A', text: '86' },
      { label: 'B', text: '96' },
      { label: 'C', text: '' },
    ],
    key: 'B',
  }
  assert.equal(payloadProblem(q, 0), '')
  const payload = questionPayload(q)
  assert.equal(payload.type, 'mcq')
  assert.deepEqual(payload.options, [{ id: 'A', text: '86' }, { id: 'B', text: '96' }])
  assert.equal(payload.answer_key.correct, 'B')
  assert.equal(payload.scoring_mode, 'all_or_nothing')
})

test('validasi ramah menolak soal belum lengkap sebelum mencapai server', () => {
  const empty = newQuestion('pg')
  assert.match(payloadProblem(empty, 0), /teks soal masih kosong/)
  const noKey = { ...empty, body: 'Soal', options: [{ label: 'A', text: '1' }, { label: 'B', text: '2' }] }
  assert.match(payloadProblem(noKey, 0), /pilih kunci jawaban/)
  const match = { ...newQuestion('menjodohkan'), body: 'Pasangkan', pairs: [{ left: 'A', right: 'B' }] }
  assert.match(payloadProblem(match, 1), /minimal 2 pasangan/)
  assert.match(keyProblem(noKey), /Kunci jawaban PG/)
  assert.equal(infoProblem({ title: '', subject_name: 'Matematika' }), 'Judul paket wajib diisi')
  assert.equal(infoProblem({ title: 'Paket', subject_name: 'Matematika' }), '')
})

test('fromServerQuestion menormalkan tipe & kunci kanonik tanpa membocorkan HTML', () => {
  const q = fromServerQuestion({
    id: 'q1',
    type: 'mcq_complex',
    body: '<p>Pilih <b>semua</b> yang benar</p>',
    answer_key: { correct: ['A', 'C'] },
    options: [{ id: 'A', text: '<b>1</b>' }, { id: 'B', text: '2' }],
    scoring_mode: 'partial',
    stimulus_id: 's1',
  })
  assert.equal(q.type, 'pg_kompleks')
  assert.deepEqual(q.correct, ['A', 'C'])
  assert.equal(q.scoring, 'partial')
  assert.equal(q.stimulus_id, 's1')
  assert.equal(q.options[0].text, '1')
  assert.equal(q.body.includes('<script'), false)
})

test('ganti tipe soal mempertahankan teks, poin, pembahasan, dan opsi PG', () => {
  const pg = {
    ...newQuestion('pg'),
    body: 'Teks soal',
    points: 3,
    explanation: 'Pembahasan',
    options: [{ label: 'A', text: 'Satu' }, { label: 'B', text: 'Dua' }],
    key: 'A',
  }
  const kompleks = changeQuestionType(pg, 'pg_kompleks')
  assert.equal(kompleks.type, 'pg_kompleks')
  assert.equal(kompleks.body, 'Teks soal')
  assert.equal(kompleks.points, 3)
  assert.equal(kompleks.explanation, 'Pembahasan')
  assert.deepEqual(kompleks.options, pg.options)
  assert.equal(changeQuestionType(pg, 'pg').key, 'A')
})
