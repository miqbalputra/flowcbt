import test from 'node:test'
import assert from 'node:assert/strict'
import {
  collectOfflinePrecacheFiles,
  filterOfflinePrecacheEntries,
  normalizePrecacheFile,
} from './offlinePrecache.ts'

function chunk(fileName, name, { imports = [], dynamicImports = [], isEntry = false } = {}) {
  return { type: 'chunk', fileName, name, imports, dynamicImports, isEntry }
}

function graph() {
  const chunks = [
    chunk('assets/index-entry.js', 'index', {
      imports: ['assets/static-shared.js'],
      dynamicImports: ['assets/SiswaRoutes-student.js', 'assets/login-staff.js'],
      isEntry: true,
    }),
    chunk('assets/static-shared.js', 'static-shared'),
    chunk('assets/SiswaRoutes-student.js', 'SiswaRoutes', {
      imports: ['assets/index-entry.js', 'assets/sanitize-shared.js', 'assets/ui-shared.js'],
      dynamicImports: ['assets/Attempt-student.js'],
    }),
    chunk('assets/sanitize-shared.js', 'sanitize'),
    chunk('assets/ui-shared.js', 'ui', { imports: ['assets/index-entry.js'] }),
    chunk('assets/Attempt-student.js', 'Attempt', { imports: ['assets/offline-db-student.js'] }),
    chunk('assets/offline-db-student.js', 'offline-db'),
    chunk('assets/RichContent-shared.js', 'RichContent', {
      imports: ['assets/index-entry.js', 'assets/sanitize-shared.js'],
    }),
    chunk('assets/login-staff.js', 'login', { imports: ['assets/index-entry.js', 'assets/shell-staff.js'] }),
    chunk('assets/shell-staff.js', 'shell'),
  ]
  return Object.fromEntries(chunks.map(item => [item.fileName, item]))
}

test('graf offline mengikuti dependency siswa dan dynamic route siswa, bukan route staf entry', () => {
  const files = collectOfflinePrecacheFiles(graph())
  assert.deepEqual([...files].sort(), [
    'assets/Attempt-student.js',
    'assets/RichContent-shared.js',
    'assets/SiswaRoutes-student.js',
    'assets/index-entry.js',
    'assets/offline-db-student.js',
    'assets/sanitize-shared.js',
    'assets/static-shared.js',
    'assets/ui-shared.js',
  ])
  assert.equal(files.has('assets/login-staff.js'), false)
  assert.equal(files.has('assets/shell-staff.js'), false)
})

test('seluruh lazy page siswa dan dependency mereka masuk graf precache', () => {
  const bundle = graph()
  const pages = ['Login', 'Guest', 'Dashboard', 'Start', 'Attempt', 'Review', 'Done', 'History']
  bundle['assets/SiswaRoutes-student.js'].dynamicImports = pages.map(name => `assets/${name}-student.js`)
  for (const name of pages.filter(name => name !== 'Attempt')) {
    bundle[`assets/${name}-student.js`] = chunk(`assets/${name}-student.js`, name, {
      imports: ['assets/ui-shared.js'],
    })
  }
  const files = collectOfflinePrecacheFiles(bundle)
  for (const name of pages) assert.equal(files.has(`assets/${name}-student.js`), true, name)
  assert.equal(files.has('assets/login-staff.js'), false)
  assert.equal(files.has('assets/shell-staff.js'), false)
})

test('cycle dependency tidak menyebabkan rekursi tak berakhir', () => {
  const bundle = graph()
  bundle['assets/sanitize-shared.js'].imports = ['assets/ui-shared.js']
  bundle['assets/ui-shared.js'].imports.push('assets/sanitize-shared.js')
  assert.doesNotThrow(() => collectOfflinePrecacheFiles(bundle))
})

test('entry atau SiswaRoutes hilang menghentikan build daripada merusak offline diam-diam', () => {
  const noStudent = graph()
  delete noStudent['assets/SiswaRoutes-student.js']
  assert.throws(() => collectOfflinePrecacheFiles(noStudent), /SiswaRoutes/)
  const noEntry = graph()
  delete noEntry['assets/index-entry.js']
  assert.throws(() => collectOfflinePrecacheFiles(noEntry), /entry|dependency/)
})

test('filter hanya membuang JS staf dan menormalkan URL manifest', () => {
  const allowed = new Set(['assets/index-entry.js', 'assets/SiswaRoutes-student.js'])
  const entries = [
    { url: 'assets/index-entry.js' },
    { url: '/assets/SiswaRoutes-student.js' },
    { url: './assets/login-staff.js' },
    { url: 'assets/index-staff.css' },
    { url: 'assets/font.woff2' },
    { url: 'index.html' },
  ]
  assert.deepEqual(filterOfflinePrecacheEntries(entries, allowed).map(entry => entry.url), [
    'assets/index-entry.js',
    '/assets/SiswaRoutes-student.js',
    'assets/index-staff.css',
    'assets/font.woff2',
    'index.html',
  ])
  assert.equal(filterOfflinePrecacheEntries(entries, undefined).length, entries.length)
  assert.equal(normalizePrecacheFile('/assets/index.js?rev=1'), 'assets/index.js')
})

test('subset font non-Latin dibuang dari precache, font Latin dipertahankan', () => {
  const entries = [
    { url: 'assets/inter-latin-wght-normal-abc.woff2' },
    { url: 'assets/jetbrains-mono-latin-wght-normal-def.woff2' },
    { url: 'assets/inter-cyrillic-wght-normal-ghi.woff2' },
    { url: 'assets/inter-greek-ext-wght-normal-jkl.woff2' },
    { url: 'assets/jetbrains-mono-vietnamese-wght-normal-mno.woff2' },
  ]
  assert.deepEqual(filterOfflinePrecacheEntries(entries, new Set()).map(entry => entry.url), [
    'assets/inter-latin-wght-normal-abc.woff2',
    'assets/jetbrains-mono-latin-wght-normal-def.woff2',
  ])
})

test('duplikat URL+revision dihapus tanpa menggabungkan revisi berbeda', () => {
  const entries = [
    { url: 'pwa-192.png', revision: 'abc' },
    { url: 'pwa-192.png', revision: 'abc' },
    { url: 'pwa-192.png', revision: 'def' },
  ]
  assert.deepEqual(filterOfflinePrecacheEntries(entries, new Set()), entries.filter((_, index) => index !== 1))
})
