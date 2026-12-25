import test from 'node:test'
import assert from 'node:assert/strict'
import {
  clearStudentImportDraft,
  commitStudentImportAfterDraftSave,
  createStudentImportKey,
  loadStudentImportDraft,
  parseStudentImportCommitResponse,
  saveStudentImportDraft,
  studentImportStorageKey,
} from './studentImportState.ts'
import { clearStudentImportDrafts, STUDENT_IMPORT_STORAGE_PREFIX } from '../lib/studentImportCleanup.ts'

function memoryStorage() {
  const values = new Map()
  return {
    get length() { return values.size },
    key(index) { return [...values.keys()][index] ?? null },
    getItem(key) { return values.get(key) ?? null },
    setItem(key, value) { values.set(key, String(value)) },
    removeItem(key) { values.delete(key) },
    dump() { return Object.fromEntries(values) },
  }
}

const preview = { rows: [{ name: 'Budi', gender: 'L', class_name: 'X', nis: '1', ok: true }] }
const rows = [{ name: '  Budi  ', gender: 'L', class_name: 'X', nis: '1' }]
const logins = [{ username: 'budi', temp_pass: 'secret-1' }]

test('parse respons lengkap dan alias kompatibel', () => {
  assert.deepEqual(parseStudentImportCommitResponse({ data: {
    created: 1, skipped: 2, login_cards: [{ username: 'budi', temp_password: 'secret-1' }],
  } }), { created: 1, skipped: 2, logins })
  assert.deepEqual(parseStudentImportCommitResponse({ logins: [{ student_code: 'budi', temp_pass: 'secret-1' }] }), {
    created: 1, skipped: 0, logins,
  })
})

test('respons dibuat tanpa kartu lengkap tidak boleh dianggap sukses', () => {
  const invalid = [
    { data: { created: 0, skipped: 3, login_cards: [] } },
    { data: { created: 1, login_cards: [] } },
    { data: { created: 2, login_cards: [{ username: 'budi', temp_password: 'secret-1' }] } },
    { data: { created: 1 } },
    { data: { created: 1, login_cards: [{ username: '—', temp_password: '—' }] } },
    { data: { created: 1, login_cards: [{ username: { bad: true }, temp_password: 'secret-1' }] } },
    { data: { created: 1, login_cards: [{ username: 'budi', temp_password: { bad: true } }] } },
    { data: { created: null, login_cards: [] } },
    { data: { created: 0, skipped: false, login_cards: [] } },
    { data: { created: -1, login_cards: [] } },
  ]
  for (const payload of invalid) {
    assert.throws(() => parseStudentImportCommitResponse(payload), error => error?.code === 'IMPORT_RESPONSE_INCOMPLETE')
  }
})

test('draft preview dan payload persis bertahan reload serta terisolasi per owner', () => {
  const storage = memoryStorage()
  const input = { key: createStudentImportKey(), step: 'preview', preview, commitRows: rows, createdLogins: [], created: 0, skipped: 0 }
  assert.equal(saveStudentImportDraft(storage, 'tenant-a:user-a', input), true)
  const restored = loadStudentImportDraft(storage, 'tenant-a:user-a')
  assert.equal(restored.key, input.key)
  assert.deepEqual(restored.commitRows, rows)
  assert.equal(restored.commitRows[0].name, '  Budi  ')
  assert.equal(loadStudentImportDraft(storage, 'tenant-a:user-b'), null)
  assert.equal(loadStudentImportDraft(storage, 'tenant-b:user-a'), null)
  assert.notEqual(studentImportStorageKey('tenant-a:user-a'), studentImportStorageKey('tenant-b:user-a'))
})

test('kartu login done bertahan reload dan clear hanya menghapus owner terkait', () => {
  const storage = memoryStorage()
  const base = { key: 'key-a', step: 'done', preview, commitRows: rows, createdLogins: logins, created: 1, skipped: 0 }
  assert.equal(saveStudentImportDraft(storage, 'tenant-a:user-a', base), true)
  assert.equal(saveStudentImportDraft(storage, 'tenant-b:user-b', { ...base, key: 'key-b' }), true)
  assert.deepEqual(loadStudentImportDraft(storage, 'tenant-a:user-a').createdLogins, logins)
  clearStudentImportDraft(storage, 'tenant-a:user-a')
  assert.equal(loadStudentImportDraft(storage, 'tenant-a:user-a'), null)
  assert.equal(loadStudentImportDraft(storage, 'tenant-b:user-b').key, 'key-b')
})

test('draft done tidak valid dan lintas akun ditolak', () => {
  const storage = memoryStorage()
  assert.equal(saveStudentImportDraft(storage, 'tenant-a:user-a', {
    key: 'key-a', step: 'done', preview, commitRows: rows, createdLogins: [], created: 1, skipped: 0,
  }), false)
  assert.equal(saveStudentImportDraft(storage, 'tenant-a:user-a', {
    key: 'key-a', step: 'done', preview, commitRows: rows, createdLogins: [], created: 0, skipped: 3,
  }), false)
  saveStudentImportDraft(storage, 'tenant-a:user-a', {
    key: 'key-a', step: 'done', preview, commitRows: rows, createdLogins: logins, created: 1, skipped: 0,
  })
  const sourceKey = studentImportStorageKey('tenant-a:user-a')
  const targetKey = studentImportStorageKey('tenant-b:user-b')
  storage.setItem(targetKey, storage.getItem(sourceKey))
  assert.equal(loadStudentImportDraft(storage, 'tenant-b:user-b'), null)
})

test('storage yang diblokir gagal tertutup tanpa exception', () => {
  const blocked = {
    getItem() { throw new Error('blocked') },
    setItem() { throw new Error('blocked') },
    removeItem() { throw new Error('blocked') },
  }
  assert.equal(loadStudentImportDraft(blocked, 'tenant:user'), null)
  assert.equal(saveStudentImportDraft(blocked, 'tenant:user', {
    key: 'key', step: 'preview', preview, commitRows: null, createdLogins: [], created: 0, skipped: 0,
  }), false)
  assert.doesNotThrow(() => clearStudentImportDraft(blocked, 'tenant:user'))
})

test('commit gate membuktikan save+read-back sebelum network pada quota/blocked/mismatch', async () => {
  const input = { key: 'key-gate', step: 'preview', preview, commitRows: rows, createdLogins: [], created: 0, skipped: 0 }
  const adapters = [
    {
      getItem() { return null },
      setItem() { throw new Error('quota') },
      removeItem() {},
    },
    {
      getItem() { throw new Error('blocked') },
      setItem() { throw new Error('blocked') },
      removeItem() {},
    },
    {
      getItem() { return '{"readback":"berbeda"}' },
      setItem() {},
      removeItem() {},
    },
  ]
  for (const storage of adapters) {
    let network = 0
    const gate = await commitStudentImportAfterDraftSave(storage, 'tenant:user', input, async () => {
      network += 1
      return 'tidak-boleh-tercapai'
    })
    assert.deepEqual(gate, { saved: false })
    assert.equal(network, 0)
  }

  const storage = memoryStorage()
  let network = 0
  let persistedAtNetwork = ''
  const gate = await commitStudentImportAfterDraftSave(storage, 'tenant:user', input, async () => {
    network += 1
    persistedAtNetwork = storage.getItem(studentImportStorageKey('tenant:user'))
    return { created: 1 }
  })
  assert.deepEqual(gate, { saved: true, value: { created: 1 } })
  assert.equal(network, 1)
  assert.equal(persistedAtNetwork, storage.getItem(studentImportStorageKey('tenant:user')))
  assert.equal(loadStudentImportDraft(storage, 'tenant:user').key, 'key-gate')
})

test('cleanup sesi hanya menghapus draft import staf', () => {
  const storage = memoryStorage()
  storage.setItem(`${STUDENT_IMPORT_STORAGE_PREFIX}tenant%3Auser`, '{"secret":true}')
  storage.setItem('flowcbt.student.offline.db', 'jangan-hapus')
  storage.setItem('flowcbt.exam-wizard.v1.user', 'jangan-hapus')
  clearStudentImportDrafts(storage)
  assert.deepEqual(storage.dump(), {
    'flowcbt.student.offline.db': 'jangan-hapus',
    'flowcbt.exam-wizard.v1.user': 'jangan-hapus',
  })
})

test('key import baru selalu UUID v4 dan unik', () => {
  const first = createStudentImportKey()
  const second = createStudentImportKey()
  const uuidV4 = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i
  assert.match(first, uuidV4)
  assert.match(second, uuidV4)
  assert.notEqual(first, second)
})

test('fallback getRandomValues menghasilkan UUID v4 RFC 4122 tanpa Math.random/date', () => {
  const descriptor = Object.getOwnPropertyDescriptor(globalThis, 'crypto')
  try {
    Object.defineProperty(globalThis, 'crypto', {
      configurable: true,
      value: {
        getRandomValues(bytes) {
          for (let index = 0; index < bytes.length; index += 1) bytes[index] = index
          return bytes
        },
      },
    })
    assert.equal(createStudentImportKey(), '00010203-0405-4607-8809-0a0b0c0d0e0f')
  } finally {
    if (descriptor) Object.defineProperty(globalThis, 'crypto', descriptor)
    else Reflect.deleteProperty(globalThis, 'crypto')
  }
})

test('import baru fail closed bila generator UUID/random aman tidak tersedia', () => {
  const descriptor = Object.getOwnPropertyDescriptor(globalThis, 'crypto')
  try {
    Object.defineProperty(globalThis, 'crypto', { configurable: true, value: undefined })
    assert.throws(() => createStudentImportKey(), /UUID aman/)
    Object.defineProperty(globalThis, 'crypto', { configurable: true, value: { randomUUID: () => 'bukan-uuid' } })
    assert.throws(() => createStudentImportKey(), /tidak valid/)
  } finally {
    if (descriptor) Object.defineProperty(globalThis, 'crypto', descriptor)
    else Reflect.deleteProperty(globalThis, 'crypto')
  }
})
