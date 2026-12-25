// Upload/download memakai core authenticated request yang sama dengan rich media.
import {
  apiUrl,
  authenticatedBlob,
  authenticatedJson,
  ObjectUrlRegistry,
} from './authenticatedBlob'
import type { AuthScope } from './api'

export { apiUrl }

/** POST FormData; scope default staff hanya untuk kompatibilitas caller guru lama. */
export async function uploadFile(
  path: string,
  file: File,
  fields?: Record<string, string>,
  scope: AuthScope = 'staff',
): Promise<Record<string, any>> {
  const body = new FormData()
  body.append('file', file)
  if (fields) for (const [key, value] of Object.entries(fields)) body.append(key, value)
  return authenticatedJson<Record<string, any>>(path, scope, { method: 'POST', body })
}

/** Unduh blob ber-Authorization dan revoke object URL setelah click diproses. */
export async function downloadFile(
  path: string,
  filename: string,
  scope: AuthScope = 'staff',
): Promise<void> {
  const blob = await authenticatedBlob(path, scope)
  const urls = new ObjectUrlRegistry()
  const url = urls.open(blob)
  const anchor = document.createElement('a')
  try {
    anchor.href = url
    anchor.download = filename
    document.body.appendChild(anchor)
    anchor.click()
  } finally {
    anchor.remove()
    setTimeout(() => urls.clear(), 0)
  }
}
