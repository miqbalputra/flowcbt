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

async function openFinish(page) {
  await page.locator('button:has-text("Selesai")').first().click()
  await page.getByRole('dialog', { name: 'Akhiri Ujian' }).waitFor()
  await page.waitForTimeout(60)
}

async function closeFinish(page) {
  await page.getByRole('button', { name: 'Kembali mengerjakan' }).click()
  await page.getByRole('dialog', { name: 'Akhiri Ujian' }).waitFor({ state: 'hidden' })
}

test('Attempt memblokir shortcut pada confirm/violate dan alertdialog mengelola focus', async t => {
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
  await context.addInitScript(() => {
    const questions = [
      {
        id: 'q1', type: 'mcq', body: 'Pertanyaan satu', points: 1,
        options: [{ id: 'a', text: 'Pilihan A' }, { id: 'b', text: 'Pilihan B' }],
      },
      { id: 'q2', type: 'short_answer', body: 'Pertanyaan dua', points: 1 },
    ]
    window.__testQuestions = questions
    const now = Date.now()
    const calls = []
    window.__attemptCalls = calls
    window.fetch = async (input, init) => {
      const url = String(input)
      calls.push({ url, body: init?.body ?? null })
      const headers = { 'Content-Type': 'application/json' }
      if (url.includes('/violations')) {
        return new Response(JSON.stringify({ violations: 1, warn_left: 2, should_auto_submit: false }), { status: 200, headers })
      }
      if (url.includes('answers:sync')) {
        const body = JSON.parse(String(init?.body ?? '{}'))
        return new Response(JSON.stringify({
          acked: (body.events ?? []).map(event => event.client_event_id), rejected: [], status: 'in_progress',
        }), { status: 200, headers })
      }
      if (url.endsWith('/api/v1/attempts/keyboard-a1')) {
        return new Response(JSON.stringify({
          attempt: {
            id: 'keyboard-a1', status: 'in_progress', exam_name: 'Keyboard', exam_code: 'KEY1',
            started_at: now, deadline_at: now + 3600000,
          },
          package: { questions }, answers: {}, flags: {},
          rules: { anti_cheat_enabled: true, tolerance_seconds: 0, flag_threshold: 3 },
          server_offset_ms: 0,
        }), { status: 200, headers })
      }
      if (url.includes('/status') || url.includes('/result')) {
        return new Response(JSON.stringify({ status: 'in_progress' }), { status: 200, headers })
      }
      return new Response(JSON.stringify({}), { status: 200, headers })
    }
    document.addEventListener('click', event => {
      const button = event.target.closest('button')
      if (button?.textContent.includes('Selesai')) window.__lastOpener = button
    }, true)
  })
  const pageErrors = []
  page.on('pageerror', error => pageErrors.push(error.message))
  await page.goto(`${base}/s/login`, { waitUntil: 'networkidle' })

  await page.evaluate(async () => {
    localStorage.clear()
    localStorage.setItem('flowcbt.student.account', 'account-a')
    localStorage.setItem('flowcbt.student.access', 'access-a')
    localStorage.setItem('flowcbt.student.refresh', 'refresh-a')
    localStorage.setItem('flowcbt.student.generation', '0')
    localStorage.setItem('flowcbt.access', 'access-a')
    localStorage.setItem('flowcbt.auth.scope', 'student')
    const questions = window.__testQuestions
    const now = Date.now()
    const { saveAttempt } = await import('/src/siswa/db.ts')
    await saveAttempt({
      attempt_id: 'keyboard-a1', exam_name: 'Keyboard', exam_code: 'KEY1',
      questions, deadline_at: now + 3600000, server_offset: 0, started_at: now,
      status: 'in_progress', profile: { id: 'account-a', name: 'Siswa A' }, answers: {}, flags: {},
    })
  })

  await page.goto(`${base}/s/attempt/keyboard-a1`, { waitUntil: 'domcontentloaded' })
  await page.getByText('Pertanyaan satu', { exact: true }).waitFor()
  await page.waitForTimeout(250)

  // Confirm pada MCQ: panel, tombol, dan radio di belakang dialog tidak boleh menjawab/navigate.
  await openFinish(page)
  await page.evaluate(() => {
    const panel = document.querySelector('[role="dialog"]')
    const button = panel.querySelector('button')
    const radio = document.querySelector('[role="radio"]')
    for (const target of [panel, button, radio]) {
      target.dispatchEvent(new KeyboardEvent('keydown', { key: 'a', bubbles: true }))
    }
    panel.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true }))
  })
  await page.waitForTimeout(120)
  assert.equal(await page.locator('[role="radio"]').first().getAttribute('aria-checked'), 'false')
  assert.equal(await page.getByText('Pertanyaan satu', { exact: true }).count(), 1)
  for (let index = 0; index < 6; index++) {
    await page.keyboard.press('Tab')
    assert.equal(await page.evaluate(() => document.querySelector('[role="dialog"]').contains(document.activeElement)), true)
  }
  await closeFinish(page)
  assert.equal(await page.evaluate(() => document.activeElement === window.__lastOpener), true)

  // Confirm pada input: ArrowLeft dan huruf tidak boleh mengubah soal/jawaban.
  await page.locator('[role="radio"]').first().focus()
  await page.keyboard.press('ArrowRight')
  const input = page.locator('input[aria-label="Jawaban singkat"]')
  await input.waitFor()
  await input.focus()
  await openFinish(page)
  await page.evaluate(() => {
    const panel = document.querySelector('[role="dialog"]')
    const button = panel.querySelector('button')
    const field = document.querySelector('input[aria-label="Jawaban singkat"]')
    for (const target of [panel, button, field]) {
      target.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowLeft', bubbles: true }))
      target.dispatchEvent(new KeyboardEvent('keydown', { key: 'a', bubbles: true }))
    }
  })
  await page.waitForTimeout(120)
  assert.equal(await input.inputValue(), '')
  assert.equal(await page.getByText('Pertanyaan dua', { exact: true }).count(), 1)
  await closeFinish(page)
  await page.keyboard.press('ArrowLeft')
  await page.locator('[role="radio"]').first().waitFor()

  // Violation: alertdialog fokus ke acknowledgement, Escape tidak dismiss, dan shortcut terblokir.
  await page.locator('[role="radio"]').first().focus()
  await page.evaluate(() => {
    window.__violationOpener = document.activeElement
    window.dispatchEvent(new Event('blur'))
    window.dispatchEvent(new Event('focus'))
  })
  const alert = page.getByRole('alertdialog', { name: /Pelanggaran ke-/ })
  await alert.waitFor()
  await page.waitForTimeout(60)
  assert.equal(await page.evaluate(() => document.activeElement.textContent.includes('Saya mengerti')), true)
  assert.equal(await page.evaluate(() => document.getElementById('root').hasAttribute('inert')), true)
  await page.evaluate(() => {
    const panel = document.querySelector('[role="alertdialog"]')
    const button = panel.querySelector('button')
    const radio = document.querySelector('[role="radio"]')
    for (const target of [panel, button, radio]) {
      target.dispatchEvent(new KeyboardEvent('keydown', { key: 'a', bubbles: true }))
    }
    panel.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true }))
  })
  await page.waitForTimeout(120)
  assert.equal(await page.locator('[role="radio"]').first().getAttribute('aria-checked'), 'false')
  await page.keyboard.press('Escape')
  await alert.waitFor()
  await page.keyboard.press('Tab')
  assert.equal(await page.evaluate(() => document.activeElement.textContent.includes('Saya mengerti')), true)
  await page.getByRole('button', { name: /Saya mengerti/ }).click()
  await alert.waitFor({ state: 'hidden' })
  assert.equal(await page.evaluate(() => document.activeElement === window.__violationOpener), true)
  assert.equal(await page.evaluate(() => document.getElementById('root').hasAttribute('inert')), false)

  // Positive control: shortcut di luar dialog tetap menyimpan jawaban.
  await page.keyboard.press('a')
  await page.waitForFunction(() => document.querySelector('[role="radio"]')?.getAttribute('aria-checked') === 'true')
  assert.deepEqual(pageErrors, [])
  await context.close()
})
