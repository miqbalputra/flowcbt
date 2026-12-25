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

test('Done server-final tanpa IndexedDB lokal lanjut polling hasil tanpa submit/event palsu', async t => {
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
  const context = await browser.newContext({ serviceWorkers: 'block' })
  const page = await context.newPage()
  const pageErrors = []
  page.on('pageerror', error => pageErrors.push(error.message))

  await context.addInitScript(() => {
    localStorage.clear()
    localStorage.setItem('flowcbt.student.account', 'account-a')
    localStorage.setItem('flowcbt.student.access', 'access-a')
    localStorage.setItem('flowcbt.student.refresh', 'refresh-a')
    localStorage.setItem('flowcbt.student.generation', '0')
    localStorage.setItem('flowcbt.auth.scope', 'student')
    const calls = []
    window.__doneCalls = calls
    window.fetch = async (input, init) => {
      const url = String(input)
      calls.push({ url, body: init?.body ?? null })
      const headers = { 'Content-Type': 'application/json' }
      if (url.includes('/api/v1/attempts/server-only/status')) {
        return new Response(JSON.stringify({
          status: 'submitted', exam_name: 'Ujian Server', exam_code: 'SRV1', question_count: 3,
        }), { status: 200, headers })
      }
      if (url.includes('/api/v1/attempts/server-only/result')) {
        return new Response(JSON.stringify({
          status: 'submitted', final_score_pending: true, show_score: false,
        }), { status: 200, headers })
      }
      return new Response(JSON.stringify({ code: 'NOT_FOUND', message: `Unexpected ${url}` }), {
        status: 404, headers,
      })
    }
  })

  await page.goto(`${base}/s/attempt/server-only/done`, { waitUntil: 'domcontentloaded' })
  await page.waitForFunction(() => window.__doneCalls.some(call => call.url.includes('/result')), null, { timeout: 10000 })
  await page.getByText(/Nilai akhir menunggu koreksi uraian/).waitFor({ timeout: 5000 })

  const evidence = await page.evaluate(async () => {
    const { openDb } = await import('/src/siswa/db.ts')
    const db = await openDb()
    return {
      calls: window.__doneCalls,
      attempts: (await db.getAll('attempts')).length,
      queue: (await db.getAll('queue')).length,
      deadLetters: (await db.getAll('deadLetters')).length,
      headings: [...document.querySelectorAll('h1')].map(node => node.textContent ?? ''),
    }
  })
  assert.equal(evidence.attempts, 0)
  assert.equal(evidence.queue, 0)
  assert.equal(evidence.deadLetters, 0)
  assert.equal(evidence.calls.some(call => call.url.includes('/submit') || call.url.includes('answers:sync')), false)
  assert.equal(evidence.calls.some(call => call.url.includes('/status')), true)
  assert.equal(evidence.calls.some(call => call.url.includes('/result')), true)
  assert.equal(evidence.headings.some(text => /Jawaban berhasil (diserahkan|dikirim)/.test(text)), true)
  assert.deepEqual(pageErrors, [])
  await context.close()
})
