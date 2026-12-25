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

test('R3 Done membaca ulang IndexedDB setelah status sebelum memilih serverOnly', async t => {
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
    localStorage.setItem('flowcbt.student.auth_nonce', 'nonce-a')
    localStorage.setItem('flowcbt.auth.scope', 'student')
    const calls = []
    window.__doneCalls = calls
    window.__statusWrites = 0
    window.fetch = async (input, init) => {
      const url = String(input)
      calls.push({ url, body: init?.body ?? null })
      const headers = { 'Content-Type': 'application/json' }
      if (url.includes('/api/v1/attempts/reread/status')) {
        // Initial getAttempt sebelum fetch ini melihat DB kosong. Record ditulis
        // seolah tab lain sementara status request sedang in-flight.
        if (window.__statusWrites === 0) {
          window.__statusWrites += 1
          const db = await import('/src/siswa/db.ts')
          await db.saveAttempt({
            attempt_id: 'reread', exam_name: 'Record Tab Lain', exam_code: 'REREAD',
            questions: [], deadline_at: Date.now() + 60_000, server_offset: 0,
            started_at: Date.now() - 1000, status: 'submitted', account_id: 'account-a',
            submit_event_id: 'event-reread', submit_phase: 'acked',
            submit_client_elapsed_ms: 1000,
          })
        }
        return new Response(JSON.stringify({
          status: 'submitted', exam_name: 'Server Name', exam_code: 'SRV', question_count: 3,
        }), { status: 200, headers })
      }
      if (url.includes('/api/v1/attempts/reread/result')) {
        return new Response(JSON.stringify({
          status: 'submitted', final_score_pending: true, show_score: false,
        }), { status: 200, headers })
      }
      return new Response(JSON.stringify({ code: 'NOT_FOUND', message: `Unexpected ${url}` }), {
        status: 404, headers,
      })
    }
  })

  await page.goto(`${base}/s/attempt/reread/done`, { waitUntil: 'domcontentloaded' })
  await page.getByText('Record Tab Lain', { exact: false }).first().waitFor({ timeout: 10000 })
  await page.waitForFunction(() => window.__doneCalls.some(call => call.url.includes('/result')), null, { timeout: 10000 })
  const evidence = await page.evaluate(async () => {
    const db = await import('/src/siswa/db.ts')
    return {
      calls: window.__doneCalls,
      statusWrites: window.__statusWrites,
      record: await db.getAttempt('reread'),
      body: document.body.innerText,
    }
  })
  assert.equal(evidence.statusWrites, 1)
  assert.equal(evidence.record?.exam_name, 'Record Tab Lain')
  assert.equal(evidence.record?.submit_queue_reconciled_at > 0, true)
  assert.ok(evidence.calls.filter(call => call.url.includes('/status')).length >= 2,
    'recovery memakai record yang muncul setelah status, bukan cabang serverOnly')
  assert.equal(evidence.calls.some(call => call.url.includes('/submit') || call.url.includes('answers:sync')), false)
  assert.equal(evidence.body.includes('Status pengiriman dikonfirmasi server pada device ini'), false)
  // Polling hasil dapat mengganti pesan recovery menjadi status nilai; keduanya
  // hanya terjadi setelah cabang local-record, bukan serverOnly.
  assert.equal(
    /Jawaban (sudah )?terkirim|Jawaban sudah diterima server|Jawaban berhasil dikonfirmasi server/.test(evidence.body),
    true,
  )
  assert.deepEqual(pageErrors, [])
  await context.close()
})
