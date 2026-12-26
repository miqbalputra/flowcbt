// Kerangka Area Siswa — "Portal Ujian" gaya lembaga ujian nasional.
// Kepala institusional gelap + garis aksen biru, konten terpusat, footer resmi.
// Menyediakan TextField ber-ikon, Panel, MetaRow, EmptyState — tanpa emoji.
import { useEffect, useState, type InputHTMLAttributes, type ReactNode } from 'react'
import { Navigate, useNavigate } from 'react-router-dom'
import { LogoMark, IconEmpty, IconLogout } from '@/components/icons'
import { ThemeToggle } from '@/components/ThemeToggle'
import { HelpButton } from '@/components/HelpPanel'
import { logoutErrorDetail, logoutErrorMessage, type LogoutResult } from '@/lib/logout'
import { COPY } from '@/lib/messageCatalog'
import { studentLogoutWithResult } from '../lib/student-api'
import { getStudentTabBinding, isStudentTabBindingCurrent } from '../lib/session'
import { ConnStatus } from './ConnStatus'

export function SiswaLayout({
  title,
  subtitle,
  titleIcon,
  children,
  width = 'md',
  footerNote,
}: {
  title: string
  subtitle?: string
  titleIcon?: ReactNode
  children: ReactNode
  /** md = 768px (default), lg = 1024px, xl = 1200px (halaman ujian) */
  width?: 'md' | 'lg' | 'xl'
  footerNote?: string
}) {
  const max = width === 'xl' ? 'max-w-6xl' : width === 'lg' ? 'max-w-5xl' : 'max-w-3xl'
  const nav = useNavigate()
  const tabBinding = getStudentTabBinding()
  const bindingStale = !isStudentTabBindingCurrent(tabBinding)
  const [loggingOut, setLoggingOut] = useState(false)
  const [logoutRecovery, setLogoutRecovery] = useState<LogoutResult | null>(null)
  const [, setStorageVersion] = useState(0)
  useEffect(() => {
    const onStorage = () => setStorageVersion(version => version + 1)
    window.addEventListener('storage', onStorage)
    return () => window.removeEventListener('storage', onStorage)
  }, [])
  const cleanupError = logoutRecovery?.cleanupError
  const dataMayRemain = Boolean(logoutRecovery?.dataMayRemain || cleanupError)
  const acknowledgmentRequired = Boolean(
    logoutRecovery?.applied && !logoutRecovery.confirmed && !logoutRecovery.cleanupError,
  )
  // Generation sengaja berubah setelah wipe berhasil. Jangan jadikan perubahan
  // tersebut redirect otomatis sebelum pengguna mengakui status server ambiguous.
  const logoutTransitionPending = loggingOut || dataMayRemain || acknowledgmentRequired
  const stale = bindingStale && !logoutTransitionPending
  async function logout(forceLocal = false) {
    if (loggingOut) return
    const expected = getStudentTabBinding()
    if (!isStudentTabBindingCurrent(expected)) {
      setLogoutRecovery({ status: 'stale', confirmed: false, applied: false, retryRequired: false })
      return
    }
    setLoggingOut(true)
    setLogoutRecovery(null)
    try {
      const result = await studentLogoutWithResult({ forceLocal, expectedBinding: expected })
      if (result.applied && result.confirmed) {
        nav('/s/login', { replace: true })
        return
      }
      // applied + unconfirmed tetap ditahan untuk acknowledgment M3.
      setLogoutRecovery(result)
    } finally {
      setLoggingOut(false)
    }
  }
  if (stale) return <Navigate to="/s/login" replace state={{ stale: true }} />
  return (
    <div className="flex min-h-dvh flex-col bg-bg text-text">
      <header className="appbar sticky top-0 z-40">
        <div className={`mx-auto flex h-14 w-full ${max} items-center gap-3 px-4`}>
          <LogoMark size={22} />
          <div className="hidden shrink-0 border-l border-ink-line pl-3 sm:block">
            <div className="text-[13px] font-bold leading-tight tracking-tight">Nilayku</div>
            <div className="text-[10px] uppercase tracking-wider text-ink-muted">Sistem Ujian</div>
          </div>
          <div className="min-w-0 flex-1">
            <h1 className="flex items-center gap-1.5 truncate text-sm font-semibold leading-tight sm:text-[15px]">
              {titleIcon && <span className="shrink-0 text-ink-muted" aria-hidden>{titleIcon}</span>}
              <span className="truncate">{title}</span>
            </h1>
            {subtitle && <div className="truncate text-[11px] text-ink-muted">{subtitle}</div>}
          </div>
          <div className="flex shrink-0 items-center gap-1.5">
            <span className="hidden sm:block"><ConnStatus /></span>
            <ThemeToggle tone="inverse" />
            <button
              type="button"
              onClick={() => void logout()}
              disabled={loggingOut}
              className="inline-flex h-11 w-11 items-center justify-center rounded-md text-ink-muted hover:bg-white/10 hover:text-white disabled:opacity-50"
              aria-label={loggingOut ? 'Sedang keluar' : 'Keluar dari akun siswa'}
              title="Keluar dan bersihkan sesi di perangkat ini"
            >
              <IconLogout size={17} />
            </button>
          </div>
        </div>
      </header>

      <main className={`mx-auto w-full ${max} flex-1 px-4 py-4 pb-10 sm:py-5`}>{children}</main>

      <footer className="border-t border-border bg-surface">
        <div className={`mx-auto flex w-full ${max} flex-col gap-1 px-4 py-3 text-[11px] text-muted sm:flex-row sm:items-center sm:justify-between`}>
          <span>Nilayku — Ujian tenang, nilai jelas.</span>
          <span className="flex flex-wrap items-center gap-1.5">
            <HelpButton compact />
            <span className="sm:hidden"><ConnStatus /></span>
            {footerNote ?? 'Hubungi pengawas bila mengalami kendala teknis.'}
          </span>
        </div>
      </footer>
      {logoutRecovery && !(logoutRecovery.applied && logoutRecovery.confirmed) && (
        <section
          className="fixed inset-x-4 bottom-4 z-[60] mx-auto max-w-md rounded-lg border border-warn-line bg-surface p-4 shadow-lg"
          role="alert"
          aria-label={acknowledgmentRequired
            ? 'Keluar dari akun belum selesai'
            : dataMayRemain ? 'Pembersihan data di perangkat belum selesai' : 'Keluar dari akun belum selesai'}
        >
          <p className="text-sm text-text">
            {acknowledgmentRequired
              ? COPY.logout.serverUnconfirmed
              : dataMayRemain
                ? cleanupError
                  ? logoutErrorMessage(cleanupError)
                  : COPY.logout.localCleanupFailed
                : logoutRecovery.status === 'stale'
                  ? logoutRecovery.confirmed
                    ? 'Akun lama sudah keluar dari server, tetapi tab ini kini memakai akun yang lebih baru. Data di perangkat tidak dihapus agar login baru tetap aman.'
                    : COPY.logout.newTabSession
                  : logoutRecovery.error
                    ? logoutErrorMessage(logoutRecovery.error)
                    : COPY.logout.localNotConfirmed}
          </p>
          <div className="mt-3 flex flex-wrap justify-end gap-2">
            {acknowledgmentRequired ? (
              <button
                type="button"
                className="btn-danger h-auto min-h-11 whitespace-normal px-3 py-2 text-left"
                onClick={() => nav('/s/login', { replace: true })}
              >
                {COPY.logout.acknowledge}
              </button>
            ) : (
              <>
                {!dataMayRemain && (
                  <button type="button" className="btn-quiet min-h-11" disabled={loggingOut} onClick={() => setLogoutRecovery(null)}>
                    {COPY.logout.cancel}
                  </button>
                )}
                {dataMayRemain ? (
                  <>
                    {bindingStale ? (
                      <button type="button" className="btn-quiet min-h-11" onClick={() => window.location.reload()}>
                        {COPY.logout.reload}
                      </button>
                    ) : (
                      <button
                        type="button"
                        className="btn-danger min-h-11"
                        disabled={loggingOut}
                        onClick={() => void logout(true)}
                      >
                        {COPY.logout.retryCleanup}
                      </button>
                    )}
                  </>
                ) : (
                  <>
                    {logoutRecovery.retryRequired && (
                      <button type="button" className="btn-primary min-h-11" disabled={loggingOut} onClick={() => void logout(false)}>
                        {COPY.logout.retryLogout}
                      </button>
                    )}
                    {logoutRecovery.status === 'unconfirmed' && (
                      <button type="button" className="btn-danger min-h-11" disabled={loggingOut} onClick={() => void logout(true)}>
                        {COPY.logout.logoutLocal}
                      </button>
                    )}
                  </>
                )}
              </>
            )}
          </div>
          {logoutErrorDetail(cleanupError ?? logoutRecovery.error) && (
            <details className="mt-2 text-xs text-muted">
              <summary className="cursor-pointer select-none">{COPY.common.technicalSummary}</summary>
              <p className="mono mt-1 break-words">{logoutErrorDetail(cleanupError ?? logoutRecovery.error)}</p>
            </details>
          )}
        </section>
      )}
    </div>
  )
}

/** Panel berjudul (gaya kartu formulir institusi). */
export function Panel({
  title,
  action,
  children,
  flush = false,
  icon,
  footer,
}: {
  title?: ReactNode
  action?: ReactNode
  children: ReactNode
  flush?: boolean
  icon?: ReactNode
  footer?: ReactNode
}) {
  return (
    <section className="panel">
      {(title || action) && (
        <header className="panel-hd">
          <h2 className="panel-title min-w-0">
            {icon && <span aria-hidden>{icon}</span>}
            <span className="truncate">{title}</span>
          </h2>
          {action && <div className="shrink-0">{action}</div>}
        </header>
      )}
      <div className={flush ? 'panel-bd-flush' : 'panel-bd'}>{children}</div>
      {footer && <footer className="panel-ft">{footer}</footer>}
    </section>
  )
}

/** Baris label–nilai untuk ringkasan identitas ujian. */
export function MetaRow({ label, value, mono = false }: { label: string; value: ReactNode; mono?: boolean }) {
  return (
    <div className="flex items-start justify-between gap-4 border-b border-border py-2 last:border-0">
      <dt className="shrink-0 text-xs text-muted">{label}</dt>
      <dd className={`min-w-0 text-right text-[13px] font-medium ${mono ? 'mono' : ''}`}>{value}</dd>
    </div>
  )
}

/** Input satu baris dgn ikon kiri (18px, muted, pl-9) — sebaris label. */
export function TextField({
  label,
  icon,
  mono = false,
  hint,
  ...rest
}: InputHTMLAttributes<HTMLInputElement> & {
  label: string
  icon?: ReactNode
  /** font-mono + tracking-widest + uppercase (kode/token/NIS). */
  mono?: boolean
  hint?: string
}) {
  const { id, className, ...others } = rest
  return (
    <div>
      <label className="auth-label" htmlFor={id}>{label}</label>
      <div className="relative">
        {icon && (
          <span
            aria-hidden
            className="pointer-events-none absolute left-3 top-1/2 -translate-y-1/2 text-muted [&_svg]:block"
          >
            {icon}
          </span>
        )}
        <input
          id={id}
          className={`auth-input ${icon ? 'pl-10' : ''} ${mono ? 'mono tracking-[0.18em] uppercase' : ''} ${className ?? ''}`}
          spellCheck={mono ? false : others.spellCheck}
          {...others}
        />
      </div>
      {hint && <p className="hint mt-1">{hint}</p>}
    </div>
  )
}

/** Empty state dgn ikon outline sederhana (tanpa emoji besar). */
export function EmptyState({ title, hint }: { title: string; hint?: string }) {
  return (
    <div className="flex flex-col items-center gap-2 px-4 py-10 text-center">
      <IconEmpty size={30} className="text-muted" />
      <p className="text-sm font-semibold">{title}</p>
      {hint && <p className="max-w-xs text-xs text-muted">{hint}</p>}
    </div>
  )
}
