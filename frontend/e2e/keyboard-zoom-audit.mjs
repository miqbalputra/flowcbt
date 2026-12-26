// Audit keyboard & zoom 200% (UX-05). Zoom 200% pada desktop 1280 px diuji
// sebagai viewport CSS 640 px (lebar efektif setelah zoom); memastikan tidak
// ada overflow horizontal dan alur keyboard inti berfungsi tanpa mouse.
import { chromium } from 'playwright'
import { sleep, startApp } from './helpers.mjs'

async function main() {
  const app = await startApp()
  const browser = await chromium.launch({ headless: true })
  const issues = []
  const checks = []
  const assert = (name, ok, detail = '') => {
    checks.push({ name, ok, ...(detail ? { detail } : {}) })
    if (!ok) issues.push({ name, detail })
  }
  const staffEmail = process.env.AUDIT_TEACHER_EMAIL || 'guru@demo.cbt'
  const staffPass = process.env.AUDIT_TEACHER_PASSWORD || 'Guru#12345'

  try {
    // ---------- 1. Keyboard-only login + shortcut + help ----------
    const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } })
    const page = await ctx.newPage()
    await page.goto(app.base + '/login', { waitUntil: 'domcontentloaded' })
    await sleep(900)

    const focusOrder = []
    for (let i = 0; i < 12; i++) {
      await page.keyboard.press('Tab')
      const current = await page.evaluate(() => {
        const el = document.activeElement
        return el ? { id: el.id || '', tag: el.tagName, label: (el.getAttribute('aria-label') || el.textContent || '').trim().slice(0, 40) } : null
      })
      if (current) focusOrder.push(current)
      if (focusOrder.some(item => item.id === 'email') && focusOrder.some(item => item.id === 'password')) break
    }
    assert('TAB menjangkau email dan password', focusOrder.some(i => i.id === 'email') && focusOrder.some(i => i.id === 'password'),
      focusOrder.map(i => i.id || i.tag || i.label).join(' > '))

    await page.locator('#email').focus()
    await page.keyboard.type(staffEmail)
    await page.keyboard.press('Tab')
    const afterFirstTab = await page.evaluate(() => document.activeElement?.id || document.activeElement?.textContent?.trim().slice(0, 24) || '')
    await page.keyboard.press('Tab')
    const activeAfterTab = await page.evaluate(() => document.activeElement?.id ?? '')
    assert('Tab dari email mencapai password', activeAfterTab === 'password', `${afterFirstTab} > ${activeAfterTab}`)
    await page.keyboard.type(staffPass)
    await page.keyboard.press('Enter')
    await page.waitForURL('**/dashboard', { timeout: 12000 }).catch(() => {})
    await page.getByRole('button', { name: /Buka bantuan halaman ini/i }).first().waitFor({ timeout: 12000 }).catch(() => {})
    assert('Login staf selesai dengan keyboard saja', page.url().includes('/dashboard'), page.url())

    // Command Palette: Ctrl+K, cari bantuan, panah, Enter
    await page.keyboard.press('Control+k')
    await page.getByRole('dialog', { name: /Navigasi cepat/i }).waitFor({ timeout: 4000 }).catch(() => {})
    assert('Ctrl+K membuka Command Palette', await page.getByRole('dialog', { name: /Navigasi cepat/i }).isVisible().catch(() => false))
    await page.keyboard.type('offline')
    await sleep(350)
    const resultsCount = await page.locator('[role="option"]').count()
    assert('Command Palette menampilkan hasil bantuan', resultsCount > 0, `opsi=${resultsCount}`)
    await page.keyboard.press('ArrowDown')
    await page.keyboard.press('Enter')
    await sleep(500)
    assert('Enter membuka hasil bantuan', page.url().includes('/help'), page.url())
    await page.goBack({ waitUntil: 'domcontentloaded' })
    await sleep(600)

    // Esc menutup palette dan fokus kembali
    await page.keyboard.press('Control+k')
    await sleep(250)
    await page.keyboard.press('Escape')
    await sleep(250)
    assert('Escape menutup Command Palette', (await page.getByRole('dialog', { name: /Navigasi cepat/i }).count()) === 0)

    // Tombol bantuan kontekstual via keyboard
    const helpBtn = page.getByRole('button', { name: /Buka bantuan halaman ini/i }).first()
    await helpBtn.focus()
    await page.keyboard.press('Enter')
    await sleep(300)
    assert('Tombol Bantuan dapat dibuka dengan keyboard',
      await page.getByRole('dialog').filter({ hasText: 'Bantuan untuk halaman ini' }).isVisible().catch(() => false))
    await page.keyboard.press('Escape')
    await sleep(250)
    assert('Escape menutup panel bantuan',
      (await page.getByRole('dialog').filter({ hasText: 'Bantuan untuk halaman ini' }).count()) === 0)

    // ---------- 2. Zoom 200% (viewport efektif 640 px) ----------
    const zoomRoutes = ['/dashboard', '/students', '/classes', '/question-sets', '/exams', '/exams/new', '/reports/live', '/help']
    await page.setViewportSize({ width: 640, height: 400 })
    for (const route of zoomRoutes) {
      await page.goto(app.base + route, { waitUntil: 'domcontentloaded' })
      await sleep(700)
      const result = await page.evaluate(() => ({
        overflow: document.documentElement.scrollWidth > window.innerWidth + 1,
        scrollWidth: document.documentElement.scrollWidth,
        innerWidth: window.innerWidth,
        hasMain: Boolean(document.querySelector('main')),
      }))
      assert(`Zoom 200% tanpa overflow ${route}`, !result.overflow && result.hasMain,
        `scrollWidth=${result.scrollWidth} innerWidth=${result.innerWidth}`)
    }
    await ctx.close()

    // ---------- 3. Zoom 200% halaman siswa publik ----------
    const sctx = await browser.newContext({ viewport: { width: 640, height: 400 } })
    const spage = await sctx.newPage()
    for (const route of ['/s/login', '/s/login?jalur=akun']) {
      await spage.goto(app.base + route, { waitUntil: 'domcontentloaded' })
      await sleep(1000)
      const result = await spage.evaluate(() => ({
        overflow: document.documentElement.scrollWidth > window.innerWidth + 1,
        scrollWidth: document.documentElement.scrollWidth,
        innerWidth: window.innerWidth,
      }))
      assert(`Zoom 200% tanpa overflow ${route}`, !result.overflow,
        `scrollWidth=${result.scrollWidth} innerWidth=${result.innerWidth}`)
    }
    await sctx.close()
  } catch (error) {
    issues.push({ fatal: error instanceof Error ? error.message : String(error) })
  } finally {
    await browser.close()
    await app.stop()
  }
  const report = { checked: checks.length, passed: checks.filter(c => c.ok).length, issueCount: issues.length, issues, checks }
  console.log(JSON.stringify(report, null, 2))
  process.exit(issues.length ? 1 : 0)
}

main()
