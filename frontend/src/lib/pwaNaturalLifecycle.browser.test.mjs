import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readdirSync, readFileSync, existsSync } from 'node:fs'
import { createServer as createHttpServer } from 'node:http'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { join, extname, resolve, sep } from 'node:path'
import { build } from 'vite'

const frontendRoot = fileURLToPath(new URL('../../', import.meta.url))
const pnpmRoot = fileURLToPath(new URL('../../../web/node_modules/.pnpm/', import.meta.url))
const playwrightEntry = readdirSync(pnpmRoot).find(name => /^playwright@/.test(name))
if (!playwrightEntry) throw new Error('Playwright browser test dependency tidak ditemukan.')
const { chromium } = await import(pathToFileURL(join(
  pnpmRoot, playwrightEntry, 'node_modules/playwright/index.mjs',
)).href)

const delay = ms => new Promise(resolve => setTimeout(resolve, ms))

async function registrationSnapshot(page) {
  return await page.evaluate(async () => {
    const registration = await navigator.serviceWorker.getRegistration()
    return {
      active: registration?.active?.state ?? '',
      installing: registration?.installing?.state ?? '',
      waiting: registration?.waiting?.state ?? '',
    }
  })
}

async function waitForRegistration(page, predicate, label) {
  for (let attempt = 0; attempt < 150; attempt += 1) {
    const snapshot = await registrationSnapshot(page)
    if (predicate(snapshot)) return snapshot
    await delay(100)
  }
  throw new Error(`Timeout registrasi ${label}: ${JSON.stringify(await registrationSnapshot(page))}`)
}

const mime = {
  '.html': 'text/html; charset=utf-8', '.js': 'text/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8', '.svg': 'image/svg+xml', '.png': 'image/png',
  '.woff2': 'font/woff2', '.webmanifest': 'application/manifest+json', '.ico': 'image/x-icon',
}

async function controllerVersion(page) {
  return await page.evaluate(async () => {
    if (!navigator.serviceWorker.controller) return 'uncontrolled'
    const response = await fetch('/__worker_version', { cache: 'no-store' })
    return await response.text()
  })
}

async function probeWorker(page, kind) {
  return await page.evaluate(async kind => {
    const registration = await navigator.serviceWorker.getRegistration()
    const worker = kind === 'waiting' ? registration?.waiting : registration?.active
    if (!worker) return ''
    return await new Promise((resolve, reject) => {
      const channel = new MessageChannel()
      const timer = setTimeout(() => reject(new Error('probe worker timeout')), 5000)
      channel.port1.onmessage = event => {
        clearTimeout(timer)
        resolve(event.data?.version ?? '')
      }
      worker.postMessage({ type: '__VERSION_PROBE' }, [channel.port2])
    })
  }, kind)
}

async function writeQueue(page, reconciled) {
  return await page.evaluate(async reconciled => {
    const db = await new Promise((resolve, reject) => {
      const request = indexedDB.open('flowcbt-pwa-lifecycle-test', 1)
      request.onupgradeneeded = () => request.result.createObjectStore('queue')
      request.onsuccess = () => resolve(request.result)
      request.onerror = () => reject(request.error)
    })
    await new Promise((resolve, reject) => {
      const tx = db.transaction('queue', 'readwrite')
      tx.objectStore('queue').put({ id: 'after-consent', reconciled }, 'after-consent')
      tx.oncomplete = resolve
      tx.onerror = () => reject(tx.error)
    })
    db.close()
    return reconciled
  }, reconciled)
}

async function readQueue(page) {
  return await page.evaluate(async () => {
    const db = await new Promise((resolve, reject) => {
      const request = indexedDB.open('flowcbt-pwa-lifecycle-test', 1)
      request.onsuccess = () => resolve(request.result)
      request.onerror = () => reject(request.error)
    })
    const value = await new Promise((resolve, reject) => {
      const tx = db.transaction('queue', 'readonly')
      const request = tx.objectStore('queue').get('after-consent')
      request.onsuccess = () => resolve(request.result)
      request.onerror = () => reject(request.error)
    })
    db.close()
    return value
  })
}

async function cacheText(page, cacheName, key) {
  return await page.evaluate(async ({ cacheName, key }) => {
    const cache = await caches.open(cacheName)
    const response = await cache.match(key)
    return response ? await response.text() : null
  }, { cacheName, key })
}

test('H4 worker produksi A→B aktif natural hanya setelah semua klien lama tutup', async t => {
  // Test selalu memakai worker hasil build terkini, bukan dist yang kedaluwarsa.
  await build({ root: frontendRoot, logLevel: 'silent' })
  const dist = join(frontendRoot, 'dist')
  const builtWorker = readFileSync(join(dist, 'sw.js'), 'utf8')
  const sourceFiles = ['src/sw.ts', 'src/lib/pwaRegister.ts', 'src/components/PWAUpdatePrompt.tsx']
    .map(file => readFileSync(join(frontendRoot, file), 'utf8'))
    .join('\n')
    .replace(/\/\*[\s\S]*?\*\//g, '')
    .replace(/\/\/.*$/gm, '')
  assert.equal(/self\s*\.\s*skipWaiting\s*\(/.test(sourceFiles), false)
  assert.equal(/clients\s*\.\s*claim\s*\(/.test(sourceFiles), false)
  assert.equal(/addEventListener\s*\(\s*['"]controllerchange['"]/.test(sourceFiles), false)
  assert.equal(/postMessage\s*\(/.test(sourceFiles), false, 'client produksi tidak boleh mengirim aktivasi paksa')
  assert.equal(/caches\s*\.\s*delete\s*\(/.test(sourceFiles), false, 'tidak ada purge Cache API legacy eksplisit')

  let workerVersion = 'A'
  const workerSource = version => `${builtWorker}\n;(() => {\n` +
    `const VERSION = ${JSON.stringify(version)};\n` +
    `self.addEventListener('message', event => {\n` +
    `  if (event.data?.type !== '__VERSION_PROBE') return;\n` +
    `  const reply = { type: '__VERSION', version: VERSION };\n` +
    `  if (event.ports?.[0]) event.ports[0].postMessage(reply);\n` +
    `  else event.source?.postMessage(reply);\n` +
    `});\n` +
    `self.addEventListener('fetch', event => {\n` +
    `  if (new URL(event.request.url).pathname !== '/__worker_version') return;\n` +
    `  event.respondWith(new Response(VERSION, { headers: { 'Content-Type': 'text/plain', 'Cache-Control': 'no-store' } }));\n` +
    `});\n` +
    `})();\n`

  const clientHtml = `<!doctype html><html><body><main>client</main><script>
    window.__controllerChanges = 0
    window.__sentinel = 'still-old-client'
    navigator.serviceWorker.addEventListener('controllerchange', () => { window.__controllerChanges += 1 })
  </script></body></html>`
  const server = createHttpServer((request, response) => {
    const url = new URL(request.url ?? '/', 'http://127.0.0.1')
    const pathname = decodeURIComponent(url.pathname)
    if (pathname === '/sw.js') {
      response.writeHead(200, {
        'Content-Type': 'text/javascript; charset=utf-8',
        'Cache-Control': 'no-store', 'Service-Worker-Allowed': '/',
      })
      response.end(workerSource(workerVersion))
      return
    }
    if (pathname === '/__worker_version') {
      response.writeHead(200, { 'Content-Type': 'text/plain', 'Cache-Control': 'no-store' })
      response.end('network')
      return
    }
    if (pathname.startsWith('/api/')) {
      response.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8', 'Cache-Control': 'no-store' })
      response.end(clientHtml)
      return
    }
    const relative = pathname === '/' ? 'index.html' : pathname.replace(/^\/+/, '')
    const file = resolve(dist, relative)
    if (!file.startsWith(resolve(dist) + sep) || !existsSync(file)) {
      response.writeHead(404); response.end('not found'); return
    }
    response.writeHead(200, { 'Content-Type': mime[extname(file)] ?? 'application/octet-stream' })
    response.end(readFileSync(file))
  })
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  const address = server.address()
  const base = `http://127.0.0.1:${typeof address === 'object' && address ? address.port : 0}`
  let browser
  t.after(async () => {
    if (browser) await browser.close()
    await new Promise(resolve => server.close(resolve))
  })
  browser = await chromium.launch({ headless: true })
  const context = await browser.newContext({ serviceWorkers: 'allow' })

  const left = await context.newPage()
  await left.goto(`${base}/api/setup`, { waitUntil: 'domcontentloaded' })
  await left.evaluate(async () => { await navigator.serviceWorker.register('/sw.js') })
  await waitForRegistration(left, state => state.active === 'activated', 'aktivasi A')
  assert.equal(await probeWorker(left, 'active'), 'A')
  assert.equal(await left.evaluate(() => Boolean(navigator.serviceWorker.controller)), false,
    'first install tidak boleh clients.claim pada setup page')

  // Navigasi setelah aktivasi membuat dua klien yang benar-benar dikontrol A.
  await left.goto(`${base}/api/client?id=A1`, { waitUntil: 'domcontentloaded' })
  const right = await context.newPage()
  await right.goto(`${base}/api/client?id=A2`, { waitUntil: 'domcontentloaded' })
  await Promise.all([
    left.waitForFunction(() => Boolean(navigator.serviceWorker.controller)),
    right.waitForFunction(() => Boolean(navigator.serviceWorker.controller)),
  ])
  assert.equal(await controllerVersion(left), 'A')
  assert.equal(await controllerVersion(right), 'A')

  const cacheNames = await left.evaluate(() => caches.keys())
  const precacheName = cacheNames.find(name => name.includes('workbox-precache'))
  assert.ok(precacheName, 'precache produksi harus ada')
  await left.evaluate(async precacheName => {
    const old = await caches.open(precacheName)
    await old.put('/__old_precache_marker__', new Response('old-precache'))
    const legacy = await caches.open('flowcbt-attempt-api-legacy')
    await legacy.put('/__legacy_marker__', new Response('keep-legacy'))
  }, precacheName)

  // Deploy B: byte worker berubah, tetapi tidak ada skipWaiting/claim.
  workerVersion = 'B'
  await left.evaluate(async () => {
    const registration = await navigator.serviceWorker.getRegistration()
    await registration.update()
  })
  await waitForRegistration(left, state => Boolean(state.waiting) && !state.installing, 'waiting B')
  assert.equal(await probeWorker(left, 'waiting'), 'B')
  assert.equal(await probeWorker(left, 'active'), 'A')

  // Simulasikan consent/client lama yang masih mengirim pesan legacy.
  await left.evaluate(async () => {
    const registration = await navigator.serviceWorker.getRegistration()
    registration.waiting?.postMessage({ type: 'SKIP_WAITING' })
  })
  await writeQueue(left, false)
  await delay(400)
  assert.equal(await controllerVersion(left), 'A')
  assert.equal(await controllerVersion(right), 'A')
  assert.equal(await probeWorker(left, 'waiting'), 'B')
  assert.equal(await cacheText(left, precacheName, '/__old_precache_marker__'), 'old-precache')
  assert.equal(await cacheText(left, 'flowcbt-attempt-api-legacy', '/__legacy_marker__'), 'keep-legacy')
  for (const page of [left, right]) {
    const state = await page.evaluate(() => ({
      sentinel: window.__sentinel, controllerChanges: window.__controllerChanges,
    }))
    assert.deepEqual(state, { sentinel: 'still-old-client', controllerChanges: 0 })
  }

  // Satu klien lama ditutup dengan queue belum reconciled: B tetap waiting.
  await left.close()
  await delay(400)
  assert.equal(await controllerVersion(right), 'A')
  assert.equal(await probeWorker(right, 'waiting'), 'B')
  assert.equal(await cacheText(right, precacheName, '/__old_precache_marker__'), 'old-precache')
  assert.deepEqual(await readQueue(right), { id: 'after-consent', reconciled: false })

  // Rekonsiliasi lalu tutup klien lama terakhir. Tidak ada reload/claim sebelumnya.
  await writeQueue(right, true)
  assert.equal(await controllerVersion(right), 'A')
  assert.equal(await right.evaluate(() => window.__sentinel), 'still-old-client')
  assert.equal(await right.evaluate(() => window.__controllerChanges), 0)
  await right.close()

  // Reopen bounded: klien yang masih kebetulan mendapat A ditutup lagi agar
  // aktivasi natural dapat selesai; tidak ada pemaksaan dari test.
  let next
  let nextVersion = ''
  for (let attempt = 0; attempt < 20; attempt += 1) {
    await delay(250)
    next = await context.newPage()
    await next.goto(`${base}/api/client?id=B${attempt}`, { waitUntil: 'domcontentloaded' })
    nextVersion = await controllerVersion(next)
    const waiting = await next.evaluate(async () => Boolean((await navigator.serviceWorker.getRegistration())?.waiting))
    if (nextVersion === 'B' && !waiting) break
    await next.close()
    next = undefined
  }
  assert.ok(next, 'worker B harus aktif natural setelah klien lama terakhir tutup')
  assert.equal(nextVersion, 'B')
  assert.equal(await probeWorker(next, 'active'), 'B')
  assert.equal(await probeWorker(next, 'waiting'), '')
  assert.equal(await cacheText(next, 'flowcbt-attempt-api-legacy', '/__legacy_marker__'), 'keep-legacy')
  assert.deepEqual(await readQueue(next), { id: 'after-consent', reconciled: true })
  await context.close()
})
