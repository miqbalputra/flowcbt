// Wizard 5 langkah buat ujian (FR-5.1..5.5, §11): Info → Peserta → Jadwal → Aturan → Ringkas+Publish.
// Tampilan Design System v3: stepper nomor mono + garis, satu Panel per langkah.
import { useEffect, useMemo, useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Link, useNavigate } from 'react-router-dom'
import { api } from '@/lib/api'
import { trackEvent } from '@/lib/telemetry'
import { toast } from '@/components/toast'
import { ConfirmDialog } from '@/components/modal'
import { useAuth } from '@/stores/auth'
import {
  Callout,
  EmptyState,
  ErrorBox,
  LoadMore,
  PageHeader,
  Panel,
  SearchBox,
  SkeletonRows,
} from '../ui'
import { asDict, copyText, errCode, errMessage, fmtDateTime, fmtDateTimeLong, qs, unwrap, unwrapList, qRows, type Dict } from '../types'
import { useCursorPagination } from '../useCursorPagination'
import {
  applyExamTemplate,
  clearWizardState,
  emptyWizardState,
  examPayload,
  EXAM_TEMPLATES,
  freshExamForm,
  loadWizardState,
  matchingQuestionSet,
  saveWizardState,
  studentSelectionProblem,
  verifiedStudentChoices,
  validateExamForm,
  type ExamForm,
  type WizardDone,
  type WizardState,
} from './wizardState'
import {
  IconCalendar,
  IconCheck,
  IconClipboard,
  IconCopy,
  IconExam,
  IconLeft,
  IconRight,
  IconSettings,
  IconStudents,
  IconWarn,
} from '@/components/icons'

const STEPS = ['Info', 'Peserta', 'Jadwal', 'Aturan', 'Ringkas & Publish']
const STEP_SHORT = ['Info', 'Peserta', 'Jadwal', 'Aturan', 'Publish']
const STEP_ICONS = [IconExam, IconStudents, IconCalendar, IconSettings, IconClipboard]
const LOGIN_MODES = [
  { value: 'account', label: 'Akun (username/NIS + password)' },
  { value: 'guest', label: 'Tanpa akun (data diri + kode)' },
  { value: 'both', label: 'Keduanya (default)' },
]

export default function ExamWizard() {
  const nav = useNavigate()
  const { session } = useAuth()
  const userKey = session?.kind === 'staff' ? session.userId || 'staff' : 'staff'
  const storageKey = `flowcbt.exam-wizard.v1.${userKey}`
  const storage = typeof window === 'undefined' ? undefined : window.sessionStorage
  const [initial] = useState(() => loadWizardState(storage, storageKey))
  const [step, setStep] = useState(initial.step)
  const [mode, setMode] = useState<'cepat' | 'lengkap'>('cepat')
  const [form, setForm] = useState<ExamForm>(initial.form)
  const [busy, setBusy] = useState(false)
  const [done, setDone] = useState<WizardDone | null>(initial.done)
  const [examId, setExamId] = useState(initial.examId)
  const [assignmentsSaved, setAssignmentsSaved] = useState(initial.assignmentsSaved)
  const [idempotencyKey, setIdempotencyKey] = useState(initial.idempotencyKey)
  const [studentSearch, setStudentSearch] = useState('')
  const [stepError, setStepError] = useState('')
  const [resetOpen, setResetOpen] = useState(false)
  const submitLock = useRef(false)
  const locked = Boolean(examId) && !done

  const set = <K extends keyof ExamForm>(k: K, v: ExamForm[K]) => setForm(f => ({ ...f, [k]: v }))
  const snapshot = (): WizardState => ({ form, step, examId, assignmentsSaved, done, idempotencyKey })
  const persist = (override: Partial<WizardState> = {}) => {
    saveWizardState(storage, storageKey, { ...snapshot(), ...override })
  }

  // Simpan form, langkah, ID resource, dan fase operasi di sessionStorage per tab.
  useEffect(() => { persist() }, [form, step, examId, assignmentsSaved, done, idempotencyKey, storageKey])

  const hasInput = !done && (Boolean(examId) || JSON.stringify(form) !== JSON.stringify(freshExamForm()))
  useEffect(() => {
    if (!hasInput) return
    const onBeforeUnload = (event: BeforeUnloadEvent) => {
      event.preventDefault()
      event.returnValue = 'Progres ujian tersimpan di tab ini — yakin ingin keluar?'
      return event.returnValue
    }
    window.addEventListener('beforeunload', onBeforeUnload)
    return () => window.removeEventListener('beforeunload', onBeforeUnload)
  }, [hasInput])

  const qsets = useCursorPagination(
    ['question-sets', 'for-exam'],
    cursor => `/question-sets${qs({ limit: 50, cursor: cursor || undefined })}`,
  )
  const classes = useQuery({
    queryKey: ['classes', 'picker'],
    queryFn: async ({ signal }) => unwrapList(await api('/classes?limit=50', { signal })),
  })
  const students = useCursorPagination(
    ['students', 'picker', studentSearch],
    cursor => `/students${qs({ limit: 50, q: studentSearch || undefined, cursor: cursor || undefined })}`,
  )
  const studentRows = useMemo(() => {
    const byId = new Map<string, Dict>()
    for (const row of students.rows) {
      const id = String(row.id ?? '')
      if (id && !byId.has(id)) byId.set(id, row)
    }
    return [...byId.values()]
  }, [students.rows])
  const loadedStudentIds = useMemo(() => new Set(
    studentRows.map(row => String(row.id ?? '')),
  ), [studentRows])
  const missingSelectedStudentIds = useMemo(
    () => form.student_ids.filter(id => !loadedStudentIds.has(id)),
    [form.student_ids, loadedStudentIds],
  )
  const selectedStudentDetails = useQuery<Record<string, Dict>>({
    queryKey: ['students', 'picker', 'selected', [...missingSelectedStudentIds].sort()],
    queryFn: async ({ signal }) => {
      const entries = await Promise.all(missingSelectedStudentIds.map(async id => {
        const row = unwrap(await api(`/students/${encodeURIComponent(id)}`, { signal }))
        return [id, row] as const
      }))
      return Object.fromEntries(entries)
    },
    enabled: missingSelectedStudentIds.length > 0,
  })
  const verifiedStudentRows = useMemo(
    () => verifiedStudentChoices(
      form.student_ids,
      studentRows,
      selectedStudentDetails.data,
      missingSelectedStudentIds,
    ),
    [form.student_ids, missingSelectedStudentIds, selectedStudentDetails.data, studentRows],
  )
  const verifiedStudentIds = useMemo(
    () => verifiedStudentRows.map(row => String(row.id ?? '')),
    [verifiedStudentRows],
  )
  const studentDetailsPending = missingSelectedStudentIds.length > 0 &&
    (selectedStudentDetails.isLoading || selectedStudentDetails.isFetching)
  const studentProblem = studentSelectionProblem(form.student_ids, verifiedStudentIds, studentDetailsPending)

  const loadedChosenSet = qsets.rows.find(row => String(row.id) === form.question_set_id)
  const selectedQset = useQuery({
    queryKey: ['question-sets', 'selected', form.question_set_id],
    queryFn: async ({ signal }) => unwrap(await api(`/question-sets/${encodeURIComponent(form.question_set_id)}`, { signal })),
    enabled: Boolean(form.question_set_id) && !loadedChosenSet,
  })
  // Bahkan bila adapter query menampilkan data sebelumnya, ID yang tidak cocok tidak boleh dieksekusi.
  const chosenSet = matchingQuestionSet(loadedChosenSet, selectedQset.data, form.question_set_id)
  const draftProblems = validateExamForm(form, { questionSet: chosenSet, studentProblem })
  const publishProblems = validateExamForm(form, { publish: true, questionSet: chosenSet, studentProblem })
  // Mode cepat: 4 langkah inti (Aturan memakai default cerdas); mode lengkap
  // menampilkan kelima langkah termasuk semua opsi lanjutan.
  const visibleSteps = mode === 'cepat' ? [0, 1, 2, 4] : [0, 1, 2, 3, 4]
  const visibleIndex = Math.max(0, visibleSteps.indexOf(step))
  const loginModeText = LOGIN_MODES.find(item => item.value === form.login_mode)?.label ?? 'Keduanya (default)'

  function changeMode(nextMode: 'cepat' | 'lengkap') {
    setMode(nextMode)
    if (nextMode === 'cepat' && step === 3) setStep(4)
  }

  function stepProblem(): string {
    return draftProblems.find(problem => problem.step === step)?.message ?? ''
  }

  function next() {
    if (locked) return
    const problem = stepProblem()
    if (problem) {
      setStepError(problem)
      toast(problem, 'error')
      return
    }
    setStepError('')
    const nextIndex = visibleSteps.findIndex(index => index > step)
    setStep(nextIndex >= 0 ? visibleSteps[nextIndex] : STEPS.length - 1)
  }

  function prev() {
    const prior = [...visibleSteps].reverse().find(index => index < step)
    setStep(prior ?? 0)
  }

  function goToStep(target: number) {
    if (busy || locked || target > step) return
    setStepError('')
    setStep(target)
  }

  function openProblem(target: number) {
    if (target === 3 && mode === 'cepat') setMode('lengkap')
    goToStep(target)
  }

  function resetWizard() {
    const fresh = emptyWizardState()
    clearWizardState(storage, storageKey)
    setForm(fresh.form)
    setStep(0)
    setExamId('')
    setAssignmentsSaved(false)
    setDone(null)
    setIdempotencyKey(fresh.idempotencyKey)
    setStepError('')
    setResetOpen(false)
  }

  async function markPublished(id: string) {
    const current = unwrap(await api(`/exams/${id}`))
    const nextDone = {
      token: String(current.token ?? '—'),
      code: String(current.exam_code ?? '—'),
    }
    setDone(nextDone)
    setStep(STEPS.length - 1)
    persist({ examId: id, assignmentsSaved: true, done: nextDone })
  }

  // Retry melanjutkan resource/fase yang sudah tersimpan. Assignment bersifat
  // REPLACE dan publish yang terlanjur sukses dipulihkan lewat GET, sehingga
  // retry tidak membuat resource ganda atau menggandakan penugasan.
  async function submit(publish: boolean) {
    if (submitLock.current) return
    const problems = locked
      ? (studentProblem ? [{ step: 1, message: studentProblem }] : [])
      : validateExamForm(form, { publish, questionSet: chosenSet, studentProblem })
    if (problems.length > 0) {
      setStep(problems[0].step)
      setStepError(problems[0].message)
      toast(problems[0].message, 'error')
      return
    }

    submitLock.current = true
    setBusy(true)
    setStepError('')
    try {
      let id = examId
      const payload = examPayload(form)
      if (!id) {
        const created = unwrap(await api('/exams', {
          method: 'POST',
          body: payload,
          headers: { 'Idempotency-Key': `exam-create-${idempotencyKey}` },
          timeoutMs: 30_000,
        }))
        id = String(asDict(created).id ?? '')
        if (!id) throw new Error('Server tidak mengembalikan ID ujian; periksa daftar ujian sebelum mencoba lagi')
        setExamId(id)
        persist({ examId: id })
      }

      if (!assignmentsSaved) {
        await api(`/exams/${id}/assignments`, {
          method: 'PUT',
          body: { class_ids: form.class_ids, student_ids: form.student_ids },
          headers: { 'Idempotency-Key': `exam-assignments-${idempotencyKey}` },
          timeoutMs: 30_000,
        })
        setAssignmentsSaved(true)
        persist({ examId: id, assignmentsSaved: true })
      }

      if (!publish) {
        clearWizardState(storage, storageKey)
        toast('Ujian disimpan sebagai draft', 'success')
        nav(`/exams/${id}`)
        return
      }

      try {
        const published = unwrap(await api(`/exams/${id}/publish`, {
          method: 'POST',
          headers: { 'Idempotency-Key': `exam-publish-${idempotencyKey}` },
          timeoutMs: 30_000,
        }))
        const nextDone = {
          token: String(asDict(published).token ?? '—'),
          code: String(asDict(published).exam_code ?? '—'),
        }
        setDone(nextDone)
        persist({ examId: id, assignmentsSaved: true, done: nextDone })
        toast('Ujian diterbitkan', 'success')
        trackEvent('funnel.exam_published', { props: { page: '/exams/new' } })
      } catch (error) {
        if (errCode(error) !== 'ALREADY_PUBLISHED') throw error
        // Respons publish sebelumnya mungkin hilang di jaringan. Ambil token
        // dari resource yang memang sudah terbit, jangan publish/create lagi.
        await markPublished(id)
        toast('Ujian sudah terbit; data berhasil dipulihkan', 'success')
      }
    } catch (error) {
      setStepError(errMessage(error))
      toast(errMessage(error), 'error')
    } finally {
      submitLock.current = false
      setBusy(false)
    }
  }

  const waMessage = done
    ? [
        `Halo! Ujian *${form.name}* sudah dibuka ya,`,
        `Kode ujian: *${done.code}*`,
        `Token: *${done.token}*`,
        `Dibuka: ${fmtDateTime(form.open_at)} — ditutup: ${fmtDateTime(form.close_at)} (WIB)`,
        'Mau pakai FlowCBT. Semangat mengerjakan!',
      ].join('\n')
    : ''

  const StepIcon = STEP_ICONS[step] ?? IconExam

  return (
    <div className="space-y-4">
      <PageHeader
        eyebrow="Akademik · Ujian"
        title="Buat Ujian"
        desc="5 langkah singkat: info, peserta, jadwal, aturan, terbitkan."
        icon={<IconExam size={18} />}
        action={<Link to="/exams" className="btn-ghost" onClick={() => { if (done) clearWizardState(storage, storageKey) }}>Ke daftar ujian</Link>}
      />

      {/* indikator langkah bernomor */}
      <Panel
        title="Progres Pembuatan"
        icon={<IconClipboard size={15} />}
        bodyClassName="space-y-2.5"
        action={<button type="button" className="btn-quiet btn-sm" disabled={busy} onClick={() => setResetOpen(true)}>Mulai ulang</button>}
      >
        <div className="flex flex-wrap items-center gap-2 rounded-md border border-border bg-canvas p-2">
          <span className="text-xs font-semibold">Kecepatan pengaturan</span>
          <div className="inline-flex rounded-md border border-border bg-surface p-0.5" role="group" aria-label="Mode pengaturan ujian">
            <button
              type="button"
              aria-pressed={mode === 'cepat'}
              onClick={() => changeMode('cepat')}
              className={`min-h-11 rounded px-2.5 text-xs font-semibold ${mode === 'cepat' ? 'bg-primary-bg text-primary-fg' : 'text-muted hover:text-text'}`}
            >
              Cepat
            </button>
            <button
              type="button"
              aria-pressed={mode === 'lengkap'}
              onClick={() => changeMode('lengkap')}
              className={`min-h-11 rounded px-2.5 text-xs font-semibold ${mode === 'lengkap' ? 'bg-primary-bg text-primary-fg' : 'text-muted hover:text-text'}`}
            >
              Atur lengkap
            </button>
          </div>
          <span className="hint">
            {mode === 'cepat'
              ? 'Langkah inti saja; aturan ujian memakai default cerdas (bisa diubah kapan saja).'
              : 'Tampilkan semua langkah termasuk aturan pengerjaan & anti-curang.'}
          </span>
        </div>
        <ol className={`grid gap-1.5 sm:gap-2 ${mode === 'cepat' ? 'grid-cols-4' : 'grid-cols-5'}`} aria-label="Langkah pembuatan ujian">
          {visibleSteps.map((i, order) => {
            const active = i === step
            const doneStep = i < step
            return (
              <li key={STEPS[i]} className="min-w-0">
                <button
                  type="button"
                  aria-current={active ? 'step' : undefined}
                  onClick={() => goToStep(i)}
                  disabled={i > step || busy || locked}
                  className={`flex min-h-11 w-full items-center justify-center gap-1.5 rounded-md border px-1.5 py-1.5 text-left transition-colors sm:justify-start sm:px-2 ${
                    active
                      ? 'border-primary-bg bg-primary-bg text-primary-fg'
                      : doneStep
                        ? 'border-success-line bg-success-soft text-success hover:border-success'
                        : 'border-border bg-surface text-muted'
                  } ${i > step ? 'cursor-not-allowed opacity-70' : ''}`}
                >
                  <span
                    aria-hidden
                    className={`mono flex h-6 w-6 shrink-0 items-center justify-center rounded border text-[11px] font-bold ${
                      active
                        ? 'border-primary-fg/40 bg-primary-fg/15 text-primary-fg'
                        : doneStep
                          ? 'border-success-line bg-surface text-success'
                          : 'border-border bg-canvas text-muted'
                    }`}
                  >
                    {doneStep ? <IconCheck size={12} /> : order + 1}
                  </span>
                  <span
                    className={`hidden min-w-0 truncate text-[12px] font-semibold sm:block ${
                      active ? 'text-primary-fg' : ''
                    }`}
                  >
                    {STEP_SHORT[i]}
                  </span>
                  <span className="sr-only">
                    Langkah {order + 1} dari {visibleSteps.length}: {STEP_SHORT[i]}
                    {active ? ' (aktif)' : doneStep ? ' (selesai)' : ''}
                  </span>
                </button>
              </li>
            )
          })}
        </ol>
        <p className="text-xs text-muted sm:hidden">
          Langkah <span className="mono font-semibold text-text">{visibleIndex + 1}</span> dari{' '}
          <span className="mono font-semibold text-text">{visibleSteps.length}</span> · {STEPS[step]}
        </p>
        <p className="hidden text-xs text-muted sm:block">
          Langkah aktif ditandai biru, langkah selesai hijau. Klik langkah sebelumnya untuk kembali.
        </p>
      </Panel>

      {hasInput && (
        <Callout tone="info" title="Progres tersimpan otomatis" icon={<IconCheck size={16} />}>
          Form dan langkah disimpan di tab ini, sehingga aman dimuat ulang.
          {locked ? ' Ujian sudah dibuat; tombol final melanjutkan penugasan/publish tanpa membuat duplikat.' : ''}
        </Callout>
      )}

      {/* pesan masalah langkah aktif (inline, selain toast) */}
      {stepError && (
        <div role="alert">
          <Callout tone="danger" title="Lengkapi langkah ini" icon={<IconWarn size={16} />}>
            {stepError}
          </Callout>
        </div>
      )}

      {/* ringkasan berjalan: selalu terlihat dan diperbarui saat isian berubah */}
      {!done && (
        <Panel title="Ringkasan Berjalan" icon={<IconClipboard size={15} />} bodyClassName="space-y-2">
          <dl className="grid gap-x-4 gap-y-2 text-xs sm:grid-cols-2 lg:grid-cols-3">
            <div className="min-w-0">
              <dt className="section-label">Nama ujian</dt>
              <dd className="mt-0.5 truncate font-semibold">{form.name.trim() || '—'}</dd>
            </div>
            <div className="min-w-0">
              <dt className="section-label">Paket soal</dt>
              <dd className="mt-0.5 truncate font-semibold">{String(chosenSet?.title ?? '—')}</dd>
            </div>
            <div className="min-w-0">
              <dt className="section-label">Peserta</dt>
              <dd className="mt-0.5 font-semibold">
                <span className="mono">{form.class_ids.length}</span> kelas ·{' '}
                <span className="mono">{form.student_ids.length}</span> siswa
              </dd>
            </div>
            <div className="min-w-0">
              <dt className="section-label">Durasi & percobaan</dt>
              <dd className="mt-0.5 font-semibold">
                <span className="mono">{form.duration_minutes}</span> menit · <span className="mono">{form.max_attempts}</span>×
              </dd>
            </div>
            <div className="min-w-0">
              <dt className="section-label">Jadwal (WIB)</dt>
              <dd className="mt-0.5 break-words text-[11.5px] font-semibold">
                {form.open_at ? fmtDateTimeLong(form.open_at) : 'Buka belum diisi'}
                {form.close_at ? ` — ${fmtDateTimeLong(form.close_at)}` : ' — tutup belum diisi'}
              </dd>
            </div>
            <div className="min-w-0">
              <dt className="section-label">Aturan</dt>
              <dd className="mt-0.5 break-words font-semibold">
                KKM <span className="mono">{form.kkm_score}</span> · anti-curang {form.anti_cheat_enabled ? 'aktif' : 'nonaktif'}
              </dd>
            </div>
          </dl>
          <p className="rounded border border-border bg-canvas px-2.5 py-2 text-[11.5px] leading-relaxed text-muted">
            <b className="text-text">Pratinjau yang dilihat siswa:</b>{' '}
            {form.name.trim() || 'Ujian'} · {form.duration_minutes} menit · {loginModeText} ·{' '}
            {form.show_score ? 'nilai tampil setelah selesai' : 'nilai disembunyikan sampai dirilis guru'} ·{' '}
            {form.anti_cheat_enabled ? 'deteksi keluar aplikasi aktif' : 'tanpa deteksi keluar aplikasi'}.
          </p>
        </Panel>
      )}

      {/* ---------- langkah 1: info ---------- */}
      {step === 0 && (
        <Panel title="Info Ujian" icon={<StepIcon size={15} />} bodyClassName="space-y-3">
          {qsets.isError && <ErrorBox error={qsets.error} onRetry={() => void qsets.refetch()} />}
          {selectedQset.isError && <ErrorBox error={selectedQset.error} onRetry={() => void selectedQset.refetch()} />}
          {!locked && (
            <div className="rounded-md border border-border bg-canvas p-2.5">
              <div className="mb-2 flex flex-wrap items-baseline justify-between gap-x-2 gap-y-1">
                <span className="text-xs font-semibold">Mulai dari template</span>
                <span className="hint">Preset mengisi pengaturan awal; nama, jadwal, dan peserta tetap bisa diubah.</span>
              </div>
              <div className="flex flex-wrap gap-2">
                {EXAM_TEMPLATES.map(template => (
                  <button
                    key={template.id}
                    type="button"
                    onClick={() => {
                      setForm(formValue => applyExamTemplate(formValue, template.id))
                      toast(`Template ${template.label} diterapkan`, 'success')
                    }}
                    className="flex min-h-11 flex-col items-start rounded-md border border-border bg-surface px-2.5 py-1.5 text-left transition-colors hover:border-primary hover:bg-primary-soft/40"
                  >
                    <span className="text-[12.5px] font-semibold leading-tight">{template.label}</span>
                    <span className="text-[11px] leading-snug text-muted">{template.desc}</span>
                  </button>
                ))}
              </div>
            </div>
          )}
          <div className="grid gap-3 lg:grid-cols-2">
            <div>
              <label className="label" htmlFor="ex-name">Nama ujian</label>
              <input
                id="ex-name"
                className="input"
                placeholder="PTS Ganjil Matematika"
                value={form.name}
                onChange={e => set('name', e.target.value)}
              />
              <p className="hint mt-1">Tampil di halaman peserta, token, dan laporan.</p>
            </div>
            <div>
              <label className="label" htmlFor="ex-qs">Paket soal (draft/published)</label>
              {qsets.isLoading || selectedQset.isLoading ? (
                <div className="skeleton h-11 w-full" />
              ) : (
                <select
                  id="ex-qs"
                  className="input"
                  value={form.question_set_id}
                  onChange={e => {
                    const q = qsets.rows.find(r => String(r.id) === e.target.value)
                    setForm(f => ({
                      ...f,
                      question_set_id: e.target.value,
                      subject_name: String(q?.subject_name ?? f.subject_name), // prefill mapel
                    }))
                  }}
                >
                  <option value="">— pilih paket —</option>
                  {chosenSet && !loadedChosenSet && (
                    <option value={String(chosenSet.id ?? form.question_set_id)}>
                      [{String(chosenSet.status ?? '?')}] {String(chosenSet.title ?? '')} · {String(chosenSet.subject_name ?? '')}
                    </option>
                  )}
                  {qsets.rows.filter(r => r.status !== 'archived').map((r, i) => (
                    <option key={r.id ?? i} value={String(r.id ?? '')}>
                      [{String(r.status ?? '?')}] {String(r.title ?? '')} · {String(r.subject_name ?? '')}
                    </option>
                  ))}
                </select>
              )}
              {qsets.next && (
                <div className="mt-2">
                  <LoadMore
                    count={qsets.rows.length}
                    label="paket"
                    busy={qsets.isFetchingNextPage}
                    onClick={() => void qsets.fetchNextPage()}
                  />
                </div>
              )}
              <p className="hint mt-1">Paket menentukan butir soal, kunci, dan total poin.</p>
            </div>
          </div>
          {chosenSet && (
            <div className="flex flex-wrap items-center gap-x-3 gap-y-1 rounded-md border border-border bg-canvas px-2.5 py-2 text-xs text-muted">
              <span><span className="mono font-semibold text-text">{String(chosenSet.question_count ?? chosenSet.questions_count ?? 0)}</span> soal</span>
              <span aria-hidden>·</span>
              <span>kode <span className="mono font-semibold text-text">{String(chosenSet.exam_code ?? '—')}</span></span>
            </div>
          )}
        </Panel>
      )}

      {/* ---------- langkah 2: peserta (FR-5.6) ---------- */}
      {step === 1 && (
        <div className="grid items-start gap-4 lg:grid-cols-2">
          <Panel
            title="Kelas"
            icon={<IconStudents size={15} />}
            action={<span className="chip mono">{form.class_ids.length} dipilih</span>}
          >
            {classes.isLoading ? (
              <SkeletonRows rows={3} cols={2} />
            ) : classes.isError ? (
              <ErrorBox error={classes.error} onRetry={() => void classes.refetch()} />
            ) : qRows(classes).length === 0 ? (
              <EmptyState icon={<IconStudents size={20} />} title="Belum ada kelas">
                Bikin dulu di menu Kelas.
              </EmptyState>
            ) : (
              <div className="grid gap-2 sm:grid-cols-2">
                {qRows(classes).map((c, i) => {
                  const cid = String(c.id ?? '')
                  const checked = form.class_ids.includes(cid)
                  return (
                    <label key={cid || i} className="choice !items-center" data-active={checked ? 'true' : 'false'}>
                      <input
                        type="checkbox"
                        className="shrink-0"
                        checked={checked}
                        onChange={e => set('class_ids', e.target.checked ? [...form.class_ids, cid] : form.class_ids.filter(x => x !== cid))}
                      />
                      <span className="min-w-0 truncate text-sm">{String(c.name ?? '—')}</span>
                    </label>
                  )
                })}
              </div>
            )}
            <p className="hint mt-2.5">Boleh pilih beberapa kelas sekaligus.</p>
          </Panel>

          <Panel
            title="Siswa Tertentu"
            icon={<IconStudents size={15} />}
            action={<span className="chip mono">{form.student_ids.length} dipilih</span>}
          >
            <div className="space-y-2.5">
              <SearchBox
                label="Cari siswa"
                placeholder="Cari siswa…"
                value={studentSearch}
                onChange={setStudentSearch}
              />
              {selectedStudentDetails.isError && (
                <ErrorBox error={selectedStudentDetails.error} onRetry={() => void selectedStudentDetails.refetch()} />
              )}
              {missingSelectedStudentIds.length > 0 && (
                <div className="space-y-1.5 rounded-md border border-border bg-canvas p-2" aria-label="Siswa terpilih dari halaman atau filter lain">
                  <p className="text-xs font-semibold text-text">Pilihan dari halaman/filter lain</p>
                  {missingSelectedStudentIds.map(id => {
                    const selected = verifiedStudentRows.find(row => String(row.id ?? '') === id)
                    const name = selected ? String(selected.full_name ?? selected.name ?? '') : ''
                    return (
                      <div key={id} className="flex min-h-11 items-center gap-2 rounded border border-border bg-surface px-2.5 text-sm">
                        <span className="min-w-0 flex-1 truncate">
                          {selected ? name : `ID ${id} — ${studentDetailsPending ? 'memverifikasi…' : 'belum terverifikasi'}`}
                        </span>
                        {selected && <span className="shrink-0 text-xs text-muted">{String(selected.class_name ?? '')}</span>}
                        <button
                          type="button"
                          className="btn-quiet min-h-11 shrink-0"
                          aria-label={`Hapus siswa ${name || id}`}
                          onClick={() => set('student_ids', form.student_ids.filter(value => value !== id))}
                        >
                          Hapus
                        </button>
                      </div>
                    )
                  })}
                </div>
              )}
              {students.isLoading ? (
                <SkeletonRows rows={3} cols={2} />
              ) : students.isError ? (
                <ErrorBox error={students.error} onRetry={() => void students.refetch()} />
              ) : studentRows.length === 0 ? (
                <EmptyState icon={<IconStudents size={20} />} title="Tidak ada hasil." />
              ) : (
                <div className="max-h-64 space-y-1.5 overflow-y-auto pr-0.5">
                  {studentRows.map(s => {
                    const sid = String(s.id ?? '')
                    const checked = form.student_ids.includes(sid)
                    return (
                      <label
                        key={sid}
                        className={`flex min-h-11 cursor-pointer items-center gap-2 rounded-md border px-2.5 text-sm ${
                          checked ? 'border-primary bg-primary-soft' : 'border-border bg-surface'
                        }`}
                      >
                        <input
                          type="checkbox"
                          className="shrink-0"
                          checked={checked}
                          onChange={e => set('student_ids', e.target.checked
                            ? [...form.student_ids.filter(id => id !== sid), sid]
                            : form.student_ids.filter(x => x !== sid))}
                        />
                        <span className="min-w-0 flex-1 truncate">{String(s.full_name ?? s.name ?? '—')}</span>
                        <span className="shrink-0 text-xs text-muted">{String(s.class_name ?? '')}</span>
                      </label>
                    )
                  })}
                </div>
              )}
              {students.next && (
                <LoadMore
                  count={studentRows.length}
                  label="siswa"
                  busy={students.isFetchingNextPage}
                  onClick={() => void students.fetchNextPage()}
                />
              )}
              <p className="hint">
                Terpilih: <span className="mono font-semibold text-text">{form.class_ids.length}</span> kelas ·{' '}
                <span className="mono font-semibold text-text">{form.student_ids.length}</span> siswa
              </p>
              {form.login_mode === 'guest' && (
                <p className="hint mt-1">Mode tanpa akun tidak memerlukan penugasan; daftar ini boleh dikosongkan.</p>
              )}
            </div>
          </Panel>
        </div>
      )}

      {/* ---------- langkah 3: jadwal (FR-5.1..5.4) ---------- */}
      {step === 2 && (
        <div className="grid items-start gap-4 lg:grid-cols-2">
          <Panel title="Jadwal Ujian" icon={<IconCalendar size={15} />} bodyClassName="space-y-3">
            <div className="grid gap-3 sm:grid-cols-2">
              <div>
                <label className="label" htmlFor="ex-open">Buka (WIB)</label>
                <input
                  id="ex-open"
                  type="datetime-local"
                  className="input"
                  value={form.open_at}
                  onChange={e => set('open_at', e.target.value)}
                />
                {form.open_at && <p className="hint mt-1">Tampil: {fmtDateTimeLong(form.open_at)}</p>}
              </div>
              <div>
                <label className="label" htmlFor="ex-close">Tutup (WIB)</label>
                <input
                  id="ex-close"
                  type="datetime-local"
                  className="input"
                  value={form.close_at}
                  onChange={e => set('close_at', e.target.value)}
                />
                {form.close_at && <p className="hint mt-1">Tampil: {fmtDateTimeLong(form.close_at)}</p>}
              </div>
            </div>
            <div>
              <label className="label" htmlFor="ex-dur">Durasi pengerjaan (menit sejak siswa menekan Mulai)</label>
              <input
                id="ex-dur"
                type="number"
                min={1}
                className="input sm:max-w-40"
                value={form.duration_minutes}
                onChange={e => set('duration_minutes', Number(e.target.value) || 0)}
              />
              <p className="hint mt-1">Waktu berjalan di server sejak peserta menekan Mulai.</p>
            </div>
          </Panel>

          <Panel title="Percobaan & Akses" icon={<IconSettings size={15} />} bodyClassName="space-y-3">
            <div className="grid gap-3 sm:grid-cols-2">
              <div>
                <label className="label" htmlFor="ex-att">Percobaan maksimal</label>
                <input
                  id="ex-att"
                  type="number"
                  min={1}
                  max={10}
                  className="input"
                  value={form.max_attempts}
                  onChange={e => set('max_attempts', Number(e.target.value) || 1)}
                />
              </div>
              <div>
                <label className="label" htmlFor="ex-policy">Aturan nilai akhir</label>
                <select
                  id="ex-policy"
                  className="input"
                  value={form.score_policy}
                  onChange={e => set('score_policy', e.target.value as ExamForm['score_policy'])}
                >
                  <option value="highest">Nilai tertinggi</option>
                  <option value="last">Nilai terakhir</option>
                  <option value="avg">Rata-rata</option>
                </select>
              </div>
            </div>
            <div>
              <label className="label" htmlFor="ex-close-policy">Maks. waktu tombol tutup (Batas Waktu)</label>
              <select
                id="ex-close-policy"
                className="input"
                value={form.close_policy}
                onChange={e => set('close_policy', e.target.value as ExamForm['close_policy'])}
              >
                <option value="grace">Grace — biarkan habis durasi walau telat dikit</option>
                <option value="hard_close">Hard close — dipotong di close_at</option>
              </select>
            </div>
            <div>
              <label className="label" htmlFor="ex-login">Mode login siswa</label>
              <select
                id="ex-login"
                className="input"
                value={form.login_mode}
                onChange={e => set('login_mode', e.target.value as ExamForm['login_mode'])}
              >
                {LOGIN_MODES.map(m => <option key={m.value} value={m.value}>{m.label}</option>)}
              </select>
            </div>
            <label className="flex min-h-11 items-center gap-2 text-sm">
              <input
                type="checkbox"
                checked={form.show_score}
                onChange={e => set('show_score', e.target.checked)}
              />
              Nilai langsung tampil setelah siswa selesai
            </label>
          </Panel>
        </div>
      )}

      {/* ---------- langkah 4: aturan (FR-5.5, FR-5.8) ---------- */}
      {step === 3 && (
        <div className="grid items-start gap-4 lg:grid-cols-2">
          <Panel title="Aturan Pengerjaan" icon={<IconSettings size={15} />} bodyClassName="space-y-3">
            <div className="grid gap-2">
              {([
                ['shuffle_questions', 'Acak urutan soal'],
                ['shuffle_options', 'Acak urutan pilihan'],
                ['free_navigation', 'Navigasi bebas (bisa mundur)'],
                ['require_all_answered', 'Wajib semua soal dijawab'],
              ] as const).map(([key, label]) => (
                <label key={key} className="choice !items-center" data-active={form[key] ? 'true' : 'false'}>
                  <input
                    type="checkbox"
                    checked={form[key]}
                    onChange={e => set(key, e.target.checked)}
                  />
                  <span className="text-sm">{label}</span>
                </label>
              ))}
            </div>
            <div>
              <label className="label" htmlFor="ex-kkm">Nilai KKM / ambang kelulusan</label>
              <input
                id="ex-kkm"
                type="number"
                min={0}
                max={100}
                className="input sm:max-w-40"
                value={form.kkm_score}
                onChange={e => set('kkm_score', Number(e.target.value) || 0)}
              />
              <p className="hint mt-1">Dipakai untuk penanda lulus/belum lulus di laporan.</p>
            </div>
          </Panel>

          <Panel title="Anti-cheat: deteksi keluar aplikasi" icon={<IconWarn size={15} />} bodyClassName="space-y-3">
            <label className="flex min-h-11 items-center gap-2 text-sm font-medium">
              <input
                type="checkbox"
                checked={form.anti_cheat_enabled}
                onChange={e => set('anti_cheat_enabled', e.target.checked)}
              />
              Aktifkan deteksi keluar aplikasi
            </label>
            {form.anti_cheat_enabled && (
              <>
                <div className="grid gap-3 sm:grid-cols-2">
                  <div>
                    <label className="label" htmlFor="ex-tol">Toleransi (detik)</label>
                    <input
                      id="ex-tol"
                      type="number"
                      min={0}
                      className="input"
                      value={form.anti_cheat_tolerance_seconds}
                      onChange={e => set('anti_cheat_tolerance_seconds', Number(e.target.value) || 0)}
                    />
                  </div>
                  <div>
                    <label className="label" htmlFor="ex-pen">Pengurangan poin / pelanggaran</label>
                    <input
                      id="ex-pen"
                      type="number"
                      min={0}
                      max={100}
                      className="input"
                      value={form.anti_cheat_penalty_points}
                      onChange={e => set('anti_cheat_penalty_points', Number(e.target.value) || 0)}
                    />
                  </div>
                  <div>
                    <label className="label" htmlFor="ex-max">Batas total penalti (poin)</label>
                    <input
                      id="ex-max"
                      type="number"
                      min={0}
                      max={100}
                      className="input"
                      value={form.anti_cheat_max_penalty}
                      onChange={e => set('anti_cheat_max_penalty', Number(e.target.value) || 0)}
                    />
                  </div>
                  <div>
                    <label className="label" htmlFor="ex-flag">Ambang "dilaporkan curang" (n pelanggaran)</label>
                    <input
                      id="ex-flag"
                      type="number"
                      min={1}
                      max={10}
                      className="input"
                      value={form.anti_cheat_flag_threshold}
                      onChange={e => set('anti_cheat_flag_threshold', Number(e.target.value) || 3)}
                    />
                  </div>
                </div>
                <div className="grid gap-2 sm:grid-cols-2">
                  <label className="choice !items-center" data-active={form.anti_cheat_auto_submit ? 'true' : 'false'}>
                    <input
                      type="checkbox"
                      checked={form.anti_cheat_auto_submit}
                      onChange={e => set('anti_cheat_auto_submit', e.target.checked)}
                    />
                    <span className="text-sm">Auto-submit (default off)</span>
                  </label>
                  <label className="choice !items-center" data-active={form.anti_cheat_camera ? 'true' : 'false'}>
                    <input
                      type="checkbox"
                      checked={form.anti_cheat_camera}
                      onChange={e => set('anti_cheat_camera', e.target.checked)}
                    />
                    <span className="text-sm">Kamera (default off)</span>
                  </label>
                  <label className="choice !items-center sm:col-span-2" data-active={form.anti_cheat_require_android_app ? 'true' : 'false'}>
                    <input
                      type="checkbox"
                      checked={form.anti_cheat_require_android_app}
                      onChange={e => set('anti_cheat_require_android_app', e.target.checked)}
                    />
                    <span className="text-sm">
                      Wajib aplikasi Android FlowCBT di ponsel (blokir browser mobile; default off)
                    </span>
                  </label>
                </div>
              </>
            )}
            <p className="hint">Aturan ini tampil di halaman tata tertib & siswa wajib setuju sebelum mulai.</p>
          </Panel>
        </div>
      )}

      {/* ---------- langkah 5: ringkasan + publish (FR-5.7) ---------- */}
      {step === 4 && !done && (
        <Panel
          title="Ringkasan & Publish"
          icon={<StepIcon size={15} />}
          footer={
            <div className="flex flex-col gap-2 sm:flex-row sm:justify-end">
              <button
                type="button"
                className="btn-ghost"
                disabled={busy || (!locked && draftProblems.length > 0)}
                onClick={() => void submit(false)}
              >
                Simpan Draft
              </button>
              <button
                type="button"
                className="btn-primary"
                disabled={busy || (!locked && publishProblems.length > 0)}
                onClick={() => void submit(true)}
              >
                {busy ? 'Memproses…' : locked ? 'Lanjutkan Publish' : 'Buat & Publish'}
              </button>
            </div>
          }
        >
          {locked ? (
            <Callout tone="info" title="Siap melanjutkan penyimpanan">
              ID ujian dan fase terakhir tersimpan. Retry memakai ID yang sama; penugasan bersifat replace dan publish yang sudah berhasil akan dipulihkan.
            </Callout>
          ) : publishProblems.length > 0 ? (
            <div role="alert">
              <Callout tone="warn" title="Belum siap diterbitkan" icon={<IconWarn size={16} />}>
                <ul className="mt-1 space-y-1">
                  {publishProblems.map(problem => (
                    <li key={`${problem.step}-${problem.message}`}>
                      <button
                        type="button"
                        className="text-left font-semibold underline decoration-primary/40 underline-offset-2 hover:!text-primary"
                        onClick={() => openProblem(problem.step)}
                      >
                        Langkah {problem.step + 1}: {problem.message}
                      </button>
                    </li>
                  ))}
                </ul>
              </Callout>
            </div>
          ) : null}
          <dl className="grid gap-x-4 gap-y-3 sm:grid-cols-2 lg:grid-cols-3">
            <div className="min-w-0">
              <dt className="section-label">Nama</dt>
              <dd className="mt-0.5 break-words text-sm font-semibold">{form.name}</dd>
            </div>
            <div className="min-w-0">
              <dt className="section-label">Paket soal</dt>
              <dd className="mt-0.5 break-words text-sm font-semibold">
                {String(chosenSet?.title ?? '—')}
              </dd>
            </div>
            <div className="min-w-0">
              <dt className="section-label">Peserta</dt>
              <dd className="mt-0.5 text-sm font-semibold">
                <span className="mono">{form.class_ids.length}</span> kelas ·{' '}
                <span className="mono">{form.student_ids.length}</span> siswa
              </dd>
            </div>
            <div className="min-w-0">
              <dt className="section-label">Durasi</dt>
              <dd className="mt-0.5 text-sm font-semibold">
                <span className="mono">{form.duration_minutes}</span> menit · percobaan{' '}
                <span className="mono">{form.max_attempts}</span>×
              </dd>
            </div>
            <div className="min-w-0">
              <dt className="section-label">Buka — tutup</dt>
              <dd className="mt-0.5 break-words text-[11.5px] font-semibold">
                {form.open_at ? fmtDateTimeLong(form.open_at) : '—'}
                <span className="block">{form.close_at ? fmtDateTimeLong(form.close_at) : '—'}</span>
              </dd>
            </div>
            <div className="min-w-0">
              <dt className="section-label">Anti-cheat</dt>
              <dd className="mt-0.5 break-words text-sm font-semibold">
                {form.anti_cheat_enabled
                  ? `aktif (toleransi ${form.anti_cheat_tolerance_seconds} dtk, penalti -${form.anti_cheat_penalty_points})`
                  : 'nonaktif'}
              </dd>
            </div>
          </dl>
          <p className="hint mt-3">Ujian tersimpan sebagai draft bila memilih Simpan Draft, atau langsung terbit dengan token.</p>
        </Panel>
      )}

      {/* sukses publish → token & kode ujian */}
      {done && (
        <Panel title="Ujian Dipublish" icon={<IconCheck size={15} />} bodyClassName="space-y-3">
          <Callout tone="success" title="Ujian dipublish!" icon={<IconCheck size={16} />}>
            Bagikan kode dan token berikut kepada peserta sebelum jadwal buka.
          </Callout>
          <div className="grid gap-2 sm:grid-cols-2">
            <div className="rounded-md border border-border bg-canvas p-3">
              <div className="section-label">Kode ujian</div>
              <div className="mono mt-1 break-all text-lg font-bold">{done.code}</div>
            </div>
            <div className="rounded-md border border-border bg-canvas p-3">
              <div className="section-label">Token</div>
              <div className="mono mt-1 break-all text-lg font-bold">{done.token}</div>
            </div>
          </div>
          <div className="flex flex-col gap-2 sm:flex-row">
            <button
              type="button"
              className="btn-ghost sm:flex-1"
              onClick={() => void copyText(waMessage, 'Pesan WhatsApp disalin')}
            >
              <IconCopy size={14} /> Salin pesan WA
            </button>
            <button type="button" className="btn-primary sm:flex-1" onClick={() => { clearWizardState(storage, storageKey); nav('/exams') }}>
              Ke daftar ujian
            </button>
          </div>
        </Panel>
      )}

      {/* nav bawah wizard */}
      {!done && (
        <div className="flex flex-col-reverse gap-2 sm:flex-row sm:items-center sm:justify-between">
          {step > 0 ? (
            <button type="button" className="btn-ghost" onClick={prev} disabled={busy || locked}>
              <IconLeft size={15} /> Kembali
            </button>
          ) : (
            <span className="hidden sm:block" />
          )}
          {step < STEPS.length - 1 ? (
            <button
              type="button"
              className="btn-primary"
              onClick={next}
              disabled={busy || locked || (step === 0 && (qsets.isLoading || selectedQset.isLoading))}
            >
              {step === 0 ? 'Lanjut ke Peserta' : 'Lanjut'} <IconRight size={15} />
            </button>
          ) : (
            <p className="hint hidden sm:block">Periksa ringkasan sebelum publish.</p>
          )}
        </div>
      )}

      <ConfirmDialog
        open={resetOpen}
        title="Mulai wizard dari awal?"
        message="Form dan progres di tab ini akan dihapus. Ujian yang sudah dibuat di server tidak dihapus; periksa daftar ujian bila perlu."
        confirmLabel="Ya, mulai dari awal"
        danger
        onConfirm={resetWizard}
        onClose={() => setResetOpen(false)}
      />
    </div>
  )
}
