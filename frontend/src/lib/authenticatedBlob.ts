import {
  API_BASE,
  expireSession,
  getStaffTabBinding,
  isStaffTabBindingCurrent,
  refreshSession,
  responseError,
  type ApiError,
  type AuthScope,
  type StaffTabBinding,
} from './api'

export { ObjectUrlRegistry, revokeObjectUrls } from './objectUrl'

/** Hanya path internal; kredensial tidak boleh dikirim ke origin arbitrer. */
export function apiUrl(path: string): string {
  if (!path.startsWith('/') || path.startsWith('//') || /^https?:\/\//i.test(path)) {
    throw new Error('URL media/download harus berupa path internal.')
  }
  const base = API_BASE.replace(/\/+$/, '')
  const suffix = path === '/api/v1'
    ? ''
    : path.startsWith('/api/v1/')
      ? path.slice('/api/v1'.length)
      : path
  return `${base}${suffix}`
}

function superseded(): ApiError {
  return { status: 409, code: 'SESSION_SUPERSEDED', message: 'Sesi telah diganti oleh login yang lebih baru.' }
}

function definitiveStaffAuthError(error: unknown): boolean {
  const candidate = error as Partial<ApiError> | null
  const status = Number(candidate?.status ?? 0)
  if (!Number.isFinite(status) || status === 0 || status >= 500) return false
  if (status === 401 || status === 403) return true
  return ['REFRESH_REQUIRED', 'SESSION_EXPIRED', 'TOKEN_INVALID', 'TOKEN_REUSE_DETECTED']
    .includes(String(candidate?.code ?? ''))
}

type StudentCoordinator = typeof import('@/siswa/lib/session')
type StudentBinding = ReturnType<StudentCoordinator['getStudentTabBinding']>

async function requestParsed<T>(
  path: string,
  scope: AuthScope,
  init: RequestInit,
  parse: (response: Response) => Promise<T>,
): Promise<T> {
  const url = apiUrl(path)
  // Dynamic import menjaga coordinator/offline engine siswa di luar jalur inicial
  // staf. Fetch tetap langsung di helper ini agar FormData/blob tidak melalui
  // JSON.stringify milik api().
  const studentCoordinator: StudentCoordinator | null = scope === 'student'
    ? await import('@/siswa/lib/session')
    : null
  let studentBinding: StudentBinding | null = studentCoordinator?.getStudentTabBinding() ?? null
  const studentAuthNonce = studentBinding?.authNonce ?? ''
  let generation: StaffTabBinding | null = scope === 'staff' ? getStaffTabBinding() : null
  let token = studentBinding ? studentBinding.accessToken.trim() : generation?.accessToken.trim() ?? ''
  if (!token) {
    throw { status: 401, code: 'SESSION_EXPIRED', message: 'Sesi tidak tersedia.' } as ApiError
  }
  const isCurrent = () => {
    if (studentCoordinator && studentBinding) {
      return studentCoordinator.isStudentTabBindingCurrent(studentBinding)
    }
    return !generation || isStaffTabBindingCurrent(generation)
  }
  const doFetch = () => {
    const headers = new Headers(init.headers)
    headers.set('Authorization', `Bearer ${token}`)
    return fetch(url, {
      ...init,
      headers,
      credentials: init.credentials ?? 'same-origin',
    })
  }

  if (!isCurrent()) throw superseded()
  let response = await doFetch()
  if (!isCurrent()) throw superseded()
  if (response.status === 401) {
    if (init.signal?.aborted) throw await responseError(response)
    // Tepat satu refresh dan satu replay request; body harus replayable (FormData/file/string).
    const refreshGeneration = generation
    const refreshBinding = studentBinding
    try {
      if (studentCoordinator && refreshBinding) {
        token = await studentCoordinator.refreshStudentSession(refreshBinding)
        if (studentCoordinator.getStudentAuthNonce() !== studentAuthNonce) throw superseded()
        const refreshed = studentCoordinator.getStudentTabBinding()
        if (refreshed.account !== refreshBinding.account ||
          refreshed.generation !== refreshBinding.generation ||
          refreshed.accessToken !== token || refreshed.authNonce !== studentAuthNonce) throw superseded()
        // Refresh memutar access/refresh tanpa menaikkan generation. Binding
        // replay harus berpindah ke token baru pada account/generation yang sama.
        studentBinding = refreshed
      } else {
        token = await refreshSession(scope, refreshGeneration)
      }
    } catch (error) {
      if (!isCurrent()) throw superseded()
      if (studentCoordinator && refreshBinding) {
        const status = (error as ApiError)?.status ?? 0
        if (status === 401 || status === 403) {
          const applied = await studentCoordinator.expireStudentSession(refreshBinding, studentAuthNonce)
          if (!applied) throw superseded()
        }
      } else if (scope === 'staff' && refreshGeneration && definitiveStaffAuthError(error)) {
        // Hanya error autentikasi definitif yang membersihkan generation+akun
        // pemulai. Network/5xx/transient error mempertahankan credential untuk retry.
        await expireSession(scope, refreshGeneration)
      }
      throw error
    }
    if (scope === 'staff') {
      generation = getStaffTabBinding()
      if (generation.accessToken !== token) throw superseded()
    }
    if (!isCurrent()) throw superseded()
    response = await doFetch()
    if (!isCurrent()) throw superseded()
  }

  if (!response.ok) {
    const error = await responseError(response)
    if (!isCurrent()) throw superseded()
    if (response.status === 401 && scope === 'staff') {
      await expireSession(scope, generation)
    } else if (response.status === 401 && studentCoordinator && studentBinding) {
      // Retry 401 memakai binding token hasil refresh, bukan snapshot lama.
      const applied = await studentCoordinator.expireStudentSession(studentBinding, studentAuthNonce)
      if (!applied) throw superseded()
    }
    throw error
  }
  const result = await parse(response)
  if (!isCurrent()) throw superseded()
  return result
}

/** Authenticated blob dengan scope eksplisit dan satu refresh/retry pada 401. */
export function authenticatedBlob(path: string, scope: AuthScope, init: RequestInit = {}): Promise<Blob> {
  return requestParsed(path, scope, init, response => response.blob())
}

/** Varian JSON untuk upload FormData; memakai core request dan guard yang sama. */
export function authenticatedJson<T = unknown>(path: string, scope: AuthScope, init: RequestInit = {}): Promise<T> {
  return requestParsed(path, scope, init, async response => {
    if (response.status === 204) return undefined as T
    return await response.json() as T
  })
}
