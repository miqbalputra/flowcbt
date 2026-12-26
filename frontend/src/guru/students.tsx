// Daftar siswa (FR-3.2..3.4): CRUD, filter kelas, pencarian, import wizard, export, kuota.
// Tampilan Design System v3 "Portal Ujian": PageHeader + Panel, toolbar tabel, aksi massal.
import { useEffect, useRef, useState, type FormEvent } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useSearchParams } from 'react-router-dom'
import { useNavigate } from 'react-router-dom'
import { api } from '@/lib/api'
import { send } from './rpc'
import { toast } from '@/components/toast'
import { ConfirmDialog, Modal } from '@/components/modal'
import {
  Callout, EmptyState, ErrorBox, LoadMore, PageHeader, Panel, SearchBox,
  SkeletonRows, SortHeader, TableToolbar, sortRowsBy, type SortDir,
} from './ui'
import { IconCheck, IconCopy, IconDownload, IconPlus, IconStudents, IconUpload, IconWarn } from '@/components/icons'
import { asDict, asList, asDict as d, errCode, errMessage, GENDERS, qs, unwrap, unwrapList } from './types'
import { downloadFile, uploadFile } from '@/lib/upload'
import { useCursorPagination } from './useCursorPagination'
import { useAuth } from '@/stores/auth'
import { trackEvent } from '@/lib/telemetry'
import { buildImportCorrectionCsv, importPreviewStats, importRowProblem } from './studentImportUtils'
import {
  clearStudentImportDraft, commitStudentImportAfterDraftSave, createStudentImportKey, getStudentImportStorage,
  loadStudentImportDraft, parseStudentImportCommitResponse, saveStudentImportDraft,
  type StudentImportCommitRow, type StudentImportLogin, type StudentImportPreview,
  type StudentImportStep,
} from './studentImportState'

const PAGE = 25
const EMPTY = { full_name: '', gender: 'L', class_id: '', nis: '', birth_place: '', birth_date: '', phone: '', parent_phone: '' }

/* ------------------------- import wizard: stepper ------------------------- */

const IMPORT_STEPS: { key: 'upload' | 'preview' | 'done'; label: string }[] = [
  { key: 'upload', label: 'Berkas' },
  { key: 'preview', label: 'Pratinjau' },
  { key: 'done', label: 'Kartu login' },
]

function ImportSteps({ current }: { current: 'upload' | 'preview' | 'done' }) {
  const idx = IMPORT_STEPS.findIndex(s => s.key === current)
  return (
    <ol className="flex flex-wrap items-center gap-1.5 border-b border-border pb-3" aria-label="Langkah import">
      {IMPORT_STEPS.map((s, i) => {
        const done = i < idx
        const active = i === idx
        return (
          <li key={s.key} className="flex items-center gap-1.5">
            <span
              aria-hidden
              className={`mono flex h-6 w-6 shrink-0 items-center justify-center rounded border text-[11px] font-bold ${
                active
                  ? 'border-primary-bg bg-primary-bg text-primary-fg'
                  : done
                    ? 'border-success-line bg-success-soft text-success'
                    : 'border-border bg-canvas text-muted'
              }`}
            >
              {done ? <IconCheck size={12} /> : i + 1}
            </span>
            <span className={`text-xs ${active ? 'font-semibold text-text' : 'text-muted'}`}>{s.label}</span>
            {i < IMPORT_STEPS.length - 1 && <span aria-hidden className="mx-0.5 h-px w-5 bg-border-strong" />}
          </li>
        )
      })}
    </ol>
  )
}

/* --------------------------------- halaman -------------------------------- */

export default function Students() {
  const qc = useQueryClient()
  const nav = useNavigate()
  const [params, setParams] = useSearchParams()
  const session = useAuth(state => state.session)
  const importOwner = session?.kind === 'staff' && session.tenantId && session.userId
    ? `${session.tenantId}:${session.userId}`
    : ''
  const importStorage = getStudentImportStorage()
  const [initialImport] = useState(() => loadStudentImportDraft(importStorage, importOwner))

  const [classId, setClassId] = useState(params.get('class_id') ?? '')
  const [search, setSearch] = useState(params.get('q') ?? '')
  const [debounced, setDebounced] = useState(search)
  const [exportBusy, setExportBusy] = useState(false)
  const [templateBusy, setTemplateBusy] = useState(false)
  const [editing, setEditing] = useState<null | ({ id?: string } & typeof EMPTY)>(null)
  const [deleting, setDeleting] = useState<{ id: string; name: string } | null>(null)
  const [resetting, setResetting] = useState<{ id: string; name: string } | null>(null)
  const [newPass, setNewPass] = useState<string | null>(null)
  const [importOpen, setImportOpen] = useState(params.get('import') === '1' || Boolean(initialImport))
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    const t = window.setTimeout(() => setDebounced(search), 350)
    return () => window.clearTimeout(t)
  }, [search])
  const classes = useQuery({ queryKey: ['classes'], queryFn: async () => unwrapList(await api('/classes')) })
  const list = useCursorPagination(
    ['students', 'list', classId, debounced],
    cursor => `/students${qs({ class_id: classId || undefined, q: debounced || undefined, limit: PAGE, cursor: cursor || undefined })}`,
  )

  // ---- sort tabel (klik header: asc → desc → netral; hanya halaman aktif, directive §3A) ----
  type SortKey = 'name' | 'kelas'
  const [sort, setSort] = useState<{ key: SortKey; dir: SortDir } | null>(null)
  function toggleSort(key: SortKey) {
    setSort(prev => {
      if (!prev || prev.key !== key) return { key, dir: 'asc' }
      if (prev.dir === 'asc') return { key, dir: 'desc' }
      return null
    })
  }

  // ---- batch selection (checkbox per baris; hanya halaman aktif) ----
  const [selected, setSelected] = useState<Set<string>>(new Set())
  useEffect(() => { setSelected(new Set()) }, [classId, debounced])
  const rows = list.rows
  const pageIds = rows.map(r => String(r.id ?? '')).filter(Boolean)
  const allSelected = pageIds.length > 0 && pageIds.every(id => selected.has(id))
  const headCheckRef = useRef<HTMLInputElement>(null)
  useEffect(() => {
    if (headCheckRef.current) headCheckRef.current.indeterminate = selected.size > 0 && !allSelected
  }, [selected, allSelected])
  // Seleksi dipertahankan saat halaman berikutnya ditambahkan; filter/pencarian
  // mengosongkannya agar aksi massal tidak mengenai konteks data yang berbeda.

  function toggleRow(id: string) {
    setSelected(prev => {
      const n = new Set(prev)
      if (n.has(id)) n.delete(id)
      else n.add(id)
      return n
    })
  }
  function toggleAllRows() {
    setSelected(allSelected ? new Set() : new Set(pageIds))
  }

  // ---- aksi massal: pindah kelas & hapus — loop per siswa; satu gagal TIDAK menghentikan sisanya ----
  const [moveOpen, setMoveOpen] = useState(false)
  const [moveTarget, setMoveTarget] = useState('')
  const [moveBusy, setMoveBusy] = useState(false)
  const [delBatchOpen, setDelBatchOpen] = useState(false)
  type BatchFailure = { id: string; name: string; reason: string }
  const [batchResult, setBatchResult] = useState<{
    kind: 'move' | 'delete'; total: number; success: number; failures: BatchFailure[]; target?: string
  } | null>(null)
  const rowLabel = (id: string) => {
    const row = rows.find(r => String(r.id ?? '') === id)
    return String(row?.full_name ?? row?.name ?? id)
  }

  function batchIdempotencyKey(prefix: string): string {
    try {
      if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') return `${prefix}-${crypto.randomUUID()}`
    } catch { /* fallback di bawah */ }
    return `${prefix}-${Date.now()}-${Math.random().toString(36).slice(2, 10)}`
  }

  function resultsToFailures(
    ids: string[], labels: Record<string, string>, rawResults: Record<string, any>[],
    fallbackReason: string,
  ): { success: number; failures: BatchFailure[] } {
    const byId = new Map(rawResults.map(item => [String(item.id ?? ''), item]))
    const failures: BatchFailure[] = []
    let success = 0
    for (const id of ids) {
      const result = byId.get(id)
      if (result?.ok === true) success++
      else failures.push({
        id,
        name: labels[id] ?? id,
        reason: String(result?.error ?? fallbackReason),
      })
    }
    return { success, failures }
  }

  async function doMoveClass() {
    if (!moveTarget) { toast('Pilih kelas tujuan dulu', 'error'); return }
    const ids = [...selected]
    const labels = Object.fromEntries(ids.map(id => [id, rowLabel(id)]))
    const targetName = String(classOptions.find(c => String(c.id ?? '') === moveTarget)?.name ?? 'kelas tujuan')
    setBatchResult(null)
    setMoveBusy(true)
    try {
      const res = unwrap(await api('/students/batch/move-class', {
        method: 'POST',
        body: { ids, class_id: moveTarget },
        headers: { 'Idempotency-Key': batchIdempotencyKey('move') },
        timeoutMs: 60_000,
      }))
      const { success, failures } = resultsToFailures(ids, labels, asList(asDict(res).results), 'Gagal dipindahkan')
      setMoveOpen(false)
      setSelected(new Set())
      setBatchResult({ kind: 'move', total: ids.length, success, failures, target: targetName })
      if (failures.length === 0) toast(`${ids.length} siswa dipindahkan`, 'success')
      else toast(`Selesai: ${success} berhasil, ${failures.length} gagal`, success === 0 ? 'error' : 'warn')
      refresh()
    } catch (err) {
      toast(errMessage(err), 'error')
    } finally {
      setMoveBusy(false)
    }
  }

  async function doBatchDelete() {
    const ids = [...selected]
    const labels = Object.fromEntries(ids.map(id => [id, rowLabel(id)]))
    setBatchResult(null)
    setBusy(true)
    try {
      const res = unwrap(await api('/students/batch/deactivate', {
        method: 'POST',
        body: { ids },
        headers: { 'Idempotency-Key': batchIdempotencyKey('deactivate') },
        timeoutMs: 60_000,
      }))
      const { success, failures } = resultsToFailures(ids, labels, asList(asDict(res).results), 'Gagal dinonaktifkan')
      setDelBatchOpen(false)
      setSelected(new Set())
      setBatchResult({ kind: 'delete', total: ids.length, success, failures })
      if (failures.length === 0) toast(`${ids.length} siswa dihapus`, 'success')
      else toast(`Selesai: ${success} berhasil, ${failures.length} gagal`, success === 0 ? 'error' : 'warn')
      refresh()
    } catch (err) {
      toast(errMessage(err), 'error')
    } finally {
      setBusy(false)
    }
  }

  function refresh() {
    void qc.invalidateQueries({ queryKey: ['students'] })
    void qc.invalidateQueries({ queryKey: ['classes'] })
    void qc.invalidateQueries({ queryKey: ['dashboard'] })
  }

  // ---------- import wizard ----------
  const fileRef = useRef<HTMLInputElement>(null)
  const [step, setStep] = useState<StudentImportStep>(initialImport?.step ?? 'upload')
  const [preview, setPreview] = useState<StudentImportPreview | null>(initialImport?.preview ?? null)
  const [createdLogins, setCreatedLogins] = useState<StudentImportLogin[]>(initialImport?.createdLogins ?? [])
  const [importCounts, setImportCounts] = useState({ created: initialImport?.created ?? 0, skipped: initialImport?.skipped ?? 0 })
  const [commitRows, setCommitRows] = useState<StudentImportCommitRow[] | null>(initialImport?.commitRows ?? null)
  const [importKey, setImportKey] = useState(initialImport?.key ?? '')
  const [importStorageWarning, setImportStorageWarning] = useState(false)
  const [quotaExceeded, setQuotaExceeded] = useState(false)
  const importLock = useRef(false)
  const importStartedRef = useRef(0)

  // Simpan key, payload persis, dan kartu login per tenant+user sampai selesai/dibatalkan.
  useEffect(() => {
    if (!importOwner || !importKey || !preview || step === 'upload') return
    const saved = saveStudentImportDraft(importStorage, importOwner, {
      key: importKey,
      step,
      preview,
      commitRows,
      createdLogins,
      created: importCounts.created,
      skipped: importCounts.skipped,
    })
    setImportStorageWarning(!saved)
  }, [commitRows, createdLogins, importCounts, importKey, importOwner, importStorage, preview, step])

  const importPending = Boolean(importKey && preview && (step === 'preview' || importStorageWarning))
  useEffect(() => {
    if (!importPending) return
    const onBeforeUnload = (event: BeforeUnloadEvent) => {
      event.preventDefault()
      event.returnValue = step === 'done'
        ? 'Kartu login belum tersimpan permanen. Salin dan bagikan sekarang sebelum meninggalkan tab.'
        : importStorageWarning
          ? 'Import belum dikonfirmasi dan draft tidak dapat disimpan. Jangan meninggalkan tab sebelum respons lengkap diterima.'
          : 'Import belum dikonfirmasi. Key tersimpan di tab ini agar retry dapat memakai key yang sama.'
      return event.returnValue
    }
    window.addEventListener('beforeunload', onBeforeUnload)
    return () => window.removeEventListener('beforeunload', onBeforeUnload)
  }, [importPending, importStorageWarning, step])

  const rowProblem = (r: Record<string, any>): string => importRowProblem(r)

  function downloadCorrection() {
    if (!preview) return
    const csv = buildImportCorrectionCsv(preview.rows)
    const blob = new Blob([csv], { type: 'text/csv;charset=utf-8' })
    const url = URL.createObjectURL(blob)
    const a = document.createElement('a')
    a.href = url
    a.download = 'koreksi_import_siswa.csv'
    document.body.appendChild(a)
    a.click()
    a.remove()
    URL.revokeObjectURL(url)
    toast('Berkas koreksi diunduh — perbaiki lalu unggah ulang', 'success')
  }

  async function onUploadFile(f: File | null) {
    if (!f) return
    setBusy(true)
    importStartedRef.current = Date.now()
    try {
      const res = await uploadFile('/students/import/preview', f, undefined, 'staff')
      const d = asDict(res.data ?? res)
      const rows = asList(d.rows ?? d.data ?? d)
      setPreview({ rows, summary: asDict(d.summary) })
      setImportKey(createStudentImportKey())
      setCommitRows(null)
      setCreatedLogins([])
      setImportCounts({ created: 0, skipped: 0 })
      setQuotaExceeded(false)
      setStep('preview')
      trackEvent('funnel.student_import_started', {
        props: { page: '/students', count: rows.length },
        durationMs: Date.now() - importStartedRef.current,
      })
    } catch (err) {
      if (errCode(err) === 'QUOTA_EXCEEDED') setQuotaExceeded(true)
      trackEvent('funnel.student_import_started', {
        outcome: 'error', errorCode: errCode(err), props: { page: '/students' },
      })
      toast(errMessage(err), 'error')
    } finally {
      setBusy(false)
    }
  }

  async function commitImport() {
    if (!preview || importLock.current) return
    // Setelah percobaan pertama, jangan hitung ulang payload: request_hash retry harus sama.
    const validRows = commitRows ?? preview.rows.filter(row => !rowProblem(row)).map(row => ({
      name: String(row.name ?? row.full_name ?? '').trim(),
      gender: String(row.gender ?? '').trim().toUpperCase(),
      class_name: String(row.class_name ?? row.class_id ?? '').trim(),
      nis: String(row.nis ?? '').trim(),
    }))
    if (validRows.length === 0) { toast('Tidak ada baris valid untuk diimpor', 'error'); return }
    let key = importKey
    if (!key) {
      try { key = createStudentImportKey() } catch (err) {
        toast(errMessage(err), 'error')
        return
      }
    }
    if (!importKey) setImportKey(key)
    setCommitRows(validRows)
    importLock.current = true
    setBusy(true)
    let result: ReturnType<typeof parseStudentImportCommitResponse> | null = null
    try {
      const gate = await commitStudentImportAfterDraftSave(importStorage, importOwner, {
        key,
        step: 'preview',
        preview,
        commitRows: validRows,
        createdLogins,
        created: importCounts.created,
        skipped: importCounts.skipped,
      }, async () => await api('/students/import/commit', {
        method: 'POST',
        body: { rows: validRows },
        headers: { 'Idempotency-Key': key },
        timeoutMs: 60_000,
      }))
      if (!gate.saved) {
        setImportStorageWarning(true)
        setStep('preview')
        toast('Data import belum siap dikirim, jadi pengiriman dibatalkan sebelum mencapai server. Jangan unggah file baru; muat ulang halaman lalu coba kirim ulang data yang sama.', 'error', { duration: 0 })
        return
      }
      setImportStorageWarning(false)
      result = parseStudentImportCommitResponse(gate.value)
    } catch (err) {
      // Key, preview, commitRows, dan logins lama sengaja dipertahankan untuk replay.
      setStep('preview')
      if (errCode(err) === 'QUOTA_EXCEEDED') setQuotaExceeded(true)
      trackEvent('funnel.student_import_completed', {
        outcome: 'error', errorCode: errCode(err), props: { page: '/students', count: validRows.length },
      })
      toast(errMessage(err), 'error')
    } finally {
      importLock.current = false
      setBusy(false)
    }
    if (!result) return
    const doneSaved = saveStudentImportDraft(importStorage, importOwner, {
      key,
      step: 'done',
      preview,
      commitRows: validRows,
      createdLogins: result.logins,
      created: result.created,
      skipped: result.skipped,
    })
    setImportStorageWarning(!doneSaved)
    setCreatedLogins(result.logins)
    setImportCounts({ created: result.created, skipped: result.skipped })
    setStep('done')
    trackEvent('funnel.student_import_completed', {
      props: { page: '/students', count: result.created },
      durationMs: importStartedRef.current ? Date.now() - importStartedRef.current : undefined,
    })
    if (doneSaved) toast(`${result.created} siswa diimpor${result.skipped > 0 ? `, ${result.skipped} dilewati` : ''}`, 'success')
    else toast('Data siswa sudah masuk, tetapi kartu login belum tersimpan dengan aman di tab ini. Salin dan bagikan sekarang; jangan ulangi import.', 'warn', { duration: 0 })
    refresh()
  }

  function resetImport() {
    if (importLock.current) return
    clearStudentImportDraft(importStorage, importOwner)
    setStep('upload')
    setPreview(null)
    setCreatedLogins([])
    setImportCounts({ created: 0, skipped: 0 })
    setCommitRows(null)
    setImportKey('')
    setImportStorageWarning(false)
    setQuotaExceeded(false)
  }

  function closeImport() {
    if (importLock.current) return
    // Menutup modal bukan pembatalan: draft tetap dapat dilanjutkan setelah reload.
    setImportOpen(false)
  }

  function finishImport() {
    resetImport()
    setImportOpen(false)
  }

  // ---------- CRUD ----------
  /** Buka modal edit dengan data lengkap (list tak memuat data lahir & HP). */
  async function openEdit(id: string) {
    try {
      const d = unwrap(await api(`/students/${id}`))
      setEditing({
        id,
        full_name: String(d.full_name ?? d.name ?? ''),
        gender: String(d.gender ?? 'L').toUpperCase() === 'P' ? 'P' : 'L',
        class_id: String(d.class_id ?? ''),
        nis: String(d.nis ?? ''),
        birth_place: String(d.birth_place ?? ''),
        birth_date: String(d.birth_date ?? ''),
        phone: String(d.phone ?? ''),
        parent_phone: String(d.parent_phone ?? ''),
      })
    } catch (err) {
      toast(errMessage(err), 'error')
    }
  }

  async function save(e: FormEvent) {
    e.preventDefault()
    if (!editing) return
    if (editing.full_name.trim().length < 2) { toast('Nama siswa minimal 2 karakter', 'error'); return }
    if (!editing.id && !editing.class_id) { toast('Pilih kelas untuk siswa baru', 'error'); return }
    setBusy(true)
    const body: Record<string, unknown> = {
      name: editing.full_name.trim(),
      gender: editing.gender,
      birth_place: editing.birth_place.trim(),
      phone: editing.phone.trim(),
      parent_phone: editing.parent_phone.trim(),
    }
    if (editing.id || editing.class_id) body.class_id = editing.class_id
    if (editing.nis.trim()) body.nis = editing.nis.trim()
    // tanggal harus YYYY-MM-DD; kosong = hapus
    if (/^\d{4}-\d{2}-\d{2}$/.test(editing.birth_date)) body.birth_date = editing.birth_date
    try {
      if (editing.id) {
        await send(`/students/${editing.id}`, body, 'PUT')
        toast('Data siswa diperbarui', 'success')
      } else {
        await send('/students', body, 'POST')
        toast('Siswa ditambahkan', 'success')
      }
      setEditing(null)
      refresh()
    } catch (err) {
      if (errCode(err) === 'QUOTA_EXCEEDED') { setEditing(null); setQuotaExceeded(true) }
      toast(errMessage(err), 'error')
    } finally {
      setBusy(false)
    }
  }

  async function del() {
    if (!deleting) return
    setBusy(true)
    try {
      await api(`/students/${deleting.id}`, { method: 'DELETE' })
      toast('Siswa dihapus', 'success')
      setDeleting(null)
      refresh()
    } catch (err) {
      toast(errMessage(err), 'error')
    } finally {
      setBusy(false)
    }
  }

  async function resetPass() {
    if (!resetting) return
    setBusy(true)
    try {
      const res = unwrap(await api(`/students/${resetting.id}/reset-password`, { method: 'POST' }))
      const rd = asDict(res)
      setNewPass(String(rd.new_password ?? rd.temp_password ?? rd.password ?? '—'))
      setResetting(null)
      toast('Password baru dibuat', 'success')
    } catch (err) {
      toast(errMessage(err), 'error')
    } finally {
      setBusy(false)
    }
  }

  async function copyLogin(text: string, msg = 'Kartu login disalin') {
    try {
      await navigator.clipboard.writeText(text)
      toast(msg, 'success')
    } catch {
      toast('Gagal menyalin — salin manual ya', 'error')
    }
  }

  async function exportStudents() {
    setExportBusy(true)
    try {
      await downloadFile(
        `/students/export${qs({ class_id: classId || undefined, q: debounced || undefined, format: 'xlsx' })}`,
        'siswa.xlsx',
      )
      toast('Data siswa berhasil diunduh', 'success')
    } catch (err) {
      toast(errMessage(err), 'error')
    } finally {
      setExportBusy(false)
    }
  }

  async function downloadTemplate() {
    setTemplateBusy(true)
    try {
      await downloadFile('/students/import/template', 'template_import_siswa.xlsx')
      toast('Template import berhasil diunduh', 'success')
    } catch (err) {
      toast(errMessage(err), 'error')
    } finally {
      setTemplateBusy(false)
    }
  }

  const classOptions = classes.isError ? [] : classes.data ? classes.data.rows : []
  const previewStats = preview
    ? importPreviewStats(preview.rows)
    : { total: 0, valid: 0, problems: 0, duplicates: 0 }
  const validCount = previewStats.valid
  const problemCount = previewStats.problems
  const commitCount = commitRows?.length ?? validCount

  const shown = sort
    ? sortRowsBy(rows, r => (sort.key === 'name' ? (r.full_name ?? r.name) : r.class_name), sort.dir)
    : rows

  return (
    <div className="space-y-4">
      <PageHeader
        eyebrow="Data Akademik"
        title="Siswa"
        desc="Kelola data siswa, import massal, dan bagikan kartu login."
        icon={<IconStudents size={18} />}
        action={
          <>
            <button
              type="button"
              className="btn-ghost btn-sm"
              onClick={() => void exportStudents()}
              disabled={exportBusy}
              title="Unduh data siswa sesuai filter dalam format .xlsx"
            >
              <IconDownload size={14} /> {exportBusy ? 'Mengunduh…' : 'XLSX'}
            </button>
            <button type="button" className="btn-ghost btn-sm" onClick={() => setImportOpen(true)}>
              <IconUpload size={14} /> {importKey ? (step === 'done' ? 'Kartu login' : 'Lanjutkan import') : 'Impor banyak'}
            </button>
            <button type="button" className="btn-primary btn-sm" onClick={() => setEditing({ ...EMPTY })}>
              <IconPlus size={14} /> Tambah siswa
            </button>
          </>
        }
      />

      {quotaExceeded && (
        <Callout tone="warn" title="Kuota siswa habis" icon={<IconWarn size={16} />}>
          <p>Jumlah siswa sudah mencapai batas paket Anda. Tingkatkan paket untuk menambah siswa.</p>
          <button type="button" className="btn-primary btn-sm mt-2" onClick={() => nav('/billing')}>
            Tingkatkan paket
          </button>
        </Callout>
      )}

      {batchResult && (
        <Callout
          tone={batchResult.failures.length > 0 ? 'warn' : 'success'}
          title={batchResult.failures.length > 0 ? 'Sebagian aksi massal gagal' : 'Aksi massal selesai'}
        >
          <p className="text-sm">
            {batchResult.kind === 'move' ? 'Pindah kelas' : 'Hapus'}:{' '}
            <b className="mono">{batchResult.success}</b> berhasil dari <b className="mono">{batchResult.total}</b>
            {batchResult.target ? ` ke ${batchResult.target}` : ''}
            {batchResult.failures.length > 0 ? `, ${batchResult.failures.length} gagal:` : '.'}
          </p>
          {batchResult.failures.length > 0 && (
            <ul className="mt-1.5 max-h-40 space-y-1 overflow-y-auto text-xs">
              {batchResult.failures.map(item => (
                <li key={item.id}>
                  <b>{item.name}</b>: {item.reason}
                </li>
              ))}
            </ul>
          )}
          <button type="button" className="btn-ghost btn-sm mt-2" onClick={() => setBatchResult(null)}>
            Tutup ringkasan
          </button>
        </Callout>
      )}

      <Panel
        title="Daftar siswa"
        icon={<IconStudents size={15} />}
        flush
        footer={list.next ? (
          <LoadMore
            count={rows.length}
            label="siswa"
            busy={list.isFetchingNextPage}
            onClick={() => void list.fetchNextPage()}
          />
        ) : undefined}
      >
        <div className="border-b border-border p-3">
          <TableToolbar count={rows.length} label="siswa">
            <select
              className="input sm:!w-auto sm:max-w-52"
              value={classId}
              onChange={e => setClassId(e.target.value)}
              aria-label="Filter kelas"
            >
              <option value="">Semua kelas</option>
              {classOptions.map((c, i) => (
                <option key={c.id ?? i} value={String(c.id ?? '')}>{String(c.name ?? '')}</option>
              ))}
            </select>
            <SearchBox
              className="w-full sm:w-64"
              label="Cari nama, NIS, atau username"
              placeholder="Cari nama / NIS…"
              value={search}
              onChange={v => { setSearch(v); setParams(p => { const n = new URLSearchParams(p); if (v) n.set('q', v); else n.delete('q'); return n }) }}
            />
          </TableToolbar>
        </div>

        {/* toolbar batch — muncul saat ada baris dipilih (directive §3A) */}
        {selected.size > 0 && (
          <div className="flex flex-wrap items-center gap-2 border-b border-primary-line bg-primary-soft px-3 py-2">
            <span className="text-xs font-semibold text-primary">
              <span className="mono">{selected.size}</span> siswa dipilih
            </span>
            <div className="ml-auto flex flex-wrap items-center gap-1.5">
              <button type="button" className="btn-ghost btn-sm" onClick={() => { setMoveTarget(''); setMoveOpen(true) }}>
                Pindah kelas
              </button>
              <button type="button" className="btn-quiet btn-sm" onClick={() => setDelBatchOpen(true)}>
                Hapus
              </button>
              <button type="button" className="btn-quiet btn-sm" onClick={() => setSelected(new Set())}>
                Batal
              </button>
            </div>
          </div>
        )}

        {list.isLoading ? (
          <div className="p-3">
            <SkeletonRows rows={4} cols={5} />
          </div>
        ) : list.isError && rows.length === 0 ? (
          <div className="p-3">
            <ErrorBox error={list.error} onRetry={() => void list.refetch()} />
          </div>
        ) : rows.length === 0 ? (
          <EmptyState icon={<IconStudents size={20} />} title="Belum ada siswa">
            <p>Tambahkan satu siswa secara manual, atau impor banyak siswa sekaligus dari file Excel/CSV.</p>
            <div className="mt-3 flex flex-wrap justify-center gap-2">
              <button type="button" className="btn-primary btn-sm" onClick={() => setEditing({ ...EMPTY })}>
                <IconPlus size={14} /> Tambah satu siswa
              </button>
              <button type="button" className="btn-ghost btn-sm" onClick={() => setImportOpen(true)}>
                <IconUpload size={14} /> Impor dari file
              </button>
            </div>
          </EmptyState>
        ) : (
          <div className="table-scroll">
            <table className="table-base responsive-table">
              <thead>
                <tr>
                  <th scope="col" className="w-10">
                    <label className="check-hit">
                      <input
                        ref={headCheckRef}
                        type="checkbox"
                        aria-label="Pilih semua siswa yang dimuat"
                        checked={allSelected}
                        onChange={toggleAllRows}
                      />
                    </label>
                  </th>
                  <th scope="col" aria-sort={sort?.key === 'name' ? (sort.dir === 'asc' ? 'ascending' : 'descending') : undefined}>
                    <SortHeader label="Nama" active={sort?.key === 'name'} dir={sort?.dir ?? 'asc'} onClick={() => toggleSort('name')} />
                  </th>
                  <th scope="col" className="w-16">L/P</th>
                  <th scope="col" aria-sort={sort?.key === 'kelas' ? (sort.dir === 'asc' ? 'ascending' : 'descending') : undefined}>
                    <SortHeader label="Kelas" active={sort?.key === 'kelas'} dir={sort?.dir ?? 'asc'} onClick={() => toggleSort('kelas')} />
                  </th>
                  <th scope="col">NIS</th>
                  <th scope="col" className="num">Aksi</th>
                </tr>
              </thead>
              <tbody>
                {shown.map((r, i) => {
                  const id = String(r.id ?? '')
                  const name = String(r.full_name ?? r.name ?? '—')
                  return (
                    <tr key={r.id ?? i}>
                      <td data-th="Pilih" className="w-10">
                        <label className="check-hit">
                          <input
                            type="checkbox"
                            aria-label={`Pilih ${name}`}
                            checked={selected.has(id)}
                            onChange={() => toggleRow(id)}
                          />
                        </label>
                      </td>
                      <td data-th="Nama">
                        <button
                          type="button"
                          className="text-left font-semibold text-primary hover:underline"
                          onClick={() => nav(`/students/${r.id}`)}
                        >
                          {name}
                        </button>
                        {r.username ? <div className="mono text-xs text-muted">@{String(r.username)}</div> : null}
                      </td>
                      <td data-th="L/P"><span className="mono">{String(r.gender ?? '—')}</span></td>
                      <td data-th="Kelas">{String(r.class_name ?? '—')}</td>
                      <td data-th="NIS"><span className="mono text-xs">{String(r.nis ?? '—')}</span></td>
                      <td data-th="Aksi" className="num">
                        <div className="flex flex-wrap justify-end gap-1.5">
                          <button
                            type="button"
                            className="btn-ghost btn-sm"
                            onClick={() => void openEdit(String(r.id ?? ''))}
                          >
                            Edit
                          </button>
                          <button
                            type="button"
                            className="btn-quiet btn-sm"
                            onClick={() => { setNewPass(null); setResetting({ id: String(r.id ?? ''), name: String(r.full_name ?? r.name ?? '') }) }}
                          >
                            Reset sandi
                          </button>
                          <button
                            type="button"
                            className="btn-quiet btn-sm text-danger"
                            onClick={() => setDeleting({ id: String(r.id ?? ''), name: String(r.full_name ?? r.name ?? '') })}
                          >
                            Hapus
                          </button>
                        </div>
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
        {list.isError && rows.length > 0 && (
          <div className="border-t border-border p-3">
            <ErrorBox error={list.error} onRetry={() => void list.refetch()} />
          </div>
        )}
      </Panel>

      {/* modal tambah/edit siswa */}
      <Modal
        open={!!editing}
        onClose={() => setEditing(null)}
        title={editing?.id ? 'Edit Siswa' : 'Siswa Baru'}
        footer={
          <>
            <button type="button" className="btn-ghost" onClick={() => setEditing(null)} disabled={busy}>Batal</button>
            <button type="button" className="btn-primary" onClick={save} disabled={busy}>Simpan</button>
          </>
        }
      >
        <form onSubmit={save} className="space-y-3">
          <div>
            <label className="label" htmlFor="st-name">Nama lengkap</label>
            <input
              id="st-name"
              className="input"
              required
              value={editing?.full_name ?? ''}
              onChange={e => setEditing(f => (f ? { ...f, full_name: e.target.value } : f))}
              placeholder="Nama siswa"
            />
            <p className="hint mt-1">Nama tampil di kartu login dan laporan nilai.</p>
          </div>
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <div>
              <label className="label" htmlFor="st-g">Jenis kelamin</label>
              <select
                id="st-g"
                className="input"
                value={editing?.gender ?? 'L'}
                onChange={e => setEditing(f => (f ? { ...f, gender: e.target.value } : f))}
              >
                {GENDERS.map(g => <option key={g} value={g}>{g === 'L' ? 'Laki-laki (L)' : 'Perempuan (P)'}</option>)}
              </select>
            </div>
            <div>
              <label className="label" htmlFor="st-cls">Kelas</label>
              <select
                id="st-cls"
                className="input"
                required={!editing?.id}
                value={editing?.class_id ?? ''}
                onChange={e => setEditing(f => (f ? { ...f, class_id: e.target.value } : f))}
              >
                <option value="">— pilih —</option>
                {classOptions.map((c, i) => <option key={c.id ?? i} value={String(c.id ?? '')}>{String(c.name ?? '')}</option>)}
              </select>
            </div>
          </div>
          <div>
            <label className="label" htmlFor="st-nis">
              NIS/NISN <span className="font-normal text-muted">(opsional)</span>
            </label>
            <input
              id="st-nis"
              className="input mono"
              value={editing?.nis ?? ''}
              onChange={e => setEditing(f => (f ? { ...f, nis: e.target.value } : f))}
              placeholder="NIS"
            />
            <p className="hint mt-1">Dipakai saat import massal; boleh dikosongkan.</p>
          </div>
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <div>
              <label className="label" htmlFor="st-birth-place">Tempat lahir</label>
              <input
                id="st-birth-place"
                className="input"
                value={editing?.birth_place ?? ''}
                onChange={e => setEditing(f => (f ? { ...f, birth_place: e.target.value } : f))}
                placeholder="Purbalingga"
              />
            </div>
            <div>
              <label className="label" htmlFor="st-birth-date">Tanggal lahir</label>
              <input
                id="st-birth-date"
                type="date"
                className="input"
                value={editing?.birth_date ?? ''}
                onChange={e => setEditing(f => (f ? { ...f, birth_date: e.target.value } : f))}
              />
            </div>
          </div>
          <p className="hint -mt-1">Tempat & tanggal lahir tercetak di kartu ujian (gaya TKA).</p>
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <div>
              <label className="label" htmlFor="st-phone">HP siswa (WhatsApp)</label>
              <input
                id="st-phone"
                className="input mono"
                inputMode="tel"
                value={editing?.phone ?? ''}
                onChange={e => setEditing(f => (f ? { ...f, phone: e.target.value } : f))}
                placeholder="0812xxxxxxx"
              />
            </div>
            <div>
              <label className="label" htmlFor="st-parent-phone">HP orang tua</label>
              <input
                id="st-parent-phone"
                className="input mono"
                inputMode="tel"
                value={editing?.parent_phone ?? ''}
                onChange={e => setEditing(f => (f ? { ...f, parent_phone: e.target.value } : f))}
                placeholder="0812xxxxxxx"
              />
            </div>
          </div>
          <p className="hint -mt-1">Dipakai tombol kirim kartu ujian via WhatsApp (HP siswa didahulukan).</p>
        </form>
      </Modal>

      {/* wizard import (FR-3.3) */}
      <Modal
        open={importOpen}
        onClose={closeImport}
        title={{ upload: '1/3 Unduh & unggah template', preview: '2/3 Periksa pratinjau', done: '3/3 Kartu login siswa' }[step]}
        footer={step === 'preview'
          ? (
            <>
              <button type="button" className="btn-ghost" onClick={resetImport} disabled={busy}>Kembali</button>
              <button type="button" className="btn-primary" onClick={commitImport} disabled={busy || !preview || commitCount === 0}>
                {busy ? 'Mengimpor…' : `${commitRows ? 'Kirim ulang' : 'Import'} ${commitCount} siswa`}
              </button>
            </>
          )
          : step === 'done' ? <button type="button" className="btn-primary" onClick={finishImport}>Selesai</button> : undefined}
      >
        {importStorageWarning && (
          <Callout tone="warn" title="Data sementara tidak dapat disimpan">
            <p>{step === 'done'
              ? 'Browser memblokir atau kehabisan ruang penyimpanan. Kartu login tidak dapat ditampilkan lagi setelah halaman dimuat ulang; salin dan bagikan sekarang.'
              : 'Browser memblokir atau kehabisan ruang penyimpanan. Jangan memuat ulang atau menutup tab sebelum pengiriman ulang berhasil dan kartu login diterima lengkap.'}</p>
          </Callout>
        )}
        <ImportSteps current={step} />

        {step === 'upload' && (
          <div className="space-y-3">
            <p className="text-sm text-muted">
              Unduh template (.xlsx), isi kolom <b className="text-text">Nama, Jenis Kelamin, Kelas</b> (+ NIS opsional), lalu unggah di sini.
            </p>
            <button
              type="button"
              className="btn-ghost btn-block"
              onClick={() => void downloadTemplate()}
              disabled={templateBusy || busy}
            >
              <IconDownload size={16} /> {templateBusy ? 'Mengunduh template…' : 'Unduh template (.xlsx)'}
            </button>
            <div>
              <label className="label" htmlFor="imp-file">File daftar siswa</label>
              <input
                ref={fileRef}
                id="imp-file"
                type="file"
                accept=".xlsx,.csv"
                className="input !py-2"
                disabled={busy}
                onChange={e => void onUploadFile(e.target.files?.[0] ?? null)}
              />
              <p className="hint mt-1">Format .xlsx atau .csv, maksimal sesuai kuota paket.</p>
            </div>
            {busy && <div className="skeleton h-4 w-full" />}
          </div>
        )}

        {step === 'preview' && preview && (
          <div className="space-y-3">
            <div className="flex flex-wrap items-center gap-2 text-xs">
              <span className="badge border border-border bg-canvas text-muted">Total <span className="mono font-bold text-text">{preview.rows.length}</span></span>
              <span className="badge border border-success-line bg-success-soft text-success">Siap <span className="mono font-bold">{validCount}</span></span>
              <span className="badge border border-danger-line bg-danger-soft text-danger">Error <span className="mono font-bold">{problemCount}</span></span>
              {previewStats.duplicates > 0 && (
                <span className="badge border border-warn-line bg-warn-soft text-warn">Duplikat <span className="mono font-bold">{previewStats.duplicates}</span></span>
              )}
              {problemCount > 0 && (
                <button type="button" className="btn-ghost btn-sm ml-auto" onClick={downloadCorrection}>
                  <IconDownload size={14} /> Unduh berkas koreksi
                </button>
              )}
            </div>
            <div className="max-h-64 overflow-y-auto rounded-md border border-border">
              <div className="table-scroll">
                <table className="table-base responsive-table">
                  <thead>
                    <tr>
                      <th scope="col" className="w-14 num">Baris</th>
                      <th scope="col">Nama</th>
                      <th scope="col" className="w-16">L/P</th>
                      <th scope="col">Kelas</th>
                      <th scope="col">Catatan</th>
                    </tr>
                  </thead>
                  <tbody>
                    {preview.rows.map((r, i) => {
                      const problem = rowProblem(d(r))
                      return (
                        <tr key={i} className={problem ? 'bg-danger-soft' : ''}>
                          <td data-th="Baris" className="num text-xs text-muted">{String(r.line ?? i + 2)}</td>
                          <td data-th="Nama" className={problem ? 'text-danger' : 'font-medium'}>{String(r.full_name ?? r.name ?? '—')}</td>
                          <td data-th="L/P"><span className="mono">{String(r.gender ?? '—')}</span></td>
                          <td data-th="Kelas">{String(r.class_name ?? r.class ?? '—')}</td>
                          <td data-th="Catatan" className={problem ? 'text-xs text-danger' : 'text-xs text-muted'}>
                            {problem || (
                              <span className="badge border border-success-line bg-success-soft text-success">Valid</span>
                            )}
                          </td>
                        </tr>
                      )
                    })}
                  </tbody>
                </table>
              </div>
            </div>
            <p className="hint">
              Kelas yang belum ada akan dibuat otomatis. Baris error merah tidak diimpor; unduh berkas koreksi,
              perbaiki barisnya, lalu unggah ulang file tersebut.
            </p>
            {commitRows && (
              <p className="hint" role="status">
                Data {commitRows.length} baris sudah tersimpan dan aman untuk dikirim ulang. Jangan unggah file baru setelah waktu habis; sistem akan mencegah data ganda saat pengiriman diulang.
              </p>
            )}
          </div>
        )}

        {step === 'done' && (
          <div className="space-y-3">
            {importCounts.created === 0 ? (
              <p className="text-sm" role="status">
                Tidak ada siswa baru yang dibuat{importCounts.skipped > 0 ? `; ${importCounts.skipped} baris dilewati` : ''}.
              </p>
            ) : (
              <p className="text-sm">Username &amp; password awal untuk {importCounts.created} siswa dibuat otomatis — salin &amp; bagikan ke siswa:</p>
            )}
            <div className="space-y-1.5">
              {createdLogins.map((l, i) => (
                <div key={i} className="flex items-center gap-2 rounded-md border border-border bg-canvas px-2.5 py-2">
                  <div className="min-w-0 flex-1">
                    <div className="mono truncate text-[13px] font-semibold">@{l.username}</div>
                    <div className="text-xs text-muted">sandi awal: <span className="mono">{l.temp_pass}</span></div>
                  </div>
                  <button
                    type="button"
                    className="btn-ghost btn-sm shrink-0"
                    onClick={() => void copyLogin(`${l.username} / ${l.temp_pass}`, 'Kartu login disalin')}
                  >
                    Salin
                  </button>
                </div>
              ))}
            </div>
            {createdLogins.length > 1 && (
              <button
                type="button"
                className="btn-ghost btn-block"
                onClick={() => void copyLogin(createdLogins.map(l => `${l.username} / ${l.temp_pass}`).join('\n'), 'Semua kartu login disalin')}
              >
                <IconCopy size={14} /> Salin semua
              </button>
            )}
            {createdLogins.length > 0 && (
              <p className="hint">Kartu login tetap tersedia di tab ini sampai Anda menekan “Selesai”. Bagikan lewat kanal aman.</p>
            )}
          </div>
        )}
      </Modal>

      {/* modal reset password siswa */}
      <ConfirmDialog
        open={!!resetting && !newPass}
        message={`Buat password baru untuk ${resetting?.name ?? ''}? Login lama siswa akan ditimpa.`}
        onClose={() => setResetting(null)}
        onConfirm={resetPass}
        busy={busy}
      />

      <Modal
        open={!!newPass}
        onClose={() => setNewPass(null)}
        title="Password baru"
        footer={<button type="button" className="btn-primary" onClick={() => setNewPass(null)}>Tutup</button>}
      >
        <p className="text-sm">Password baru untuk {resetting?.name ?? 'siswa'}:</p>
        <div className="flex items-center gap-2 rounded-md border border-border bg-canvas p-3">
          <span className="mono min-w-0 flex-1 break-all text-sm font-semibold">{newPass}</span>
          <button type="button" className="btn-ghost btn-sm shrink-0" onClick={() => void copyLogin(newPass ?? '')}>
            Salin
          </button>
        </div>
        <p className="hint">Bagikan lewat kanal aman dan minta siswa mengganti sandi setelah masuk.</p>
      </Modal>

      <ConfirmDialog
        open={!!deleting}
        message={`Hapus siswa "${deleting?.name}"? Riwayat nilai ujiannya tetap tersimpan.`}
        danger
        busy={busy}
        onConfirm={del}
        onClose={() => setDeleting(null)}
      />

      {/* modal batch: pindah kelas */}
      <Modal
        open={moveOpen}
        onClose={() => { if (!moveBusy) setMoveOpen(false) }}
        title={`Pindahkan ${selected.size} siswa`}
        footer={
          <>
            <button type="button" className="btn-ghost" onClick={() => setMoveOpen(false)} disabled={moveBusy}>Batal</button>
            <button type="button" className="btn-primary" onClick={() => void doMoveClass()} disabled={moveBusy || !moveTarget}>
              {moveBusy ? 'Memindahkan…' : 'Pindahkan'}
            </button>
          </>
        }
      >
        <div>
          <label className="label" htmlFor="mv-class">Kelas tujuan</label>
          <select
            id="mv-class"
            className="input"
            value={moveTarget}
            disabled={moveBusy}
            onChange={e => setMoveTarget(e.target.value)}
          >
            <option value="">— pilih kelas —</option>
            {classOptions.map((c, i) => <option key={c.id ?? i} value={String(c.id ?? '')}>{String(c.name ?? '')}</option>)}
          </select>
        </div>
        {moveBusy && (
          <p role="status" className="text-xs text-muted">
            Memproses <b className="mono text-text">{selected.size}</b> siswa dalam satu permintaan…
          </p>
        )}
        <p className="hint">
          Pindahkan <b className="mono">{selected.size}</b> siswa
          {moveTarget ? ` ke ${classOptions.find(c => String(c.id ?? '') === moveTarget)?.name ?? 'kelas tujuan'}` : ''}.
          Diproses per kelompok aman dalam satu permintaan; hasil berhasil/gagal ditampilkan per siswa.
        </p>
      </Modal>

      {/* konfirmasi batch: hapus */}
      <ConfirmDialog
        open={delBatchOpen}
        title={`Hapus ${selected.size} siswa?`}
        message={busy && selected.size > 0
          ? `Menonaktifkan ${selected.size} siswa dalam satu permintaan…`
          : `Hapus ${selected.size} siswa yang dipilih? Riwayat nilai mereka tetap tersimpan.`}
        danger
        busy={busy}
        confirmLabel="Ya, hapus terpilih"
        onConfirm={() => void doBatchDelete()}
        onClose={() => { if (!busy) setDelBatchOpen(false) }}
      />
    </div>
  )
}
