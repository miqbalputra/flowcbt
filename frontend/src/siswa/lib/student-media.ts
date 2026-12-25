/** Authenticated, account-partitioned rich media for student RichContent.
 * Requests/refresh deliberately go through session.ts studentRequest, never the
 * generic staff/shared refreshSession used by authenticatedBlob's default.
 */
import type { RichMediaLoader } from '@/components/richContentMedia'
import type { FetchedQuestion } from '../types'
import {
  getStudentMediaCache, putStudentMediaCache,
} from '../db'
import { getStudentSessionSnapshot, studentRequest } from './session'
import {
  collectQuestionMediaPaths, isSupportedStudentMediaMime, normalizeStudentMediaMime,
  normalizeStudentMediaPath, studentMediaCacheKey, studentMediaRequestPath,
  STUDENT_MEDIA_LIMITS,
} from './media-cache-utils'

function abortError(): Error {
  return new DOMException('Media request dibatalkan.', 'AbortError')
}

function assertSameAccountGeneration(binding: ReturnType<typeof getStudentSessionSnapshot>): void {
  const current = getStudentSessionSnapshot()
  if (current.scope !== binding.scope || current.account !== binding.account ||
    current.generation !== binding.generation) {
    throw { status: 409, code: 'STALE_SESSION', message: 'Respons media siswa stale diabaikan.' }
  }
}

async function loadStudentMedia(src: string, signal: AbortSignal): Promise<Blob> {
  const path = normalizeStudentMediaPath(src)
  if (!path) throw new Error('Hanya path media internal siswa yang didukung.')
  const binding = getStudentSessionSnapshot()
  if (!binding.account) throw new Error('Sesi akun siswa tidak tersedia untuk media.')
  if (signal.aborted) throw abortError()

  const cached = await getStudentMediaCache(binding.account, path)
  assertSameAccountGeneration(binding)
  if (cached) return cached.blob
  if (typeof navigator !== 'undefined' && !navigator.onLine) {
    throw new Error('Gambar belum tersedia di cache offline.')
  }

  const response = await studentRequest<Response>(studentMediaRequestPath(path), {
    scope: 'student',
    raw: true,
    signal,
    headers: { Accept: 'image/*' },
  })
  const blob = await response.blob()
  if (signal.aborted) throw abortError()
  // Token rotation within the same account/generation is valid; account or
  // generation changes are not. studentRequest separately validates both tokens.
  assertSameAccountGeneration(binding)
  const mime = normalizeStudentMediaMime(blob.type)
  if (!isSupportedStudentMediaMime(mime)) {
    throw new Error('Respons media bukan format gambar yang didukung.')
  }
  if (blob.size > STUDENT_MEDIA_LIMITS.maxEntryBytes) {
    throw new Error(`Gambar melebihi batas cache ${STUDENT_MEDIA_LIMITS.maxEntryBytes} byte.`)
  }
  const now = Date.now()
  await putStudentMediaCache({
    key: studentMediaCacheKey(binding.account, path, mime),
    account_id: binding.account,
    path,
    mime,
    blob,
    size: blob.size,
    created_at: now,
    last_accessed: now,
  })
  assertSameAccountGeneration(binding)
  return blob
}

/** Stable loader identity for RichContent's effect dependencies. */
export const studentMediaLoader: RichMediaLoader = async (src, context) => {
  if (context.scope !== 'student') throw new Error('Loader media siswa menerima scope yang salah.')
  return loadStudentMedia(src, context.signal)
}

export interface StudentMediaPreloadReport {
  total: number
  loaded: number
  failed: number
}

/** Best-effort bounded-concurrency preload while the package is online. Every
 * success is already durably cached; failures remain visible as placeholders
 * when RichContent later encounters an offline cache miss. */
export async function preloadStudentMedia(questions: FetchedQuestion[]): Promise<StudentMediaPreloadReport> {
  const paths = collectQuestionMediaPaths(questions)
  const report = { total: paths.length, loaded: 0, failed: 0 }
  if (!paths.length || (typeof navigator !== 'undefined' && !navigator.onLine)) return report
  let cursor = 0
  const worker = async () => {
    while (cursor < paths.length) {
      const path = paths[cursor++]
      const controller = new AbortController()
      try {
        await loadStudentMedia(path, controller.signal)
        report.loaded += 1
      } catch {
        report.failed += 1
      }
    }
  }
  await Promise.all(Array.from({ length: Math.min(4, paths.length) }, () => worker()))
  return report
}
