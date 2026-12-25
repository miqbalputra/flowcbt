import test from 'node:test'
import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'
import {
  COPY,
  containsInternalTerm,
  humanFinalStatus,
  studentAnswerLabel,
  submitOutcomeCopy,
  technicalDetail,
  userFacingErrorMessage,
} from './messageCatalog.ts'

function collectStrings(value, out = []) {
  if (typeof value === 'string') out.push(value)
  else if (Array.isArray(value)) for (const item of value) collectStrings(item, out)
  else if (value && typeof value === 'object') for (const item of Object.values(value)) collectStrings(item, out)
  return out
}

test('semua teks katalog bebas istilah internal', () => {
  const strings = collectStrings(COPY)
  assert.ok(strings.length > 30)
  const offenders = strings.filter(containsInternalTerm)
  assert.deepEqual(offenders, [])
})

test('pemetaan error memakai bahasa manusia dan detail teknis terpisah', () => {
  assert.match(userFacingErrorMessage({ code: 'QUOTA_EXCEEDED', message: 'quota' }), /Kuota ujian/)
  assert.match(userFacingErrorMessage({ code: 'NETWORK' }), /koneksi internet/)
  assert.equal(
    userFacingErrorMessage({ code: 'VALIDATION', message: 'client_event_id harus UUID yang valid' }),
    COPY.error.validation,
  )
  assert.match(userFacingErrorMessage({ code: 'UNKNOWN', message: 'Nama siswa minimal 2 karakter' }), /Nama siswa/)
  const detail = technicalDetail({ code: 'VALIDATION', message: 'client_event_id harus UUID', request_id: 'r-1' })
  assert.match(detail, /VALIDATION/)
  assert.match(detail, /r-1/)
  assert.equal(containsInternalTerm('Sudah diterima server.'), false)
  assert.equal(containsInternalTerm('Jawaban menunggu ACK server'), true)
})

test('status jawaban siswa memakai tiga keadaan manusiawi', () => {
  assert.equal(studentAnswerLabel('saved'), 'Tersimpan di perangkat')
  assert.equal(studentAnswerLabel('sending'), 'Sedang dikirim')
  assert.equal(studentAnswerLabel('received'), 'Sudah diterima server')
  assert.equal(studentAnswerLabel('failed'), 'Gagal terkirim — coba lagi')
  for (const state of ['saved', 'sending', 'received', 'failed']) {
    assert.equal(containsInternalTerm(studentAnswerLabel(state)), false)
  }
})

test('pesan hasil pengiriman tidak membocorkan istilah internal', () => {
  const samples = [
    submitOutcomeCopy({ final: false, pending: 2 }),
    submitOutcomeCopy({ final: true, reconciled: false, pending: 1, deadLetters: 1 }),
    submitOutcomeCopy({ final: true, reconciled: true, partial: true, submitAccepted: true }),
    submitOutcomeCopy({ final: true, reconciled: true, partial: true, submitAccepted: false }),
    submitOutcomeCopy({ final: true, reconciled: true, outcome: 'accepted' }),
    submitOutcomeCopy({ final: true, reconciled: true, outcome: 'terminal' }),
  ]
  for (const sample of samples) {
    assert.ok(sample.length > 0)
    assert.equal(containsInternalTerm(sample), false, sample)
  }
  assert.equal(humanFinalStatus('expired'), 'waktu habis')
  assert.equal(humanFinalStatus('submitted'), 'selesai')
})

// ---- tes salinan otomatis pada elemen yang terlihat pengguna ----
const SRC = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const VISIBLE_ATTRS = new Set(['aria-label', 'title', 'placeholder', 'alt'])

function walkFiles(dir, out = []) {
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name)
    if (entry.isDirectory()) walkFiles(full, out)
    else if (/\.tsx$/.test(entry.name)) out.push(full)
  }
  return out
}

function isStringLike(node) {
  return ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node) ||
    ts.isTemplateExpression(node)
}

/** String literal di dalam JSX expression (kondisional/teks dinamis), bukan
 *  className/href/key atau nilai teknis yang bukan tampilan. */
function isVisibleJsxString(node) {
  let current = node.parent
  while (current) {
    if (ts.isJsxExpression(current)) return true
    if (ts.isCallExpression(current) || ts.isJsxElement(current) || ts.isJsxSelfClosingElement(current)) break
    current = current.parent
  }
  return false
}

function isVisibleCallArg(node) {
  const parent = node.parent
  if (!parent || !ts.isCallExpression(parent)) return false
  const expr = parent.expression
  if (!ts.isIdentifier(expr)) return false
  return ['toast', 'setError', 'setMessage', 'show'].includes(expr.text)
}

function copyOffenders(file, source) {
  const kind = file.endsWith('.tsx') ? ts.ScriptKind.TSX : ts.ScriptKind.TS
  const sf = ts.createSourceFile(file, source, ts.ScriptTarget.Latest, true, kind)
  const found = []
  const record = node => {
    const raw = node.getText(sf)
    if (!containsInternalTerm(raw)) return
    const { line } = sf.getLineAndCharacterOfPosition(node.getStart(sf))
    found.push(`${path.relative(SRC, file)}:${line + 1} ${raw.slice(0, 100)}`)
  }
  const visit = node => {
    if (ts.isJsxText(node) && node.text.trim() && containsInternalTerm(node.text)) record(node)
    if (ts.isJsxAttribute(node) && VISIBLE_ATTRS.has(node.name.getText(sf)) && node.initializer) {
      if (ts.isStringLiteral(node.initializer) && containsInternalTerm(node.initializer.text)) record(node.initializer)
      if (ts.isJsxExpression(node.initializer) && node.initializer.expression &&
          isStringLike(node.initializer.expression) && containsInternalTerm(node.initializer.getText(sf))) {
        record(node.initializer)
      }
    }
    if (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node) || ts.isTemplateExpression(node)) {
      if ((node.parent && ts.isJsxExpression(node.parent)) || isVisibleJsxString(node) || isVisibleCallArg(node)) {
        if (containsInternalTerm(node.getText(sf))) record(node)
      }
    }
    ts.forEachChild(node, visit)
  }
  visit(sf)
  return found
}

test('tidak ada istilah internal pada teks yang dirender di UI utama', () => {
  const files = walkFiles(SRC).filter(file => !file.endsWith('.test.mjs'))
  const offenders = files.flatMap(file => copyOffenders(file, fs.readFileSync(file, 'utf8')))
  assert.deepEqual(offenders, [], `Istilah internal ditemukan di UI:\n${offenders.join('\n')}`)
})
