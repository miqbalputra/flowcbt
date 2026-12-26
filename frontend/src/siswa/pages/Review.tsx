// Review — ringkasan dan final submit offline-first (FR-6.5/AC-4).
// Status sukses hanya dibuat setelah flush/ACK dan penulisan status final durabel.
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { useNavigate, useParams } from 'react-router-dom'
import { getAttempt, saveAttempt, getAnswers } from '../db'
import { getServerAttempt, toEpochMs, normalizeQuestions } from '../lib/student-api'
import {
  getEngineState, subscribeSync,
  registerAttempt, unregisterAttempt,
} from '../lib/sync'
import { recoverSubmit } from '../lib/submit-recovery'
import { SiswaLayout, Panel } from '../components/SiswaLayout'
import { toast } from '@/components/toast'
import { IconCheck, IconClipboard, IconFlag, IconWarn, IconWifi, IconWifiOff } from '@/components/icons'
import type { AttemptRecord, FetchedQuestion } from '../types'
import { getProfile } from '../lib/util'
import {
  COPY, humanFinalStatus, submitOutcomeCopy, technicalDetail, userFacingErrorMessage,
} from '@/lib/messageCatalog'

export default function Review() {
  const { id = '' } = useParams()
  const nav = useNavigate()
  const qc = useQueryClient()
  const [rec, setRec] = useState<AttemptRecord | null>(null)
  const [busy, setBusy] = useState(false)
  const [pending, setPending] = useState(getEngineState().pending)
  const [deadLetters, setDeadLetters] = useState(getEngineState().deadLetters)
  const [online, setOnline] = useState(typeof navigator === 'undefined' ? true : navigator.onLine)
  const [error, setError] = useState('')
  const [tech, setTech] = useState('')
  const [submitQueued, setSubmitQueued] = useState(false)
  const recRef = useRef<AttemptRecord | null>(null)
  const submitQueuedRef = useRef(false)
  const finalizingRef = useRef(false)
  recRef.current = rec

  /** Rekonsiliasi server + retry ID tersimpan; queue kosong bukan alasan submit baru. */
  const finalize = useCallback(async (): Promise<boolean> => {
    if (finalizingRef.current || !submitQueuedRef.current) return false
    finalizingRef.current = true
    setError('')
    setTech('')
    try {
      const outcome = await recoverSubmit(id)
      if (outcome.record) {
        recRef.current = outcome.record
        setRec(outcome.record)
      }
      if (!outcome.final || !outcome.reconciled) {
        setError(submitOutcomeCopy(outcome))
        setTech(technicalDetail({ code: outcome.outcome, message: `status=${outcome.record?.status ?? '—'} · fase=${outcome.record?.submit_phase ?? '—'}` }))
        return false
      }
      if (outcome.outcome === 'accepted') {
        toast(COPY.student.receivedFinal, 'success')
      } else if (outcome.outcome === 'partial') {
        toast('Jawaban utama sudah tersimpan, tetapi sebagian catatan tambahan belum dapat diproses. Periksa halaman status setelah ini.', 'warn')
      } else {
        toast(`Ujian sudah berakhir (${humanFinalStatus(outcome.record?.status)}); jawaban belum tercatat terkirim.`, 'warn')
      }
      void qc.invalidateQueries({ queryKey: ['student'] })
      nav(`/s/attempt/${id}/done`, { replace: true })
      return true
    } catch (e) {
      setError(`Status akhir belum dapat disimpan. ${userFacingErrorMessage(e, 'Periksa penyimpanan perangkat lalu coba lagi.')}`)
      setTech(technicalDetail(e))
      return false
    } finally {
      finalizingRef.current = false
    }
  }, [id, nav])

  useEffect(() => {
    let alive = true
    registerAttempt(id)
    void (async () => {
      try {
        let r = await getAttempt(id)
        // Perangkat lain/cache dibersihkan: pulihkan paket dari server sekali.
        if (!r) {
          try {
            const v = await getServerAttempt(id)
            const meta = (v.attempt ?? {}) as Record<string, unknown>
            const questions = normalizeQuestions((v.package?.questions ?? []) as FetchedQuestion[])
            if (alive && meta.id && questions.length) {
              r = {
                attempt_id: id,
                exam_name: String(meta.exam_name ?? 'Ujian'),
                exam_code: typeof meta.exam_code === 'string' ? meta.exam_code : undefined,
                subject_name: typeof meta.subject_name === 'string' ? meta.subject_name : undefined,
                questions,
                deadline_at: toEpochMs(meta.deadline_at) || 0,
                server_offset: v.server_offset_ms || 0,
                started_at: toEpochMs(meta.started_at) || Date.now(),
                status: (typeof meta.status === 'string' ? meta.status : 'in_progress') as AttemptRecord['status'],
                profile: getProfile(),
                flags: v.flags ?? {},
                answers: v.answers ?? {},
              }
            }
          } catch { /* offline → pesan memuat di bawah */ }
        }
        if (!alive || !r) { if (alive) setRec(null); return }
        const rows = await getAnswers(id)
        const answers: Record<string, unknown> = { ...(r.answers ?? {}) }
        const flags: Record<string, boolean> = { ...(r.flags ?? {}) }
        for (const row of rows) {
          const present = row.answer_present ?? (row.answer !== null && row.answer !== undefined)
          if (present) answers[row.question_id] = row.answer
          flags[row.question_id] = Boolean(row.flag)
        }
        const hydrated = { ...r, answers, flags }
        // Hidrasi juga durabel sebelum ringkasan dianggap siap.
        await saveAttempt(hydrated)
        if (!alive) return
        recRef.current = hydrated
        setRec(hydrated)
        if (hydrated.status === 'graded' || hydrated.status === 'disqualified') {
          nav(`/s/attempt/${id}/done`, { replace: true })
          return
        }
        if (hydrated.status === 'pending_sync' || hydrated.status === 'submitted' || hydrated.status === 'expired') {
          submitQueuedRef.current = true
          setSubmitQueued(true)
        }
      } catch (e) {
        if (alive) {
          setError(`Gagal memuat ringkasan. ${userFacingErrorMessage(e, 'Periksa penyimpanan perangkat lalu muat ulang halaman.')}`)
          setTech(technicalDetail(e))
        }
      }
    })()
    const unsub = subscribeSync(s => {
      setPending(s.pending)
      setDeadLetters(s.deadLetters)
      setOnline(s.online)
    })
    const on = () => setOnline(true)
    const off = () => setOnline(false)
    window.addEventListener('online', on)
    window.addEventListener('offline', off)
    return () => {
      alive = false
      unsub()
      window.removeEventListener('online', on)
      window.removeEventListener('offline', off)
      unregisterAttempt(id)
    }
  }, [id])

  // Saat retry engine mendapat ACK setelah koneksi kembali, finalisasi berjalan
  // otomatis tanpa meminta siswa menekan submit berkali-kali.
  useEffect(() => {
    if (!submitQueued) return
    return subscribeSync(s => {
      if (!s.syncing && s.pending === 0 && s.deadLetters === 0 && s.online) void finalize()
    })
  }, [submitQueued, finalize])

  // Hidrasi pending/final dan transisi offline→online memulihkan finish tanpa
  // menunggu event queue baru. finalizingRef mencegah overlap dengan confirm.
  useEffect(() => {
    if (submitQueued && online && rec) void finalize()
  }, [submitQueued, online, rec?.attempt_id, finalize])

  // Rehidrasi submit/final yang di-commit tab lain. Pembacaan lokal single-flight;
  // Done tetap melakukan rekonsiliasi server sebelum menampilkan sukses.
  useEffect(() => {
    let alive = true
    let reading = false
    const readLocal = async () => {
      if (!alive || reading) return
      reading = true
      try {
        const latest = await getAttempt(id)
        if (!alive || !latest) return
        if (['submitted', 'graded', 'expired', 'disqualified'].includes(latest.status)) {
          recRef.current = latest
          setRec(latest)
          submitQueuedRef.current = true
          setSubmitQueued(true)
          if (typeof navigator !== 'undefined' && !navigator.onLine) {
            nav(`/s/attempt/${id}/done`, { replace: true })
          } else {
            // A final row from another tab still needs this tab's complete
            // non-submit queue reconciliation before any success navigation.
            void finalize()
          }
        } else if (latest.status === 'pending_sync' && recRef.current?.status !== 'pending_sync') {
          recRef.current = latest
          setRec(latest)
          submitQueuedRef.current = true
          setSubmitQueued(true)
          setError('Pengiriman dari tab lain ditemukan. Retry memakai ID submit tersimpan.')
        }
      } catch { /* keep the current durable summary */ } finally {
        reading = false
      }
    }
    const onRead = () => void readLocal()
    const timer = setInterval(onRead, 2000)
    window.addEventListener('focus', onRead)
    window.addEventListener('online', onRead)
    return () => {
      alive = false
      clearInterval(timer)
      window.removeEventListener('focus', onRead)
      window.removeEventListener('online', onRead)
    }
  }, [id, nav, finalize])

  const { answered, blank, ragu } = useMemo(() => {
    let answered = 0, ragu = 0
    const answers = rec?.answers ?? {}
    const flags = rec?.flags ?? {}
    for (const q of rec?.questions ?? []) {
      const v = answers[q.id]
      const filled = Array.isArray(v) ? v.length > 0 : v !== null && v !== undefined && v !== ''
      if (filled) answered++
      if (flags[q.id]) ragu++
    }
    return { answered, blank: (rec?.questions?.length ?? 0) - answered, ragu }
  }, [rec])

  async function confirm() {
    if (!rec || busy || finalizingRef.current) return
    setBusy(true)
    setError('')
    try {
      submitQueuedRef.current = true
      setSubmitQueued(true)
      // finalize mem-durabelkan pending/ID sebelum network dan menyimpan stored
      // result sebelum navigasi. Tombol tetap aktif untuk retry pending_sync.
      await finalize()
    } catch (e) {
      setError(`Pengiriman belum dapat diproses. ${userFacingErrorMessage(e, 'Coba lagi.')}`)
      setTech(technicalDetail(e))
    } finally {
      setBusy(false)
    }
  }

  if (!rec) {
    return (
      <SiswaLayout title="Ringkasan Jawaban">
        <p className="py-10 text-center text-sm text-muted">{error || 'Memuat ringkasan…'}</p>
      </SiswaLayout>
    )
  }

  const total = rec.questions.length
  const pct = total ? Math.round((answered / total) * 100) : 0

  return (
    <SiswaLayout
      title="Ringkasan Jawaban"
      subtitle={rec.exam_name}
      titleIcon={<IconClipboard size={17} />}
      width="md"
    >
      <div className="space-y-4">
        <Panel title="Status Pengerjaan" icon={<IconClipboard size={15} />}>
          <div className="grid grid-cols-3 gap-2">
            <StatTile n={answered} label="Terjawab" tone="success" icon={<IconCheck size={14} />} />
            <StatTile n={ragu} label="Ragu-ragu" tone="warn" icon={<IconFlag size={14} />} />
            <StatTile n={blank} label="Kosong" tone="muted" icon={<IconWarn size={14} />} />
          </div>
          <div className="mt-3">
            <div className="mb-1 flex justify-between text-[11px] text-muted">
              <span>Progres pengisian</span><span className="mono font-semibold text-text">{pct}%</span>
            </div>
            <div className="progress" aria-hidden><span style={{ width: `${pct}%` }} /></div>
          </div>
          {ragu > 0 && (
            <p className="mt-3 flex items-start gap-1.5 rounded border border-border bg-canvas p-2 text-[12.5px] text-muted">
              <IconFlag size={13} className="mt-0.5 shrink-0 text-warn" aria-hidden />
              <span><b className="text-text">{ragu} soal</b> masih ditandai ragu-ragu — tanda tetap tersimpan, jawaban tetap dikirim.</span>
            </p>
          )}
          {blank > 0 && (
            <p role="status" className="mt-2 flex items-start gap-1.5 rounded border border-warn-line bg-warn-soft p-2 text-[12.5px] text-warn">
              <IconWarn size={14} className="mt-0.5 shrink-0" />
              <span><b>Perhatian:</b> {blank} soal belum dijawab. Soal kosong bernilai 0 — pastikan kamu yakin.</span>
            </p>
          )}
        </Panel>

        <Panel title="Status Koneksi" icon={online ? <IconWifi size={15} /> : <IconWifiOff size={15} />}>
          {!online ? (
            <p className="flex items-start gap-2 text-[13px] leading-relaxed">
              <span aria-hidden className="mt-1.5 inline-block h-2 w-2 shrink-0 rounded-full bg-danger" />
              <span><b className="text-danger">Kamu sedang offline.</b> Jawaban tersimpan di perangkat dan dikirim otomatis saat internet kembali. <b>Jangan tutup atau bersihkan data peramban.</b></span>
            </p>
          ) : deadLetters > 0 ? (
            <p role="alert" className="flex items-start gap-2 text-[13px] text-danger">
              <span aria-hidden className="mt-1.5 inline-block h-2 w-2 shrink-0 rounded-full bg-danger" />
              {COPY.student.rejectedCount(deadLetters)} Pengiriman belum berhasil; coba lagi atau hubungi pengawas.
            </p>
          ) : pending > 0 || submitQueued ? (
            <p role="status" className="flex items-start gap-2 text-[13px] text-warn">
              <span aria-hidden className="mt-1.5 inline-block h-2 w-2 shrink-0 rounded-full bg-warn" />
              {pending > 0 ? COPY.student.pendingCount(pending) : COPY.student.sendingFinal}
            </p>
          ) : (
            <p role="status" className="flex items-start gap-2 text-[13px] text-success">
              <span aria-hidden className="mt-1.5 inline-block h-2 w-2 shrink-0 rounded-full bg-success" />
              Terhubung — semua jawaban sudah diterima server.
            </p>
          )}
        </Panel>

        {error && (
          <div role="alert" className="rounded-md border border-warn-line bg-warn-soft p-3 text-[13px] leading-relaxed text-warn">
            {error}
            {tech && (
              <details className="mt-2 text-xs">
                <summary className="cursor-pointer select-none">{COPY.common.technicalSummary}</summary>
                <p className="mono mt-1 break-words">{tech}</p>
              </details>
            )}
          </div>
        )}

        <div className="space-y-2">
          <button
            type="button"
            className="btn btn-block btn-lg"
            style={{ background: 'var(--c-success-bg)', borderColor: 'var(--c-success-bg)', color: '#fff' }}
            disabled={busy || finalizingRef.current}
            onClick={() => void confirm()}
          >
            {busy ? 'Mengirim…' : submitQueued ? 'Periksa pengiriman lagi' : online ? (<><IconCheck size={18} /> Ya, Selesaikan &amp; Kirim</>) : ('Selesai (menunggu internet)')}
          </button>
          <button type="button" className="btn-ghost btn-block" disabled={submitQueued} onClick={() => nav(`/s/attempt/${id}`)}>
            <IconFlag size={15} /> {submitQueued ? 'Jawaban terkunci, menunggu dikirim' : 'Kembali mengerjakan'}
          </button>
        </div>
        <p className="text-center text-[11px] leading-relaxed text-muted">
          Setelah dikonfirmasi server, jawaban tidak dapat diubah. Nilai tampil sesuai pengaturan gurumu.
        </p>
      </div>
    </SiswaLayout>
  )
}

function StatTile({ n, label, tone, icon }: { n: number; label: string; tone: 'success' | 'warn' | 'muted'; icon?: React.ReactNode }) {
  const map = {
    success: { borderColor: 'var(--c-success-line)', background: 'var(--c-success-soft)', color: 'var(--c-success)' },
    warn: { borderColor: 'var(--c-warn-line)', background: 'var(--c-warn-soft)', color: 'var(--c-warn)' },
    muted: { borderColor: 'var(--c-border-strong)', background: 'var(--c-canvas)', color: 'var(--c-muted)' },
  }[tone]
  return (
    <div className="rounded-md border p-2.5 text-center" style={map}>
      <div className="mono flex items-center justify-center gap-1 text-2xl font-bold leading-none" aria-hidden>{icon}{n}</div>
      <div className="mt-1 text-[11px] font-semibold" style={{ color: 'var(--c-muted)' }}>{label}</div>
      <span className="sr-only">{label}: {n}</span>
    </div>
  )
}
