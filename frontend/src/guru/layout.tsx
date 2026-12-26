// Kerangka aplikasi guru/admin — "Ruang Kerja" gaya portal institusi.
// Desktop: sidebar 240px (brand ink + grup navigasi + kartu pengguna),
// topbar tipis berisi jejak halaman. Mobile: bottom nav 5 slot + sheet.
import { useEffect, useRef, useState, type ComponentType } from 'react'
import { NavLink, Navigate, Outlet, useLocation, useNavigate } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import {
  api, clearStaffSession, getStaffTabBinding, isStaffTabBindingCurrent,
  logoutStaffSession, staffLogoutRequest,
} from '@/lib/api'
import { useAuth } from '@/stores/auth'
import { logoutErrorDetail, logoutErrorMessage, type LogoutResult } from '@/lib/logout'
import { COPY } from '@/lib/messageCatalog'
import { toast } from '@/components/toast'
import { ThemeToggle } from '@/components/ThemeToggle'
import { HelpButton } from '@/components/HelpPanel'
import { Modal } from '@/components/modal'
import { CommandPalette, useCommandPalette } from '@/components/CommandPalette'
import {
  LogoMark, IconBank, IconChart2, IconClass, IconCredit, IconDashboard,
  IconDots, IconExam, IconLogout, IconSearch, IconSettings, IconShield, IconStudents,
  IconChevronDown, IconTrendUp,
} from '@/components/icons'
import { asDict, unwrap } from './types'

type NavIco = ComponentType<{ size?: number }>

type NavItem = { to: string; label: string; Ico: NavIco }

const NAV_GROUPS: { label: string; items: NavItem[] }[] = [
  {
    label: 'Ringkasan',
    items: [{ to: '/dashboard', label: 'Dashboard', Ico: IconDashboard }],
  },
  {
    label: 'Akademik',
    items: [
      { to: '/classes', label: 'Kelas', Ico: IconClass },
      { to: '/students', label: 'Siswa', Ico: IconStudents },
      { to: '/question-sets', label: 'Bank Soal', Ico: IconBank },
      { to: '/exams', label: 'Ujian', Ico: IconExam },
    ],
  },
  {
    label: 'Analitik',
    items: [
      { to: '/reports', label: 'Laporan', Ico: IconChart2 },
      { to: '/cheating', label: 'Anti-Curang', Ico: IconShield },
      { to: '/telemetry', label: 'Telemetri', Ico: IconTrendUp },
    ],
  },
  {
    label: 'Akun',
    items: [
      { to: '/billing', label: 'Langganan', Ico: IconCredit },
      { to: '/settings', label: 'Pengaturan', Ico: IconSettings },
    ],
  },
]

const NAV = NAV_GROUPS.flatMap(g => g.items)

/** 4 rute utama di bottom nav mobile; sisanya masuk sheet "Lainnya" (FR-11.2) */
const MOBILE_NAV = [
  { to: '/dashboard', label: 'Dashboard', Ico: IconDashboard },
  { to: '/students', label: 'Siswa', Ico: IconStudents },
  { to: '/exams', label: 'Ujian', Ico: IconExam },
  { to: '/reports', label: 'Laporan', Ico: IconChart2 },
]
const MORE_KEYS = ['/classes', '/question-sets', '/cheating', '/telemetry', '/billing', '/settings']

function titleFor(pathname: string): string {
  const rules: [RegExp, string][] = [
    [/^\/cheating/, 'Anti-Curang'],
    [/^\/telemetry/, 'Telemetri'],
    [/^\/dashboard/, 'Dashboard'],
    [/^\/classes/, 'Kelas'],
    [/^\/students\/[^/]+/, 'Profil Siswa'],
    [/^\/students/, 'Siswa'],
    [/^\/question-sets\/[^/]+\/edit/, 'Editor Paket Soal'],
    [/^\/question-sets/, 'Bank Soal'],
    [/^\/exams\/new/, 'Buat Ujian'],
    [/^\/exams\/[^/]+\/cheating/, 'Laporan Kecurangan'],
    [/^\/exams\/[^/]+\/cards/, 'Kartu Ujian'],
    [/^\/exams\/[^/]+/, 'Detail Ujian'],
    [/^\/exams/, 'Ujian'],
    [/^\/reports\/live\/[^/]+/, 'Pantauan Live'],
    [/^\/reports\/live/, 'Laporan Live'],
    [/^\/reports\/history/, 'Riwayat Ujian'],
    [/^\/reports\/exams\/[^/]+/, 'Laporan Ujian'],
    [/^\/reports/, 'Laporan'],
    [/^\/billing/, 'Langganan'],
    [/^\/settings/, 'Pengaturan'],
  ]
  for (const [re, t] of rules) if (re.test(pathname)) return t
  return 'Nilayku'
}

/** Sesi masih dihidupkan dari token tersimpan (/auth/me) */
function SessionBoot() {
  return (
    <div className="flex min-h-dvh items-center justify-center p-6">
      <div className="w-full max-w-sm space-y-3 rounded-lg border border-border bg-surface p-6 text-center shadow-xs">
        <div className="flex items-center justify-center gap-2">
          <LogoMark size={26} />
          <h1 className="text-lg font-bold tracking-tight">Nilayku</h1>
        </div>
        <div className="skeleton mx-auto h-3 w-2/3" />
        <div className="skeleton h-9 w-full" />
        <p className="text-xs text-muted">Memuat sesi…</p>
      </div>
    </div>
  )
}

export default function ProtectedLayout() {
  const loc = useLocation()
  const navigate = useNavigate()
  const logoutLock = useRef(false)
  const [logoutRecovery, setLogoutRecovery] = useState<LogoutResult | null>(null)
  const [logoutBusy, setLogoutBusy] = useState(false)
  const { session, setSession, logout } = useAuth()
  const tabBinding = getStaffTabBinding()
  const accessToken = tabBinding.accessToken
  const bindingStale = !isStaffTabBindingCurrent(tabBinding)
  // Selama strict cleanup/retry, tombstone atau penghapusan parsial milik tab
  // ini tidak boleh langsung me-redirect sebelum error dan readback ditampilkan.
  const cleanupRetryPending = logoutBusy || Boolean(logoutRecovery?.dataMayRemain)
  const stale = bindingStale && !cleanupRetryPending
  const [, setStorageVersion] = useState(0)
  useEffect(() => {
    const onStorage = () => setStorageVersion(version => version + 1)
    window.addEventListener('storage', onStorage)
    return () => window.removeEventListener('storage', onStorage)
  }, [])

  const me = useQuery({
    queryKey: ['auth', 'me', tabBinding.accountId, tabBinding.generation],
    queryFn: async () => unwrap(await api('/auth/me', {
      scope: 'staff',
      refresh: false,
      redirectOnUnauthorized: false,
      sessionBinding: tabBinding,
    })),
    enabled: Boolean(accessToken) && !bindingStale && !cleanupRetryPending,
    retry: false,
    staleTime: 60_000,
  })
  const meUser = me.data ? asDict(me.data.user ?? me.data) : null
  const meUserId = String(meUser?.id ?? meUser?.user_id ?? '')
  const sessionUserId = session?.kind === 'staff' ? session.userId : ''

  function invalidateStaffSession() {
    void clearStaffSession(tabBinding).then(cleared => {
      if (cleared) logout()
    }).catch(() => { /* lock error tidak boleh menjadi unhandled rejection */ })
  }

  useEffect(() => {
    // Respons lama hanya boleh mengubah UI lokal tab ini. Jangan cleanup current
    // credential bila binding tab sudah kalah oleh commit tab lain.
    if (cleanupRetryPending) return
    if (bindingStale || !isStaffTabBindingCurrent(tabBinding)) {
      logout()
      return
    }
    if (!accessToken) return
    if (me.isError) {
      invalidateStaffSession()
      return
    }
    if (!meUser) return
    const role = String(meUser.role ?? '')
    if (!meUserId || !['owner', 'teacher', 'superadmin'].includes(role) ||
        (session?.kind === 'staff' && sessionUserId !== meUserId)) {
      // ID/role yang berubah tidak boleh mengisi Shell akun sebelumnya.
      invalidateStaffSession()
      return
    }
    if (session?.kind === 'staff') return
    if (!isStaffTabBindingCurrent(tabBinding)) {
      logout()
      return
    }
    setSession({
      kind: 'staff',
      userId: meUserId,
      role: role as 'owner' | 'teacher' | 'superadmin',
      tenantId: String(meUser.tenant_id ?? ''),
      name: String(meUser.full_name || meUser.name || 'Guru'),
    })
  }, [
    accessToken, stale, bindingStale, cleanupRetryPending, tabBinding.accountId, tabBinding.generation,
    me.isError, meUser, meUserId, session?.kind, sessionUserId, setSession, logout,
  ])

  async function handleLogout(forceLocal = false) {
    if (logoutLock.current) return
    logoutLock.current = true
    setLogoutBusy(true)
    setLogoutRecovery(null)
    // Snapshot lokal tab; bukan generation/current account yang dibaca saat klik.
    const expected = getStaffTabBinding()
    try {
      const result = await logoutStaffSession(expected, staffLogoutRequest, cleanupResult => {
        if (!cleanupResult.confirmed) toast('Data di perangkat ini sudah dibersihkan, tetapi kami belum bisa memastikan akun sudah keluar dari server.', 'warn', { duration: 0 })
        setLogoutRecovery(null)
        logout()
        navigate('/login', { replace: true })
      }, { forceLocal })
      if ((result.status === 'unconfirmed' && !result.applied) || result.dataMayRemain || result.cleanupError) {
        setLogoutRecovery(result)
        const error = result.cleanupError ?? result.error
        if (error) toast(logoutErrorMessage(error), 'error')
      } else if (result.status === 'stale') {
        toast(COPY.logout.newTabSession, 'info')
      }
    } finally {
      setLogoutBusy(false)
      logoutLock.current = false
    }
  }

  const staffSession = session?.kind === 'staff' ? session : null
  const staff = !stale && staffSession && me.data && meUserId === staffSession.userId ? staffSession : null
  const cleanupFailed = Boolean(logoutRecovery?.dataMayRemain || logoutRecovery?.cleanupError)
  const logoutDetail = logoutErrorDetail(logoutRecovery?.cleanupError ?? logoutRecovery?.error)
  const logoutRecoveryOverlay = logoutRecovery && !logoutRecovery.applied ? (
    <section
      className="fixed inset-x-4 bottom-20 z-[60] mx-auto max-w-md rounded-lg border border-warn-line bg-surface p-4 shadow-lg"
      role="alert"
      aria-label={cleanupFailed ? 'Pembersihan data di perangkat belum selesai' : 'Keluar dari akun belum selesai'}
    >
      <p className="text-sm text-text">
        {logoutRecovery.cleanupError
          ? logoutErrorMessage(logoutRecovery.cleanupError)
          : logoutRecovery.error ? logoutErrorMessage(logoutRecovery.error) : COPY.logout.localNotConfirmed}
      </p>
      {!cleanupFailed && <p className="mt-1 text-xs text-muted">{COPY.logout.localRetained}</p>}
      <div className="mt-3 flex flex-wrap justify-end gap-2">
        {cleanupFailed ? (
          logoutRecovery.retryRequired ? (
            <button
              type="button"
              className="btn-danger min-h-11"
              disabled={logoutBusy}
              onClick={() => void handleLogout(true)}
            >
              {COPY.logout.retryCleanup}
            </button>
          ) : (
            <button type="button" className="btn-quiet min-h-11" onClick={() => window.location.reload()}>
              {COPY.logout.reload}
            </button>
          )
        ) : (
          <>
            <button type="button" className="btn-quiet min-h-11" disabled={logoutBusy} onClick={() => setLogoutRecovery(null)}>{COPY.logout.cancel}</button>
            {logoutRecovery.retryRequired && (
              <button type="button" className="btn-primary min-h-11" disabled={logoutBusy} onClick={() => void handleLogout(false)}>
                {COPY.logout.retryLogout}
              </button>
            )}
            <button type="button" className="btn-danger min-h-11" disabled={logoutBusy} onClick={() => void handleLogout(true)}>
              {COPY.logout.logoutLocal}
            </button>
          </>
        )}
      </div>
      {logoutDetail && (
        <details className="mt-2 text-xs text-muted">
          <summary className="cursor-pointer select-none">{COPY.common.technicalSummary}</summary>
          <p className="mono mt-1 break-words">{logoutDetail}</p>
        </details>
      )}
    </section>
  ) : null
  if (stale) return <Navigate to="/login" replace state={{ from: loc.pathname, stale: true }} />
  if (staff) return (
    <>
      <Shell name={staff.name} role={staff.role} onLogout={() => { void handleLogout(false) }} />
      {logoutRecoveryOverlay}
    </>
  )
  if (!accessToken) return <Navigate to="/login" replace state={{ from: loc.pathname }} />
  // Shell hanya dirender setelah /auth/me mengonfirmasi ID akun yang sama.
  return <><SessionBoot />{logoutRecoveryOverlay}</>
}

function Shell({ name, role, onLogout }: { name: string; role?: string; onLogout: () => void }) {
  const loc = useLocation()
  const title = titleFor(loc.pathname)
  const [moreOpen, setMoreOpen] = useState(false)
  const palette = useCommandPalette()
  const moreItems = NAV.filter(item => MORE_KEYS.includes(item.to))
  const moreActive = MORE_KEYS.some(p => loc.pathname.startsWith(p))
  const initials = name.trim().split(/\s+/).slice(0, 2).map(w => w.charAt(0)).join('').toUpperCase() || 'G'
  const roleLabel = role === 'superadmin' ? 'Super Admin' : role === 'teacher' ? 'Guru' : 'Admin Sekolah'

  return (
    <div className="min-h-dvh bg-bg lg:flex">
      {/* ================= SIDEBAR DESKTOP ================= */}
      <aside className="sticky top-0 hidden h-dvh w-[244px] shrink-0 flex-col border-r border-border bg-surface lg:flex">
        <div className="flex items-center gap-2.5 border-b border-border px-4 py-3.5">
          <LogoMark size={30} />
          <div className="min-w-0">
            <div className="text-[15px] font-bold leading-tight tracking-tight">Nilayku</div>
            <div className="text-[11px] text-muted">Ujian tenang, nilai jelas.</div>
          </div>
        </div>

        <nav className="flex-1 space-y-4 overflow-y-auto px-2.5 py-3.5" aria-label="Navigasi utama">
          {NAV_GROUPS.map(group => (
            <div key={group.label}>
              <div className="px-2 pb-1.5 text-[10px] font-bold uppercase tracking-[0.09em] text-muted">{group.label}</div>
              <div className="space-y-0.5">
                {group.items.map(item => (
                  <NavLink
                    key={item.to}
                    to={item.to}
                    end={item.to === '/reports'}
                    className={({ isActive }) =>
                      `flex min-h-11 items-center gap-2.5 rounded-md border px-2.5 text-sm transition-colors ${
                        isActive
                          ? 'border-primary-line bg-primary-soft font-semibold text-primary'
                          : 'border-transparent text-muted hover:bg-canvas hover:text-text'
                      }`
                    }
                  >
                    <span aria-hidden className="flex w-5 justify-center"><item.Ico size={17} /></span>
                    <span className="truncate">{item.label}</span>
                  </NavLink>
                ))}
              </div>
            </div>
          ))}
        </nav>

        <div className="border-t border-border p-2.5">
          <div className="flex items-center gap-2.5 rounded-md px-1.5 py-2">
            <span aria-hidden className="mono flex h-8 w-8 shrink-0 items-center justify-center rounded-md bg-ink text-[11px] font-bold text-ink-fg">
              {initials}
            </span>
            <div className="min-w-0 flex-1">
              <div className="truncate text-[13px] font-semibold leading-tight">{name}</div>
              <div className="truncate text-[11px] text-muted">{roleLabel}</div>
            </div>
            <button type="button" onClick={onLogout} title="Keluar" aria-label="Keluar" className="btn-quiet h-11 w-11 !p-0">
              <IconLogout size={16} />
            </button>
          </div>
        </div>
      </aside>

      {/* ================= AREA KONTEN ================= */}
      <div className="min-w-0 flex-1 pb-[68px] lg:pb-0">
        <header className="sticky top-0 z-30 border-b border-border bg-surface">
          <div className="flex h-14 items-center gap-2 px-3 sm:px-5">
            <div className="flex min-w-0 flex-1 items-center gap-2">
              <span className="hidden text-xs text-muted sm:inline">Nilayku</span>
              <span aria-hidden className="hidden text-muted sm:inline">/</span>
              <div className="truncate text-sm font-semibold sm:text-[15px]">{title}</div>
            </div>
            <span className="hidden max-w-40 truncate text-xs text-muted md:inline">{name}</span>
            <button
              type="button"
              onClick={() => palette.setOpen(true)}
              className="btn-quiet flex h-11 min-w-11 items-center gap-2 !px-2.5 text-xs text-muted"
              title="Navigasi cepat (Ctrl+K)"
            >
              <IconSearch size={15} aria-hidden />
              <span className="hidden lg:inline">Cari…</span>
              <kbd className="mono hidden rounded border border-border bg-canvas px-1 text-[10px] xl:inline">Ctrl K</kbd>
              <span className="sr-only">Buka navigasi cepat halaman, fitur, dan bantuan</span>
            </button>
            <HelpButton />
            <ThemeToggle />
            <button
              type="button"
              onClick={onLogout}
              aria-label="Keluar"
              title="Keluar"
              className="btn-quiet h-11 w-11 shrink-0 !p-0"
            >
              <IconLogout size={18} />
            </button>
          </div>
        </header>
        <main id="main-content" tabIndex={-1} className="mx-auto w-full max-w-[1240px] px-3 py-4 outline-none sm:px-5 sm:py-5 lg:px-7 lg:py-6">
          <Outlet />
        </main>
      </div>

      {/* ================= BOTTOM NAV MOBILE ================= */}
      <nav
        className="safe-bottom fixed inset-x-0 bottom-0 z-40 flex border-t border-border bg-surface lg:hidden"
        aria-label="Menu utama"
      >
        {MOBILE_NAV.map(item => (
          <NavLink
            key={item.to}
            to={item.to}
            className={({ isActive }) =>
              `flex min-h-14 min-w-0 flex-1 flex-col items-center justify-center gap-1 border-t-2 px-1 py-1.5 text-center text-[11px] leading-tight ${
                isActive ? 'border-primary font-semibold text-primary' : 'border-transparent text-muted'
              }`
            }
          >
            <span aria-hidden><item.Ico size={20} /></span>
            {item.label}
          </NavLink>
        ))}
        <button
          type="button"
          onClick={() => setMoreOpen(true)}
          aria-haspopup="dialog"
          aria-expanded={moreOpen}
          className={`flex min-h-14 min-w-0 flex-1 flex-col items-center justify-center gap-1 border-t-2 px-1 py-1.5 text-center text-[11px] leading-tight ${
            moreActive ? 'border-primary font-semibold text-primary' : 'border-transparent text-muted'
          }`}
        >
          <span aria-hidden><IconDots size={20} /></span>
          Lainnya
        </button>
      </nav>

      <Modal open={moreOpen} onClose={() => setMoreOpen(false)} title="Menu lainnya">
        <div className="grid grid-cols-2 gap-2">
          {moreItems.map(item => (
            <NavLink
              key={item.to}
              to={item.to}
              onClick={() => setMoreOpen(false)}
              className={({ isActive }) =>
                `flex min-h-11 items-center gap-2.5 rounded-md border px-3 text-sm ${
                  isActive ? 'border-primary-line bg-primary-soft font-semibold text-primary' : 'border-border hover:bg-canvas'
                }`
              }
            >
              <span aria-hidden><item.Ico size={16} /></span>
              <span className="truncate">{item.label}</span>
            </NavLink>
          ))}
        </div>
        <div className="flex min-h-11 items-center justify-between rounded-md border border-border px-3 text-sm">
          <span>Tema tampilan</span>
          <ThemeToggle />
        </div>
      </Modal>

      <CommandPalette open={palette.open} onClose={() => palette.setOpen(false)} />
    </div>
  )
}
