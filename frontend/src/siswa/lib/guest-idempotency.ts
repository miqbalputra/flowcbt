/** Persistent, token-free idempotency records for POST /student/auth/guest.
 * Pure storage rules are synchronous so Node tests can model retry/reload and
 * cleanup interleavings without browser or API imports.
 */
import type { GuestLoginInput } from './guest-utils'

export const GUEST_IDEMPOTENCY_HEADER = 'Idempotency-Key'
export const GUEST_IDEMPOTENCY_PREFIX = 'flowcbt.guest_idempotency.v1.'

export interface GuestIdempotencyRecord {
  version: 1
  fingerprint: string
  key: string
  generation: number
  account_id?: string
  auth_nonce?: string
  state: 'pending' | 'succeeded'
  tenant_id?: string
  exam_id?: string
  created_at: number
  updated_at: number
}

export interface GuestExamScope {
  tenantId: string
  examId: string
}

export interface GuestCompletionSession extends GuestExamScope {
  generation: number
  account: string
}

export interface KeyValueStorage {
  readonly length: number
  key(index: number): string | null
  getItem(key: string): string | null
  setItem(key: string, value: string): void
  removeItem(key: string): void
}

export type GuestIdentity = Pick<GuestLoginInput, 'exam_code' | 'token' | 'name' | 'gender' | 'class_name'>

/** Token is intentionally accepted by the type but never read or persisted. */
export function canonicalGuestIdentity(input: GuestIdentity): string {
  return JSON.stringify([
    input.exam_code.trim().toUpperCase(),
    input.name.trim(),
    input.gender.trim().toUpperCase(),
    typeof input.class_name === 'string' ? input.class_name.trim() : '',
  ])
}

const ROTR = (value: number, bits: number) => (value >>> bits) | (value << (32 - bits))
const K = [
  0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
  0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
  0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
  0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
  0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
  0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
  0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
  0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
]

/** Small dependency-free SHA-256 for fingerprinting on HTTP and HTTPS. */
export function sha256Hex(value: string): string {
  const bytes = new TextEncoder().encode(value)
  const bitLength = bytes.length * 8
  const length = Math.ceil((bytes.length + 9) / 64) * 64
  const data = new Uint8Array(length)
  data.set(bytes)
  data[bytes.length] = 0x80
  const view = new DataView(data.buffer)
  view.setUint32(length - 8, Math.floor(bitLength / 0x100000000))
  view.setUint32(length - 4, bitLength >>> 0)
  const hash = [
    0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a,
    0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19,
  ]
  const words = new Uint32Array(64)
  for (let offset = 0; offset < length; offset += 64) {
    for (let i = 0; i < 16; i++) words[i] = view.getUint32(offset + i * 4)
    for (let i = 16; i < 64; i++) {
      const x = words[i - 15]
      const y = words[i - 2]
      const s0 = ROTR(x, 7) ^ ROTR(x, 18) ^ (x >>> 3)
      const s1 = ROTR(y, 17) ^ ROTR(y, 19) ^ (y >>> 10)
      words[i] = (words[i - 16] + s0 + words[i - 7] + s1) >>> 0
    }
    let [a, b, c, d, e, f, g, h] = hash
    for (let i = 0; i < 64; i++) {
      const s1 = ROTR(e, 6) ^ ROTR(e, 11) ^ ROTR(e, 25)
      const ch = (e & f) ^ (~e & g)
      const t1 = (h + s1 + ch + K[i] + words[i]) >>> 0
      const s0 = ROTR(a, 2) ^ ROTR(a, 13) ^ ROTR(a, 22)
      const maj = (a & b) ^ (a & c) ^ (b & c)
      const t2 = (s0 + maj) >>> 0
      h = g; g = f; f = e; e = (d + t1) >>> 0
      d = c; c = b; b = a; a = (t1 + t2) >>> 0
    }
    hash[0] = (hash[0] + a) >>> 0
    hash[1] = (hash[1] + b) >>> 0
    hash[2] = (hash[2] + c) >>> 0
    hash[3] = (hash[3] + d) >>> 0
    hash[4] = (hash[4] + e) >>> 0
    hash[5] = (hash[5] + f) >>> 0
    hash[6] = (hash[6] + g) >>> 0
    hash[7] = (hash[7] + h) >>> 0
  }
  return hash.map(value => value.toString(16).padStart(8, '0')).join('')
}

export function guestIdentityFingerprint(input: GuestIdentity): string {
  return sha256Hex(canonicalGuestIdentity(input))
}

export function normalizeGuestExamScope(tenantId: string, examId: string): GuestExamScope {
  const scope = { tenantId: tenantId.trim().toLowerCase(), examId: examId.trim().toLowerCase() }
  if (!scope.tenantId || !scope.examId) {
    throw new Error('Respons tamu wajib memuat tenant_id dan exam_id sebelum sesi disimpan.')
  }
  return scope
}

export function guestExamScopeFromStudent(student: unknown): GuestExamScope {
  const value = student && typeof student === 'object' ? student as Record<string, unknown> : {}
  return normalizeGuestExamScope(String(value.tenant_id ?? ''), String(value.exam_id ?? ''))
}

function scopeDigest(scope: GuestExamScope): string {
  const normalized = normalizeGuestExamScope(scope.tenantId, scope.examId)
  return sha256Hex(JSON.stringify([normalized.tenantId, normalized.examId]))
}

/** Pending memakai key v1 lama. Succeeded memakai suffix scope agar dua exam
 * dengan fingerprint identitas yang sama tidak pernah menimpa satu sama lain. */
export function guestIdempotencyStorageKey(fingerprint: string, scope?: GuestExamScope): string {
  const base = `${GUEST_IDEMPOTENCY_PREFIX}${fingerprint}`
  return scope ? `${base}.${scopeDigest(scope)}` : base
}

const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[1-5][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i

export function randomGuestUuid(): string {
  const cryptoApi = globalThis.crypto as Crypto | undefined
  if (cryptoApi?.randomUUID) return cryptoApi.randomUUID()
  if (cryptoApi?.getRandomValues) {
    const bytes = cryptoApi.getRandomValues(new Uint8Array(16))
    bytes[6] = (bytes[6] & 0x0f) | 0x40
    bytes[8] = (bytes[8] & 0x3f) | 0x80
    const hex = [...bytes].map(value => value.toString(16).padStart(2, '0')).join('')
    return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`
  }
  throw new Error('Crypto UUID tidak tersedia; sesi tamu tidak dapat dibuat dengan aman.')
}

function readRecordAtKey(storage: KeyValueStorage, storageKey: string): GuestIdempotencyRecord | null {
  const raw = storage.getItem(storageKey)
  if (!raw) return null
  try {
    const value = JSON.parse(raw) as Record<string, unknown>
    if (value.version !== 1 || typeof value.fingerprint !== 'string' ||
      !/^[0-9a-f]{64}$/.test(value.fingerprint) ||
      typeof value.key !== 'string' || !UUID_RE.test(value.key) ||
      typeof value.generation !== 'number' || !Number.isSafeInteger(value.generation) || value.generation < 0 ||
      (value.state !== 'pending' && value.state !== 'succeeded')) return null
    const hasTenant = typeof value.tenant_id === 'string' && value.tenant_id.length > 0
    const hasExam = typeof value.exam_id === 'string' && value.exam_id.length > 0
    if (hasTenant !== hasExam) return null
    const scope = hasTenant && hasExam
      ? normalizeGuestExamScope(value.tenant_id as string, value.exam_id as string)
      : undefined
    if (scope && value.state !== 'succeeded') return null
    const record: GuestIdempotencyRecord = {
      version: 1,
      fingerprint: value.fingerprint,
      key: value.key,
      generation: value.generation,
      account_id: typeof value.account_id === 'string' && value.account_id ? value.account_id : undefined,
      auth_nonce: typeof value.auth_nonce === 'string' && value.auth_nonce ? value.auth_nonce : undefined,
      state: value.state,
      tenant_id: scope?.tenantId,
      exam_id: scope?.examId,
      created_at: typeof value.created_at === 'number' ? value.created_at : 0,
      updated_at: typeof value.updated_at === 'number' ? value.updated_at : 0,
    }
    // A record is accepted only at its canonical key. Cleanup therefore never
    // derives identity from an arbitrary suffix or deletes a misplaced record.
    if (guestIdempotencyStorageKey(record.fingerprint, scope) !== storageKey) return null
    return record
  } catch { return null }
}

function readRecord(
  storage: KeyValueStorage,
  fingerprint: string,
  scope?: GuestExamScope,
): GuestIdempotencyRecord | null {
  return readRecordAtKey(storage, guestIdempotencyStorageKey(fingerprint, scope))
}

function listRecords(storage: KeyValueStorage): Array<{ storageKey: string; record: GuestIdempotencyRecord }> {
  const keys: string[] = []
  for (let i = 0; i < storage.length; i++) {
    const key = storage.key(i)
    if (key?.startsWith(GUEST_IDEMPOTENCY_PREFIX)) keys.push(key)
  }
  const records: Array<{ storageKey: string; record: GuestIdempotencyRecord }> = []
  for (const storageKey of keys) {
    const record = readRecordAtKey(storage, storageKey)
    if (record) records.push({ storageKey, record })
  }
  return records
}

function writeRecord(storage: KeyValueStorage, record: GuestIdempotencyRecord): GuestIdempotencyRecord {
  if (!UUID_RE.test(record.key) || !/^[0-9a-f]{64}$/.test(record.fingerprint)) {
    throw new Error('Record idempotency tamu tidak valid.')
  }
  const scope = record.tenant_id || record.exam_id
    ? normalizeGuestExamScope(record.tenant_id ?? '', record.exam_id ?? '')
    : undefined
  if (scope && record.state !== 'succeeded') throw new Error('Record pending tamu tidak boleh memiliki scope exam.')
  // Rebuild the object so unknown/token fields from older/corrupt records are
  // never carried forward. Access/refresh tokens are deliberately not fields.
  const clean: GuestIdempotencyRecord = {
    version: 1,
    fingerprint: record.fingerprint,
    key: record.key,
    generation: record.generation,
    account_id: record.account_id,
    auth_nonce: record.auth_nonce,
    state: record.state,
    tenant_id: scope?.tenantId,
    exam_id: scope?.examId,
    created_at: record.created_at,
    updated_at: record.updated_at,
  }
  const storageKey = guestIdempotencyStorageKey(clean.fingerprint, scope)
  storage.setItem(storageKey, JSON.stringify(clean))
  const verified = readRecordAtKey(storage, storageKey)
  const fields: Array<keyof GuestIdempotencyRecord> = [
    'version', 'fingerprint', 'key', 'generation', 'account_id', 'auth_nonce',
    'state', 'tenant_id', 'exam_id', 'created_at', 'updated_at',
  ]
  if (!verified || !fields.every(field => verified[field] === clean[field])) {
    throw new Error('Record idempotency tamu tidak dapat diverifikasi setelah disimpan.')
  }
  return verified
}

export interface PrepareGuestKeyOptions {
  generation: number
  authNonce: string
  forceNew?: boolean
  now?: number
  uuid?: () => string
}

/** Read/reuse or create+persist the key BEFORE the caller performs fetch. */
export function prepareGuestIdempotency(
  storage: KeyValueStorage,
  input: GuestIdentity,
  options: PrepareGuestKeyOptions,
): { fingerprint: string; key: string; record: GuestIdempotencyRecord; created: boolean } {
  const fingerprint = guestIdentityFingerprint(input)
  const existing = readRecord(storage, fingerprint)
  const now = options.now ?? Date.now()
  if (existing?.state === 'pending' && !options.forceNew) {
    // Hanya record pending yang boleh diperbarui oleh prepare. Record succeeded
    // milik exam lain tidak pernah disentuh sebelum response scope diketahui.
    const record = writeRecord(storage, {
      ...existing,
      generation: options.generation,
      auth_nonce: options.authNonce,
      updated_at: now,
    })
    return { fingerprint, key: record.key, record, created: false }
  }
  if (existing?.state === 'succeeded') {
    // Upgrade record v1 yang belum mempunyai tenant/exam. Replay pada generation
    // yang sama tetap kompatibel; rotasi/pindah sesi dihentikan daripada
    // menghapus satu-satunya bukti scope atau menebak tenant/exam.
    if (options.forceNew || existing.generation !== options.generation) {
      throw new Error('Record idempotency tamu legacy perlu dibersihkan melalui logout sebelum membuat sesi baru.')
    }
    return { fingerprint, key: existing.key, record: existing, created: false }
  }

  const completed = listRecords(storage).filter(({ record }) =>
    record.fingerprint === fingerprint && record.state === 'succeeded')
  const completedKeys = [...new Set(completed.map(({ record }) => record.key))]
  if (!options.forceNew && completedKeys.length > 1) {
    throw new Error('Beberapa key tamu ditemukan untuk identitas ini. Retry otomatis dihentikan agar tidak membuat guest duplikat.')
  }
  const reusableKey = !options.forceNew && completedKeys.length === 1 ? completedKeys[0] : ''
  const key = reusableKey || (options.uuid ?? randomGuestUuid)()
  if (!UUID_RE.test(key)) throw new Error('Idempotency-Key harus berupa UUID yang valid.')
  const record = writeRecord(storage, {
    version: 1,
    fingerprint,
    key,
    generation: options.generation,
    auth_nonce: options.authNonce,
    state: 'pending',
    created_at: now,
    updated_at: now,
  })
  return { fingerprint, key: record.key, record, created: !reusableKey }
}

/** Tulis succeeded pada partisi tenant+exam sebelum pending dihapus. Bila crash
 * terjadi di antara kedua operasi, pending dan scoped record memakai UUID sama
 * sehingga retry tetap replay, bukan membuat identitas baru. */
export function completeGuestIdempotency(
  storage: KeyValueStorage,
  fingerprint: string,
  authNonce: string,
  session: GuestCompletionSession,
  now = Date.now(),
  authGeneration?: number,
): GuestIdempotencyRecord {
  const scope = normalizeGuestExamScope(session.tenantId, session.examId)
  const existing = readRecord(storage, fingerprint)
  const matches = authGeneration === undefined
    ? existing?.auth_nonce === authNonce
    : existing?.generation === authGeneration
  if (!existing || !matches) {
    throw new Error('Record idempotency tamu tidak sesuai dengan auth attempt.')
  }
  const previous = readRecord(storage, fingerprint, scope)
  if (previous && previous.key !== existing.key) {
    throw new Error('Scope tenant+exam sudah memakai Idempotency-Key lain; record tidak ditimpa.')
  }
  const completed = writeRecord(storage, {
    ...existing,
    generation: session.generation,
    account_id: session.account,
    auth_nonce: undefined,
    state: 'succeeded',
    tenant_id: scope.tenantId,
    exam_id: scope.examId,
    created_at: previous?.created_at ?? existing.created_at,
    updated_at: now,
  })
  storage.removeItem(guestIdempotencyStorageKey(fingerprint))
  return completed
}

/** Delete only records belonging to the captured generation/account. Newer
 * login records are untouched, including when cleanup runs late. */
export function cleanupGuestIdempotency(
  storage: KeyValueStorage,
  scope: { generation: number; accountId: string },
): string[] {
  const deleted: string[] = []
  for (const { storageKey, record } of listRecords(storage)) {
    if (record.generation !== scope.generation) continue
    if (record.account_id && record.account_id !== scope.accountId) continue
    if (!record.account_id && scope.accountId && record.state === 'succeeded') continue
    storage.removeItem(storageKey)
    deleted.push(storageKey)
  }
  return deleted
}
