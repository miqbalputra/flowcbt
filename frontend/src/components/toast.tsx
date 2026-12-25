// Komponen toast sederhana — dipakai: import { toast } from '@/components/toast'
import { useEffect, useRef, useState, type ComponentType, type ReactNode } from 'react'
import { IconAlertCircle, IconCheck, IconInfo, IconWarn, IconX } from '@/components/icons'

export type ToastKind = 'success' | 'error' | 'info' | 'warn'
export type ToastOptions = {
  /** Milidetik sebelum toast hilang. 0 = tetap tampil sampai ditutup pengguna. */
  duration?: number
}
type Item = { id: number; msg: string; kind: ToastKind }
type Push = (msg: string, kind: ToastKind, options?: ToastOptions) => void

let push: Push | null = null

const DEFAULT_DURATION: Record<ToastKind, number> = {
  success: 3500,
  info: 4500,
  warn: 6500,
  error: 7500,
}

/** Tampilkan pesan singkat di bawah layar: toast('Tersimpan', 'success')
 *  Opsi ketiga: toast('Periksa lagi', 'warn', { duration: 0 }) untuk pesan yang
 *  perlu dibaca atau ditindaklanjuti tanpa terburu-buru. */
export function toast(msg: string, kind: ToastKind = 'info', options: ToastOptions = {}) {
  push?.(msg, kind, options)
}

const COLORS: Record<ToastKind, string> = {
  success: 'var(--c-success)',
  error: 'var(--c-danger)',
  info: 'var(--c-primary)',
  warn: 'var(--c-warn)',
}
const ICONS: Record<ToastKind, ComponentType<{ size?: number }>> = {
  success: IconCheck, error: IconAlertCircle, info: IconInfo, warn: IconWarn,
}
const CHIP: Record<ToastKind, string> = {
  success: 'bg-success-soft text-success',
  error: 'bg-danger-soft text-danger',
  info: 'bg-primary-soft text-primary',
  warn: 'bg-warn-soft text-warn',
}

export function ToastProvider({ children }: { children: ReactNode }) {
  const [items, setItems] = useState<Item[]>([])
  const seq = useRef(0)
  const timers = useRef(new Map<number, number>())

  useEffect(() => {
    const dismiss = (id: number) => {
      const timer = timers.current.get(id)
      if (timer !== undefined) {
        window.clearTimeout(timer)
        timers.current.delete(id)
      }
      setItems(prev => prev.filter(t => t.id !== id))
    }
    push = (msg, kind, options = {}) => {
      const id = ++seq.current
      const duration = options.duration ?? DEFAULT_DURATION[kind]
      setItems(prev => [...prev.slice(-3), { id, msg, kind }])
      if (duration > 0) {
        timers.current.set(id, window.setTimeout(() => dismiss(id), duration))
      }
    }
    const active = timers.current
    return () => {
      push = null
      for (const timer of active.values()) window.clearTimeout(timer)
      active.clear()
    }
  }, [])

  function dismiss(id: number) {
    const timer = timers.current.get(id)
    if (timer !== undefined) {
      window.clearTimeout(timer)
      timers.current.delete(id)
    }
    setItems(prev => prev.filter(t => t.id !== id))
  }

  return (
    <>
      {children}
      <div
        aria-live="polite"
        aria-relevant="additions text"
        className="fixed bottom-4 inset-x-4 sm:left-auto sm:right-4 z-[70] flex flex-col gap-2 items-end pointer-events-none"
      >
        {items.map(t => {
          const Ico = ICONS[t.kind]
          const urgent = t.kind === 'error' || t.kind === 'warn'
          return (
            <div
              key={t.id}
              role={urgent ? 'alert' : 'status'}
              className="pointer-events-auto w-full max-w-sm rounded-lg border border-border bg-surface px-3.5 py-2.5 text-sm shadow-sm flex items-start gap-2.5"
              style={{ borderLeft: `3px solid ${COLORS[t.kind]}` }}
            >
              <span aria-hidden className={`mt-0.5 shrink-0 w-6 h-6 rounded-full flex items-center justify-center ${CHIP[t.kind]}`}>
                <Ico size={13} />
              </span>
              <span className="min-w-0 flex-1 break-words leading-snug">{t.msg}</span>
              <button
                type="button"
                onClick={() => dismiss(t.id)}
                className="-mr-1 -mt-1 inline-flex h-8 w-8 shrink-0 items-center justify-center rounded-md text-muted hover:bg-canvas hover:text-text focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary"
                aria-label="Tutup notifikasi"
              >
                <IconX size={14} />
              </button>
            </div>
          )
        })}
      </div>
    </>
  )
}
