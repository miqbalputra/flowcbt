// Gerbang a11y frontend (EF-01/UX-05): axe-core serious/critical, target
// sentuh < 24 px, overflow horizontal 360 px, light & dark, rute publik +
// guru terautentikasi + rute siswa yang tersedia.
import { chromium } from 'playwright'
import AxeBuilder from '@axe-core/playwright'
import {
  apiGet, apiLoginStaff, apiLoginStudent, sleep, startApp, API_ORIGIN,
} from './helpers.mjs'

const publicRoutes = [
  '/login', '/register', '/forgot-password', '/reset-password',
  '/help', '/help?guide=persiapan-hari-ujian', '/help?guide=panduan-siswa',
  '/download/android', '/s/login', '/s/login?jalur=akun',
]

async function scanPage(page, tag) {
  const axe = await new AxeBuilder({ page })
    .withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa', 'wcag22aa'])
    .analyze()
  const serious = axe.violations
    .filter(v => ['serious', 'critical'].includes(v.impact))
    .map(v => ({ id: v.id, impact: v.impact, nodes: v.nodes.slice(0, 2).map(n => n.target.join(' ')) }))
  const metrics = await page.evaluate(() => {
    const small = []
    for (const el of document.querySelectorAll('a[href],button,input,select,textarea,[role="button"],[role="tab"],[role="option"],[role="link"]')) {
      const s = getComputedStyle(el)
      if (s.display === 'none' || s.visibility === 'hidden' || s.opacity === '0') continue
      let r = el.getBoundingClientRect()
      if (r.width === 0 || r.height === 0) continue
      // Kotak centang/radio visual boleh kecil; area klik efektifnya adalah
      // label pembungkus (min 44px) yang memang mengaktifkan input tersebut.
      if (el.matches('input[type="checkbox"], input[type="radio"]')) {
        const wrapper = el.closest('label')
        if (wrapper) {
          const wr = wrapper.getBoundingClientRect()
          if (wr.width >= r.width && wr.height >= r.height) r = wr
        }
      }
      const label = (el.getAttribute('aria-label') || el.textContent || el.id || el.tagName).trim().slice(0, 40)
      if (r.width < 24 || r.height < 24) small.push(`${label} ${Math.round(r.width)}x${Math.round(r.height)}`)
    }
    return {
      small: small.slice(0, 6), smallCount: small.length,
      overflow: document.documentElement.scrollWidth > window.innerWidth + 1,
    }
  })
  const issues = []
  if (serious.length) issues.push({ tag, axe: serious })
  if (metrics.smallCount) issues.push({ tag, small: metrics.small, smallCount: metrics.smallCount })
  if (metrics.overflow) issues.push({ tag, overflow: true })
  return issues
}

async function main() {
  const app = await startApp()
  const browser = await chromium.launch({ headless: true })
  const issues = []
  const errors = []
  let checked = 0
  const combos = []
  for (const colorScheme of ['light', 'dark']) {
    for (const width of [1440, 360]) combos.push({ colorScheme, width })
  }
  const staffEmail = process.env.AUDIT_TEACHER_EMAIL || 'guru@demo.cbt'
  const staffPass = process.env.AUDIT_TEACHER_PASSWORD || 'Guru#12345'
  const studentUser = process.env.AUDIT_STUDENT_USERNAME || 'siswa2012'
  const studentPass = process.env.AUDIT_STUDENT_PASSWORD || 'Siswa#123'

  try {
    const staff = await apiLoginStaff(staffEmail, staffPass)
    if (!staff?.access_token) throw new Error(`Login staf gagal untuk ${staffEmail} via ${API_ORIGIN}`)
    const exams = await apiGet('/exams?limit=5', staff.access_token)
    const qsets = await apiGet('/question-sets?limit=5', staff.access_token)
    const examId = exams?.data?.[0]?.id
    const qsetId = qsets?.data?.[0]?.id
    const teacherRoutes = [
      '/dashboard', '/students', '/classes', '/question-sets', '/exams', '/exams/new',
      '/reports', '/reports/live', '/reports/history', '/cheating', '/billing', '/settings', '/help',
    ]
    if (examId) {
      teacherRoutes.push(`/exams/${examId}`, `/exams/${examId}/grading`, `/exams/${examId}/cards`, `/reports/exams/${examId}`)
    }
    if (qsetId) teacherRoutes.push(`/question-sets/${qsetId}/edit`)

    for (const { colorScheme, width } of combos) {
      // ---- Publik ----
      let ctx = await browser.newContext({ viewport: { width, height: 900 }, colorScheme })
      let page = await ctx.newPage()
      page.on('pageerror', e => errors.push({ tag: `public ${colorScheme} ${width}`, error: e.message }))
      for (const route of publicRoutes) {
        await page.goto(app.base + route, { waitUntil: 'domcontentloaded' })
        await sleep(1100)
        issues.push(...await scanPage(page, `${colorScheme} ${width} ${route}`))
        checked++
      }
      await ctx.close()

      // ---- Guru terautentikasi ----
      ctx = await browser.newContext({ viewport: { width, height: 900 }, colorScheme })
      page = await ctx.newPage()
      page.on('pageerror', e => errors.push({ tag: `teacher ${colorScheme} ${width}`, error: e.message }))
      await page.goto(app.base + '/login', { waitUntil: 'domcontentloaded' })
      await sleep(1000)
      await page.fill('#email', staffEmail)
      await page.fill('#password', staffPass)
      await page.click('button[type=submit]')
      await page.waitForURL('**/dashboard', { timeout: 12000 }).catch(() => {})
      if (!page.url().includes('/dashboard')) {
        issues.push({ tag: `${colorScheme} ${width} teacher-login`, url: page.url() })
        await ctx.close()
        continue
      }
      for (const route of teacherRoutes) {
        await page.goto(app.base + route, { waitUntil: 'domcontentloaded' })
        await sleep(850)
        issues.push(...await scanPage(page, `${colorScheme} ${width} ${route}`))
        checked++
      }
      await ctx.close()

      // ---- Siswa terautentikasi (rute yang tersedia) ----
      const studentAuth = await apiLoginStudent(studentUser, studentPass)
      if (studentAuth?.access_token) {
        ctx = await browser.newContext({ viewport: { width, height: 900 }, colorScheme })
        page = await ctx.newPage()
        page.on('pageerror', e => errors.push({ tag: `student ${colorScheme} ${width}`, error: e.message }))
        await page.goto(app.base + '/s/login?jalur=akun', { waitUntil: 'domcontentloaded' })
        await sleep(1000)
        await page.fill('#id', studentUser)
        await page.fill('#pw', studentPass)
        await page.click('button[type=submit]')
        await page.waitForURL('**/s/exams', { timeout: 12000 }).catch(() => {})
        if (page.url().includes('/s/exams')) {
          const me = await apiGet('/student/me/exams', studentAuth.access_token)
          const open = me?.data?.open ?? []
          const activeAttempt = open.find(e => e.active_attempt_id)?.active_attempt_id
          const studentRoutes = ['/s/exams', '/s/history']
          const openExamId = open[0]?.id ?? open[0]?.exam_id
          if (openExamId) studentRoutes.push(`/s/exams/${openExamId}/start`)
          if (activeAttempt) studentRoutes.push(`/s/attempt/${activeAttempt}`, `/s/attempt/${activeAttempt}/review`, `/s/attempt/${activeAttempt}/done`)
          for (const route of studentRoutes) {
            await page.goto(app.base + route, { waitUntil: 'domcontentloaded' })
            await sleep(900)
            issues.push(...await scanPage(page, `${colorScheme} ${width} ${route}`))
            checked++
          }
        }
        await ctx.close()
      }
    }
  } catch (error) {
    issues.push({ fatal: error instanceof Error ? error.message : String(error) })
  } finally {
    await browser.close()
    await app.stop()
  }
  if (errors.length) issues.push(...errors.slice(0, 10))
  const report = { checked, issueCount: issues.length, issues }
  console.log(JSON.stringify(report, null, 2))
  process.exit(issues.length ? 1 : 0)
}

main()
