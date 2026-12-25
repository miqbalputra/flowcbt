import test from 'node:test'
import assert from 'node:assert/strict'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { createServer } from 'vite'

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..')
const encode = value => Buffer.from(JSON.stringify(value)).toString('base64url')
const token = (subject, generation = '') => `${encode({ alg: 'HS256' })}.${encode({ sub: subject, typ: 'staff', role: 'owner', jti: generation })}.signature`

function storageMock() {
  const values = new Map()
  return {
    getItem: key => values.get(key) ?? null,
    setItem: (key, value) => values.set(key, String(value)),
    removeItem: key => values.delete(key),
    clear: () => values.clear(),
  }
}

test('authenticated blob request actual', async t => {
  const server = await createServer({
    configFile: false,
    root,
    logLevel: 'silent',
    appType: 'custom',
    resolve: { alias: { '@': path.join(root, 'src') } },
    server: { middlewareMode: true },
  })
  const original = { fetch: globalThis.fetch, localStorage: globalThis.localStorage, location: globalThis.location }
  globalThis.localStorage = storageMock()
  const redirects = []
  globalThis.location = { pathname: '/dashboard', assign: value => redirects.push(value) }

  try {
    const api = await server.ssrLoadModule('/src/lib/api.ts')
    const helper = await server.ssrLoadModule('/src/lib/authenticatedBlob.ts')
    const oldToken = token('user-a', 'old')
    const newToken = token('user-a', 'new')
    const otherAccount = token('user-b', 'new')

    await t.test('apiUrl menormalisasi prefix dan menolak origin eksternal', () => {
      assert.equal(helper.apiUrl('/api/v1/media/x.png'), '/api/v1/media/x.png')
      assert.equal(helper.apiUrl('/media/x.png'), '/api/v1/media/x.png')
      assert.throws(() => helper.apiUrl('https://evil.example/x.png'), /path internal/)
      assert.throws(() => helper.apiUrl('//evil.example/x.png'), /path internal/)
    })

    await t.test('blob sukses mengirim Bearer scope tanpa menggandakan prefix', async () => {
      api.setTokens(oldToken, '', 'staff')
      let requestUrl = ''
      let requestInit
      globalThis.fetch = async (url, init) => {
        requestUrl = String(url)
        requestInit = init
        return new Response(new Uint8Array([1, 2]), { status: 200, headers: { 'Content-Type': 'image/png' } })
      }
      const blob = await helper.authenticatedBlob('/api/v1/media/x.png', 'staff')
      assert.equal(requestUrl, '/api/v1/media/x.png')
      assert.equal(new Headers(requestInit.headers).get('authorization'), `Bearer ${oldToken}`)
      assert.equal(blob.type, 'image/png')
      assert.deepEqual([...new Uint8Array(await blob.arrayBuffer())], [1, 2])
    })

    await t.test('401 melakukan satu refresh dan satu retry dengan token baru', async () => {
      api.setTokens(oldToken, '', 'staff')
      const calls = []
      globalThis.fetch = async (url, init) => {
        const target = String(url)
        calls.push({ target, authorization: new Headers(init.headers).get('authorization') })
        if (target.endsWith('/auth/refresh')) {
          return new Response(JSON.stringify({ access_token: newToken }), {
            status: 200, headers: { 'Content-Type': 'application/json' },
          })
        }
        if (calls.filter(call => call.target === '/api/v1/media/x.png').length === 1) {
          return new Response(JSON.stringify({ code: 'TOKEN_INVALID', message: 'expired' }), {
            status: 401, headers: { 'Content-Type': 'application/json' },
          })
        }
        return new Response(new Uint8Array([3, 4]), { status: 200, headers: { 'Content-Type': 'image/png' } })
      }
      const blob = await helper.authenticatedBlob('/media/x.png', 'staff')
      assert.deepEqual(calls.map(call => call.target), [
        '/api/v1/media/x.png',
        '/api/v1/auth/refresh',
        '/api/v1/media/x.png',
      ])
      assert.equal(calls[2].authorization, `Bearer ${newToken}`)
      assert.deepEqual([...new Uint8Array(await blob.arrayBuffer())], [3, 4])
    })

    await t.test('401 berulang tidak retry lagi dan cleanup hanya staf', async () => {
      api.setTokens(oldToken, '', 'staff')
      const cleanups = []
      const unregister = api.registerSessionCleanup(scope => cleanups.push(scope))
      let originalCalls = 0
      globalThis.fetch = async url => {
        const target = String(url)
        if (target.endsWith('/auth/refresh')) {
          return new Response(JSON.stringify({ access_token: newToken }), {
            status: 200, headers: { 'Content-Type': 'application/json' },
          })
        }
        originalCalls += 1
        return new Response(JSON.stringify({ code: 'TOKEN_INVALID', message: 'expired' }), {
          status: 401, headers: { 'Content-Type': 'application/json' },
        })
      }
      await assert.rejects(helper.authenticatedBlob('/media/x.png', 'staff'), error => error?.code === 'TOKEN_INVALID')
      assert.equal(originalCalls, 2)
      assert.deepEqual(cleanups, ['staff'])
      assert.equal(api.getAccessToken('staff'), '')
      assert.equal(redirects.at(-1), '/login')
      unregister()
    })

    await t.test('blob lama setelah login akun lain ditolak tanpa menimpa token baru', async () => {
      api.setTokens(oldToken, '', 'staff')
      let resolveFetch
      globalThis.fetch = () => new Promise(resolve => { resolveFetch = resolve })
      const pending = helper.authenticatedBlob('/media/x.png', 'staff')
      await new Promise(resolve => setTimeout(resolve, 0))
      api.setTokens(otherAccount, '', 'staff')
      resolveFetch(new Response(new Uint8Array([9]), { status: 200, headers: { 'Content-Type': 'image/png' } }))
      await assert.rejects(pending, error => error?.code === 'SESSION_SUPERSEDED')
      assert.equal(api.getAccessToken('staff'), otherAccount)
    })

    await t.test('refresh staf 500 tidak expireSession dan tidak replay kedua', async () => {
      api.setTokens(oldToken, '', 'staff')
      const cleanups = []
      const unregister = api.registerSessionCleanup(scope => cleanups.push(scope))
      const calls = []
      globalThis.fetch = async url => {
        const target = String(url)
        calls.push(target)
        if (target.endsWith('/auth/refresh')) {
          return new Response(JSON.stringify({ code: 'REFRESH_TEMP', message: 'refresh gagal' }), {
            status: 500, headers: { 'Content-Type': 'application/json' },
          })
        }
        return new Response(JSON.stringify({ code: 'TOKEN_INVALID', message: 'expired' }), {
          status: 401, headers: { 'Content-Type': 'application/json' },
        })
      }
      await assert.rejects(helper.authenticatedBlob('/media/x.png', 'staff'), error => error?.code === 'REFRESH_TEMP')
      assert.deepEqual(calls, ['/api/v1/media/x.png', '/api/v1/auth/refresh'])
      assert.deepEqual(cleanups, [])
      assert.equal(api.getAccessToken('staff'), oldToken)
      unregister()
    })

    await t.test('refresh staf network error juga mempertahankan credential', async () => {
      api.setTokens(oldToken, '', 'staff')
      const cleanups = []
      const unregister = api.registerSessionCleanup(scope => cleanups.push(scope))
      globalThis.fetch = async url => {
        if (String(url).endsWith('/auth/refresh')) throw new Error('offline')
        return new Response(JSON.stringify({ code: 'TOKEN_INVALID', message: 'expired' }), {
          status: 401, headers: { 'Content-Type': 'application/json' },
        })
      }
      await assert.rejects(helper.authenticatedBlob('/media/x.png', 'staff'), /offline/)
      assert.deepEqual(cleanups, [])
      assert.equal(api.getAccessToken('staff'), oldToken)
      unregister()
    })

    await t.test('refresh staf 401 definitif cleanup expected-generation tanpa replay kedua', async () => {
      api.setTokens(oldToken, '', 'staff')
      const expected = api.getStaffGeneration()
      const cleanups = []
      const unregister = api.registerSessionCleanup(scope => cleanups.push(scope))
      const calls = []
      globalThis.fetch = async url => {
        const target = String(url)
        calls.push(target)
        return new Response(JSON.stringify({ code: 'SESSION_EXPIRED', message: 'expired' }), {
          status: 401, headers: { 'Content-Type': 'application/json' },
        })
      }
      await assert.rejects(helper.authenticatedBlob('/media/x.png', 'staff'), error => error?.code === 'SESSION_EXPIRED')
      assert.deepEqual(calls, ['/api/v1/media/x.png', '/api/v1/auth/refresh'])
      assert.deepEqual(cleanups, ['staff'])
      assert.equal(api.getAccessToken('staff'), '')
      assert.equal(api.getStaffGeneration().generation > expected.generation, true)
      unregister()
    })

    await t.test('kegagalan refresh stale tidak cleanup token akun pemenang', async () => {
      api.setTokens(oldToken, '', 'staff')
      const cleanups = []
      const unregister = api.registerSessionCleanup(scope => cleanups.push(scope))
      let announceRefresh
      const refreshStarted = new Promise(resolve => { announceRefresh = resolve })
      let resolveRefresh
      globalThis.fetch = async url => {
        const target = String(url)
        if (target.endsWith('/auth/refresh')) {
          announceRefresh()
          return await new Promise(resolve => { resolveRefresh = resolve })
        }
        return new Response(JSON.stringify({ code: 'TOKEN_INVALID', message: 'expired' }), {
          status: 401, headers: { 'Content-Type': 'application/json' },
        })
      }
      const pending = helper.authenticatedBlob('/media/x.png', 'staff')
      await refreshStarted
      api.setTokens(otherAccount, '', 'staff')
      resolveRefresh(new Response(JSON.stringify({ code: 'REFRESH_TEMP', message: 'late' }), {
        status: 500, headers: { 'Content-Type': 'application/json' },
      }))
      await assert.rejects(pending, error => error?.code === 'SESSION_SUPERSEDED')
      assert.equal(api.getAccessToken('staff'), otherAccount)
      assert.deepEqual(cleanups, [])
      unregister()
    })

    await t.test('upload JSON mempertahankan FormData dan tidak set Content-Type manual', async () => {
      api.setTokens(oldToken, '', 'staff')
      const form = new FormData()
      form.append('file', new Blob(['xlsx'], { type: 'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet' }), 'siswa.xlsx')
      let requestInit
      globalThis.fetch = async (url, init) => {
        requestInit = init
        return new Response(JSON.stringify({ data: { ok: true } }), {
          status: 200, headers: { 'Content-Type': 'application/json' },
        })
      }
      const result = await helper.authenticatedJson('/students/import/preview', 'staff', { method: 'POST', body: form })
      assert.deepEqual(result, { data: { ok: true } })
      assert.equal(requestInit.body, form)
      assert.equal(new Headers(requestInit.headers).has('content-type'), false)
      assert.equal(new Headers(requestInit.headers).get('authorization'), `Bearer ${oldToken}`)
    })
  } finally {
    globalThis.fetch = original.fetch
    globalThis.localStorage = original.localStorage
    globalThis.location = original.location
    await server.close()
  }
})
