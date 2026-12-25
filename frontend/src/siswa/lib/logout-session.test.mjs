import test from 'node:test'
import assert from 'node:assert/strict'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { createServer } from 'vite'

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../../..')

function token(subject) {
  const encode = value => Buffer.from(JSON.stringify(value)).toString('base64url')
  return `${encode({ alg: 'HS256', typ: 'JWT' })}.${encode({ sub: subject, typ: 'student', role: 'student' })}.signature`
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

function json(body, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

test('student logout HTTP contract, ambiguous recovery, and generation/account binding', async t => {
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
  }
  globalThis.localStorage = storageMock()
  globalThis.location = { pathname: '/s/exams', assign: () => {} }

  try {
    const session = await server.ssrLoadModule('/src/siswa/lib/session.ts')
    const api = await server.ssrLoadModule('/src/lib/api.ts')
    const studentA = token('student-a')
    const studentB = token('student-b')
    const seed = (access = studentA, refresh = 'refresh-a', account = 'student-a', generation = 7) => {
      globalThis.localStorage.clear()
      api.setTokens(access, refresh, 'student')
      api.setStudentAccount(account)
      globalThis.localStorage.setItem('flowcbt.student.generation', String(generation))
      globalThis.localStorage.setItem('flowcbt.student.auth_nonce', `nonce-${account}`)
      // Simulasi boot/commit lokal SETELAH seed; binding tidak boleh dibaca ulang
      // dari current storage pada klik logout.
      session.captureStudentTabBinding()
    }

    await t.test('H1 logout siswa mengirim cookie+body+access captured dalam satu request', async () => {
      seed()
      const requests = []
      globalThis.fetch = async (url, init) => {
        requests.push({ url: String(url), init })
        return json({ message: 'ok' })
      }
      const confirmed = await api.logoutStudent()
      assert.equal(confirmed, true)
      assert.equal(requests.length, 1)
      const request = requests[0]
      assert.equal(request.url, '/api/v1/student/auth/logout')
      assert.equal(request.init.credentials, 'same-origin', 'preferred cookie tetap disertakan')
      assert.equal(new Headers(request.init.headers).get('x-flowcbt-logout'), '1')
      assert.equal(new Headers(request.init.headers).get('authorization'), `Bearer ${studentA}`)
      assert.equal(request.init.body, '{"refresh_token":"refresh-a"}')
      assert.deepEqual(JSON.parse(request.init.body), { refresh_token: 'refresh-a' })
      assert.equal(api.getAccessToken('student'), '')
      assert.equal(api.getRefreshToken('student'), '')
    })

    await t.test('LOGOUT_CREDENTIAL_REQUIRED siswa tidak memicu retry otomatis', async () => {
      seed()
      const requests = []
      globalThis.fetch = async (url, init) => {
        requests.push({ url: String(url), init })
        return json({ code: 'LOGOUT_CREDENTIAL_REQUIRED', message: 'Credential wajib' }, 400)
      }
      const result = await session.logoutStudentSession()
      assert.equal(result.status, 'unconfirmed')
      assert.equal(result.retryRequired, true)
      assert.equal(result.error.code, 'LOGOUT_CREDENTIAL_REQUIRED')
      assert.equal(requests.length, 1)
      assert.equal(requests[0].init.body, '{"refresh_token":"refresh-a"}')
      assert.equal(new Headers(requests[0].init.headers).get('authorization'), `Bearer ${studentA}`)
      assert.equal(api.getAccessToken('student'), studentA)
      assert.equal(api.getRefreshToken('student'), 'refresh-a')
    })

    await t.test('request semua-credential memakai token captured dan stale logout tidak cleanup B', async () => {
      seed()
      const requests = []
      globalThis.fetch = async (url, init) => {
        requests.push({ url: String(url), init })
        api.setTokens(studentB, 'refresh-b', 'student')
        api.setStudentAccount('student-b')
        globalThis.localStorage.setItem('flowcbt.student.generation', '8')
        globalThis.localStorage.setItem('flowcbt.student.auth_nonce', 'nonce-student-b')
        return json({ message: 'ok' })
      }
      const result = await session.logoutStudentSession()
      assert.equal(result.status, 'stale')
      assert.equal(result.confirmed, true)
      assert.equal(result.applied, false)
      assert.equal(requests.length, 1)
      assert.equal(requests[0].init.credentials, 'same-origin')
      assert.equal(new Headers(requests[0].init.headers).get('authorization'), `Bearer ${studentA}`)
      assert.equal(new Headers(requests[0].init.headers).get('x-flowcbt-logout'), '1')
      assert.equal(requests[0].init.body, '{"refresh_token":"refresh-a"}')
      assert.equal(api.getAccessToken('student'), studentB)
      assert.equal(api.getRefreshToken('student'), 'refresh-b')
      assert.equal(api.getStudentAccountId(), 'student-b')
      assert.equal(globalThis.localStorage.getItem('flowcbt.student.generation'), '8')
    })

    await t.test('5xx tidak retry otomatis atau clear credential; retry eksplisit dapat confirmed', async () => {
      seed()
      const requests = []
      globalThis.fetch = async (url, init) => {
        requests.push({ url: String(url), init })
        return json({ code: 'INTERNAL', message: 'DB unavailable' }, 500)
      }
      const failed = await session.logoutStudentSession()
      assert.equal(failed.status, 'unconfirmed')
      assert.equal(failed.confirmed, false)
      assert.equal(failed.applied, false)
      assert.equal(failed.retryRequired, true)
      assert.equal(requests.length, 1)
      assert.equal(requests[0].init.body, '{"refresh_token":"refresh-a"}')
      assert.equal(new Headers(requests[0].init.headers).get('authorization'), `Bearer ${studentA}`)
      assert.equal(api.getAccessToken('student'), studentA)
      assert.equal(api.getRefreshToken('student'), 'refresh-a')
      assert.equal(api.getStudentAccountId(), 'student-a')
      assert.equal(globalThis.localStorage.getItem('flowcbt.student.generation'), '7')

      globalThis.fetch = async () => json({ message: 'ok' })
      const retried = await session.logoutStudentSession()
      assert.equal(retried.status, 'confirmed')
      assert.equal(retried.applied, true)
      assert.equal(api.getAccessToken('student'), '')
    })

    await t.test('network error preserved by default dan forceLocal tidak mengklaim revokasi', async () => {
      seed()
      globalThis.fetch = async () => { throw new Error('offline') }
      const failed = await session.logoutStudentSession()
      assert.equal(failed.status, 'unconfirmed')
      assert.equal(failed.applied, false)
      assert.equal(api.getAccessToken('student'), studentA)
      assert.equal(api.getRefreshToken('student'), 'refresh-a')

      const forced = await session.logoutStudentSession({ forceLocal: true })
      assert.equal(forced.status, 'unconfirmed')
      assert.equal(forced.confirmed, false)
      assert.equal(forced.applied, true)
      assert.equal(forced.retryRequired, false)
      assert.equal(api.getAccessToken('student'), '')
      assert.equal(api.getRefreshToken('student'), '')
    })

    await t.test('forceLocal gagal wipe mempertahankan credential dan retry memakai reason logout', async () => {
      seed()
      globalThis.fetch = async () => { throw new Error('offline') }
      const reasons = []
      let shouldFail = true
      const unregister = session.registerStudentSessionCleanup(async (_session, reason) => {
        reasons.push(reason)
        if (shouldFail) throw new Error('IndexedDB blocked')
      })
      try {
        const failed = await session.logoutStudentSession({ forceLocal: true })
        assert.equal(failed.status, 'unconfirmed')
        assert.equal(failed.confirmed, false)
        assert.equal(failed.applied, false)
        assert.equal(failed.retryRequired, true)
        assert.equal(failed.dataMayRemain, true)
        assert.equal(failed.cleanupError.code, 'LOCAL_CLEANUP_FAILED')
        assert.match(failed.cleanupError.message, /IndexedDB blocked/)
        assert.equal(api.getAccessToken('student'), studentA)
        assert.equal(api.getRefreshToken('student'), 'refresh-a')
        assert.equal(api.getStudentAccountId(), 'student-a')
        // Binding immutable tetap valid untuk retry; generation tidak boleh
        // ditinggalkan pada tombstone cleanup yang gagal.
        assert.equal(globalThis.localStorage.getItem('flowcbt.student.generation'), '7')
        assert.equal(session.isStudentTabBindingCurrent(session.getStudentTabBinding()), true)
        assert.deepEqual(reasons, ['logout'])

        shouldFail = false
        const retried = await session.logoutStudentSession({ forceLocal: true })
        assert.equal(retried.status, 'unconfirmed')
        assert.equal(retried.confirmed, false)
        assert.equal(retried.applied, true)
        assert.equal(retried.retryRequired, false)
        assert.equal(retried.dataMayRemain, undefined)
        assert.equal(api.getAccessToken('student'), '')
        assert.equal(api.getRefreshToken('student'), '')
        assert.equal(api.getStudentAccountId(), '')
        assert.deepEqual(reasons, ['logout', 'logout'])
      } finally {
        unregister()
      }
    })

    await t.test('HTTP 200 tetap tidak applied bila wipe lokal gagal', async () => {
      seed()
      globalThis.fetch = async () => json({ message: 'ok' })
      const reasons = []
      const unregister = session.registerStudentSessionCleanup(async (_session, reason) => {
        reasons.push(reason)
        throw new Error('cache deletion denied')
      })
      try {
        const result = await session.logoutStudentSession()
        assert.equal(result.status, 'confirmed')
        assert.equal(result.confirmed, true)
        assert.equal(result.applied, false)
        assert.equal(result.retryRequired, true)
        assert.equal(result.dataMayRemain, true)
        assert.equal(result.cleanupError.code, 'LOCAL_CLEANUP_FAILED')
        assert.match(result.cleanupError.message, /cache deletion denied/)
        assert.equal(result.error, undefined)
        assert.equal(api.getAccessToken('student'), studentA)
        assert.equal(api.getRefreshToken('student'), 'refresh-a')
        assert.equal(api.getStudentAccountId(), 'student-a')
        assert.deepEqual(reasons, ['logout'])
      } finally {
        unregister()
      }
    })

    await t.test('profil yang gagal dihapus membatalkan wipe sebelum credential dibersihkan', async () => {
      seed()
      globalThis.fetch = async () => json({ message: 'ok' })
      globalThis.localStorage.setItem('flowcbt.profile.student-a', '{"name":"A"}')
      const originalRemove = globalThis.localStorage.removeItem
      globalThis.localStorage.removeItem = key => {
        if (key === 'flowcbt.profile.student-a') throw new Error('profile denied')
        return originalRemove(key)
      }
      try {
        const result = await session.logoutStudentSession()
        assert.equal(result.status, 'confirmed')
        assert.equal(result.applied, false)
        assert.equal(result.dataMayRemain, true)
        assert.equal(result.cleanupError.code, 'LOCAL_CLEANUP_FAILED')
        assert.match(result.cleanupError.message, /Profil\/token ujian lokal/)
        assert.equal(api.getAccessToken('student'), studentA)
        assert.equal(api.getRefreshToken('student'), 'refresh-a')
        assert.equal(api.getStudentAccountId(), 'student-a')
        assert.notEqual(globalThis.localStorage.getItem('flowcbt.profile.student-a'), null)
      } finally {
        globalThis.localStorage.removeItem = originalRemove
      }
    })

    await t.test('credential yang masih tersisa tidak dianggap applied dan retry eksplisit dapat menyelesaikan wipe', async () => {
      seed()
      globalThis.fetch = async () => json({ message: 'ok' })
      const originalRemove = globalThis.localStorage.removeItem
      globalThis.localStorage.removeItem = key => {
        if (key === 'flowcbt.student.access') throw new Error('access removal denied')
        return originalRemove(key)
      }
      try {
        const failed = await session.logoutStudentSession()
        assert.equal(failed.status, 'confirmed')
        assert.equal(failed.applied, false)
        assert.equal(failed.retryRequired, true)
        assert.equal(failed.dataMayRemain, true)
        assert.match(failed.cleanupError.message, /Credential sesi lokal masih tersisa/)
        assert.equal(api.getAccessToken('student'), studentA)

        globalThis.localStorage.removeItem = originalRemove
        const retried = await session.logoutStudentSession()
        assert.equal(retried.status, 'confirmed')
        assert.equal(retried.applied, true)
        assert.equal(api.getAccessToken('student'), '')
        assert.equal(api.getRefreshToken('student'), '')
        assert.equal(api.getStudentAccountId(), '')
      } finally {
        globalThis.localStorage.removeItem = originalRemove
      }
    })

    await t.test('logout A selama cleanup async tidak menghapus login/account/generation B', async () => {
      seed()
      globalThis.fetch = async () => json({ message: 'ok' })
      let announceCleanup
      const cleanupStarted = new Promise(resolve => { announceCleanup = resolve })
      let releaseCleanup
      const cleanupGate = new Promise(resolve => { releaseCleanup = resolve })
      const unregister = session.registerStudentSessionCleanup(async () => {
        announceCleanup()
        await cleanupGate
      })
      try {
        const pending = session.logoutStudentSession()
        await cleanupStarted
        api.setTokens(studentB, 'refresh-b', 'student')
        api.setStudentAccount('student-b')
        globalThis.localStorage.setItem('flowcbt.student.generation', '9')
        globalThis.localStorage.setItem('flowcbt.student.auth_nonce', 'nonce-student-b')
        releaseCleanup()
        const result = await pending
        assert.equal(result.status, 'stale')
        assert.equal(result.confirmed, true)
        assert.equal(result.applied, false)
        assert.equal(api.getAccessToken('student'), studentB)
        assert.equal(api.getRefreshToken('student'), 'refresh-b')
        assert.equal(api.getStudentAccountId(), 'student-b')
        assert.equal(globalThis.localStorage.getItem('flowcbt.student.generation'), '9')
      } finally {
        releaseCleanup()
        unregister()
      }
    })
  } finally {
    globalThis.fetch = original.fetch
    globalThis.localStorage = original.localStorage
    globalThis.location = original.location
    await server.close()
  }
})
