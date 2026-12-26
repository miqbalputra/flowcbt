import test from 'node:test'
import assert from 'node:assert/strict'
import {
  buildImportCorrectionCsv, csvCell, importPreviewStats, importRowProblem,
} from './studentImportUtils.ts'

test('pesan masalah baris membaca errors/ok dari backend dan fallback validasi', () => {
  assert.equal(importRowProblem({ name: 'Budi', gender: 'L', class_name: 'X IPA 1', ok: true, errors: [] }), '')
  assert.equal(importRowProblem({ ok: false, errors: ['Nama minimal 3 karakter', 'Jenis kelamin harus L atau P'] }),
    'Nama minimal 3 karakter; Jenis kelamin harus L atau P')
  assert.equal(importRowProblem({ valid: false, message: 'Duplikat NIS' }), 'Duplikat NIS')
  assert.equal(importRowProblem({ name: '', gender: 'L', class_name: 'X' }), 'Nama kosong')
  assert.equal(importRowProblem({ name: 'Budi', gender: 'X', class_name: 'X' }), 'Jenis kelamin harus L atau P')
})

test('ringkasan pratinjau menghitung valid, error, dan duplikat', () => {
  const stats = importPreviewStats([
    { ok: true, errors: [] },
    { ok: true, errors: [] },
    { ok: false, errors: ['Nama minimal 3 karakter'] },
    { ok: false, errors: ['NIS sudah ada (duplikat)'] },
  ])
  assert.deepEqual(stats, { total: 4, valid: 2, problems: 2, duplicates: 1 })
})

test('CSV koreksi memakai kolom template + Catatan dan meng-escape sel', () => {
  assert.equal(csvCell('Budi, S.Pd'), '"Budi, S.Pd"')
  assert.equal(csvCell('kata "kutip"'), '"kata ""kutip"""')
  const csv = buildImportCorrectionCsv([
    { name: 'Budi', gender: 'L', class_name: 'X IPA 1', nis: '2001', ok: true, errors: [] },
    { name: 'Si', gender: 'X', class_name: 'X, IPA', nis: '', ok: false, errors: ['Nama minimal 3 karakter', 'Jenis kelamin harus L atau P'] },
  ])
  assert.equal(csv.startsWith('\uFEFF'), true)
  const lines = csv.replace(/^\uFEFF/, '').trim().split('\r\n')
  assert.equal(lines.length, 2)
  assert.equal(lines[0], 'Nama,Jenis Kelamin,Kelas,NIS,Catatan')
  assert.match(lines[1], /^Si,X,"X, IPA",,Nama minimal 3 karakter; Jenis kelamin harus L atau P$/)
})
