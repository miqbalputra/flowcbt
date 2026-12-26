export const GURU_TIME_ZONE = 'Asia/Jakarta'
const WIB_MS = 7 * 60 * 60 * 1000
const LOCAL_DATETIME_RE = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})(?::(\d{2})(?:\.(\d{1,3}))?)?$/

/** Interpretasi field datetime-local sebagai WIB, bukan zona perangkat. */
export function wibInputToIso(local: string): string | undefined {
  const match = LOCAL_DATETIME_RE.exec(String(local ?? ''))
  if (!match) return undefined
  const year = Number(match[1])
  const month = Number(match[2])
  const day = Number(match[3])
  const hour = Number(match[4])
  const minute = Number(match[5])
  const second = Number(match[6] ?? 0)
  const millisecond = Number((match[7] ?? '').padEnd(3, '0') || 0)
  const asUtc = Date.UTC(year, month - 1, day, hour, minute, second, millisecond)
  const check = new Date(asUtc)
  if (year < 1000 || check.getUTCFullYear() !== year || check.getUTCMonth() !== month - 1 ||
      check.getUTCDate() !== day || check.getUTCHours() !== hour ||
      check.getUTCMinutes() !== minute || check.getUTCSeconds() !== second) return undefined
  return new Date(asUtc - WIB_MS).toISOString()
}

function guruDate(value: unknown): Date {
  if (value instanceof Date) return new Date(value.getTime())
  if (typeof value === 'number') return new Date(value)
  const text = String(value ?? '')
  if (LOCAL_DATETIME_RE.test(text)) {
    const iso = wibInputToIso(text)
    return iso ? new Date(iso) : new Date(NaN)
  }
  // Date-only adalah tanggal kalender WIB, bukan instant UTC yang dapat
  // bergeser sehari ketika perangkat berada di zona lain.
  if (/^\d{4}-\d{2}-\d{2}$/.test(text)) return new Date(`${text}T00:00:00+07:00`)
  return new Date(text)
}

/** ISO/Date → nilai datetime-local pada zona Asia/Jakarta (UTC+7, tanpa DST). */
export function toWibInput(value: unknown): string {
  const date = guruDate(value)
  if (Number.isNaN(date.getTime())) return ''
  const wib = new Date(date.getTime() + WIB_MS)
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${wib.getUTCFullYear()}-${pad(wib.getUTCMonth() + 1)}-${pad(wib.getUTCDate())}T${pad(wib.getUTCHours())}:${pad(wib.getUTCMinutes())}`
}

export function fmtDate(value: unknown): string {
  const date = guruDate(value)
  return Number.isNaN(date.getTime()) ? '—' : date.toLocaleDateString('id-ID', {
    day: 'numeric', month: 'short', year: 'numeric', timeZone: GURU_TIME_ZONE,
  })
}

export function fmtDateTime(value: unknown): string {
  const date = guruDate(value)
  return Number.isNaN(date.getTime()) ? '—' : date.toLocaleString('id-ID', {
    day: 'numeric', month: 'short', year: 'numeric', hour: '2-digit', minute: '2-digit',
    hourCycle: 'h23', timeZone: GURU_TIME_ZONE,
  })
}

export function fmtDateLong(value: unknown): string {
  const date = guruDate(value)
  return Number.isNaN(date.getTime()) ? '—' : date.toLocaleDateString('id-ID', {
    day: '2-digit', month: 'long', year: 'numeric', timeZone: GURU_TIME_ZONE,
  })
}

/** Contoh terbaca untuk guru: "Senin, 22 Nov 2026, 18.00 WIB". */
export function fmtDateTimeLong(value: unknown): string {
  const date = guruDate(value)
  if (Number.isNaN(date.getTime())) return '—'
  const formatted = date.toLocaleString('id-ID', {
    weekday: 'long', day: 'numeric', month: 'short', year: 'numeric',
    hour: '2-digit', minute: '2-digit', hourCycle: 'h23', timeZone: GURU_TIME_ZONE,
  })
  return `${formatted} WIB`
}

export function fmtDayMonth(value: unknown): string {
  const date = guruDate(value)
  return Number.isNaN(date.getTime()) ? '—' : date.toLocaleDateString('id-ID', {
    day: '2-digit', month: '2-digit', timeZone: GURU_TIME_ZONE,
  })
}

export function fmtTime(value: unknown): string {
  const date = guruDate(value)
  return Number.isNaN(date.getTime()) ? '—' : date.toLocaleTimeString('id-ID', {
    hour: '2-digit', minute: '2-digit', hourCycle: 'h23', timeZone: GURU_TIME_ZONE,
  })
}

export function fmtYear(value: unknown): string {
  const date = guruDate(value)
  return Number.isNaN(date.getTime()) ? '—' : date.toLocaleDateString('id-ID', {
    year: 'numeric', timeZone: GURU_TIME_ZONE,
  })
}
