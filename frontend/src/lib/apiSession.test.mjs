import test from 'node:test'
import assert from 'node:assert/strict'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { createServer } from 'vite'

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..')

function token(subject, typ = 'staff') {
  const encode = value => Buffer.from(JSON.stringify(value)).toString('base64url')
  return `${encode({ alg: 'HS256', typ: 'JWT' })}.${encode({ sub: subject, typ, role: typ === 'staff' ? 'owner' : 'student' })}.signature`
}

function storageMock() {
  const values = new Map()
  return {
    getItem: key => values.get(key) ?? null,
    setItem: (key, value) => values.set(key, String(value)),
    removeItem: key => values.delete(key),
    clear: () => values.clear(),
  }
}

test('api session generation dan scope cleanup', async t => {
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
  const redirects = []
  globalThis.location = { pathname: '/dashboard', assign: value => redirects.push(value) }

  try {
    const api = await server.ssrLoadModule('/src/lib/api.ts')
    const staffA = token('user-a')
    const staffB = token('user-b')
    const student = token('student-a', 'student')

    await t.test('clearTokens staff mempertahankan token dan refresh siswa', () => {
      api.setTokens(student, 'student-refresh', 'student')
      api.setTokens(staffA, '', 'staff')
      api.clearTokens('staff')
      assert.equal(api.getAccessToken('staff'), '')
      assert.equal(api.getAccessToken('student'), student)
      assert.equal(api.getRefreshToken('student'), 'student-refresh')
    })

    await t.test('respons refresh lama tidak menimpa login akun baru', async () => {
      api.setTokens(staffA, '', 'staff')
      let resolveFetch
      globalThis.fetch = () => new Promise(resolve => { resolveFetch = resolve })
      const pending = api.refreshSession('staff')
      await new Promise(resolve => setTimeout(resolve, 0))
      api.setTokens(staffB, '', 'staff')
      resolveFetch(new Response(JSON.stringify({ access_token: token('user-a') }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }))
      await assert.rejects(pending, error => error?.code === 'SESSION_SUPERSEDED')
      assert.equal(api.getAccessToken('staff'), staffB)
    })

    await t.test('REFRESH_REQUIRED lama tidak membersihkan akun baru', async () => {
      api.setTokens(staffA, '', 'staff')
      let cleanups = 0
      const unregister = api.registerSessionCleanup(scope => {
        if (scope === 'staff') cleanups += 1
      })
      let resolveFetch
      globalThis.fetch = () => new Promise(resolve => { resolveFetch = resolve })
      const pending = api.refreshSession('staff')
      await new Promise(resolve => setTimeout(resolve, 0))
      api.setTokens(staffB, '', 'staff')
      resolveFetch(new Response(JSON.stringify({ code: 'REFRESH_REQUIRED', message: 'missing' }), {
        status: 400,
        headers: { 'Content-Type': 'application/json' },
      }))
      await assert.rejects(pending, error => error?.code === 'SESSION_SUPERSEDED')
      assert.equal(cleanups, 0)
      assert.equal(api.getAccessToken('staff'), staffB)
      unregister()
    })

    await t.test('REFRESH_REQUIRED current membersihkan staf saja dan redirect', async () => {
      api.setTokens(student, 'student-refresh', 'student')
      api.setTokens(staffA, '', 'staff')
      const cleanups = []
      const unregister = api.registerSessionCleanup(scope => { cleanups.push(scope) })
      globalThis.fetch = async () => new Response(JSON.stringify({ code: 'REFRESH_REQUIRED', message: 'missing' }), {
        status: 400,
        headers: { 'Content-Type': 'application/json' },
      })
      await assert.rejects(api.refreshSession('staff'), error => error?.code === 'REFRESH_REQUIRED')
      assert.equal(api.getAccessToken('staff'), '')
      assert.equal(api.getAccessToken('student'), student)
      assert.equal(api.getRefreshToken('student'), 'student-refresh')
      assert.deepEqual(cleanups, ['staff'])
      assert.equal(redirects.at(-1), '/login')
      unregister()
    })
  } finally {
    globalThis.fetch = original.fetch
    globalThis.localStorage = original.localStorage
    globalThis.location = original.location
    await server.close()
  }
})

test('staff Web Lock session commit/logout dan legacy refresh binding', async t => {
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
  globalThis.location = { pathname: '/dashboard', assign: () => {} }

  try {
    const api = await server.ssrLoadModule('/src/lib/api.ts')
    const staffA = token('user-a')
    const staffB = token('user-b')
    const staffC = token('user-c')

    await t.test('error ambigu mempertahankan credential dan retry eksplisit dapat berhasil', async () => {
      api.setTokens(staffA, 'refresh-a', 'staff')
      const expected = api.getStaffGeneration()
      const cleanups = []
      const unregister = api.registerSessionCleanup(scope => { cleanups.push(scope) })
      let after = 0
      const failed = await api.logoutStaffSession(expected, async credential => {
        assert.equal(credential.refreshToken, 'refresh-a')
        throw new Error('offline')
      }, () => { after += 1 })
      assert.equal(failed.status, 'unconfirmed')
      assert.equal(failed.applied, false)
      assert.equal(failed.retryRequired, true)
      assert.equal(after, 0)
      assert.deepEqual(cleanups, [])
      assert.equal(api.getAccessToken('staff'), staffA)
      assert.equal(api.getRefreshToken('staff'), 'refresh-a')

      const retried = await api.logoutStaffSession(expected, async () => ({ ok: true }), () => { after += 1 })
      assert.equal(retried.status, 'confirmed')
      assert.equal(retried.confirmed, true)
      assert.equal(retried.applied, true)
      assert.equal(after, 1)
      assert.deepEqual(cleanups, ['staff'])
      assert.equal(api.getAccessToken('staff'), '')
      unregister()
    })

    await t.test('forceLocal adalah cleanup explicit setelah error, bukan klaim revokasi server', async () => {
      api.setTokens(staffA, 'refresh-a', 'staff')
      const expected = api.getStaffGeneration()
      const cleanups = []
      const unregister = api.registerSessionCleanup(scope => { cleanups.push(scope) })
      let after = 0
      const result = await api.logoutStaffSession(expected, async () => { throw new Error('offline') }, cleanupResult => {
        assert.equal(cleanupResult.confirmed, false)
        after += 1
      }, { forceLocal: true })
      assert.equal(result.status, 'unconfirmed')
      assert.equal(result.confirmed, false)
      assert.equal(result.applied, true)
      assert.equal(result.retryRequired, false)
      assert.equal(after, 1)
      assert.deepEqual(cleanups, ['staff'])
      assert.equal(api.getAccessToken('staff'), '')
      unregister()
    })

    await t.test('logout A tertunda tidak clear login B atau menjalankan cleanup lama', async () => {
      api.setTokens(staffA, '', 'staff')
      const expected = api.getStaffGeneration()
      let resolveLogout
      let cleanups = 0
      let after = 0
      const unregister = api.registerSessionCleanup(() => { cleanups += 1 })
      const pending = api.logoutStaffSession(expected, () => new Promise(resolve => { resolveLogout = resolve }), () => { after += 1 })
      await new Promise(resolve => setTimeout(resolve, 0))
      api.setTokens(staffB, '', 'staff')
      resolveLogout({})
      const result = await pending
      assert.equal(result.status, 'stale')
      assert.equal(result.confirmed, true)
      assert.equal(result.applied, false)
      assert.equal(api.getAccessToken('staff'), staffB)
      assert.equal(cleanups, 0)
      assert.equal(after, 0)
      unregister()
    })

    await t.test('commit login membatalkan write bila generation berubah selama cleanup async', async () => {
      api.setTokens(staffA, '', 'staff')
      const expected = api.getStaffGeneration()
      let announceCleanup
      const cleanupStarted = new Promise(resolve => { announceCleanup = resolve })
      let releaseCleanup
      const cleanupGate = new Promise(resolve => { releaseCleanup = resolve })
      const unregister = api.registerSessionCleanup(async () => {
        announceCleanup()
        await cleanupGate
      })
      const pending = api.commitStaffLogin(staffB, '', expected)
      await cleanupStarted
      api.setTokens(staffC, '', 'staff')
      releaseCleanup()
      await assert.rejects(pending, error => error?.code === 'SESSION_SUPERSEDED')
      assert.equal(api.getAccessToken('staff'), staffC)
      unregister()
    })

    await t.test('tab menunggu mengadopsi hanya rotasi satu generation pada akun sama', async () => {
      api.setTokens(staffA, '', 'staff')
      const expected = api.getStaffGeneration()
      let calls = 0
      globalThis.fetch = async () => {
        calls += 1
        return new Response(JSON.stringify({ access_token: staffA }), {
          status: 200, headers: { 'Content-Type': 'application/json' },
        })
      }
      assert.equal(await api.refreshSession('staff', expected), staffA)
      assert.equal(calls, 1)
      assert.equal(await api.refreshSession('staff', expected), staffA)
      assert.equal(calls, 1)

      api.setTokens(staffA, '', 'staff')
      const beforeAccountSwitch = api.getStaffGeneration()
      api.setTokens(staffB, '', 'staff')
      await assert.rejects(api.refreshSession('staff', beforeAccountSwitch), error => error?.code === 'SESSION_SUPERSEDED')
      assert.equal(calls, 1)
      assert.equal(api.getAccessToken('staff'), staffB)
    })

    await t.test('legacy refresh bertbinding akun dikirim di body lalu salinan lokal dibersihkan', async () => {
      api.setTokens(staffA, '', 'staff')
      globalThis.localStorage.setItem('flowcbt.access', staffA)
      globalThis.localStorage.setItem('flowcbt.auth.scope', 'staff')
      globalThis.localStorage.setItem('flowcbt.refresh', 'legacy-user-a')
      globalThis.localStorage.setItem('flowcbt.legacy.staff.refresh.account', 'user-a')
      let request
      globalThis.fetch = async (url, init) => {
        request = { url: String(url), init }
        return new Response(JSON.stringify({ access_token: staffA }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      }
      assert.equal(await api.refreshSession('staff'), staffA)
      assert.equal(request.url, '/api/v1/auth/refresh')
      assert.deepEqual(JSON.parse(request.init.body), { refresh_token: 'legacy-user-a' })
      assert.equal(globalThis.localStorage.getItem('flowcbt.refresh'), null)
      assert.equal(globalThis.localStorage.getItem('flowcbt.legacy.staff.refresh.account'), null)
      assert.equal(globalThis.localStorage.getItem('flowcbt.staff.refresh'), null)
    })

    await t.test('H1 logout staf mengirim cookie+body+access captured dalam satu request', async () => {
      api.setTokens(staffA, 'legacy-user-a', 'staff')
      const expected = api.getStaffGeneration()
      const requests = []
      globalThis.fetch = async (url, init) => {
        requests.push({ url: String(url), init })
        return new Response(JSON.stringify({ message: 'ok' }), {
          status: 200, headers: { 'Content-Type': 'application/json' },
        })
      }
      const result = await api.logoutStaffSession(expected, api.staffLogoutRequest)
      assert.equal(result.status, 'confirmed')
      assert.equal(result.applied, true)
      assert.equal(requests.length, 1)
      const request = requests[0]
      assert.equal(request.url, '/api/v1/auth/logout')
      assert.equal(request.init.credentials, 'same-origin', 'preferred cookie tetap disertakan')
      assert.equal(new Headers(request.init.headers).get('x-flowcbt-logout'), '1')
      assert.equal(new Headers(request.init.headers).get('authorization'), `Bearer ${staffA}`)
      assert.equal(request.init.body, '{"refresh_token":"legacy-user-a"}')
      assert.deepEqual(JSON.parse(request.init.body), { refresh_token: 'legacy-user-a' })
      assert.equal(api.getRefreshToken('staff'), '')
    })

    await t.test('logout staf 5xx tidak retry otomatis atau menghapus credential', async () => {
      api.setTokens(staffA, 'legacy-user-a', 'staff')
      const expected = api.getStaffGeneration()
      const requests = []
      globalThis.fetch = async (url, init) => {
        requests.push({ url: String(url), init })
        return new Response(JSON.stringify({ code: 'INTERNAL', message: 'DB unavailable' }), {
          status: 500, headers: { 'Content-Type': 'application/json' },
        })
      }
      const result = await api.logoutStaffSession(expected, api.staffLogoutRequest)
      assert.equal(result.status, 'unconfirmed')
      assert.equal(result.confirmed, false)
      assert.equal(result.applied, false)
      assert.equal(result.retryRequired, true)
      assert.equal(requests.length, 1)
      assert.equal(requests[0].init.body, '{"refresh_token":"legacy-user-a"}')
      assert.equal(new Headers(requests[0].init.headers).get('x-flowcbt-logout'), '1')
      assert.equal(new Headers(requests[0].init.headers).get('authorization'), `Bearer ${staffA}`)
      assert.equal(api.getAccessToken('staff'), staffA)
      assert.equal(api.getRefreshToken('staff'), 'legacy-user-a')
    })

    await t.test('LOGOUT_CREDENTIAL_REQUIRED staf tidak memicu retry otomatis', async () => {
      api.setTokens(staffA, 'legacy-user-a', 'staff')
      const expected = api.getStaffGeneration()
      const requests = []
      globalThis.fetch = async (url, init) => {
        requests.push({ url: String(url), init })
        return new Response(JSON.stringify({ code: 'LOGOUT_CREDENTIAL_REQUIRED', message: 'Credential wajib' }), {
          status: 400, headers: { 'Content-Type': 'application/json' },
        })
      }
      const result = await api.logoutStaffSession(expected, api.staffLogoutRequest)
      assert.equal(result.status, 'unconfirmed')
      assert.equal(result.retryRequired, true)
      assert.equal(result.error.code, 'LOGOUT_CREDENTIAL_REQUIRED')
      assert.equal(requests.length, 1)
      assert.equal(requests[0].init.body, '{"refresh_token":"legacy-user-a"}')
      assert.equal(new Headers(requests[0].init.headers).get('authorization'), `Bearer ${staffA}`)
      assert.equal(api.getAccessToken('staff'), staffA)
      assert.equal(api.getRefreshToken('staff'), 'legacy-user-a')
    })

    await t.test('M1 cleanup error tidak applied/navigasi dan retry memakai binding immutable yang sama', async () => {
      const student = token('student-keep', 'student')
      api.setTokens(student, 'student-refresh', 'student')
      api.setTokens(staffA, 'refresh-a', 'staff')
      const expected = api.getStaffTabBinding()
      let attempts = 0
      let after = 0
      const unregister = api.registerSessionCleanup(async scope => {
        if (scope !== 'staff') return
        attempts += 1
        if (attempts === 1) throw new Error('cache denial')
      })
      try {
        const failed = await api.logoutStaffSession(expected, async () => ({ ok: true }), () => { after += 1 }, { forceLocal: true })
        assert.equal(failed.status, 'confirmed')
        assert.equal(failed.applied, false)
        assert.equal(failed.dataMayRemain, true)
        assert.equal(failed.cleanupError.code, 'LOCAL_CLEANUP_FAILED')
        assert.match(failed.cleanupError.message, /cache denial/)
        assert.equal(after, 0)
        assert.equal(api.getAccessToken('staff'), staffA)
        assert.equal(api.getRefreshToken('staff'), 'refresh-a')
        assert.equal(api.isStaffTabBindingCurrent(expected), true)
        assert.equal(api.getAccessToken('student'), student)

        const retried = await api.logoutStaffSession(expected, async () => ({ ok: true }), () => { after += 1 }, { forceLocal: true })
        assert.equal(retried.applied, true)
        assert.equal(after, 1)
        assert.equal(attempts, 2)
        assert.equal(api.getAccessToken('staff'), '')
        assert.equal(api.getAccessToken('student'), student)
        assert.equal(api.getRefreshToken('student'), 'student-refresh')
      } finally {
        unregister()
      }
    })

    await t.test('M1 readback token gagal memulihkan penghapusan parsial sebelum retry', async () => {
      api.setTokens(staffA, 'refresh-a', 'staff')
      const expected = api.getStaffTabBinding()
      const originalRemove = globalThis.localStorage.removeItem
      globalThis.localStorage.removeItem = key => {
        if (key === 'flowcbt.staff.access') throw new Error('access removal denied')
        return originalRemove(key)
      }
      let after = 0
      try {
        const failed = await api.logoutStaffSession(expected, async () => ({ ok: true }), () => { after += 1 })
        assert.equal(failed.applied, false)
        assert.equal(failed.dataMayRemain, true)
        assert.match(failed.cleanupError.message, /flowcbt.staff.access/)
        assert.equal(after, 0)
        assert.equal(api.getAccessToken('staff'), staffA)
        assert.equal(api.getRefreshToken('staff'), 'refresh-a')
        assert.equal(api.isStaffTabBindingCurrent(expected), true)

        globalThis.localStorage.removeItem = originalRemove
        const retried = await api.logoutStaffSession(expected, async () => ({ ok: true }), () => { after += 1 })
        assert.equal(retried.applied, true)
        assert.equal(after, 1)
        assert.equal(api.getAccessToken('staff'), '')
      } finally {
        globalThis.localStorage.removeItem = originalRemove
      }
    })

    await t.test('legacy refresh akun lain tidak dikirim dan tidak dihapus oleh akun aktif', async () => {
      api.setTokens(staffA, '', 'staff')
      globalThis.localStorage.setItem('flowcbt.access', staffA)
      globalThis.localStorage.setItem('flowcbt.auth.scope', 'staff')
      globalThis.localStorage.setItem('flowcbt.refresh', 'legacy-user-a')
      globalThis.localStorage.setItem('flowcbt.legacy.staff.refresh.account', 'user-a')
      api.setTokens(staffB, '', 'staff')
      assert.equal(api.getRefreshToken('staff'), '')
      assert.equal(globalThis.localStorage.getItem('flowcbt.refresh'), 'legacy-user-a')
      assert.equal(globalThis.localStorage.getItem('flowcbt.legacy.staff.refresh.account'), 'user-a')
    })
  } finally {
    globalThis.fetch = original.fetch
    globalThis.localStorage = original.localStorage
    globalThis.location = original.location
    await server.close()
  }
})
