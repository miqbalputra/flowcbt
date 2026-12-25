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
if (!playwrightEntry) throw new Error('Playwright browser test dependency tidak ditemukan di web/node_modules/.pnpm.')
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
    if (child.exitCode !== null) throw new Error(`Vite test server keluar lebih awal (${child.exitCode}).`)
    try {
      const response = await fetch(`${base}/s/login`)
      if (response.ok) return
    } catch { /* starting */ }
    await new Promise(resolve => setTimeout(resolve, 100))
  }
  throw new Error('Vite test server tidak siap.')
}

async function newPage(browser, base) {
  const context = await browser.newContext({ serviceWorkers: 'block' })
  const page = await context.newPage()
  await page.goto(`${base}/s/login`, { waitUntil: 'networkidle' })
  return { context, page }
}

async function seedSession(page) {
  await page.evaluate(async () => {
    localStorage.clear()
    localStorage.setItem('flowcbt.student.account', 'account-a')
    localStorage.setItem('flowcbt.student.access', 'access-a1')
    localStorage.setItem('flowcbt.student.refresh', 'refresh-a1')
    localStorage.setItem('flowcbt.student.generation', '0')
    localStorage.setItem('flowcbt.student.auth_nonce', 'nonce-a')
    localStorage.setItem('flowcbt.access', 'access-a1')
    localStorage.setItem('flowcbt.auth.scope', 'student')
    // Modul sudah dievaluasi oleh halaman sebelum seed fixture ini. Capture
    // eksplisit menyimulasikan boot/commit; click handler tidak boleh re-capture.
    const session = await import('/src/siswa/lib/session.ts')
    session.captureStudentTabBinding()
  })
}

test('studentRequest browser interleaving regression', async t => {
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

  await t.test('403 SCORE_HIDDEN on retry never enters refresh cleanup', async () => {
    const { context, page } = await newPage(browser, base)
    await seedSession(page)
    const result = await page.evaluate(async () => {
      const session = await import('/src/siswa/lib/session.ts')
      let cleanups = 0
      session.registerStudentSessionCleanup(() => { cleanups += 1 })
      const original = window.fetch
      let call = 0
      window.fetch = async () => {
        call += 1
        if (call === 1) return new Response(JSON.stringify({ code: 'EXPIRED', message: 'expired' }), { status: 401, headers: { 'Content-Type': 'application/json' } })
        if (call === 2) return new Response(JSON.stringify({ access_token: 'access-a2', refresh_token: 'refresh-a2', student: { id: 'account-a' } }), { status: 200, headers: { 'Content-Type': 'application/json' } })
        return new Response(JSON.stringify({ code: 'SCORE_HIDDEN', message: 'hidden' }), { status: 403, headers: { 'Content-Type': 'application/json' } })
      }
      let thrown = ''
      try { await session.studentRequest('/attempts/browser-403/result') } catch (error) { thrown = String(error?.code ?? error) } finally { window.fetch = original }
      return {
        thrown, cleanups,
        account: localStorage.getItem('flowcbt.student.account'),
        access: localStorage.getItem('flowcbt.student.access'),
        refresh: localStorage.getItem('flowcbt.student.refresh'),
      }
    })
    assert.deepEqual(result, {
      thrown: 'SCORE_HIDDEN', cleanups: 0, account: 'account-a',
      access: 'access-a2', refresh: 'refresh-a2',
    })
    await context.close()
  })

  await t.test('retry A 401 after full login B cannot clean account B', async () => {
    const { context, page } = await newPage(browser, base)
    await seedSession(page)
    const result = await page.evaluate(async () => {
      const session = await import('/src/siswa/lib/session.ts')
      const cleaned = []
      session.registerStudentSessionCleanup(binding => { cleaned.push(binding.account) })
      const original = window.fetch
      let call = 0
      window.fetch = async () => {
        call += 1
        if (call === 1) return new Response(JSON.stringify({ code: 'EXPIRED', message: 'expired' }), { status: 401, headers: { 'Content-Type': 'application/json' } })
        if (call === 2) return new Response(JSON.stringify({ access_token: 'access-a2', refresh_token: 'refresh-a2', student: { id: 'account-a' } }), { status: 200, headers: { 'Content-Type': 'application/json' } })
        // Model a complete login B: new binding and cleared auth nonce.
        localStorage.setItem('flowcbt.student.account', 'account-b')
        localStorage.setItem('flowcbt.student.access', 'access-b')
        localStorage.setItem('flowcbt.student.refresh', 'refresh-b')
        localStorage.setItem('flowcbt.student.generation', '1')
        localStorage.setItem('flowcbt.access', 'access-b')
        localStorage.setItem('flowcbt.auth.scope', 'student')
        localStorage.removeItem('flowcbt.student.auth_nonce')
        return new Response(JSON.stringify({ code: 'EXPIRED', message: 'expired' }), { status: 401, headers: { 'Content-Type': 'application/json' } })
      }
      let thrown = ''
      try { await session.studentRequest('/attempts/browser-401/result') } catch (error) { thrown = String(error?.code ?? error) } finally { window.fetch = original }
      return {
        thrown, cleaned,
        account: localStorage.getItem('flowcbt.student.account'),
        access: localStorage.getItem('flowcbt.student.access'),
        refresh: localStorage.getItem('flowcbt.student.refresh'),
      }
    })
    assert.deepEqual(result, {
      thrown: 'STALE_SESSION', cleaned: [], account: 'account-b',
      access: 'access-b', refresh: 'refresh-b',
    })
    await context.close()
  })
})
