export type TwoFAConfirmResult =
  | { status: 'confirmed'; codes: string[] }
  | { status: 'already-confirmed'; codes: [] }
  | { status: 'invalid' }

export type TwoFAConfirmErrorKind = 'rejected' | 'invalid-key' | 'ambiguous'

export function canReplayTwoFAConfirm(committed: boolean, key: string, code: string): boolean {
  return !committed && Boolean(key.trim()) && code.trim().length >= 6
}

const record = (value: unknown): Record<string, unknown> =>
  value && typeof value === 'object' && !Array.isArray(value) ? value as Record<string, unknown> : {}

export function readBackupCodes(value: unknown): string[] {
  if (!Array.isArray(value) || value.length === 0) return []
  const codes = value.map(item => typeof item === 'string' ? item.trim().toUpperCase() : '')
  const valid = codes.every(code => /^[A-Z0-9]{4}-[A-Z0-9]{4}$/.test(code))
  return valid && new Set(codes).size === codes.length ? codes : []
}

/** Kontrak confirm baru + compat legacy; kombinasi parsial dianggap ambiguous. */
export function parseTwoFAConfirmResponse(value: unknown): TwoFAConfirmResult {
  const root = record(value)
  const data = record(root.data)
  const response = Object.keys(data).length > 0 ? data : root
  if (response.enabled !== true) return { status: 'invalid' }
  const rawCodes = response.backup_codes
  const codes = readBackupCodes(rawCodes)

  const replay = response.confirm_status === 'already_confirmed' &&
    response.replay === true && response.backup_codes_status === 'not_recoverable'
  if (replay) {
    return Array.isArray(rawCodes) && rawCodes.length === 0
      ? { status: 'already-confirmed', codes: [] }
      : { status: 'invalid' }
  }

  const current = response.confirm_status === 'confirmed' &&
    response.replay === false && response.backup_codes_status === 'returned_once'
  const legacy = response.confirm_status === undefined &&
    response.replay === undefined && response.backup_codes_status === undefined
  return (current || legacy) && codes.length > 0
    ? { status: 'confirmed', codes }
    : { status: 'invalid' }
}

/** Hanya rejection yang terjadi sebelum UPDATE boleh dianggap pasti tidak commit. */
export function classifyTwoFAConfirmError(error: unknown): TwoFAConfirmErrorKind {
  const candidate = record(error)
  const status = Number(candidate.status ?? 0)
  const code = String(candidate.code ?? '').toUpperCase()
  if (status === 400 && code === 'IDEMPOTENCY_KEY_INVALID') return 'invalid-key'
  if (status === 400 && (code === 'CODE_INVALID' || code === 'VALIDATION')) return 'rejected'
  return 'ambiguous'
}
