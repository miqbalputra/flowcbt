import { test } from 'node:test'
import assert from 'node:assert/strict'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { createServer } from 'vite'

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..')
const encode = value => Buffer.from(JSON.stringify(value)).toString('base64url')
const token = subject => `${encode({ alg: 'HS256' })}.${encode({ sub: subject, typ: 'student', role: 'student' })}.signature`

function storageMock() {
  const values = new Map()
  return {
    getItem: key => values.get(key) ?? null,
    setItem: (key, value) => values.set(key, String(value)),
    removeItem: key => values.delete(key),
    clear: () => values.clear(),
  }
}

function webLocksMock() {
  let tail = Promise.resolve()
  return {
    locks: {
      request(_name, callback) {
        const result = tail.then(callback, callback)
        tail = result.then(() => undefined, () => undefined)
        return result
      },
    },
  }
}

test('R2 binding caller bertahan melintasi dynamic import saat akun berpindah', async () => {
  const server = await createServer({
    configFile: false,
    root,
    logLevel: 'silent',
    appType: 'custom',
    resolve: { alias: { '@': path.join(root, 'src') } },
    server: { middlewareMode: true },
    plugins: [{
      name: 'barrier-student-session-import',
      enforce: 'post',
      transform(code, id) {
        if (!id.endsWith('/src/siswa/lib/session.ts')) return null
        return {
          code: `globalThis.__sessionImportStarted = true;\nawait new Promise(resolve => { globalThis.__releaseSessionImport = resolve });\n${code}`,
          map: null,
        }
      },
    }],
  })
  const original = {
    fetch: globalThis.fetch,
    localStorage: globalThis.localStorage,
    location: globalThis.location,
    navigator: Object.getOwnPropertyDescriptor(globalThis, 'navigator'),
  }
  globalThis.localStorage = storageMock()
  globalThis.location = { pathname: '/s/exams', assign: () => {} }
  Object.defineProperty(globalThis, 'navigator', { configurable: true, value: webLocksMock() })
  let refreshCalls = 0
  globalThis.fetch = async () => {
    refreshCalls += 1
    return new Response(JSON.stringify({ code: 'UNEXPECTED', message: 'refresh tidak boleh jalan' }), { status: 500 })
  }

  const seed = (access, refresh, account, generation) => {
    globalThis.localStorage.clear()
    // setTokens membutuhkan modul api; pemanggil mengisi dedicated key langsung
    // agar fixture tidak secara tidak sengaja mengevaluasi session lebih awal.
    globalThis.localStorage.setItem('flowcbt.student.access', access)
    globalThis.localStorage.setItem('flowcbt.student.refresh', refresh)
    globalThis.localStorage.setItem('flowcbt.student.account', account)
    globalThis.localStorage.setItem('flowcbt.student.generation', String(generation))
    globalThis.localStorage.setItem('flowcbt.student.auth_nonce', `nonce-${account}`)
    globalThis.localStorage.setItem('flowcbt.access', access)
    globalThis.localStorage.setItem('flowcbt.auth.scope', 'student')
  }

  try {
    const api = await server.ssrLoadModule('/src/lib/api.ts')
    const accessA = token('student-a')
    const accessB = token('student-b')
    seed(accessA, 'refresh-a', 'student-a', 4)
    const expected = {
      scope: 'student', account: 'student-a', generation: 4,
      accessToken: accessA, refreshToken: 'refresh-a', authNonce: 'nonce-student-a',
    }
    const pending = api.refreshSession('student', expected)
    for (let attempt = 0; attempt < 100 && !globalThis.__sessionImportStarted; attempt += 1) {
      await new Promise(resolve => setTimeout(resolve, 10))
    }
    assert.equal(globalThis.__sessionImportStarted, true, 'barrier dynamic import tercapai')

    // Account B commit sementara import/lock caller A belum selesai.
    seed(accessB, 'refresh-b', 'student-b', 5)
    globalThis.__releaseSessionImport()
    await assert.rejects(pending, error => error?.code === 'SESSION_SUPERSEDED')
    assert.equal(refreshCalls, 0)
    assert.equal(api.getAccessToken('student'), accessB)
    assert.equal(api.getRefreshToken('student'), 'refresh-b')
    assert.equal(api.getStudentAccountId(), 'student-b')
    assert.equal(globalThis.localStorage.getItem('flowcbt.student.generation'), '5')
  } finally {
    globalThis.__releaseSessionImport?.()
    globalThis.fetch = original.fetch
    globalThis.localStorage = original.localStorage
    globalThis.location = original.location
    if (original.navigator) Object.defineProperty(globalThis, 'navigator', original.navigator)
    else Reflect.deleteProperty(globalThis, 'navigator')
    delete globalThis.__sessionImportStarted
    delete globalThis.__releaseSessionImport
    await server.close()
  }
})
