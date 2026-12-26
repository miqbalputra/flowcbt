import test from 'node:test'
import assert from 'node:assert/strict'
import {
  HELP_TOPICS,
  PRINTABLE_GUIDES,
  guideBySlug,
  helpTopicForPath,
  helpTopicsForPath,
  searchHelp,
} from './helpContent.ts'

test('bantuan kontekstual memilih topik yang tepat per halaman inti', () => {
  assert.equal(helpTopicForPath('/dashboard').id, 'dashboard')
  assert.equal(helpTopicForPath('/students').id, 'students')
  assert.equal(helpTopicForPath('/question-sets/q1/edit').id, 'question-editor')
  assert.equal(helpTopicForPath('/question-sets').id, 'question-sets')
  assert.equal(helpTopicForPath('/exams/new').id, 'exam-wizard')
  assert.equal(helpTopicForPath('/exams/e1').id, 'exam-wizard')
  assert.equal(helpTopicForPath('/reports/live/e1').id, 'live-control')
  assert.equal(helpTopicForPath('/s/attempt/a1').id, 'student-attempt')
  assert.equal(helpTopicForPath('/s/attempt/a1/done').id, 'student-done')
  assert.equal(helpTopicForPath('/s/exams/e1/start').id, 'student-start')
  assert.equal(helpTopicForPath('/s/exams').id, 'student-home')
  assert.ok(helpTopicsForPath('/exams/new').length >= 1)
  for (const topic of HELP_TOPICS) {
    assert.ok(topic.steps.length >= 3 && topic.steps.length <= 5, topic.id)
    assert.ok(topic.faqs.length >= 1, topic.id)
  }
})

test('pencarian bantuan menemukan pertanyaan umum dan tipe soal', () => {
  assert.equal(searchHelp('kapan kode ujian dibagikan')[0]?.id, 'exam-wizard')
  assert.equal(searchHelp('apa yang terjadi bila siswa offline')[0]?.id, 'student-attempt')
  assert.equal(searchHelp('tipe soal')[0]?.id, 'question-editor')
  assert.equal(searchHelp('kartu ujian').some(t => t.id === 'exam-wizard'), true)
  assert.deepEqual(searchHelp(''), [])
  assert.deepEqual(searchHelp('zzzbukanbantuanxyz'), [])
})

test('panduan cetak tersedia untuk sekolah dan siswa', () => {
  assert.equal(PRINTABLE_GUIDES.length, 2)
  const prep = guideBySlug('persiapan-hari-ujian')
  const siswa = guideBySlug('panduan-siswa')
  assert.ok(prep && prep.sections.length >= 3)
  assert.ok(siswa && siswa.sections.some(section => section.items.join(' ').includes('internet')))
  assert.equal(guideBySlug('tidak-ada'), undefined)
})
