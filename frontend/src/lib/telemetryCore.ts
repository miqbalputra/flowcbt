// Inti telemetri tanpa PII (EF-07). Murni agar bisa diuji dengan node:test.
export const TELEMETRY_EVENTS = [
  'funnel.dashboard_view',
  'funnel.student_import_started',
  'funnel.student_import_completed',
  'funnel.question_set_created',
  'funnel.exam_published',
  'funnel.student_exam_started',
  'funnel.answer_saved_ack',
  'funnel.submit_completed',
  'funnel.score_released_view',
  'web_vital.lcp',
  'web_vital.inp',
  'web_vital.cls',
  'sync.batch_sent',
  'sync.retry',
  'sync.dead_letter',
] as const
export type TelemetryEventName = typeof TELEMETRY_EVENTS[number]

const ALLOWED_EVENTS = new Set<string>(TELEMETRY_EVENTS)
const ALLOWED_PROP_KEYS = new Set([
  'action', 'step', 'page', 'code', 'count', 'queue_size', 'retry_count',
  'dead_letter_count', 'source', 'kind', 'metric', 'value', 'rating', 'variant',
  'device_class',
])
const PAGE_RE = /^[a-zA-Z0-9_:/.-]{1,80}$/
const CODE_RE = /^[A-Za-z0-9_.-]{0,64}$/
const SAMPLE_RATES: Partial<Record<string, number>> = {
  'web_vital.lcp': 0.5,
  'web_vital.inp': 0.5,
  'web_vital.cls': 0.5,
}

export type TelemetryEvent = {
  event: TelemetryEventName
  outcome: 'ok' | 'error' | 'cancelled'
  error_code: string
  duration_ms?: number
  device_class: 'mobile' | 'tablet' | 'desktop' | 'unknown'
  props: Record<string, string | number | boolean>
}

export function isTelemetryEvent(name: string): name is TelemetryEventName {
  return ALLOWED_EVENTS.has(name)
}

export function sanitizeTelemetryProps(input: Record<string, unknown> | undefined): Record<string, string | number | boolean> {
  const out: Record<string, string | number | boolean> = {}
  if (!input || typeof input !== 'object') return out
  for (const [key, value] of Object.entries(input)) {
    if (!ALLOWED_PROP_KEYS.has(key)) continue
    if (typeof value === 'boolean') {
      out[key] = value
    } else if (typeof value === 'number' && Number.isFinite(value)) {
      out[key] = value
    } else if (typeof value === 'string') {
      const text = value.trim().slice(0, 80)
      if (key === 'page' && !PAGE_RE.test(text)) continue
      out[key] = text
    }
  }
  return out
}

export function classifyDevice(ua: string, touchPoints = 0): TelemetryEvent['device_class'] {
  const s = String(ua ?? '').toLowerCase()
  if (/tablet|ipad/.test(s)) return 'tablet'
  if (/mobile|android|iphone/.test(s)) return 'mobile'
  if (touchPoints > 1 && /macintosh|windows/.test(s)) return 'tablet'
  if (s.trim()) return 'desktop'
  return 'unknown'
}

export function telemetryPageKey(pathname: string): string {
  const normalized = String(pathname ?? '').split(/[?#]/, 1)[0]
    .replace(/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/gi, ':id')
    .replace(/\/(\d+)(?=\/|$)/g, '/:n')
  return normalized.slice(0, 80)
}

export function shouldSampleTelemetry(event: string, random: () => number = Math.random): boolean {
  const rate = SAMPLE_RATES[event] ?? 1
  if (rate >= 1) return true
  if (rate <= 0) return false
  return random() < rate
}

export function buildTelemetryEvent(
  event: string,
  options: {
    outcome?: string
    errorCode?: string
    durationMs?: number
    props?: Record<string, unknown>
    deviceClass?: TelemetryEvent['device_class']
  } = {},
  deviceClass: TelemetryEvent['device_class'] = 'unknown',
): TelemetryEvent | null {
  if (!isTelemetryEvent(event)) return null
  const outcome = options.outcome === 'error' || options.outcome === 'cancelled' ? options.outcome : 'ok'
  const errorCode = String(options.errorCode ?? '').slice(0, 64)
  if (!CODE_RE.test(errorCode)) return null
  const duration = options.durationMs
  const validDuration = typeof duration === 'number' && Number.isFinite(duration) && duration >= 0 && duration <= 86_400_000
  return {
    event,
    outcome,
    error_code: errorCode,
    ...(validDuration ? { duration_ms: Math.round(duration) } : {}),
    device_class: options.deviceClass ?? deviceClass,
    props: sanitizeTelemetryProps(options.props),
  }
}

export interface TelemetryClientOptions {
  send: (events: TelemetryEvent[]) => Promise<void> | void
  random?: () => number
  maxQueue?: number
  maxBatch?: number
  autoFlushMs?: number
  deviceClass?: TelemetryEvent['device_class']
  schedule?: (fn: () => void, ms: number) => unknown
  cancelSchedule?: (handle: unknown) => void
}

export function createTelemetryClient(options: TelemetryClientOptions) {
  const queue: TelemetryEvent[] = []
  const maxQueue = options.maxQueue ?? 100
  const maxBatch = options.maxBatch ?? 20
  let timer: unknown = null
  let flushing = false

  async function flush() {
    if (flushing) return
    timer = null
    if (queue.length === 0) return
    flushing = true
    const batch = queue.splice(0, maxBatch)
    try {
      await options.send(batch)
    } catch {
      // Batalkan batch yang gagal agar antrean tidak membengkak; telemetri
      // tidak boleh mengganggu alur pengguna.
    } finally {
      flushing = false
      if (queue.length > 0) scheduleFlush()
    }
  }

  function scheduleFlush() {
    const ms = options.autoFlushMs ?? 5000
    if (ms <= 0 || timer !== null) return
    const schedule = options.schedule ?? ((fn: () => void, delay: number) => setTimeout(fn, delay))
    timer = schedule(() => { void flush() }, ms)
  }

  function track(
    event: string,
    opts: Parameters<typeof buildTelemetryEvent>[1] = {},
  ): boolean {
    const built = buildTelemetryEvent(event, opts, options.deviceClass ?? 'unknown')
    if (!built) return false
    if (!shouldSampleTelemetry(event, options.random)) return false
    if (queue.length >= maxQueue) queue.shift()
    queue.push(built)
    if (queue.length >= maxBatch) void flush()
    else scheduleFlush()
    return true
  }

  function dispose() {
    if (timer !== null && options.cancelSchedule) options.cancelSchedule(timer)
    timer = null
  }

  return { track, flush, dispose, pending: () => queue.length }
}
