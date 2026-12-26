// Klien telemetri browser (EF-07): event allowlist, tanpa PII, hanya build
// produksi kecuali dipaksa lewat localStorage flowcbt.telemetry.force=1.
import { api } from './api'
import {
  classifyDevice, createTelemetryClient, type TelemetryEvent,
} from './telemetryCore'

const DEVICE = typeof navigator === 'undefined'
  ? 'unknown'
  : classifyDevice(navigator.userAgent, Number(navigator.maxTouchPoints || 0))

let client: ReturnType<typeof createTelemetryClient> | null = null
let vitalsStarted = false

function telemetryDisabled(): boolean {
  if (typeof window === 'undefined') return true
  try {
    if (localStorage.getItem('flowcbt.telemetry.optout') === '1') return true
    if (localStorage.getItem('flowcbt.telemetry.force') === '1') return false
  } catch { /* storage diblokir */ }
  if (!import.meta.env.PROD) return true
  return typeof navigator !== 'undefined' && navigator.doNotTrack === '1'
}

async function sendEvents(events: TelemetryEvent[]): Promise<void> {
  try {
    await api('/telemetry/events', {
      method: 'POST',
      body: { events },
      timeoutMs: 3000,
      refresh: false,
      redirectOnUnauthorized: false,
    })
  } catch { /* telemetri tidak pernah mengganggu alur pengguna */ }
}

function getClient() {
  if (!client) {
    client = createTelemetryClient({
      send: sendEvents,
      deviceClass: DEVICE,
    })
  }
  return client
}

export function trackEvent(
  event: string,
  options: {
    outcome?: string
    errorCode?: string
    durationMs?: number
    props?: Record<string, unknown>
  } = {},
): void {
  if (telemetryDisabled()) return
  getClient().track(event, options)
}

export async function flushTelemetry(): Promise<void> {
  if (!client) return
  await client.flush()
}

/** Web Vitals tanpa dependensi: LCP, INP (event timing), CLS (layout-shift). */
export function initWebVitals(): void {
  if (vitalsStarted || telemetryDisabled()) return
  if (typeof window === 'undefined' || typeof PerformanceObserver === 'undefined') return
  vitalsStarted = true
  let lcp = 0
  let inp = 0
  let cls = 0

  try {
    new PerformanceObserver(list => {
      const entries = list.getEntries()
      const last = entries[entries.length - 1] as { startTime?: number } | undefined
      if (last?.startTime) lcp = Math.max(lcp, last.startTime)
    }).observe({ type: 'largest-contentful-paint', buffered: true })
  } catch { /* browser tidak mendukung LCP */ }

  try {
    new PerformanceObserver(list => {
      for (const entry of list.getEntries() as Array<{ duration?: number }>) {
        if (typeof entry.duration === 'number' && entry.duration > inp) inp = entry.duration
      }
    }).observe({ type: 'event', buffered: true, durationThreshold: 40 } as PerformanceObserverInit)
  } catch { /* browser tidak mendukung event timing */ }

  try {
    new PerformanceObserver(list => {
      for (const entry of list.getEntries() as Array<{ value?: number; hadRecentInput?: boolean }>) {
        if (!entry.hadRecentInput && typeof entry.value === 'number') cls += entry.value
      }
    }).observe({ type: 'layout-shift', buffered: true } as PerformanceObserverInit)
  } catch { /* browser tidak mendukung CLS */ }

  const report = () => {
    if (lcp > 0) trackEvent('web_vital.lcp', { durationMs: lcp })
    if (inp > 0) trackEvent('web_vital.inp', { durationMs: inp })
    if (cls > 0) trackEvent('web_vital.cls', { props: { value: Math.round(cls * 1000) / 1000 } })
    lcp = 0
    inp = 0
    cls = 0
  }

  window.addEventListener('pagehide', () => {
    report()
    void flushTelemetry()
  })
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'hidden') {
      report()
      void flushTelemetry()
    }
  })
}
