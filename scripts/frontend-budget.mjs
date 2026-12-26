#!/usr/bin/env node
// Laporan anggaran bundel & precache frontend (Rencana 26 — EF-01/EF-03).
// Mengukur hasil build nyata di frontend/dist. Mode default hanya melaporkan
// (non-blocking); tambahkan --enforce untuk menjadikan ambang sebagai gate.
import fs from 'node:fs'
import path from 'node:path'
import zlib from 'node:zlib'
import { fileURLToPath } from 'node:url'

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const DIST = path.join(ROOT, 'frontend', 'dist')
const args = new Set(process.argv.slice(2))
const ENFORCE = args.has('--enforce')
const JSON_OUT = args.has('--json')

const KB = 1024
const BUDGETS = {
  entryJsGzip: 120 * KB,
  firstRouteJsGzip: 60 * KB,
  fontRaw: 100 * KB,
  // 620 KB: tambah klien ujian Android (device gate + readiness) di graf siswa.
  precacheRaw: 620 * KB,
}

function fail(message) {
  console.error(`frontend-budget: ${message}`)
  process.exit(2)
}

if (!fs.existsSync(DIST)) fail(`direktori build tidak ditemukan: ${DIST} (jalankan npm run build)`)

const rel = file => path.relative(DIST, file).split(path.sep).join('/')
const filePath = url => path.join(DIST, url.replace(/^\/+/, '').split(/[?#]/, 1)[0])
const read = url => fs.readFileSync(filePath(url))
const gzipSize = url => zlib.gzipSync(read(url), { level: 9 }).length
const rawSize = url => fs.statSync(filePath(url)).size

const indexHtml = fs.readFileSync(path.join(DIST, 'index.html'), 'utf8')
const entryAssets = new Set()
for (const match of indexHtml.matchAll(/(?:src|href)="\/?([^"]+\.(?:js|css))"/g)) {
  entryAssets.add(match[1].replace(/^\/+/, ''))
}
const entryJs = [...entryAssets].filter(u => u.endsWith('.js'))
const entryCss = [...entryAssets].filter(u => u.endsWith('.css'))
if (entryJs.length === 0) fail('tidak menemukan entry JS di frontend/dist/index.html')

const assetDir = path.join(DIST, 'assets')
const allAssets = fs.existsSync(assetDir)
  ? fs.readdirSync(assetDir).map(name => `assets/${name}`)
  : []
const routeJs = allAssets.filter(u => u.endsWith('.js') && !entryJs.includes(u))
const fonts = allAssets.filter(u => /\.woff2?$/i.test(u))

// Daftar precache diambil dari sw.js hasil workbox (injectManifest).
let precacheUrls = []
const swPath = path.join(DIST, 'sw.js')
if (fs.existsSync(swPath)) {
  const sw = fs.readFileSync(swPath, 'utf8')
  const urls = new Set()
  for (const match of sw.matchAll(/"url":"([^"]+)"/g)) {
    const url = match[1].replace(/^\/+/, '')
    if (fs.existsSync(filePath(url))) urls.add(url)
  }
  precacheUrls = [...urls]
}

const sum = (items, fn) => items.reduce((total, item) => total + fn(item), 0)
const fmt = bytes => `${(bytes / KB).toFixed(1)} KB`

const metrics = {
  entryJsGzip: sum(entryJs, gzipSize),
  entryCssGzip: sum(entryCss, gzipSize),
  firstRouteJsGzip: routeJs.length ? Math.max(...routeJs.map(gzipSize)) : 0,
  routeJsCount: routeJs.length,
  fontRaw: sum(fonts, rawSize),
  fontFiles: fonts.map(rel),
  precacheRaw: sum(precacheUrls, rawSize),
  precacheCount: precacheUrls.length,
  precacheUrls,
}

const checks = [
  { key: 'entryJsGzip', label: 'JS entri awal (gzip)', actual: metrics.entryJsGzip, budget: BUDGETS.entryJsGzip },
  { key: 'firstRouteJsGzip', label: 'JS rute pertama terbesar (gzip)', actual: metrics.firstRouteJsGzip, budget: BUDGETS.firstRouteJsGzip },
  { key: 'fontRaw', label: 'Font terunduh pertama (woff2)', actual: metrics.fontRaw, budget: BUDGETS.fontRaw },
  { key: 'precacheRaw', label: 'Precache siswa', actual: metrics.precacheRaw, budget: BUDGETS.precacheRaw },
]
for (const check of checks) check.status = check.actual <= check.budget ? 'PASS' : 'OVER'

const report = { generatedAt: new Date().toISOString(), enforce: ENFORCE, budgets: BUDGETS, metrics, checks }

if (JSON_OUT) {
  console.log(JSON.stringify(report, null, 2))
} else {
  console.log('Nilayku — Laporan Anggaran Frontend (EF-01/EF-03)')
  console.log(`Entry JS: ${entryJs.join(', ')}`)
  console.log(`Entry CSS: ${entryCss.join(', ') || '—'} (${fmt(metrics.entryCssGzip)} gzip)`)
  console.log(`Font: ${fonts.length} berkas (${fmt(metrics.fontRaw)})`)
  console.log(`Precache: ${metrics.precacheCount} entri (${fmt(metrics.precacheRaw)})`)
  console.log('')
  for (const check of checks) {
    console.log(`[${check.status}] ${check.label}: ${fmt(check.actual)} / anggaran ${fmt(check.budget)}`)
  }
  if (!ENFORCE) {
    console.log('')
    console.log('Catatan: mode laporan (belum memblokir). Jalankan dengan --enforce setelah baseline stabil.')
  }
}

const over = checks.filter(check => check.status === 'OVER')
if (ENFORCE && over.length > 0) {
  console.error(`Anggaran terlampaui: ${over.map(c => c.label).join(', ')}`)
  process.exit(1)
}
