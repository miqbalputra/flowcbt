/** Pure contract helpers for anonymous guest login (no browser/API imports). */

export interface GuestLoginInput {
  exam_code: string
  token: string
  name: string
  gender: string
  class_name?: string
  [key: string]: unknown
}

/** Build an allowlisted payload. Legacy NIS, participant-card numbers, and
 * other identity-linking fields are deliberately not copied. */
export function buildGuestLoginBody(input: GuestLoginInput): Record<string, unknown> {
  const body: Record<string, unknown> = {
    exam_code: input.exam_code.trim(),
    token: input.token.trim(),
    name: input.name.trim(),
    gender: input.gender,
  }
  if (typeof input.class_name === 'string' && input.class_name.trim()) {
    body.class_name = input.class_name.trim()
  }
  return body
}

/** Fail closed if a server ever returns a registered/matched identity for the
 * anonymous guest flow. */
export function isAnonymousGuestResponse(value: unknown): boolean {
  if (!value || typeof value !== 'object') return false
  const row = value as Record<string, unknown>
  if (row.is_guest_matched === true) return false
  const student = row.student
  return Boolean(student && typeof student === 'object' && (student as Record<string, unknown>).is_guest === true)
}
