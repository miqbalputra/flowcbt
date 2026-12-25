import { STUDENT_IMPORT_STORAGE_PREFIX } from '../lib/studentImportCleanup.ts'
import { createUUIDv4 } from '../lib/uuid.ts'

export type StudentImportStep = 'upload' | 'preview' | 'done'
export type StudentImportCommitRow = {
  name: string
  gender: string
  class_name: string
  nis: string
}
export type StudentImportLogin = { username: string; temp_pass: string }
export type StudentImportPreview = {
  rows: Record<string, any>[]
  summary?: Record<string, any>
}
export type StudentImportDraft = {
  version: 1
  owner: string
  key: string
  step: 'preview' | 'done'
  preview: StudentImportPreview
  /** Payload persis yang pertama dikirim; dipakai lagi saat retry/reload. */
  commitRows: StudentImportCommitRow[] | null
  createdLogins: StudentImportLogin[]
  created: number
  skipped: number
}
export type StudentImportDraftInput = Omit<StudentImportDraft, 'version' | 'owner'>
export type StudentImportCommitResult = {
  created: number
  skipped: number
  logins: StudentImportLogin[]
}

export type StudentImportStorage = Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>

export function getStudentImportStorage(): StudentImportStorage | undefined {
  try { return typeof window === 'undefined' ? undefined : window.sessionStorage } catch { return undefined }
}

const isRecord = (value: unknown): value is Record<string, any> =>
  Boolean(value) && typeof value === 'object' && !Array.isArray(value)
const nonNegativeInt = (value: unknown): value is number =>
  typeof value === 'number' && Number.isSafeInteger(value) && value >= 0
const responseCount = (value: unknown, fallback: number): number => {
  if (value === undefined) return fallback
  if (typeof value === 'number') return value
  if (typeof value === 'string' && value.trim()) return Number(value)
  return Number.NaN
}

export class StudentImportResponseError extends Error {
  readonly code = 'IMPORT_RESPONSE_INCOMPLETE'

  constructor() {
    super('Respons import tidak lengkap. Tekan Replay lagi dengan key yang sama; jangan unggah file baru.')
    this.name = 'StudentImportResponseError'
  }
}

export function studentImportStorageKey(owner: string): string {
  return `${STUDENT_IMPORT_STORAGE_PREFIX}${encodeURIComponent(owner)}`
}

/** Key untuk import BARU selalu UUID v4. Draft legacy tetap bisa di-replay. */
export function createStudentImportKey(): string {
  return createUUIDv4('import baru')
}

function normalizeDraft(value: unknown): StudentImportDraft | null {
  // Key legacy tetap diterima di sini khusus untuk replay draft yang sudah ada;
  // createStudentImportKey di atas menjamin semua import baru memakai UUID v4.
  if (!isRecord(value) || value.version !== 1 || typeof value.owner !== 'string' || !value.owner ||
      typeof value.key !== 'string' || !/^[\x21-\x7e]{1,200}$/.test(value.key) ||
      (value.step !== 'preview' && value.step !== 'done') || !isRecord(value.preview) ||
      !Array.isArray(value.preview.rows) || value.preview.rows.length > 1000 ||
      !value.preview.rows.every(isRecord) ||
      (value.preview.summary !== undefined && !isRecord(value.preview.summary)) ||
      !(value.commitRows === null || Array.isArray(value.commitRows)) ||
      (Array.isArray(value.commitRows) && value.commitRows.length > 1000) ||
      !Array.isArray(value.createdLogins) || value.createdLogins.length > 1000 ||
      !nonNegativeInt(value.created) || !nonNegativeInt(value.skipped)) return null

  const commitRows = value.commitRows === null ? null : value.commitRows.map((row: unknown) => {
    if (!isRecord(row) || typeof row.name !== 'string' || typeof row.gender !== 'string' ||
        typeof row.class_name !== 'string' || typeof row.nis !== 'string') return null
    return { name: row.name, gender: row.gender, class_name: row.class_name, nis: row.nis }
  })
  if (commitRows?.some((row: unknown) => row === null)) return null

  const createdLogins = value.createdLogins.map((row: unknown) => {
    if (!isRecord(row) || typeof row.username !== 'string' || typeof row.temp_pass !== 'string' ||
        !row.username.trim() || !row.temp_pass.trim() || row.username === '—' || row.temp_pass === '—') return null
    return { username: row.username, temp_pass: row.temp_pass }
  })
  if (createdLogins.some((row: unknown) => row === null)) return null

  if (value.step === 'done') {
    if (!commitRows || value.created < 1 || createdLogins.length === 0 || value.created !== createdLogins.length) return null
  } else if (value.created !== 0 || value.skipped !== 0 || createdLogins.length !== 0) {
    return null
  }

  return {
    version: 1,
    owner: value.owner,
    key: value.key,
    step: value.step,
    preview: {
      rows: value.preview.rows,
      ...(value.preview.summary === undefined ? {} : { summary: value.preview.summary }),
    },
    commitRows: commitRows as StudentImportCommitRow[] | null,
    createdLogins: createdLogins as StudentImportLogin[],
    created: value.created,
    skipped: value.skipped,
  }
}

export function loadStudentImportDraft(storage: StudentImportStorage | undefined, owner: string): StudentImportDraft | null {
  if (!storage || !owner) return null
  try {
    const raw = storage.getItem(studentImportStorageKey(owner))
    if (!raw) return null
    const draft = normalizeDraft(JSON.parse(raw))
    return draft?.owner === owner ? draft : null
  } catch {
    return null
  }
}

export function saveStudentImportDraft(
  storage: StudentImportStorage | undefined,
  owner: string,
  input: StudentImportDraftInput,
): boolean {
  if (!storage || !owner) return false
  try {
    const draft = normalizeDraft({ version: 1, owner, ...input })
    if (!draft) return false
    const key = studentImportStorageKey(owner)
    const serialized = JSON.stringify(draft)
    storage.setItem(key, serialized)
    // Barrier sinkron: quota/blocked storage atau adapter yang menulis nilai
    // berbeda membatalkan commit sebelum callback network boleh dijalankan.
    const persisted = storage.getItem(key)
    if (persisted !== serialized) return false
    const verified = normalizeDraft(JSON.parse(persisted))
    return verified?.owner === owner && JSON.stringify(verified) === serialized
  } catch {
    return false
  }
}

export type StudentImportCommitGate<T> = { saved: true; value: T } | { saved: false }

/** Save+verify draft secara sinkron sebelum satu-satunya jalan menuju fetch. */
export async function commitStudentImportAfterDraftSave<T>(
  storage: StudentImportStorage | undefined,
  owner: string,
  input: StudentImportDraftInput,
  commit: () => Promise<T>,
): Promise<StudentImportCommitGate<T>> {
  if (!saveStudentImportDraft(storage, owner, input)) return { saved: false }
  return { saved: true, value: await commit() }
}

export function clearStudentImportDraft(storage: StudentImportStorage | undefined, owner: string): void {
  if (!storage || !owner) return
  try { storage.removeItem(studentImportStorageKey(owner)) } catch { /* storage diblokir */ }
}

/** Validasi respons sebelum UI boleh menganggap import selesai. */
export function parseStudentImportCommitResponse(payload: unknown): StudentImportCommitResult {
  const root = isRecord(payload) ? payload : {}
  const data = isRecord(root.data) ? root.data : root
  const rawCards = data.login_cards ?? data.logins ?? data.accounts
  if (!Array.isArray(rawCards)) throw new StudentImportResponseError()

  const logins = rawCards.map((value: unknown) => {
    if (!isRecord(value)) throw new StudentImportResponseError()
    const username = value.username ?? value.student_code
    const tempPass = value.temp_password ?? value.temp_pass ?? value.password
    if (typeof username !== 'string' || typeof tempPass !== 'string' ||
        !username.trim() || !tempPass.trim() || username === '—' || tempPass === '—') {
      throw new StudentImportResponseError()
    }
    return { username, temp_pass: tempPass }
  })
  const createdValue = data.created !== undefined ? data.created : data.created_count
  const created = responseCount(createdValue, logins.length)
  const skipped = responseCount(data.skipped, 0)
  if (!nonNegativeInt(created) || !nonNegativeInt(skipped) || created < 1 || logins.length === 0 || created !== logins.length) {
    throw new StudentImportResponseError()
  }
  return { created, skipped, logins }
}
