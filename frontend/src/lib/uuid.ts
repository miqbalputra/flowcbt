const UUID_V4_PATTERN = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i

/** UUID v4 acak untuk idempotency key baru; jangan gunakan untuk replay key lama. */
export function createUUIDv4(purpose = 'operasi'): string {
  const crypto = globalThis.crypto
  if (!crypto) throw new Error(`Browser tidak menyediakan generator UUID aman untuk ${purpose}. Gunakan browser modern.`)
  if (typeof crypto.randomUUID === 'function') {
    const key = crypto.randomUUID()
    if (UUID_V4_PATTERN.test(key)) return key
    throw new Error(`Generator UUID browser mengembalikan nilai tidak valid untuk ${purpose}.`)
  }
  if (typeof crypto.getRandomValues === 'function') {
    const bytes = new Uint8Array(16)
    crypto.getRandomValues(bytes)
    bytes[6] = (bytes[6] & 0x0f) | 0x40 // UUID version 4
    bytes[8] = (bytes[8] & 0x3f) | 0x80 // RFC 4122 variant
    const hex = Array.from(bytes, byte => byte.toString(16).padStart(2, '0')).join('')
    return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`
  }
  throw new Error(`Browser tidak menyediakan UUID/random aman untuk ${purpose}.`)
}
