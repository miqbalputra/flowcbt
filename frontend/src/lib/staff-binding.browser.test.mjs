import { test } from 'node:test'
import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { readdirSync } from 'node:fs'
import { createServer } from 'node:net'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { join } from 'node:path'

const frontendRoot = fileURLToPath(new URL('../../', import.meta.url))
const pnpmRoot = fileURLToPath(new URL('../../../web/node_modules/.pnpm/', import.meta.url))
const playwrightEntry = readdirSync(pnpmRoot).find(name => /^playwright@/.test(name))
if (!playwrightEntry) throw new Error('Playwright browser test dependency tidak ditemukan.')
const { chromium } = await import(pathToFileURL(join(
  pnpmRoot, playwrightEntry, 'node_modules/playwright/index.mjs',
)).href)

const encode = value => Buffer.from(JSON.stringify(value)).toString('base64url')
const token = (subject, marker = '') => `${encode({ alg: 'HS256', typ: 'JWT' })}.${encode({ sub: subject, typ: 'staff', role: 'owner', ...(marker ? { jti: marker } : {}) })}.signature`
const staffA = token('user-a')
const staffA2 = token('user-a', 'rotated')
const staffB = token('user-b')

async function unusedPort() {
  const server = createServer()
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  const address = server.address()
  const port = typeof address === 'object' && address ? address.port : 0
  await new Promise(resolve => server.close(resolve))
  return port
}

async function waitForServer(base, child) {
  for (let attempt = 0; attempt < 100; attempt++) {
    if (child.exitCode !== null) throw new Error(`Vite keluar lebih awal (${child.exitCode}).`)
    try {
      const response = await fetch(`${base}/login`)
      if (response.ok) return
    } catch { /* starting */ }
    await new Promise(resolve => setTimeout(resolve, 100))
  }
  throw new Error('Vite test server tidak siap.')
}

async function newContext(browser, holdOnBoot = '') {
  const context = await browser.newContext({ serviceWorkers: 'block' })
  await context.addInitScript(({ accessA, accessA2, accessB, holdOnBoot }) => {
    if (!localStorage.getItem('__binding_fixture_seeded')) {
      localStorage.clear()
      localStorage.setItem('__binding_fixture_seeded', '1')
      localStorage.setItem('flowcbt.staff.access', accessA)
      localStorage.setItem('flowcbt.staff.refresh', 'refresh-a')
      localStorage.setItem('flowcbt.staff.refresh.account', 'user-a')
      localStorage.setItem('flowcbt.access', accessA)
      localStorage.setItem('flowcbt.refresh', 'refresh-a')
      localStorage.setItem('flowcbt.legacy.staff.refresh.account', 'user-a')
      localStorage.setItem('flowcbt.auth.scope', 'staff')
      localStorage.setItem('flowcbt.staff.session.v1', JSON.stringify({
        version: 1, generation: 0, accountId: 'user-a',
      }))
    }
    window.__staffA = accessA
    window.__staffA2 = accessA2
    window.__staffB = accessB
    window.__requests = []
    window.__holdKind = holdOnBoot
    window.__seenKind = ''
    if (holdOnBoot) window.__fetchGate = new Promise(resolve => { window.__releaseFetch = resolve })
    window.__meStatus = 200
    window.__holdFetch = kind => {
      window.__holdKind = kind
      window.__seenKind = ''
      window.__fetchGate = new Promise(resolve => { window.__releaseFetch = resolve })
    }
    window.fetch = async (input, init) => {
      const url = String(input)
      const headers = Object.fromEntries(new Headers(init?.headers).entries())
      window.__requests.push({ url, method: init?.method ?? 'GET', headers, body: init?.body ?? null })
      const kind = url.includes('/auth/refresh') ? 'refresh'
        : url.includes('/auth/login') ? 'login'
          : url.includes('/auth/me') ? 'me'
            : url.includes('/auth/logout') ? 'logout' : ''
      if (kind && window.__holdKind === kind) {
        window.__seenKind = kind
        await window.__fetchGate
        window.__holdKind = ''
      }
      const json = (body, status = 200) => new Response(JSON.stringify(body), {
        status, headers: { 'Content-Type': 'application/json' },
      })
      if (url.includes('/api/v1/auth/refresh')) {
        return json({ access_token: window.__staffA2 })
      }
      if (url.includes('/api/v1/auth/login')) {
        return json({
          access_token: window.__staffB, refresh_token: 'refresh-b',
          user: { id: 'user-b', role: 'owner', tenant_id: 'tenant-b', full_name: 'User B' },
        })
      }
      if (url.includes('/api/v1/auth/me')) {
        return json({
          user: { id: 'user-a', role: 'owner', tenant_id: 'tenant-a', full_name: 'User A Shell' },
        }, window.__meStatus)
      }
      if (url.includes('/api/v1/auth/logout')) return json({ message: 'ok' })
      return json({ code: 'NOT_FOUND', message: `Unexpected ${url}` }, 404)
    }
  }, { accessA: staffA, accessA2: staffA2, accessB: staffB, holdOnBoot })

  await context.route('**/__binding-fixture', async route => {
    await route.fulfill({
      contentType: 'text/html',
      body: `<!doctype html><html><body><div id="root">fixture</div><script type="module">
        import * as api from '/src/lib/api.ts'
        window.__api = api
        window.__startLogin = () => {
          const expected = api.getStaffTabBinding()
          window.__pendingLogin = (async () => {
            try {
              const value = await api.runStaffAuth(expected, async ({ commit }) => {
                const response = await api.api('/auth/login', {
                  method: 'POST', body: { email: 'b@example.test', password: 'secret' },
                  auth: false, refresh: false, redirectOnUnauthorized: false,
                })
                await commit(response.access_token, response.refresh_token)
                return response
              })
              return { ok: true, value }
            } catch (error) {
              return { ok: false, code: error?.code ?? '', message: error?.message ?? String(error) }
            }
          })()
        }
        window.__startRefresh = () => {
          const expected = api.getStaffTabBinding()
          window.__pendingRefresh = (async () => {
            try {
              return { ok: true, token: await api.refreshSession('staff', expected) }
            } catch (error) {
              return { ok: false, code: error?.code ?? '', message: error?.message ?? String(error) }
            }
          })()
        }
        window.__startLogout = () => {
          const expected = api.getStaffTabBinding()
          window.__pendingLogout = (async () => {
            try {
              return { ok: true, value: await api.logoutStaffSession(expected, api.staffLogoutRequest) }
            } catch (error) {
              return { ok: false, code: error?.code ?? '', message: error?.message ?? String(error) }
            }
          })()
        }
        window.__startMe = () => {
          const expected = api.getStaffTabBinding()
          window.__cleanupCount = 0
          api.registerSessionCleanup(() => { window.__cleanupCount += 1 })
          window.__pendingMe = (async () => {
            try {
              return { ok: true, value: await api.api('/auth/me', {
                scope: 'staff', refresh: false, redirectOnUnauthorized: false, sessionBinding: expected,
              }) }
            } catch (error) {
              return { ok: false, code: error?.code ?? '', message: error?.message ?? String(error) }
            }
          })()
        }
        window.__commitB = async () => {
          const expected = api.getStaffTabBinding()
          return await api.commitStaffLogin(window.__staffB, 'refresh-b', expected)
        }
        window.__binding = () => ({
          tab: api.getStaffTabBinding(),
          current: api.isStaffTabBindingCurrent(api.getStaffTabBinding()),
          access: api.getAccessToken('staff'),
          refresh: api.getRefreshToken('staff'),
          generation: api.getStaffGeneration(),
        })
        window.__fixtureReady = true
      </script></body></html>`,
    })
  })
  return context
}

async function openFixture(context, base) {
  const page = await context.newPage()
  await page.goto(`${base}/__binding-fixture`, { waitUntil: 'domcontentloaded' })
  await page.waitForFunction(() => window.__fixtureReady === true)
  return page
}

async function release(page) {
  await page.evaluate(() => window.__releaseFetch())
}

test('H1/H2 binding staf immutable dan issuance cookie terserialisasi pada Chromium native Web Locks', async t => {
  const port = await unusedPort()
  const base = `http://127.0.0.1:${port}`
  const vite = spawn(join(frontendRoot, 'node_modules/.bin/vite'), [
    '--host', '127.0.0.1', '--port', String(port), '--strictPort',
  ], { cwd: frontendRoot, stdio: 'ignore' })
  let browser
  t.after(async () => {
    if (browser) await browser.close()
    vite.kill('SIGTERM')
  })
  await waitForServer(base, vite)
  browser = await chromium.launch({ headless: true })

  await t.test('response login B ditahan sebelum commit; logout A menunggu lock lalu stale tanpa fetch', async () => {
    const context = await newContext(browser)
    try {
      const left = await openFixture(context, base)
      const right = await openFixture(context, base)
      assert.equal(await left.evaluate(() => typeof navigator.locks?.request), 'function')
      assert.deepEqual(await left.evaluate(() => window.__binding().tab.accountId), 'user-a')
      assert.deepEqual(await right.evaluate(() => window.__binding().tab.accountId), 'user-a')

      await right.evaluate(() => { window.__holdFetch('login'); window.__startLogin() })
      await right.waitForFunction(() => window.__seenKind === 'login')
      await left.evaluate(() => window.__startLogout())
      await new Promise(resolve => setTimeout(resolve, 200))
      assert.equal(await left.evaluate(() => window.__requests.filter(request => request.url.includes('/auth/logout')).length), 0)

      await release(right)
      const [login, logout] = await Promise.all([
        right.evaluate(() => window.__pendingLogin),
        left.evaluate(() => window.__pendingLogout),
      ])
      assert.equal(login.ok, true)
      assert.equal(logout.ok, true)
      assert.equal(logout.value.status, 'stale')
      assert.equal(logout.value.confirmed, false)
      assert.equal(logout.value.applied, false)
      assert.equal(await left.evaluate(() => window.__requests.filter(request => request.url.includes('/auth/logout')).length), 0)

      // Klik logout A SETELAH B selesai commit juga ditolak sebelum request.
      await left.evaluate(() => window.__startLogout())
      const lateLogout = await left.evaluate(() => window.__pendingLogout)
      assert.equal(lateLogout.value.status, 'stale')
      assert.equal(await left.evaluate(() => window.__requests.filter(request => request.url.includes('/auth/logout')).length), 0)

      const winner = await right.evaluate(() => window.__binding())
      const stale = await left.evaluate(() => window.__binding())
      assert.equal(winner.access, staffB)
      assert.equal(winner.refresh, 'refresh-b')
      assert.equal(winner.tab.accountId, 'user-b')
      assert.equal(winner.current, true)
      assert.equal(stale.tab.accountId, 'user-a')
      assert.equal(stale.tab.accessToken, staffA)
      assert.equal(stale.current, false)
      assert.equal(winner.access, staffB, 'credential lokal B tidak dibersihkan tab stale A')
      assert.equal(await right.evaluate(() => window.__requests.filter(request => request.url.includes('/auth/logout')).length), 0)
    } finally {
      await context.close()
    }
  })

  await t.test('tab yang menunggu mengadopsi rotasi dan memperbarui binding untuk replay berikutnya', async () => {
    const context = await newContext(browser)
    try {
      const left = await openFixture(context, base)
      const right = await openFixture(context, base)
      await left.evaluate(() => { window.__holdFetch('refresh'); window.__startRefresh() })
      await left.waitForFunction(() => window.__seenKind === 'refresh')
      await right.evaluate(() => window.__startRefresh())
      await new Promise(resolve => setTimeout(resolve, 150))
      assert.equal(await right.evaluate(() => window.__requests.filter(request => request.url.includes('/auth/refresh')).length), 0)
      await release(left)
      const [first, adopted] = await Promise.all([
        left.evaluate(() => window.__pendingRefresh),
        right.evaluate(() => window.__pendingRefresh),
      ])
      assert.deepEqual(first, { ok: true, token: staffA2 })
      assert.deepEqual(adopted, { ok: true, token: staffA2 })
      assert.equal(await left.evaluate(() => window.__requests.filter(request => request.url.includes('/auth/refresh')).length), 1)
      assert.equal(await right.evaluate(() => window.__requests.filter(request => request.url.includes('/auth/refresh')).length), 0)
      for (const page of [left, right]) {
        const binding = await page.evaluate(() => window.__binding())
        assert.equal(binding.access, staffA2)
        assert.equal(binding.tab.accessToken, staffA2)
        assert.equal(binding.tab.accountId, 'user-a')
        assert.equal(binding.current, true)
        await page.evaluate(() => window.__startMe())
        const replay = await page.evaluate(() => window.__pendingMe)
        assert.equal(replay.ok, true, 'replay harus memakai binding hasil adopsi, bukan token lama')
      }
    } finally {
      await context.close()
    }
  })

  await t.test('stale /auth/me A resolve setelah B commit tanpa cleanup atau menerapkan respons A', async () => {
    const context = await newContext(browser)
    try {
      const left = await openFixture(context, base)
      const right = await openFixture(context, base)
      await left.evaluate(() => { window.__meStatus = 401; window.__holdFetch('me'); window.__startMe() })
      await left.waitForFunction(() => window.__seenKind === 'me')
      await right.evaluate(() => window.__commitB())
      await release(left)
      const staleMe = await left.evaluate(() => window.__pendingMe)
      assert.equal(staleMe.ok, false)
      assert.equal(staleMe.code, 'SESSION_SUPERSEDED')
      assert.equal(await left.evaluate(() => window.__cleanupCount), 0)
      const winner = await right.evaluate(() => window.__binding())
      assert.equal(winner.access, staffB)
      assert.equal(winner.refresh, 'refresh-b')
      assert.equal(winner.current, true)
    } finally {
      await context.close()
    }
  })

  await t.test('M1 cleanup staf gagal menahan navigasi; retry eksplisit hanya navigate setelah readback bersih', async () => {
    const context = await newContext(browser)
    await context.addInitScript(() => {
      sessionStorage.setItem('flowcbt.student-import.v1.tenant%3Auser', '{"draft":true}')
      window.__denyDraftRemoval = true
      const original = Storage.prototype.removeItem
      Storage.prototype.removeItem = function (key) {
        if (window.__denyDraftRemoval && key === 'flowcbt.student-import.v1.tenant%3Auser') {
          throw new Error('draft removal denied')
        }
        return original.call(this, key)
      }
    })
    try {
      const page = await context.newPage()
      const pageErrors = []
      page.on('pageerror', error => pageErrors.push(error.message))
      await page.goto(`${base}/dashboard`, { waitUntil: 'domcontentloaded' })
      await page.getByText('User A Shell', { exact: true }).first().waitFor({ timeout: 10000 })
      await page.evaluate(() => {
        localStorage.setItem('flowcbt.student.access', 'student-keep')
        localStorage.setItem('flowcbt.student.refresh', 'student-refresh-keep')
      })
      await page.getByRole('button', { name: 'Keluar', exact: true }).first().click()
      await page.getByRole('alert', { name: 'Pembersihan data di perangkat belum selesai' }).waitFor({ timeout: 10000 })
      assert.equal(new URL(page.url()).pathname, '/dashboard')
      assert.equal(await page.evaluate(() => localStorage.getItem('flowcbt.staff.access')), staffA)
      assert.equal(await page.evaluate(() => sessionStorage.getItem('flowcbt.student-import.v1.tenant%3Auser')), '{"draft":true}')
      assert.equal(await page.evaluate(() => window.__requests.filter(request => request.url.includes('/auth/logout')).length), 1)

      await page.evaluate(() => { window.__denyDraftRemoval = false })
      await page.getByRole('button', { name: 'Ulangi pembersihan' }).click()
      await page.waitForURL('**/login', { timeout: 10000 })
      const evidence = await page.evaluate(() => ({
        staff: localStorage.getItem('flowcbt.staff.access'),
        student: localStorage.getItem('flowcbt.student.access'),
        studentRefresh: localStorage.getItem('flowcbt.student.refresh'),
        draft: sessionStorage.getItem('flowcbt.student-import.v1.tenant%3Auser'),
        logoutCalls: window.__requests.filter(request => request.url.includes('/auth/logout')).length,
      }))
      assert.equal(evidence.staff, null)
      assert.equal(evidence.student, 'student-keep')
      assert.equal(evidence.studentRefresh, 'student-refresh-keep')
      assert.equal(evidence.draft, null)
      assert.equal(evidence.logoutCalls, 2)
      assert.deepEqual(pageErrors, [])
    } finally {
      await context.close()
    }
  })

  await t.test('respons /auth/me A tidak mengisi Shell setelah commit B pada aplikasi penuh', async () => {
    const context = await newContext(browser, 'me')
    try {
      const left = await context.newPage()
      await left.goto(`${base}/dashboard`, { waitUntil: 'domcontentloaded' })
      await left.waitForFunction(() => window.__seenKind === 'me', null, { timeout: 10000 })
      const right = await openFixture(context, base)
      await right.evaluate(() => window.__commitB())
      await release(left)
      await left.waitForURL('**/login', { timeout: 10000 })
      const evidence = await left.evaluate(() => ({
        asides: document.querySelectorAll('aside').length,
        body: document.body.innerText,
        access: localStorage.getItem('flowcbt.staff.access'),
        refresh: localStorage.getItem('flowcbt.staff.refresh'),
      }))
      assert.equal(evidence.asides, 0)
      assert.equal(evidence.body.includes('User A Shell'), false)
      assert.equal(evidence.access, staffB)
      assert.equal(evidence.refresh, 'refresh-b')
    } finally {
      await context.close()
    }
  })
})
