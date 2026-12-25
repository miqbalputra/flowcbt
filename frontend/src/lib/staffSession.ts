import type { QueryClient } from '@tanstack/react-query'

export type StaffGenerationSnapshot = {
  generation: number
  accountId: string
}

type StaffSessionStorage = Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>
type StoredStaffSession = StaffGenerationSnapshot & { version: 1 }

export const STAFF_SESSION_STORAGE_KEY = 'flowcbt.staff.session.v1'
export const STAFF_SESSION_LOCK_NAME = 'flowcbt-staff-session'

function browserStorage(): StaffSessionStorage | null {
  try { return typeof localStorage === 'undefined' ? null : localStorage } catch { return null }
}

function validSnapshot(value: unknown): value is StoredStaffSession {
  if (!value || typeof value !== 'object') return false
  const candidate = value as Record<string, unknown>
  return candidate.version === 1 &&
    typeof candidate.generation === 'number' && Number.isSafeInteger(candidate.generation) && candidate.generation >= 0 &&
    typeof candidate.accountId === 'string'
}

/**
 * Generation lintas tab untuk menolak cleanup/respons refresh dari sesi lama.
 * localStorage dibaca ulang pada setiap capture/current/isCurrent; memori hanya
 * fallback ketika storage diblokir atau untuk test Node tanpa browser storage.
 * Semua advance yang mengubah kredensial harus dijalankan di dalam
 * withStaffSessionLock agar read-modify-write tidak saling menimpa antar tab.
 */
export class SessionGeneration {
  private generation = 0
  private accountId = ''
  private memoryOnly = false
  private readonly storage?: StaffSessionStorage | null

  constructor(storage?: StaffSessionStorage | null) {
    this.storage = storage
  }

  private store(): StaffSessionStorage | null {
    return this.storage === undefined ? browserStorage() : this.storage
  }

  private parse(raw: string): StaffGenerationSnapshot | null {
    const parsed = JSON.parse(raw) as unknown
    if (!validSnapshot(parsed)) throw new Error('Invalid staff session generation')
    return { generation: parsed.generation, accountId: parsed.accountId }
  }

  private readStored(): StaffGenerationSnapshot | null {
    const store = this.store()
    if (!store || this.memoryOnly) return null
    try {
      const raw = store.getItem(STAFF_SESSION_STORAGE_KEY)
      return raw ? this.parse(raw) : null
    } catch {
      // Record korup/storage yang berubah menjadi blocked tidak boleh membuat
      // snapshot lama tiba-tiba menjadi current kembali.
      this.memoryOnly = true
      return null
    }
  }

  private persist(snapshot: StaffGenerationSnapshot): void {
    this.generation = snapshot.generation
    this.accountId = snapshot.accountId
    const store = this.store()
    if (!store) return
    try {
      const stored: StoredStaffSession = { version: 1, ...snapshot }
      store.setItem(STAFF_SESSION_STORAGE_KEY, JSON.stringify(stored))
      const raw = store.getItem(STAFF_SESSION_STORAGE_KEY)
      const verified = raw ? this.parse(raw) : null
      this.memoryOnly = !verified || verified.generation !== snapshot.generation || verified.accountId !== snapshot.accountId
    } catch {
      // Kredensial juga tidak dapat dibagikan antar tab bila storage diblokir.
      // Memori mempertahankan guard tab ini; Web Locks tetap dipakai bila ada.
      this.memoryOnly = true
    }
  }

  /** Snapshot status persisten aktual, tanpa mengeklaim akun dari token lama. */
  current(): StaffGenerationSnapshot {
    const stored = this.readStored()
    if (stored) {
      this.generation = stored.generation
      this.accountId = stored.accountId
    }
    return { generation: this.generation, accountId: this.accountId }
  }

  capture(accountId: string): StaffGenerationSnapshot {
    const normalized = accountId.trim()
    const current = this.current()
    // Inisialisasi token legacy saat modul dimuat. Capture token dari akun lain
    // tetap menghasilkan snapshot yang tidak current, bukan mengaktifkannya lagi.
    if (current.generation === 0 && !current.accountId && normalized) {
      const initial = { generation: 0, accountId: normalized }
      this.persist(initial)
      return { ...initial }
    }
    return { generation: current.generation, accountId: normalized }
  }

  advance(accountId = ''): StaffGenerationSnapshot {
    const current = this.current()
    const next = { generation: current.generation + 1, accountId: accountId.trim() }
    this.persist(next)
    return { ...next }
  }

  isCurrent(snapshot: StaffGenerationSnapshot | null | undefined): boolean {
    if (!snapshot) return false
    const current = this.current()
    return snapshot.generation === current.generation && snapshot.accountId === current.accountId
  }
}

export const staffSessionGeneration = new SessionGeneration()

let fallbackLockTail: Promise<void> = Promise.resolve()

/**
 * Serialisasi refresh/login/logout staf lintas tab. Siswa tidak melewati lock
 * ini. Browser tanpa Web Locks fail-closed; fallback promise hanya untuk SSR/Node
 * test satu tab dan tidak pernah diklaim sebagai koordinasi lintas tab.
 */
export async function withStaffSessionLock<T>(callback: () => T | Promise<T>): Promise<T> {
  const locks = typeof navigator === 'undefined'
    ? undefined
    : (navigator as Navigator & { locks?: LockManager }).locks
  if (locks?.request) {
    return await locks.request(STAFF_SESSION_LOCK_NAME, { mode: 'exclusive' }, async () => await callback())
  }
  if (typeof window !== 'undefined') {
    throw {
      status: 500,
      code: 'WEB_LOCKS_REQUIRED',
      message: 'Peramban tidak menyediakan Web Locks. Login/refresh/logout staf dihentikan agar cookie lintas tab tidak tertukar.',
    }
  }

  // Fallback hanya untuk SSR/Node test satu tab; browser tidak pernah diam-diam
  // menurunkan proteksi cookie ke promise lokal.
  let release = () => {}
  const previous = fallbackLockTail
  fallbackLockTail = new Promise<void>(resolve => { release = resolve })
  await previous
  try {
    return await callback()
  } finally {
    release()
  }
}

/** Cancel kerja lama dan buang cache lintas akun; tidak menyentuh token/IndexedDB siswa. */
export async function clearStaffQueryCache(queryClient: QueryClient): Promise<void> {
  await queryClient.cancelQueries()
  queryClient.removeQueries({ queryKey: ['auth', 'me'] })
  queryClient.clear()
  const remaining = queryClient.getQueryCache().getAll()
  if (remaining.length) throw new Error('Query cache staf masih tersisa setelah cleanup.')
}
