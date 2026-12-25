import test from 'node:test'
import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { readdirSync } from 'node:fs'
import { createServer } from 'node:net'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { join } from 'node:path'

const frontendRoot = fileURLToPath(new URL('../../../', import.meta.url))
const pnpmRoot = fileURLToPath(new URL('../../../../web/node_modules/.pnpm/', import.meta.url))
const playwrightEntry = readdirSync(pnpmRoot).find(name => /^playwright@/.test(name))
if (!playwrightEntry) throw new Error('Playwright browser test dependency tidak ditemukan.')
const { chromium } = await import(pathToFileURL(join(
  pnpmRoot, playwrightEntry, 'node_modules/playwright/index.mjs',
)).href)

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
      const response = await fetch(`${base}/s/login`)
      if (response.ok) return
    } catch { /* starting */ }
    await new Promise(resolve => setTimeout(resolve, 100))
  }
  throw new Error('Vite test server tidak siap.')
}

async function newContext(browser, base, withoutLocks) {
  const context = await browser.newContext({ serviceWorkers: 'block' })
  if (withoutLocks) {
    await context.addInitScript(() => {
      Object.defineProperty(window.navigator, 'locks', { configurable: true, value: undefined })
    })
  }
  await context.addInitScript(() => {
    const original = window.fetch.bind(window)
    window.__refreshCalls = 0
    window.fetch = async (input, init) => {
      if (String(input).includes('/student/auth/refresh')) {
        window.__refreshCalls += 1
        await new Promise(resolve => setTimeout(resolve, 250))
        return new Response(JSON.stringify({
          access_token: 'access-a2', refresh_token: 'refresh-a2', student: { id: 'account-a' },
        }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      return original(input, init)
    }
  })
  const left = await context.newPage()
  const right = await context.newPage()
  await Promise.all([
    left.goto(`${base}/s/login`, { waitUntil: 'networkidle' }),
    right.goto(`${base}/s/login`, { waitUntil: 'networkidle' }),
  ])
  await left.evaluate(() => {
    localStorage.clear()
    localStorage.setItem('flowcbt.student.account', 'account-a')
    localStorage.setItem('flowcbt.student.access', 'access-a1')
    localStorage.setItem('flowcbt.student.refresh', 'refresh-a1')
    localStorage.setItem('flowcbt.student.generation', '0')
    localStorage.setItem('flowcbt.student.auth_nonce', 'nonce-a')
    localStorage.setItem('flowcbt.access', 'access-a1')
    localStorage.setItem('flowcbt.auth.scope', 'student')
  })
  // Seed dilakukan setelah modul termuat pada fixture lama; capture eksplisit
  // menyimulasikan boot/commit dan diterapkan independen pada SETIAP tab.
  await Promise.all([left, right].map(page => page.evaluate(async () => {
    const session = await import('/src/siswa/lib/session.ts')
    session.captureStudentTabBinding()
  })))
  return { context, left, right }
}

function refreshAfterBarrier(page) {
  return page.evaluate(async () => {
    const session = await import('/src/siswa/lib/session.ts')
    window.__refreshReady = true
    await new Promise(resolve => { window.__releaseRefresh = resolve })
    try {
      return { token: await session.refreshStudentSession() }
    } catch (error) {
      return { code: error?.code ?? '', message: error?.message ?? String(error) }
    }
  })
}

async function releaseTogether(left, right, pendingLeft, pendingRight) {
  await Promise.all([
    left.waitForFunction(() => window.__refreshReady === true),
    right.waitForFunction(() => window.__refreshReady === true),
  ])
  await Promise.all([
    left.evaluate(() => window.__releaseRefresh()),
    right.evaluate(() => window.__releaseRefresh()),
  ])
  return Promise.all([pendingLeft, pendingRight])
}

test('refresh/issuance siswa dua tab fail-closed tanpa Web Locks dan single-flight dengan lock native', async t => {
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

  await t.test('dua tab tanpa Web Locks ditolak sebelum fetch dan sebelum mutasi token', async () => {
    const { context, left, right } = await newContext(browser, base, true)
    try {
      const pendingLeft = refreshAfterBarrier(left)
      const pendingRight = refreshAfterBarrier(right)
      const results = await releaseTogether(left, right, pendingLeft, pendingRight)
      assert.deepEqual(results.map(result => result.code), ['WEB_LOCKS_REQUIRED', 'WEB_LOCKS_REQUIRED'])

      const wrappers = await left.evaluate(async () => {
        const session = await import('/src/siswa/lib/session.ts')
        const api = await import('/src/lib/api.ts')
        const capture = async operation => {
          try { await operation(); return '' } catch (error) { return error?.code ?? '' }
        }
        return {
          begin: await capture(() => session.beginStudentAuth()),
          persist: await capture(() => session.persistStudentSession({
            access_token: 'access-new', refresh_token: 'refresh-new', student: { id: 'account-a' },
          })),
          shared: await capture(() => api.refreshSession('student')),
        }
      })
      assert.deepEqual(wrappers, {
        begin: 'WEB_LOCKS_REQUIRED', persist: 'WEB_LOCKS_REQUIRED', shared: 'WEB_LOCKS_REQUIRED',
      })
      const evidence = await left.evaluate(() => ({
        leftCalls: window.__refreshCalls,
        access: localStorage.getItem('flowcbt.student.access'),
        refresh: localStorage.getItem('flowcbt.student.refresh'),
        generation: localStorage.getItem('flowcbt.student.generation'),
      }))
      const rightCalls = await right.evaluate(() => window.__refreshCalls)
      assert.equal(evidence.leftCalls, 0)
      assert.equal(rightCalls, 0)
      assert.equal(evidence.access, 'access-a1')
      assert.equal(evidence.refresh, 'refresh-a1')
      assert.equal(evidence.generation, '0')
    } finally {
      await context.close()
    }
  })

  await t.test('dua tab dengan Web Locks native melakukan satu refresh dan adopt token pemenang', async () => {
    const { context, left, right } = await newContext(browser, base, false)
    try {
      assert.equal(await left.evaluate(() => typeof navigator.locks?.request), 'function')
      assert.equal(await right.evaluate(() => typeof navigator.locks?.request), 'function')
      const pendingLeft = refreshAfterBarrier(left)
      const pendingRight = refreshAfterBarrier(right)
      const results = await releaseTogether(left, right, pendingLeft, pendingRight)
      assert.deepEqual(results.map(result => result.token), ['access-a2', 'access-a2'])
      const leftCalls = await left.evaluate(() => window.__refreshCalls)
      const rightCalls = await right.evaluate(() => window.__refreshCalls)
      assert.equal(leftCalls + rightCalls, 1)
      const stored = await left.evaluate(() => ({
        access: localStorage.getItem('flowcbt.student.access'),
        refresh: localStorage.getItem('flowcbt.student.refresh'),
        account: localStorage.getItem('flowcbt.student.account'),
        generation: localStorage.getItem('flowcbt.student.generation'),
      }))
      assert.deepEqual(stored, {
        access: 'access-a2', refresh: 'refresh-a2', account: 'account-a', generation: '0',
      })
    } finally {
      await context.close()
    }
  })
})
