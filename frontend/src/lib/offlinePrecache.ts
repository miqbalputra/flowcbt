import type { OutputBundle, OutputChunk } from 'rollup'

const SHARED_OFFLINE_CHUNKS = ['RichContent', 'sanitize']

export function normalizePrecacheFile(url: string): string {
  return url.split(/[?#]/, 1)[0].replace(/^(?:\.\/|\/)+/, '')
}

/**
 * Allowlist JS untuk offline siswa. Dynamic import milik entry sengaja tidak
 * ditelusuri karena itu berisi seluruh route staf; dynamic import di graf siswa
 * tetap diikutkan agar lazy route siswa masa depan tidak putus saat offline.
 */
export function collectOfflinePrecacheFiles(bundle: OutputBundle): Set<string> {
  const chunks = Object.values(bundle).filter((output): output is OutputChunk => output.type === 'chunk')
  const byFile = new Map(chunks.map(chunk => [normalizePrecacheFile(chunk.fileName), chunk]))
  const entry = chunks.find(chunk => chunk.isEntry && chunk.name === 'index') ?? chunks.find(chunk => chunk.isEntry)
  const student = chunks.find(chunk => chunk.name === 'SiswaRoutes')
  if (!entry) throw new Error('Precache offline: entry chunk index tidak ditemukan')
  if (!student) throw new Error('Precache offline: chunk SiswaRoutes tidak ditemukan; offline siswa akan rusak')

  const entryFile = normalizePrecacheFile(entry.fileName)
  const files = new Set<string>()
  const traversed = new Map<string, boolean>()

  function visit(fileName: string, includeDynamic: boolean): void {
    const file = normalizePrecacheFile(fileName)
    const chunk = byFile.get(file)
    if (!chunk) throw new Error(`Precache offline: dependency chunk ${file} tidak ditemukan`)
    // Entry tidak pernah menelusuri dynamicImports: itu justru daftar route staf.
    const dynamic = includeDynamic && file !== entryFile
    const previous = traversed.get(file)
    if (previous === true || (previous === false && !dynamic)) return
    traversed.set(file, dynamic)
    files.add(file)
    for (const dependency of chunk.imports) visit(dependency, dynamic)
    if (dynamic) for (const dependency of chunk.dynamicImports) visit(dependency, true)
  }

  visit(entry.fileName, false)
  visit(student.fileName, true)
  // Komponen/shared ini memang ditujukan juga untuk integrasi siswa offline.
  for (const name of SHARED_OFFLINE_CHUNKS) {
    const chunk = chunks.find(candidate => candidate.name === name)
    if (chunk) visit(chunk.fileName, true)
  }
  return files
}

/// Subset font non-Latin tidak diperlukan untuk bahasa Indonesia dan tidak
/// boleh ikut precache offline (Rencana 26 — EF-03).
const NON_LATIN_FONT = /(?:inter|jetbrains-mono)-(?:cyrillic|greek|vietnamese)[^/]*\.woff2?$/i

/** Non-JS (HTML/CSS/font Latin/icon/manifest) tetap diprecache; hanya JS staf
 *  dan subset font non-Latin yang difilter. */
export function filterOfflinePrecacheEntries<T extends { url: string; revision?: string | null }>(
  entries: T[],
  allowedJavaScript: Set<string> | undefined,
): T[] {
  // Fail-safe di luar build: jangan mengurangi precache tanpa graf aktual.
  if (!allowedJavaScript) return entries
  const seen = new Set<string>()
  return entries.filter(entry => {
    const file = normalizePrecacheFile(entry.url)
    if (/\.m?js$/i.test(file) && !allowedJavaScript.has(file)) return false
    if (NON_LATIN_FONT.test(file)) return false
    // vite-plugin-pwa dapat menambahkan ikon/manifest yang sudah masuk glob.
    // Dedupe hanya bila URL+revision identik; varian revisi tetap dipertahankan.
    const key = JSON.stringify([entry.url, entry.revision ?? null])
    if (seen.has(key)) return false
    seen.add(key)
    return true
  })
}
