// useLiveStream — hook EventSource untuk laporan real-time (PRD FR-9.3).
//
// Membuka SSE ke `/reports/live/stream`. EventSource tidak bisa mengirim
// header, jadi tiap koneksi TERLEBIH DULU meminta TIKET sekali-pakai
// (POST /reports/live/stream-ticket, auth header) lalu membuka stream
// dengan `?ticket=` — JWT tidak pernah muncul di URL/log akses.
// Ketangguhan:
//  - tiap (re)koneksi membaca token TERBARU (setelah refresh tidak 401 loop);
//  - kegagalan beruntun → fallback polling, lalu cooldown dan coba SSE lagi
//    (jangan jadi polling permanen hanya karena proxy sekali gagal);
//  - event `reconnect` dari server (batas sesi) → sambung ulang segera;
//  - satu koneksi dibagi semua komponen dengan path+param sama (Dashboard,
//    indeks Laporan, Laporan Live) dan ditutup saat tab tersembunyi (EF-02).
import { useEffect, useRef, useState } from 'react'
import { API_BASE, api } from './api'

export type LiveStreamStatus = 'connecting' | 'live' | 'polling'

const MAX_ERRORS = 4           // kegagalan beruntun → fallback polling
const COOLDOWN_MS = 2 * 60_000 // jeda sebelum mencoba SSE lagi setelah fallback

type DataListener = (data: unknown) => void
type StatusListener = (status: LiveStreamStatus) => void

type LiveConnection = {
  path: string
  qs: string
  listeners: Set<DataListener>
  statusListeners: Set<StatusListener>
  status: LiveStreamStatus
  active: boolean
  errors: number
  es: EventSource | null
  reconnectTimer: ReturnType<typeof setTimeout> | null
}

const connections = new Map<string, LiveConnection>()
let paused = false
let visibilityBound = false

function pageHidden(): boolean {
  return typeof document !== 'undefined' && document.hidden
}

function streamKey(path: string, qs: string): string {
  return `${path}?${qs}`
}

function notifyStatus(conn: LiveConnection, status: LiveStreamStatus) {
  if (conn.status === status) return
  conn.status = status
  for (const listener of conn.statusListeners) listener(status)
}

function clearTimer(conn: LiveConnection) {
  if (conn.reconnectTimer !== null) {
    clearTimeout(conn.reconnectTimer)
    conn.reconnectTimer = null
  }
}

function closeSocket(conn: LiveConnection) {
  conn.es?.close()
  conn.es = null
}

function stopConnection(conn: LiveConnection) {
  conn.active = false
  clearTimer(conn)
  closeSocket(conn)
}

function schedule(conn: LiveConnection, delay: number, fn: () => void) {
  clearTimer(conn)
  conn.reconnectTimer = setTimeout(() => {
    conn.reconnectTimer = null
    if (conn.active) fn()
  }, delay)
}

function failConnection(conn: LiveConnection) {
  if (!conn.active) return
  conn.errors++
  if (conn.errors >= MAX_ERRORS) {
    notifyStatus(conn, 'polling')
    schedule(conn, COOLDOWN_MS, () => {
      if (!conn.active) return
      conn.errors = 0
      notifyStatus(conn, 'connecting')
      void connect(conn)
    })
    return
  }
  schedule(conn, 1000 * conn.errors, () => { void connect(conn) })
}

async function connect(conn: LiveConnection) {
  if (!conn.active || paused || pageHidden()) return
  let ticket = ''
  try {
    // minta tiket sekali-pakai — JWT tetap di header, tidak di URL
    const t = await api<{ data?: { ticket?: string }; ticket?: string }>('/reports/live/stream-ticket', { method: 'POST' })
    ticket = t?.data?.ticket ?? t?.ticket ?? ''
  } catch {
    /* gagal minta tiket → dihitung error & di-retry oleh handler bawah */
  }
  if (!conn.active) return
  if (!ticket) {
    failConnection(conn)
    return
  }
  const url = `${API_BASE}${conn.path}?ticket=${encodeURIComponent(ticket)}&${conn.qs}`
  const es = new EventSource(url)
  conn.es = es

  es.addEventListener('snapshot', ev => {
    conn.errors = 0
    notifyStatus(conn, 'live')
    try {
      const data = JSON.parse((ev as MessageEvent).data)
      for (const listener of conn.listeners) listener(data)
    } catch {
      /* snapshot rusak — tunggu snapshot berikutnya */
    }
  })
  es.addEventListener('reconnect', () => {
    // server menutup (batas sesi) — sambung ulang segera dengan tiket baru
    closeSocket(conn)
    if (conn.active) schedule(conn, 300, () => { void connect(conn) })
  })
  es.addEventListener('error', () => {
    closeSocket(conn)
    failConnection(conn)
  })
}

function startConnection(conn: LiveConnection) {
  if (conn.active || paused || pageHidden()) return
  conn.active = true
  conn.errors = 0
  void connect(conn)
}

function ensureVisibilityBinding() {
  if (visibilityBound || typeof document === 'undefined') return
  visibilityBound = true
  document.addEventListener('visibilitychange', () => {
    paused = document.hidden
    for (const conn of connections.values()) {
      if (paused) {
        stopConnection(conn)
        notifyStatus(conn, 'connecting')
      } else if (conn.listeners.size > 0) {
        notifyStatus(conn, 'connecting')
        startConnection(conn)
      }
    }
  })
}

function subscribe(
  path: string,
  qs: string,
  onData: DataListener,
  onStatus: StatusListener,
): () => void {
  ensureVisibilityBinding()
  const key = streamKey(path, qs)
  let conn = connections.get(key)
  if (!conn) {
    conn = {
      path,
      qs,
      listeners: new Set(),
      statusListeners: new Set(),
      status: 'connecting',
      active: false,
      errors: 0,
      es: null,
      reconnectTimer: null,
    }
    connections.set(key, conn)
  }
  conn.listeners.add(onData)
  conn.statusListeners.add(onStatus)
  onStatus(conn.status)
  paused = pageHidden()
  startConnection(conn)

  return () => {
    conn!.listeners.delete(onData)
    conn!.statusListeners.delete(onStatus)
    if (conn!.listeners.size === 0) {
      stopConnection(conn!)
      connections.delete(key)
    }
  }
}

export function useLiveStream(
  path: string,
  params: Record<string, string>,
  onData: (data: unknown) => void,
  enabled = true,
): LiveStreamStatus {
  const [status, setStatus] = useState<LiveStreamStatus>('connecting')
  const dataRef = useRef(onData)
  dataRef.current = onData

  // Stabilkan query string agar effect tidak jalan berulang.
  const qs = new URLSearchParams(params).toString()
  const qsRef = useRef(qs)
  qsRef.current = qs

  useEffect(() => {
    if (!enabled) {
      setStatus('polling')
      return
    }
    return subscribe(
      path,
      qsRef.current,
      data => dataRef.current(data),
      setStatus,
    )
  }, [path, qs, enabled])

  return status
}
