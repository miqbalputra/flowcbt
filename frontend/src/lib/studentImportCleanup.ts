export const STUDENT_IMPORT_STORAGE_PREFIX = 'flowcbt.student-import.v1.'

type ImportStorage = Pick<Storage, 'length' | 'key' | 'getItem' | 'removeItem'>

/** Hapus draft/kartu login staf saat sesi berakhir; jangan sentuh storage siswa offline.
 * Kegagalan/remove yang tidak ter-verifikasi dilempar agar explicit shared-device
 * logout tidak mengklaim applied=true. */
export function clearStudentImportDrafts(storage?: ImportStorage): void {
  const target = storage ?? (typeof window === 'undefined' ? undefined : window.sessionStorage)
  if (!target) {
    if (typeof window !== 'undefined') throw new Error('Session storage draft import tidak tersedia.')
    return
  }
  const keys: string[] = []
  for (let index = 0; index < target.length; index += 1) {
    const key = target.key(index)
    if (key?.startsWith(STUDENT_IMPORT_STORAGE_PREFIX)) keys.push(key)
  }
  for (const key of keys) target.removeItem(key)
  const remaining = keys.filter(key => target.getItem(key) !== null)
  if (remaining.length) throw new Error('Draft import staf masih tersisa setelah cleanup.')
}
