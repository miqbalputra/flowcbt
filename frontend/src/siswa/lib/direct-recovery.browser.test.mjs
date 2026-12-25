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

test('H3 direct recovery pada IndexedDB nyata menolak missing/mismatch tanpa replay', async t => {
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
  await context.addInitScript(() => {
    localStorage.clear()
    localStorage.setItem('flowcbt.student.account', 'account-a')
    localStorage.setItem('flowcbt.student.access', 'access-a')
    localStorage.setItem('flowcbt.student.refresh', 'refresh-a')
    localStorage.setItem('flowcbt.student.generation', '0')
    localStorage.setItem('flowcbt.student.auth_nonce', 'nonce-a')
    window.__recoveryCalls = []
    window.fetch = async (input, init) => {
      window.__recoveryCalls.push({ url: String(input), body: init?.body ?? null })
      return new Response(JSON.stringify({ code: 'UNEXPECTED', message: 'network dilarang pada guard direct' }), {
        status: 500, headers: { 'Content-Type': 'application/json' },
      })
    }
  })
  const page = await context.newPage()
  const pageErrors = []
  page.on('pageerror', error => pageErrors.push(error.message))
  await page.goto(`${base}/s/login`, { waitUntil: 'domcontentloaded' })

  const evidence = await page.evaluate(async () => {
    const db = await import('/src/siswa/db.ts')
    const { recoverSubmit } = await import('/src/siswa/lib/submit-recovery.ts')
    const record = attemptId => ({
      attempt_id: attemptId, exam_name: 'Direct Guard', questions: [],
      deadline_at: Date.now() + 60_000, server_offset: 0, started_at: Date.now() - 1000,
      status: 'submitted', account_id: 'account-a', submit_phase: 'acked',
      submit_client_elapsed_ms: 1000, submit_transport: 'direct',
    })
    const envelope = (attemptId, eventId) => ({
      client_event_id: eventId, attempt_id: attemptId, type: 'submit',
      payload: { client_elapsed_ms: 1000, answers: [{ question_id: 'q1', answer: 'A' }] },
      client_ts: 1234, seq: 1, transport: 'direct',
    })

    const missingEnvelope = envelope('missing-direct', 'event-missing')
    await db.saveAttempt({
      ...record('missing-direct'),
      // submit_event_id dan queue row sengaja hilang; envelope asli tetap ada.
      submit_envelope: missingEnvelope,
    })
    const missingBefore = JSON.stringify((await db.getAttempt('missing-direct'))?.submit_envelope)
    const missingResult = await recoverSubmit('missing-direct')
    const missingAfterRecord = await db.getAttempt('missing-direct')

    const mismatchEnvelope = envelope('mismatch-direct', 'event-envelope')
    await db.saveAttempt({
      ...record('mismatch-direct'),
      submit_event_id: 'event-attempt',
      submit_envelope: mismatchEnvelope,
    })
    await db.enqueueRow({
      client_event_id: 'event-attempt', attempt_id: 'mismatch-direct', type: 'submit',
      payload: { client_elapsed_ms: 1000 }, client_ts: 1234, seq: 1,
    })
    const mismatchBefore = JSON.stringify((await db.getAttempt('mismatch-direct'))?.submit_envelope)
    const queueBefore = JSON.stringify(await db.getQueueFor('mismatch-direct'))
    const mismatchResult = await recoverSubmit('mismatch-direct')
    const mismatchAfterRecord = await db.getAttempt('mismatch-direct')
    const queueAfter = JSON.stringify(await db.getQueueFor('mismatch-direct'))

    return {
      missingResult,
      mismatchResult,
      missingBefore,
      missingAfter: JSON.stringify(missingAfterRecord?.submit_envelope),
      missingEventId: missingAfterRecord?.submit_event_id ?? null,
      mismatchBefore,
      mismatchAfter: JSON.stringify(mismatchAfterRecord?.submit_envelope),
      mismatchEventId: mismatchAfterRecord?.submit_event_id ?? null,
      queueBefore,
      queueAfter,
      calls: window.__recoveryCalls,
    }
  })

  assert.equal(evidence.missingResult.accepted, false)
  assert.equal(evidence.missingResult.reconciled, false)
  assert.equal(evidence.missingResult.outcome, 'partial')
  assert.match(evidence.missingResult.message, /Metadata direct tidak lengkap/)
  assert.equal(evidence.missingResult.final, true)
  assert.equal(evidence.missingBefore, evidence.missingAfter)
  assert.equal(evidence.missingEventId, null, 'deterministic ID baru tidak boleh dibuat')

  assert.equal(evidence.mismatchResult.accepted, false)
  assert.equal(evidence.mismatchResult.reconciled, false)
  assert.equal(evidence.mismatchResult.outcome, 'partial')
  assert.match(evidence.mismatchResult.message, /Identitas attempt.*tidak sama/)
  assert.equal(evidence.mismatchBefore, evidence.mismatchAfter)
  assert.equal(evidence.mismatchEventId, 'event-attempt')
  assert.equal(evidence.queueBefore, evidence.queueAfter)
  assert.deepEqual(evidence.calls, [], 'tidak boleh ada status/submit/answers:sync sebelum guard identitas')
  assert.deepEqual(pageErrors, [])
  await context.close()
})
