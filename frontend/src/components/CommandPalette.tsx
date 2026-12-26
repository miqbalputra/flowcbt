// Navigasi cepat lokal (Ctrl+K / Cmd+K). Modul pencarian entitas backend `/search`
// belum di-mount, sehingga palette ini dengan sengaja hanya mencari halaman/fitur
// yang benar-benar terdaftar—tanpa request 404 atau kontrol pura-pura.
import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { useNavigate } from 'react-router-dom'
import {
  IconSearch, IconX, IconBank, IconExam, IconStudents, IconClass,
  IconDashboard, IconChart2, IconShield, IconSettings, IconCredit,
  IconClock, IconPlay, IconPlus, IconGrid, IconClipboard, IconInfo,
} from '@/components/icons'
import { searchHelp } from '@/lib/helpContent'
import { useDialogA11y } from './useDialogA11y'

type Hit = {
  id: string
  title: string
  sub: string
  to: string
  group: string
  Icon?: typeof IconSearch
  tone?: string
}
type PageEntry = {
  to: string
  label: string
  sub: string
  Icon: typeof IconSearch
  keywords: string[]
  tone: string
}

const GROUP_TONE: Record<string, string> = {
  pages: 'border-border bg-canvas text-muted',
  exams: 'border-primary-line bg-primary-soft text-primary',
  qsets: 'border-warn-line bg-warn-soft text-warn',
  students: 'border-success-line bg-success-soft text-success',
  classes: 'border-ink-line bg-canvas text-text',
}
const groupTone = (key: string) => GROUP_TONE[key] ?? GROUP_TONE.pages

const PAGES: PageEntry[] = [
  { to: '/dashboard', label: 'Dashboard', sub: 'Ringkasan hari ini', Icon: IconDashboard, tone: 'pages', keywords: ['beranda', 'utama', 'ringkasan', 'home', 'statistik', 'hari ini'] },
  { to: '/exams', label: 'Ujian', sub: 'Daftar semua ujian & tes', Icon: IconExam, tone: 'exams', keywords: ['ujian', 'tes', 'tes online', 'jadwal', 'daftar ujian', 'exam'] },
  { to: '/exams/new', label: 'Buat Ujian Baru', sub: 'Wizard membuat ujian', Icon: IconPlus, tone: 'exams', keywords: ['buat ujian', 'ujian baru', 'tambah ujian', 'buat tes', 'tes baru', 'new exam'] },
  { to: '/exams', label: 'Kartu Ujian', sub: 'Buka detail ujian lalu pilih Kartu Ujian', Icon: IconClipboard, tone: 'exams', keywords: ['kartu', 'kartu ujian', 'nomor peserta', 'pdf', 'unduh kartu', 'kartu peserta', 'whatsapp'] },
  { to: '/question-sets', label: 'Bank Soal', sub: 'Kumpulan paket soal', Icon: IconBank, tone: 'qsets', keywords: ['bank soal', 'soal', 'paket', 'buat soal', 'editor soal', 'kumpulan soal', 'kisi-kisi'] },
  { to: '/students', label: 'Siswa', sub: 'Data & akun siswa', Icon: IconStudents, tone: 'students', keywords: ['siswa', 'peserta', 'murid', 'import siswa', 'data siswa', 'nis', 'kelas siswa'] },
  { to: '/classes', label: 'Kelas', sub: 'Rombongan belajar', Icon: IconClass, tone: 'classes', keywords: ['kelas', 'rombel', 'rombongan belajar', 'kelas baru'] },
  { to: '/reports', label: 'Laporan', sub: 'Hasil & analitik nilai', Icon: IconChart2, tone: 'pages', keywords: ['laporan', 'hasil', 'nilai', 'analitik', 'grafik', 'rapor', 'statistik nilai'] },
  { to: '/reports/live', label: 'Pantauan Live', sub: 'Pantau peserta secara real-time', Icon: IconPlay, tone: 'pages', keywords: ['live', 'pantau', 'monitoring', 'real-time', 'langsung', 'sedang berlangsung', 'pantauan'] },
  { to: '/reports/history', label: 'Riwayat Ujian', sub: 'Arsip ujian yang sudah lewat', Icon: IconClock, tone: 'pages', keywords: ['riwayat', 'arsip', 'history', 'ujian lama', 'sudah lewat', 'lampau'] },
  { to: '/cheating', label: 'Anti-Curang', sub: 'Pantau & tinjau kecurangan', Icon: IconShield, tone: 'pages', keywords: ['anti curang', 'curang', 'kecurangan', 'salin', 'copy paste', 'monitor', 'pelanggaran'] },
  { to: '/telemetry', label: 'Telemetri', sub: 'Funnel, Web Vitals & sinkronisasi tanpa PII', Icon: IconChart2, tone: 'pages', keywords: ['telemetri', 'metrik', 'web vitals', 'performa', 'funnel', 'error'] },
  { to: '/billing', label: 'Langganan', sub: 'Paket, kuota & tagihan', Icon: IconCredit, tone: 'pages', keywords: ['langganan', 'paket', 'kuota', 'tagihan', 'bayar', 'billing', 'harga', 'upgrade', 'paket aktif'] },
  { to: '/settings', label: 'Pengaturan', sub: 'Akun, keamanan & preferensi', Icon: IconSettings, tone: 'pages', keywords: ['pengaturan', 'akun', 'profil', 'sandi', 'password', 'kata sandi', 'keamanan', 'tema', 'gelap terang', 'preferensi', 'sekolah'] },
]
const QUICK_PAGES = PAGES.slice(0, 6)

function matchPages(query: string): Hit[] {
  const normalized = query.trim().toLowerCase()
  const tokens = normalized.split(/\s+/).filter(Boolean)
  if (!tokens.length) return []
  return PAGES.map(page => {
    const label = page.label.toLowerCase()
    const haystack = `${label} ${page.sub.toLowerCase()} ${page.keywords.join(' ')}`
    if (!tokens.every(token => haystack.includes(token))) return null
    const score = label.startsWith(normalized) ? 3 : label.includes(tokens[0]) ? 2 : 1
    return { page, score }
  }).filter((item): item is { page: PageEntry; score: number } => item !== null)
    .sort((a, b) => b.score - a.score)
    .slice(0, 8)
    .map(({ page }) => ({
      id: `page-${page.to}-${page.label}`,
      title: page.label,
      sub: page.sub,
      to: page.to,
      group: 'Halaman & Fitur',
      Icon: page.Icon,
      tone: page.tone,
    }))
}

const RECENT_KEY = 'flowcbt.palette.recent'
type RecentItem = Pick<Hit, 'to' | 'title' | 'sub' | 'group'>

function loadRecents(): RecentItem[] {
  try {
    const raw: unknown = JSON.parse(localStorage.getItem(RECENT_KEY) || '[]')
    if (!Array.isArray(raw)) return []
    return raw.filter((value): value is RecentItem => {
      if (!value || typeof value !== 'object') return false
      const item = value as Record<string, unknown>
      // Buang riwayat lama ke route yang sudah dihapus atau bukan halaman lokal.
      return typeof item.to === 'string' && typeof item.title === 'string' &&
        PAGES.some(page => page.to === item.to && page.label === item.title)
    }).slice(0, 6).map(item => ({
      to: item.to,
      title: item.title,
      sub: typeof item.sub === 'string' ? item.sub : '',
      group: typeof item.group === 'string' ? item.group : 'Terakhir dibuka',
    }))
  } catch {
    return []
  }
}

function saveRecent(hit: Hit) {
  try {
    const item: RecentItem = { to: hit.to, title: hit.title, sub: hit.sub, group: hit.group }
    const rest = loadRecents().filter(recent => !(recent.to === item.to && recent.title === item.title))
    localStorage.setItem(RECENT_KEY, JSON.stringify([item, ...rest].slice(0, 6)))
  } catch { /* storage penuh/private mode: navigasi tetap berjalan */ }
}

function Highlight({ text, query }: { text: string; query: string }) {
  const index = text.toLowerCase().indexOf(query.toLowerCase())
  if (index < 0 || !query) return <span className="truncate">{text}</span>
  return (
    <span className="truncate">
      {text.slice(0, index)}
      <mark className="bg-transparent font-bold text-primary">{text.slice(index, index + query.length)}</mark>
      {text.slice(index + query.length)}
    </span>
  )
}

function IconBubble({ children, tone }: { children: ReactNode; tone: string }) {
  return <span aria-hidden className={`flex h-8 w-8 shrink-0 items-center justify-center rounded-full border ${groupTone(tone)}`}>{children}</span>
}

export function useCommandPalette() {
  const [open, setOpen] = useState(false)
  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === 'k') {
        event.preventDefault()
        setOpen(value => !value)
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [])
  return { open, setOpen }
}

export function CommandPalette({ open, onClose }: { open: boolean; onClose: () => void }) {
  const nav = useNavigate()
  const [queryText, setQueryText] = useState('')
  const [recent, setRecent] = useState<RecentItem[]>([])
  const [active, setActive] = useState(0)
  const inputRef = useRef<HTMLInputElement>(null)
  const panelRef = useRef<HTMLDivElement>(null)
  const listRef = useRef<HTMLDivElement>(null)
  const query = queryText.trim()

  useDialogA11y(open, onClose, panelRef, inputRef)

  const pageHits = useMemo(() => query.length < 2 ? [] : matchPages(query), [query])
  const helpHits = useMemo<Hit[]>(() => query.length < 2 ? [] : searchHelp(query).map(topic => ({
    id: `help-${topic.id}`,
    title: topic.title,
    sub: topic.summary,
    to: `/help?topic=${encodeURIComponent(topic.id)}`,
    group: 'Bantuan',
    Icon: IconInfo,
    tone: 'pages',
  })), [query])
  const emptyRows = useMemo<Hit[]>(() => [
    ...recent.map(item => ({ ...item, id: `recent-${item.to}-${item.title}`, group: 'Terakhir dibuka' })),
    ...QUICK_PAGES.map(page => ({
      id: `quick-${page.to}-${page.label}`,
      title: page.label,
      sub: page.sub,
      to: page.to,
      group: 'Jelajah',
      Icon: page.Icon,
      tone: page.tone,
    })),
  ], [recent])
  const flat = query.length < 2 ? emptyRows : [...pageHits, ...helpHits]

  useEffect(() => {
    if (!open) return
    setQueryText('')
    setActive(0)
    setRecent(loadRecents())
  }, [open])

  function go(hit: Hit) {
    if (query.length >= 2) saveRecent(hit)
    onClose()
    nav(hit.to)
  }

  useEffect(() => {
    if (!open) return
    const onKey = (event: KeyboardEvent) => {
      // Tombol clear/option memakai perilaku native Enter/Space sendiri.
      if (event.target !== inputRef.current) return
      if (event.key === 'ArrowDown') {
        event.preventDefault()
        setActive(value => flat.length ? (value + 1) % flat.length : 0)
      } else if (event.key === 'ArrowUp') {
        event.preventDefault()
        setActive(value => flat.length ? (value - 1 + flat.length) % flat.length : 0)
      } else if (event.key === 'Home') {
        event.preventDefault()
        setActive(0)
      } else if (event.key === 'End') {
        event.preventDefault()
        setActive(Math.max(0, flat.length - 1))
      } else if (event.key === 'Enter' && flat[active] && !event.isComposing) {
        event.preventDefault()
        go(flat[active])
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  })

  useEffect(() => setActive(value => Math.min(value, Math.max(0, flat.length - 1))), [flat.length])
  useEffect(() => {
    listRef.current?.querySelector(`[data-idx="${active}"]`)?.scrollIntoView({ block: 'nearest' })
  }, [active])

  if (!open || typeof document === 'undefined') return null
  const optionId = (index: number) => `cp-opt-${index}`

  const renderRow = (hit: Hit, index: number) => {
    const page = PAGES.find(item => item.to === hit.to && item.label === hit.title)
    const Icon = hit.Icon ?? page?.Icon ?? IconGrid
    const tone = hit.tone ?? page?.tone ?? 'pages'
    return (
      <button
        key={hit.id}
        type="button"
        id={optionId(index)}
        data-idx={index}
        role="option"
        aria-selected={index === active}
        className={`flex min-h-12 w-full items-center gap-3 rounded-lg px-2.5 text-left ${index === active ? 'bg-primary-soft' : 'hover:bg-canvas'}`}
        onMouseEnter={() => setActive(index)}
        onClick={() => go(hit)}
      >
        <IconBubble tone={tone}><Icon size={14} /></IconBubble>
        <span className="min-w-0 flex-1">
          <span className="block truncate text-sm font-medium"><Highlight text={hit.title} query={query} /></span>
          <span className="block truncate text-[11px] font-normal text-muted">{hit.sub}</span>
        </span>
        <span className="shrink-0 text-[10px] text-muted">{hit.group}</span>
      </button>
    )
  }

  return createPortal(
    <div
      className="cp-fade fixed inset-0 z-50 flex items-start justify-center bg-ink/45 px-4 backdrop-blur-[3px]"
      onMouseDown={event => { if (event.target === event.currentTarget) onClose() }}
    >
      <div
        ref={panelRef}
        tabIndex={-1}
        role="dialog"
        aria-modal="true"
        aria-labelledby="cp-title"
        aria-describedby="cp-help"
        className="cp-pop mt-[11vh] w-full max-w-xl overflow-hidden rounded-xl border border-border bg-surface shadow-lg outline-none"
      >
        <h2 id="cp-title" className="sr-only">Navigasi cepat Nilayku</h2>
        <div className="flex min-h-13 items-center gap-3 border-b border-border px-4">
          <IconSearch size={17} className="shrink-0 text-muted" aria-hidden />
          <input
            ref={inputRef}
            type="search"
            className="h-11 min-w-0 flex-1 bg-transparent text-[15px] outline-none placeholder:text-muted"
            placeholder="Cari halaman, fitur, atau bantuan (mis. kartu, offline, tema)…"
            value={queryText}
            onChange={event => setQueryText(event.target.value)}
            role="combobox"
            aria-expanded="true"
            aria-controls="cp-listbox"
            aria-activedescendant={flat[active] ? optionId(active) : undefined}
            aria-label="Kata kunci navigasi halaman, fitur, dan bantuan"
            aria-describedby="cp-help"
            autoComplete="off"
            spellCheck={false}
          />
          {queryText && (
            <button type="button" className="btn-quiet h-11 w-11 !p-0" aria-label="Bersihkan kata kunci" onClick={() => { setQueryText(''); inputRef.current?.focus() }}>
              <IconX size={14} />
            </button>
          )}
          <kbd className="mono hidden rounded-md border border-border bg-canvas px-1.5 py-0.5 text-[10px] font-medium text-muted sm:inline">ESC</kbd>
        </div>

        <div ref={listRef} id="cp-listbox" role="listbox" aria-label="Hasil navigasi" className="max-h-[48vh] overflow-y-auto overscroll-contain p-2">
          {query.length < 2 && recent.length > 0 && (
            <div className="px-2 pb-1 pt-2 text-[10px] font-bold uppercase tracking-[0.09em] text-muted">Terakhir dibuka</div>
          )}
          {query.length < 2 && recent.map((item, index) => renderRow({ ...item, id: `recent-${item.to}-${item.title}`, group: 'Terakhir dibuka' }, index))}
          {query.length < 2 && <div className="px-2 pb-1 pt-2 text-[10px] font-bold uppercase tracking-[0.09em] text-muted">Jelajah</div>}
          {query.length < 2 && QUICK_PAGES.map((page, index) => renderRow({
            id: `quick-${page.to}-${page.label}`,
            title: page.label,
            sub: page.sub,
            to: page.to,
            group: 'Jelajah',
            Icon: page.Icon,
            tone: page.tone,
          }, recent.length + index))}

          {query.length >= 2 && flat.length > 0 && (
            <>
              <div className="px-2 pb-1 pt-2 text-[10px] font-bold uppercase tracking-[0.09em] text-muted">Halaman, Fitur &amp; Bantuan · {flat.length}</div>
              {flat.map((hit, index) => renderRow(hit, index))}
            </>
          )}
          {query.length >= 2 && flat.length === 0 && (
            <div className="px-3 py-8 text-center">
              <p className="mb-1 text-sm font-medium">Tidak ada halaman, fitur, atau bantuan yang cocok untuk “{query}”</p>
              <p className="text-xs text-muted">Coba kata kunci lain, misalnya “ujian”, “siswa”, “offline”, “laporan”, atau “tema”.</p>
            </div>
          )}
        </div>

        <div id="cp-help" className="flex flex-wrap items-center gap-x-4 gap-y-1 border-t border-border bg-canvas/60 px-4 py-2 text-[11px] text-muted">
          <span><kbd className="mono rounded border border-border bg-surface px-1.5">↑↓</kbd> navigasi</span>
          <span><kbd className="mono rounded border border-border bg-surface px-1.5">Enter</kbd> buka</span>
          <span><kbd className="mono rounded border border-border bg-surface px-1.5">Esc</kbd> tutup</span>
          <span className="ml-auto hidden sm:inline">Pencarian halaman, fitur &amp; bantuan lokal</span>
        </div>
      </div>
    </div>,
    document.body,
  )
}
