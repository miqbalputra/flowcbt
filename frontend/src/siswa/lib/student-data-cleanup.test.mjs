import test from 'node:test'
import assert from 'node:assert/strict'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { createServer } from 'vite'

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../../..')

function setGlobal(key, value) {
  Object.defineProperty(globalThis, key, { configurable: true, writable: true, value })
}

function storageMock() {
  const values = new Map()
  return {
    get length() { return values.size },
    key: index => [...values.keys()][index] ?? null,
    getItem: key => values.get(key) ?? null,
    setItem: (key, value) => values.set(key, String(value)),
    removeItem: key => values.delete(key),
    clear: () => values.clear(),
  }
}

function token(subject) {
  const encode = value => Buffer.from(JSON.stringify(value)).toString('base64url')
  return `${encode({ alg: 'HS256', typ: 'JWT' })}.${encode({ sub: subject, typ: 'student', role: 'student' })}.signature`
}

function cacheMock(initial, deleteOK) {
  const values = new Set(initial)
  return {
    keys: async () => [...values],
    delete: async key => {
      if (!deleteOK) return false
      values.delete(key)
      return true
    },
  }
}

test('logout wipe produksi memverifikasi partisi IndexedDB dan Cache Storage', async t => {
  const server = await createServer({
    configFile: false,
    root,
    logLevel: 'silent',
    appType: 'custom',
    resolve: { alias: { '@': path.join(root, 'src') } },
    server: { middlewareMode: true },
  })
  const original = {
    fetch: globalThis.fetch,
    indexedDB: Object.getOwnPropertyDescriptor(globalThis, 'indexedDB'),
    caches: Object.getOwnPropertyDescriptor(globalThis, 'caches'),
    localStorage: Object.getOwnPropertyDescriptor(globalThis, 'localStorage'),
    sessionStorage: Object.getOwnPropertyDescriptor(globalThis, 'sessionStorage'),
    location: Object.getOwnPropertyDescriptor(globalThis, 'location'),
    navigator: Object.getOwnPropertyDescriptor(globalThis, 'navigator'),
  }
  const restore = (key, descriptor) => {
    if (descriptor) Object.defineProperty(globalThis, key, descriptor)
    else delete globalThis[key]
  }
  const deletedNames = []
  setGlobal('indexedDB', {
    deleteDatabase(name) {
      deletedNames.push(name)
      const request = { onsuccess: null, onerror: null, onblocked: null }
      queueMicrotask(() => request.onsuccess?.())
      return request
    },
  })
  setGlobal('localStorage', storageMock())
  setGlobal('sessionStorage', storageMock())
  setGlobal('location', { pathname: '/s/exams', assign: () => {} })
  setGlobal('navigator', { onLine: true })
  globalThis.fetch = async () => new Response(JSON.stringify({ message: 'ok' }), {
    status: 200,
    headers: { 'Content-Type': 'application/json' },
  })
  try {
    const db = await server.ssrLoadModule('/src/siswa/db.ts')
    const api = await server.ssrLoadModule('/src/lib/api.ts')
    const session = await server.ssrLoadModule('/src/siswa/lib/session.ts')
    // Importing the production API registers its partition cleanup handler.
    const studentApi = await server.ssrLoadModule('/src/siswa/lib/student-api.ts')
    const access = token('student-a')
    const seed = () => {
      globalThis.localStorage.clear()
      globalThis.sessionStorage.clear()
      api.setTokens(access, 'refresh-a', 'student')
      api.setStudentAccount('student-a')
      globalThis.localStorage.setItem('flowcbt.student.generation', '7')
      globalThis.localStorage.setItem('flowcbt.student.auth_nonce', 'nonce-a')
      session.captureStudentTabBinding()
    }

    await t.test('studentLogoutWithResult menghapus DB akun+legacy dan cache sebelum applied=true', async () => {
      seed()
      deletedNames.length = 0
      setGlobal('caches', cacheMock(['flowcbt-runtime', 'attempt-images', 'unrelated'], true))
      const result = await studentApi.studentLogoutWithResult({ forceLocal: true })
      assert.equal(result.status, 'confirmed')
      assert.equal(result.applied, true)
      assert.deepEqual(new Set(deletedNames), new Set(['flowcbt', db.studentDbName('student-a')]))
      assert.deepEqual(await globalThis.caches.keys(), ['unrelated'])
      assert.equal(api.getAccessToken('student'), '')
      assert.equal(api.getRefreshToken('student'), '')
    })

    await t.test('caches.delete false menghasilkan applied=false dan credential tetap untuk retry', async () => {
      seed()
      deletedNames.length = 0
      setGlobal('caches', cacheMock(['flowcbt-runtime'], false))
      const result = await studentApi.studentLogoutWithResult({ forceLocal: true })
      assert.equal(result.status, 'confirmed')
      assert.equal(result.confirmed, true)
      assert.equal(result.applied, false)
      assert.equal(result.retryRequired, true)
      assert.equal(result.dataMayRemain, true)
      assert.equal(result.cleanupError.code, 'LOCAL_CLEANUP_FAILED')
      assert.match(result.cleanupError.message, /Cache data sesi tidak dapat dibersihkan/)
      assert.deepEqual(await globalThis.caches.keys(), ['flowcbt-runtime'])
      assert.equal(api.getAccessToken('student'), access)
      assert.equal(api.getRefreshToken('student'), 'refresh-a')
      assert.equal(api.getStudentAccountId(), 'student-a')
    })

    await t.test('force-local menghapus legacy+scoped identity dua storage dan mempertahankan akun lain', async () => {
      seed()
      setGlobal('caches', cacheMock([], true))
      const scopedA = 'student-a'
      const scopedB = 'student-b'
      for (const store of [globalThis.localStorage, globalThis.sessionStorage]) {
        store.setItem('flowcbt.profile', '{"name":"Legacy"}')
        store.setItem('cbt.last_exam_token', 'LEGACY-TOKEN')
        store.setItem(`flowcbt.profile.${scopedA}`, '{"name":"A"}')
        store.setItem(`cbt.last_exam_token.${scopedA}`, 'TOKEN-A')
        store.setItem(`flowcbt.profile.${scopedB}`, '{"name":"B"}')
        store.setItem(`cbt.last_exam_token.${scopedB}`, 'TOKEN-B')
      }
      const result = await studentApi.studentLogoutWithResult({ forceLocal: true })
      assert.equal(result.applied, true)
      for (const store of [globalThis.localStorage, globalThis.sessionStorage]) {
        for (const key of [
          'flowcbt.profile', 'cbt.last_exam_token',
          `flowcbt.profile.${scopedA}`, `cbt.last_exam_token.${scopedA}`,
        ]) assert.equal(store.getItem(key), null, key)
        assert.equal(store.getItem(`flowcbt.profile.${scopedB}`), '{"name":"B"}')
        assert.equal(store.getItem(`cbt.last_exam_token.${scopedB}`), 'TOKEN-B')
      }
    })

    await t.test('mode non-strict tetap kompatibel sedangkan strict membaca ulang sisa cache', async () => {
      setGlobal('caches', cacheMock(['flowcbt-runtime'], false))
      await db.clearStudentCaches()
      await assert.rejects(db.clearStudentCaches(true), /Cache data sesi tidak dapat dibersihkan/)
      assert.deepEqual(await globalThis.caches.keys(), ['flowcbt-runtime'])
    })
  } finally {
    await server.close()
    globalThis.fetch = original.fetch
    restore('indexedDB', original.indexedDB)
    restore('caches', original.caches)
    restore('localStorage', original.localStorage)
    restore('sessionStorage', original.sessionStorage)
    restore('location', original.location)
    restore('navigator', original.navigator)
  }
})
