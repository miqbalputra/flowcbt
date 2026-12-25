// Indikator status sinkronisasi header runner. Dead-letter ditampilkan explicit
// agar rejection server tidak tampak seperti jawaban yang berhasil tersimpan.
import { useEffect, useState } from 'react'
import { getEngineState, subscribeSync, type EngineState } from '../lib/sync'
import { IconWifi, IconWifiOff, IconAlertCircle } from '@/components/icons'

export function ConnStatus({ short = false }: { short?: boolean }) {
  const [s, setS] = useState<EngineState>(getEngineState())
  useEffect(() => subscribeSync(setS), [])

  const rejected = s.deadLetters > 0
  const syncing = !rejected && (s.syncing || s.pending > 0)
  const varFg = !s.online || rejected ? 'var(--c-danger)' : syncing ? 'var(--c-warn)' : 'var(--c-success)'
  const varBg = !s.online || rejected ? 'var(--c-danger-soft)' : syncing ? 'var(--c-warn-soft)' : 'var(--c-success-soft)'
  const full = rejected
    ? `${s.deadLetters} event ditolak — periksa pengiriman`
    : !s.online ? 'Offline — tersimpan di perangkat'
      : syncing ? `Menyinkron (${s.pending})` : 'Tersimpan'
  const mini = rejected ? `Ditolak (${s.deadLetters})` : !s.online ? 'Offline' : syncing ? `Sinkron (${s.pending})` : 'Tersimpan'
  const label = short ? mini : full

  return (
    <span
      role={rejected ? 'alert' : 'status'}
      aria-label={label}
      title={s.lastError ? `${label} — ${s.lastError}` : label}
      className="badge shrink-0 border"
      style={{ background: varBg, color: varFg, borderColor: `color-mix(in srgb, ${varFg} 35%, transparent)` }}
    >
      {rejected ? <IconAlertCircle size={14} className="shrink-0" /> : s.online ? (
        syncing ? (
          <span aria-hidden className="relative flex h-2 w-2 shrink-0" style={{ color: varFg }}>
            <span className="absolute inline-flex h-full w-full animate-ping rounded-full opacity-60" style={{ background: 'currentColor' }} />
            <span className="relative inline-flex h-2 w-2 rounded-full" style={{ background: 'currentColor' }} />
          </span>
        ) : <IconWifi size={14} className="shrink-0" />
      ) : <IconWifiOff size={14} className="shrink-0" />}
      <span className="max-w-[10rem] truncate whitespace-nowrap">{label}</span>
    </span>
  )
}
