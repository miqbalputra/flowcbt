// Indikator status sinkronisasi header runner. Status memakai bahasa siswa:
// Tersimpan di perangkat / Sedang dikirim / Sudah diterima server / Gagal.
import { useEffect, useState } from 'react'
import { getEngineState, subscribeSync, type EngineState } from '../lib/sync'
import { IconWifi, IconWifiOff, IconAlertCircle } from '@/components/icons'
import { COPY, studentAnswerLabel, type StudentAnswerState } from '@/lib/messageCatalog'

const SHORT_LABEL: Record<StudentAnswerState, string> = {
  saved: 'Tersimpan',
  sending: 'Mengirim',
  received: 'Terkirim',
  failed: 'Gagal',
}

export function answerStateOf(s: EngineState): StudentAnswerState {
  if (s.deadLetters > 0) return 'failed'
  if (!s.online) return 'saved'
  if (s.syncing || s.pending > 0) return 'sending'
  return s.lastAckedAt ? 'received' : 'saved'
}

export function ConnStatus({ short = false }: { short?: boolean }) {
  const [s, setS] = useState<EngineState>(getEngineState())
  useEffect(() => subscribeSync(setS), [])

  const state = answerStateOf(s)
  const full = studentAnswerLabel(state)
  const label = short ? SHORT_LABEL[state] : full
  const varFg = state === 'failed' || !s.online ? 'var(--c-danger)'
    : state === 'sending' ? 'var(--c-warn)'
      : 'var(--c-success)'
  const varBg = state === 'failed' || !s.online ? 'var(--c-danger-soft)'
    : state === 'sending' ? 'var(--c-warn-soft)'
      : 'var(--c-success-soft)'

  return (
    <span
      role={state === 'failed' ? 'alert' : 'status'}
      aria-label={full}
      title={s.lastError ? `${full} — ${s.lastError}` : state === 'failed' ? COPY.student.failed : full}
      className="badge shrink-0 border"
      style={{ background: varBg, color: varFg, borderColor: `color-mix(in srgb, ${varFg} 35%, transparent)` }}
    >
      {state === 'failed' ? <IconAlertCircle size={14} className="shrink-0" /> : state === 'sending' ? (
        <span aria-hidden className="relative flex h-2 w-2 shrink-0" style={{ color: varFg }}>
          <span className="absolute inline-flex h-full w-full animate-ping rounded-full opacity-60" style={{ background: 'currentColor' }} />
          <span className="relative inline-flex h-2 w-2 rounded-full" style={{ background: 'currentColor' }} />
        </span>
      ) : s.online ? <IconWifi size={14} className="shrink-0" /> : <IconWifiOff size={14} className="shrink-0" />}
      <span className="max-w-[11rem] truncate whitespace-nowrap">{label}</span>
    </span>
  )
}
