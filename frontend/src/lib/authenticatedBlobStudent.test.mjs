import test from 'node:test'
import assert from 'node:assert/strict'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { createServer } from 'vite'

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..')
const encode = value => Buffer.from(JSON.stringify(value)).toString('base64url')
const studentToken = (subject, marker = '') => `${encode({ alg: 'HS256' })}.${encode({ sub: subject, typ: 'student', role: 'student', jti: marker })}.signature`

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

function json(body, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

function image(value = 1) {
  return new Response(new Uint8Array([value]), { status: 200, headers: { 'Content-Type': 'image/png' } })
}

function webLocksMock() {
  let queue = Promise.resolve()
  return {
    locks: {
      request(name, callback) {
        const result = queue.then(callback, callback)
        queue = result.then(() => undefined, () => undefined)
        return result
      },
    },
  }
}

test('authenticated blob siswa memakai coordinator terpisah dan binding refresh', async t => {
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
    localStorage: globalThis.localStorage,
    location: globalThis.location,
    navigator: Object.getOwnPropertyDescriptor(globalThis, 'navigator'),
  }
  globalThis.localStorage = storageMock()
  globalThis.location = { pathname: '/s/exams', assign: () => {} }
  Object.defineProperty(globalThis, 'navigator', { configurable: true, value: webLocksMock() })

  try {
    const api = await server.ssrLoadModule('/src/lib/api.ts')
    const helper = await server.ssrLoadModule('/src/lib/authenticatedBlob.ts')
    const session = await server.ssrLoadModule('/src/siswa/lib/session.ts')
    const oldToken = studentToken('student-a', 'old')
    const newToken = studentToken('student-a', 'new')
    const otherToken = studentToken('student-b', 'new')
    const seed = (access = oldToken, refresh = 'refresh-old', account = 'student-a', generation = 4) => {
      globalThis.localStorage.clear()
      api.setTokens(access, refresh, 'student')
      api.setStudentAccount(account)
      globalThis.localStorage.setItem('flowcbt.student.generation', String(generation))
      globalThis.localStorage.setItem('flowcbt.student.auth_nonce', `nonce-${account}`)
      // Helper memakai snapshot tab yang diambil saat boot/commit sesi, bukan
      // membaca localStorage ulang pada setiap request.
      session.captureStudentTabBinding()
    }

    await t.test('request awal memakai Bearer snapshot siswa tanpa refresh staf', async () => {
      seed()
      const calls = []
      globalThis.fetch = async (url, init) => {
        calls.push({ url: String(url), init })
        return image(2)
      }
      const blob = await helper.authenticatedBlob('/media/student.png', 'student')
      assert.equal(blob.type, 'image/png')
      assert.equal(calls.length, 1)
      assert.equal(calls[0].url, '/api/v1/media/student.png')
      assert.equal(new Headers(calls[0].init.headers).get('authorization'), `Bearer ${oldToken}`)
    })

    await t.test('401 refresh melalui endpoint siswa lalu replay sekali dengan binding token baru', async () => {
      seed()
      const calls = []
      globalThis.fetch = async (url, init) => {
        const target = String(url)
        calls.push({ target, init })
        if (target === '/api/v1/student/auth/refresh') {
          assert.deepEqual(JSON.parse(init.body), { refresh_token: 'refresh-old' })
          return json({ access_token: newToken, refresh_token: 'refresh-new', student: { id: 'student-a' } })
        }
        if (calls.filter(call => call.target === '/api/v1/media/student.png').length === 1) {
          return json({ code: 'TOKEN_INVALID', message: 'expired' }, 401)
        }
        return image(3)
      }
      const blob = await helper.authenticatedBlob('/media/student.png', 'student')
      assert.deepEqual([...new Uint8Array(await blob.arrayBuffer())], [3])
      assert.deepEqual(calls.map(call => call.target), [
        '/api/v1/media/student.png',
        '/api/v1/student/auth/refresh',
        '/api/v1/media/student.png',
      ])
      assert.equal(new Headers(calls[2].init.headers).get('authorization'), `Bearer ${newToken}`)
      assert.equal(api.getAccessToken('student'), newToken)
      assert.equal(api.getRefreshToken('student'), 'refresh-new')
      assert.equal(api.getStudentAccountId(), 'student-a')
      assert.equal(globalThis.localStorage.getItem('flowcbt.student.generation'), '4')
    })

    await t.test('refresh 401 cleanup snapshot siswa yang benar tanpa replay kedua', async () => {
      seed()
      const cleanups = []
      const unregister = session.registerStudentSessionCleanup((binding, reason) => {
        cleanups.push({ binding, reason })
      })
      const calls = []
      globalThis.fetch = async url => {
        const target = String(url)
        calls.push(target)
        return target === '/api/v1/student/auth/refresh'
          ? json({ code: 'SESSION_EXPIRED', message: 'expired' }, 401)
          : json({ code: 'TOKEN_INVALID', message: 'expired' }, 401)
      }
      try {
        await assert.rejects(helper.authenticatedBlob('/media/student.png', 'student'), error => error?.code === 'SESSION_EXPIRED')
        assert.deepEqual(calls, ['/api/v1/media/student.png', '/api/v1/student/auth/refresh'])
        assert.equal(cleanups.length, 1)
        assert.equal(cleanups[0].binding.account, 'student-a')
        assert.equal(cleanups[0].binding.accessToken, oldToken)
        assert.equal(cleanups[0].binding.generation, 4)
        assert.equal(cleanups[0].reason, 'session-expired')
        assert.equal(api.getAccessToken('student'), '')
        assert.equal(globalThis.localStorage.getItem('flowcbt.student.generation'), '5')
      } finally {
        unregister()
      }
    })

    await t.test('refresh 500 tidak membersihkan credential siswa atau replay', async () => {
      seed()
      const calls = []
      globalThis.fetch = async url => {
        const target = String(url)
        calls.push(target)
        return target === '/api/v1/student/auth/refresh'
          ? json({ code: 'REFRESH_TEMP', message: 'temporary' }, 500)
          : json({ code: 'TOKEN_INVALID', message: 'expired' }, 401)
      }
      await assert.rejects(helper.authenticatedBlob('/media/student.png', 'student'), error => error?.code === 'REFRESH_TEMP')
      assert.deepEqual(calls, ['/api/v1/media/student.png', '/api/v1/student/auth/refresh'])
      assert.equal(api.getAccessToken('student'), oldToken)
      assert.equal(api.getRefreshToken('student'), 'refresh-old')
      assert.equal(globalThis.localStorage.getItem('flowcbt.student.generation'), '4')
    })

    await t.test('retry 401 cleanup memakai binding hasil refresh bukan token lama', async () => {
      seed()
      const cleanups = []
      const unregister = session.registerStudentSessionCleanup(binding => { cleanups.push(binding) })
      let mediaCalls = 0
      globalThis.fetch = async url => {
        const target = String(url)
        if (target === '/api/v1/student/auth/refresh') {
          return json({ access_token: newToken, refresh_token: 'refresh-new', student: { id: 'student-a' } })
        }
        mediaCalls += 1
        return json({ code: 'TOKEN_INVALID', message: 'expired' }, 401)
      }
      try {
        await assert.rejects(helper.authenticatedBlob('/media/student.png', 'student'), error => error?.code === 'TOKEN_INVALID')
        assert.equal(mediaCalls, 2)
        assert.equal(cleanups.length, 1)
        assert.equal(cleanups[0].accessToken, newToken)
        assert.equal(cleanups[0].refreshToken, 'refresh-new')
        assert.equal(cleanups[0].generation, 4)
        assert.equal(api.getAccessToken('student'), '')
      } finally {
        unregister()
      }
    })

    await t.test('response blob lama setelah account/generation B tidak diterapkan atau cleanup B', async () => {
      seed()
      let announceFetch
      const fetchStarted = new Promise(resolve => { announceFetch = resolve })
      let resolveFetch
      globalThis.fetch = async () => {
        announceFetch()
        return await new Promise(resolve => { resolveFetch = resolve })
      }
      const pending = helper.authenticatedBlob('/media/student.png', 'student')
      await fetchStarted
      api.setTokens(otherToken, 'refresh-b', 'student')
      api.setStudentAccount('student-b')
      globalThis.localStorage.setItem('flowcbt.student.generation', '8')
      globalThis.localStorage.setItem('flowcbt.student.auth_nonce', 'nonce-student-b')
      resolveFetch(image(9))
      await assert.rejects(pending, error => error?.code === 'SESSION_SUPERSEDED')
      assert.equal(api.getAccessToken('student'), otherToken)
      assert.equal(api.getRefreshToken('student'), 'refresh-b')
      assert.equal(api.getStudentAccountId(), 'student-b')
      assert.equal(globalThis.localStorage.getItem('flowcbt.student.generation'), '8')
    })
  } finally {
    globalThis.fetch = original.fetch
    globalThis.localStorage = original.localStorage
    globalThis.location = original.location
    if (original.navigator) Object.defineProperty(globalThis, 'navigator', original.navigator)
    else delete globalThis.navigator
    await server.close()
  }
})
