import { test } from 'node:test'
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

const encode = value => Buffer.from(JSON.stringify(value)).toString('base64url')
const token = subject => `${encode({ alg: 'HS256', typ: 'JWT' })}.${encode({ sub: subject, typ: 'student', role: 'student' })}.signature`
const studentA = token('student-a')
const studentB = token('student-b')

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

async function newContext(browser) {
  const context = await browser.newContext({ serviceWorkers: 'block' })
  await context.addInitScript(({ accessA, accessB }) => {
    if (!localStorage.getItem('__student_cleanup_seeded')) {
      localStorage.clear()
      sessionStorage.clear()
      localStorage.setItem('__student_cleanup_seeded', '1')
      localStorage.setItem('flowcbt.student.account', 'student-a')
      localStorage.setItem('flowcbt.student.access', accessA)
      localStorage.setItem('flowcbt.student.refresh', 'refresh-a')
      localStorage.setItem('flowcbt.student.generation', '0')
      localStorage.setItem('flowcbt.student.auth_nonce', 'nonce-a')
      localStorage.setItem('flowcbt.access', accessA)
      localStorage.setItem('flowcbt.refresh', 'refresh-a')
      localStorage.setItem('flowcbt.auth.scope', 'student')
      for (const store of [localStorage, sessionStorage]) {
        store.setItem('flowcbt.profile', '{"name":"Legacy Name"}')
        store.setItem('cbt.last_exam_token', 'LEGACY-TOKEN')
        store.setItem('flowcbt.profile.student-a', '{"name":"Account A"}')
        store.setItem('cbt.last_exam_token.student-a', 'TOKEN-A')
        store.setItem('flowcbt.profile.student-b', '{"name":"Other B"}')
        store.setItem('cbt.last_exam_token.student-b', 'TOKEN-B')
      }
    }
    window.__studentA = accessA
    window.__studentB = accessB
    window.__requests = []
    window.fetch = async (input, init) => {
      const url = String(input)
      window.__requests.push({ url, method: init?.method ?? 'GET', body: init?.body ?? null })
      const json = (body, status = 200) => new Response(JSON.stringify(body), {
        status, headers: { 'Content-Type': 'application/json' },
      })
      if (url.includes('/api/v1/student/auth/logout')) return json({ code: 'INTERNAL', message: 'DB unavailable' }, 500)
      if (url.includes('/api/v1/student/me/exams')) return json({ upcoming: [], open: [], done: [] })
      if (url.includes('/api/v1/student/exams/start-id')) return json({ code: 'NOT_OPEN', message: 'Ujian belum dibuka' }, 409)
      return json({ code: 'NOT_FOUND', message: `Unexpected ${url}` }, 404)
    }
  }, { accessA: studentA, accessB: studentB })
  await context.route('**/__student-binding-fixture', async route => {
    await route.fulfill({
      contentType: 'text/html',
      body: `<!doctype html><html><body><script type="module">
        import * as session from '/src/siswa/lib/session.ts'
        import * as api from '/src/lib/api.ts'
        window.__commitStudentB = async () => {
          await session.persistStudentSession({
            access_token: window.__studentB, refresh_token: 'refresh-b', student: { id: 'student-b' },
          })
          return {
            binding: session.getStudentTabBinding(),
            current: session.isStudentTabBindingCurrent(session.getStudentTabBinding()),
            access: api.getAccessToken('student'), refresh: api.getRefreshToken('student'),
            account: api.getStudentAccountId(),
          }
        }
        window.__startStudentLogout = async () => await session.logoutStudentSession()
        window.__studentBinding = () => ({
          binding: session.getStudentTabBinding(),
          current: session.isStudentTabBindingCurrent(session.getStudentTabBinding()),
          access: api.getAccessToken('student'), refresh: api.getRefreshToken('student'),
          account: api.getStudentAccountId(),
        })
        window.__studentFixtureReady = true
      </script></body></html>`,
    })
  })
  return context
}

async function openFixture(context, base) {
  const page = await context.newPage()
  await page.goto(`${base}/__student-binding-fixture`, { waitUntil: 'domcontentloaded' })
  await page.waitForFunction(() => window.__studentFixtureReady === true)
  return page
}

test('H1/M2/M3 binding dan strict cleanup siswa pada Chromium+IndexedDB nyata', async t => {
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

  await t.test('tab A setelah commit B tidak mengirim logout atau menghapus credential B', async () => {
    const context = await newContext(browser)
    try {
      // Fixture memuat coordinator tanpa membuka IndexedDB di tab A. Account
      // switch yang sah memang fail-closed bila tab lama masih memegang DB;
      // test ini menguji binding setelah commit B yang benar-benar selesai.
      const left = await openFixture(context, base)
      const right = await openFixture(context, base)
      const winner = await right.evaluate(() => window.__commitStudentB())
      assert.equal(winner.access, studentB)
      assert.equal(winner.current, true)

      const staleResult = await left.evaluate(() => window.__startStudentLogout())
      assert.equal(staleResult.status, 'stale')
      assert.equal(staleResult.applied, false)
      assert.equal(await left.evaluate(() => window.__requests.filter(request => request.url.includes('/student/auth/logout')).length), 0)
      const after = await right.evaluate(() => window.__studentBinding())
      assert.equal(after.access, studentB)
      assert.equal(after.refresh, 'refresh-b')
      assert.equal(after.account, 'student-b')
      assert.equal(after.current, true)
      const stale = await left.evaluate(() => window.__studentBinding())
      assert.equal(stale.binding.account, 'student-a')
      assert.equal(stale.binding.accessToken, studentA)
      assert.equal(stale.current, false)
    } finally {
      await context.close()
    }
  })

  await t.test('wipe lokal sukses dengan server 500 menunggu acknowledgment; legacy+scoped dibersihkan sebelum Start', async () => {
    const context = await newContext(browser)
    try {
      const page = await context.newPage()
      await page.goto(`${base}/s/exams`, { waitUntil: 'domcontentloaded' })
      await page.getByRole('button', { name: 'Keluar dari akun siswa' }).waitFor()
      await page.evaluate(async () => {
        const db = await import('/src/siswa/db.ts')
        await db.saveAttempt({
          attempt_id: 'wipe-me', exam_name: 'Wipe Me', questions: [], deadline_at: Date.now() + 60_000,
          server_offset: 0, started_at: Date.now(), status: 'in_progress', account_id: 'student-a',
        })
      })

      await page.getByRole('button', { name: 'Keluar dari akun siswa' }).click()
      const force = page.getByRole('button', { name: 'Keluar dari perangkat ini' })
      await force.waitFor({ timeout: 10000 })
      await force.click()
      const acknowledgment = page.getByRole('button', { name: /Saya mengerti, lanjut ke halaman masuk/ })
      await acknowledgment.waitFor({ timeout: 15000 })
      assert.equal(new URL(page.url()).pathname, '/s/exams', 'tidak boleh navigasi otomatis sebelum acknowledgment')
      assert.equal(await page.evaluate(() => window.__requests.filter(request => request.url.includes('/student/auth/logout')).length), 2)

      const cleaned = await page.evaluate(async () => {
        const db = await import('/src/siswa/db.ts')
        const read = store => ({
          legacyProfile: store.getItem('flowcbt.profile'),
          legacyToken: store.getItem('cbt.last_exam_token'),
          scopedProfile: store.getItem('flowcbt.profile.student-a'),
          scopedToken: store.getItem('cbt.last_exam_token.student-a'),
          otherProfile: store.getItem('flowcbt.profile.student-b'),
          otherToken: store.getItem('cbt.last_exam_token.student-b'),
        })
        return {
          local: read(localStorage), session: read(sessionStorage),
          attempt: await db.getAttempt('wipe-me') ?? null,
          access: localStorage.getItem('flowcbt.student.access'),
          refresh: localStorage.getItem('flowcbt.student.refresh'),
        }
      })
      for (const store of [cleaned.local, cleaned.session]) {
        assert.equal(store.legacyProfile, null)
        assert.equal(store.legacyToken, null)
        assert.equal(store.scopedProfile, null)
        assert.equal(store.scopedToken, null)
        assert.equal(store.otherProfile, '{"name":"Other B"}')
        assert.equal(store.otherToken, 'TOKEN-B')
      }
      assert.equal(cleaned.attempt, null)
      assert.equal(cleaned.access, null)
      assert.equal(cleaned.refresh, null)

      await acknowledgment.click()
      await page.waitForURL('**/s/login', { timeout: 10000 })
      await page.goto(`${base}/s/exams/start-id/start`, { waitUntil: 'domcontentloaded' })
      await page.getByLabel('Masukkan token').waitFor({ timeout: 10000 })
      assert.equal(await page.getByLabel('Masukkan token').inputValue(), '')
      const start = await page.evaluate(() => ({
        path: location.pathname,
        inputs: [...document.querySelectorAll('input')].map(input => input.value),
        body: document.body.innerText,
        otherProfile: localStorage.getItem('flowcbt.profile.student-b'),
      }))
      assert.equal(start.path, '/s/exams/start-id/start')
      assert.equal(start.inputs.some(value => /TOKEN|LEGACY/.test(value)), false)
      assert.equal(start.body.includes('Legacy Name'), false)
      assert.equal(start.body.includes('Account A'), false)
      assert.equal(start.otherProfile, '{"name":"Other B"}')
    } finally {
      await context.close()
    }
  })
})
