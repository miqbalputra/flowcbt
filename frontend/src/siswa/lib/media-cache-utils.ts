/** Pure student media cache rules; no browser/API imports so Node can test them. */
import type { FetchedQuestion } from '../types'

export const STUDENT_MEDIA_LIMITS = {
  maxEntries: 40,
  maxTotalBytes: 12 * 1024 * 1024,
  maxEntryBytes: 2 * 1024 * 1024,
} as const

const INTERNAL_PREFIX = '/api/v1/media/'
const SUPPORTED_MIME = new Set(['image/png', 'image/jpeg', 'image/gif', 'image/webp'])

export function isSupportedStudentMediaMime(value: unknown): boolean {
  return SUPPORTED_MIME.has(String(value ?? '').split(';', 1)[0].trim().toLowerCase())
}

export function normalizeStudentMediaMime(value: unknown): string {
  return String(value ?? '').split(';', 1)[0].trim().toLowerCase()
}

function decodeAttribute(value: string): string {
  return value.replace(/&(?:amp|quot|apos|lt|gt|#39);/gi, entity => ({
    '&amp;': '&', '&quot;': '"', '&apos;': "'", '&lt;': '<', '&gt;': '>', '&#39;': "'",
  }[entity.toLowerCase()] ?? entity))
}

/** Only same-origin internal media is authenticated/cached. Data raster images
 * need no request and external URLs are never credentials-bearing cache keys. */
export function normalizeStudentMediaPath(value: unknown): string {
  const path = decodeAttribute(String(value ?? '')).trim().replace(/[\u0000-\u0020\u007f]/g, '')
  return path.startsWith(INTERNAL_PREFIX) && !path.includes('\\') && !path.includes('..') ? path : ''
}

export function studentMediaRequestPath(value: unknown): string {
  const path = normalizeStudentMediaPath(value)
  if (!path) throw new Error('Path media siswa tidak valid.')
  return path.startsWith('/api/v1/') ? path.slice('/api/v1'.length) : path
}

/** JSON tuple avoids delimiter collisions and includes every partition dimension. */
export function studentMediaCacheKey(accountId: string, path: string, mime: string): string {
  const normalizedPath = normalizeStudentMediaPath(path)
  const normalizedMime = normalizeStudentMediaMime(mime)
  if (!accountId || !normalizedPath || !isSupportedStudentMediaMime(normalizedMime)) {
    throw new Error('Key cache media memerlukan account, path internal, dan MIME gambar valid.')
  }
  return JSON.stringify([accountId, normalizedPath, normalizedMime])
}

export function collectStudentMediaPaths(...htmlValues: Array<string | null | undefined>): string[] {
  const paths = new Set<string>()
  for (const html of htmlValues) {
    if (!html) continue
    const pattern = /<img\b[^>]*?\bsrc\s*=\s*["']([^"']+)["'][^>]*>/gi
    let match: RegExpExecArray | null
    while ((match = pattern.exec(String(html)))) {
      const path = normalizeStudentMediaPath(match[1])
      if (path) paths.add(path)
    }
  }
  return [...paths]
}

export function collectQuestionMediaPaths(questions: FetchedQuestion[]): string[] {
  const paths = new Set<string>()
  for (const question of questions) {
    const stimulus = typeof question.stimulus === 'string'
      ? question.stimulus : question.stimulus?.content
    const values = [
      question.body,
      stimulus,
      ...(question.options ?? []).map(option => option.text),
      ...(question.left ?? []).map(option => option.text),
      ...(question.right ?? []).map(option => option.text),
    ]
    for (const path of collectStudentMediaPaths(...values)) paths.add(path)
  }
  return [...paths]
}

export interface MediaCacheEntrySize {
  key: string
  size: number
  last_accessed: number
}

/** LRU eviction with the newly written entry protected until older entries have
 * been considered. Limits are hard upper bounds, not best-effort targets. */
export function planMediaCacheEviction(
  entries: MediaCacheEntrySize[],
  limits = STUDENT_MEDIA_LIMITS,
  protectKey = '',
): string[] {
  const ordered = [...entries].sort((a, b) => {
    if (a.key === protectKey) return 1
    if (b.key === protectKey) return -1
    return a.last_accessed - b.last_accessed || a.key.localeCompare(b.key)
  })
  let count = ordered.length
  let bytes = ordered.reduce((total, entry) => total + Math.max(0, entry.size), 0)
  const evict: string[] = []
  for (const entry of ordered) {
    if (count <= limits.maxEntries && bytes <= limits.maxTotalBytes) break
    evict.push(entry.key)
    count -= 1
    bytes -= Math.max(0, entry.size)
  }
  return evict
}
