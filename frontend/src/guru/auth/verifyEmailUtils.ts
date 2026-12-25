export type VerifyEmailContext = 'activation' | 'change-email'

const record = (value: unknown): Record<string, unknown> =>
  value && typeof value === 'object' && !Array.isArray(value) ? value as Record<string, unknown> : {}

export function cleanVerifyEmailToken(value: unknown): string {
  return typeof value === 'string' ? value.trim() : ''
}

export function parseVerifyEmailContext(value: unknown): VerifyEmailContext | undefined {
  const normalized = typeof value === 'string'
    ? value.trim().toLowerCase().replace(/_/g, '-')
    : ''
  if (['change-email', 'pending-new-email', 'email-change'].includes(normalized)) return 'change-email'
  if (['activation', 'activate', 'register', 'registration', 'initial'].includes(normalized)) return 'activation'
  return undefined
}

/** Dukungan maju untuk respons yang mengekspos konteks; token itu sendiri tetap opaque. */
export function responseVerifyEmailContext(response: unknown): VerifyEmailContext | undefined {
  const root = record(response)
  const data = record(root.data)
  for (const candidate of [data, root]) {
    const explicit = parseVerifyEmailContext(candidate.context ?? candidate.purpose ?? candidate.type)
    if (explicit) return explicit
    if (candidate.pending_new_email === true || candidate.verified_new_email === true) return 'change-email'
    if (typeof candidate.pending_new_email === 'string' && candidate.pending_new_email.trim()) return 'change-email'
    if (candidate.pending_new_email === false || candidate.account_activated === true) return 'activation'
  }
  return undefined
}

export function resolveVerifyEmailContext(options: {
  override?: unknown
  query?: unknown
  response?: unknown
  /** @deprecated Diabaikan: sesi aktif bukan bukti purpose token. */
  hasStaffSession?: boolean
}): VerifyEmailContext | undefined {
  return responseVerifyEmailContext(options.response)
    ?? parseVerifyEmailContext(options.override)
    ?? parseVerifyEmailContext(options.query)
}

export function verifyEmailDestination(context: VerifyEmailContext): '/login' | '/settings' {
  return context === 'change-email' ? '/settings' : '/login'
}

export function verifyEmailSuccessMessage(context: VerifyEmailContext): string {
  return context === 'change-email'
    ? 'Email baru terverifikasi. Profil Anda akan dimuat ulang.'
    : 'Email terverifikasi. Silakan masuk dengan akun Anda.'
}
