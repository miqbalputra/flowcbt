// Done — status ACK/pengiriman + hasil bila dirilis. Polling single-flight,
// backoff+jitter, endpoint ringan, dan rekonsiliasi queue bahkan setelah final.
import { useEffect, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { Link, useParams } from 'react-router-dom'
import { getAttempt } from '../db'
import { getMyResult, getAttemptStatus } from '../lib/student-api'
import { flushAndWait, getQueueSnapshot, registerAttempt, unregisterAttempt, type QueueSnapshot } from '../lib/sync'
import { recoverSubmit, type SubmitRecoveryResult } from '../lib/submit-recovery'
import { backoffDelay, isFinalAttemptStatus, isSuccessfulSubmitStatus } from '../lib/offline-utils'
import { serverOnlyFinalView, shouldStopDonePolling } from '../lib/remediation-utils'
import { SiswaLayout, Panel, MetaRow } from '../components/SiswaLayout'
import { IconChart2, IconCheck, IconDashboard, IconWifi, IconWifiOff, IconTrophy, IconAlertCircle } from '@/components/icons'
import type { AttemptRecord } from '../types'
import { fmtDateTime } from '../types'
import {
  COPY, humanFinalStatus, studentAnswerLabel, submitOutcomeCopy, technicalDetail, userFacingErrorMessage,
} from '@/lib/messageCatalog'
import { trackEvent } from '@/lib/telemetry'

interface ResultRow {
  score?: number
  final_score?: number
  final_score_pending?: boolean
  penalty_points?: number
  violations_count?: number
  status?: string
  show_score?: boolean
  submitted_at?: string
  [k: string]: unknown
}

type SyncView = 'pending' | 'done' | 'terminal' | 'partial' | 'rejected'
const EMPTY_QUEUE: QueueSnapshot = { pending: 0, deadLetters: 0, resolvedDeadLetters: 0, rejected: 0, rows: [] }

export default function Done() {
  const { id = '' } = useParams()
  const qc = useQueryClient()
  const [rec, setRec] = useState<AttemptRecord | null>(null)
  const [res, setRes] = useState<ResultRow | null>(null)
  const [serverMeta, setServerMeta] = useState<{ name?: string; code?: string; count?: number } | null>(null)
  const [syncState, setSyncState] = useState<SyncView>('pending')
  const [message, setMessage] = useState<string>(COPY.student.sendingFinal)
  const manualRefreshRef = useRef<() => void>(() => {})
  const scoreTrackedRef = useRef(false)
  const [checking, setChecking] = useState(false)

  useEffect(() => {
    void qc.invalidateQueries({ queryKey: ['student'] })
  }, [qc])

  useEffect(() => {
    if (scoreTrackedRef.current) return
    const score = res?.final_score ?? res?.score
    if (typeof score === 'number' && res?.show_score !== false) {
      scoreTrackedRef.current = true
      trackEvent('funnel.score_released_view', { props: { page: '/s/attempt/:id/done' } })
    }
  }, [res])

  useEffect(() => {
    let alive = true
    let timer: ReturnType<typeof setTimeout> | undefined
    let stopped = false
    let inFlight = false
    let failures = 0
    /** Means only that a durable server-final status was found, never success. */
    let submissionComplete = false
    let refreshRequested = false
    let currentView: SyncView = 'pending'
    let currentMessage: string = COPY.student.sendingFinal
    registerAttempt(id)

    const show = (view: SyncView, text: string) => {
      currentView = view
      currentMessage = text
      setSyncState(view)
      setMessage(text)
    }
    const schedule = (delay: number) => {
      if (!alive || stopped || timer) return
      timer = setTimeout(() => {
        timer = undefined
        void check()
      }, delay)
    }
    const localView = (local: AttemptRecord, queue: QueueSnapshot): { view: SyncView; text: string } => {
      const nonSubmitRejected = queue.rows.filter(row => row.type !== 'submit' && row.dead_letter).length
      if (queue.pending > 0 || queue.deadLetters > 0) {
        return { view: 'partial', text: `Masih ada ${queue.pending} perubahan yang menunggu dikirim dan ${queue.deadLetters} yang perlu ditindaklanjuti.` }
      }
      if (nonSubmitRejected > 0 || local.submit_partial) {
        return { view: 'partial', text: `Jawaban utama sudah tersimpan di server, tetapi ${nonSubmitRejected} catatan tambahan (misalnya tanda ragu) tidak dapat diproses. Ini tidak mengubah jawabanmu.` }
      }
      if (isSuccessfulSubmitStatus(local.status)) {
        return { view: 'done', text: COPY.student.receivedFinal }
      }
      return { view: 'terminal', text: `Ujian berakhir (${humanFinalStatus(local.status)}). Ini belum tercatat sebagai pengiriman jawaban yang berhasil.` }
    }
    const applyOutcome = (outcome: SubmitRecoveryResult, current: AttemptRecord | null): { ready: boolean; local: AttemptRecord | null } => {
      const local = outcome.record ?? current
      if (outcome.record) setRec(outcome.record)
      const text = submitOutcomeCopy(outcome)
      if (!outcome.final) {
        show('pending', text)
        return { ready: false, local }
      }
      submissionComplete = true
      if (!outcome.reconciled) {
        show('partial', text)
        return { ready: false, local }
      }
      const view: SyncView = outcome.outcome === 'accepted' ? 'done'
        : outcome.outcome === 'terminal' ? 'terminal' : 'partial'
      show(view, text)
      return { ready: true, local }
    }

    async function check() {
      if (!alive || stopped) return
      if (inFlight) {
        refreshRequested = true
        return
      }
      inFlight = true
      refreshRequested = false
      setChecking(true)
      try {
        let local: AttemptRecord | null = (await getAttempt(id)) ?? null
        if (!alive) return
        if (local) setRec(local)

        if (typeof navigator !== 'undefined' && !navigator.onLine) {
          const queue = local ? await getQueueSnapshot(id) : EMPTY_QUEUE
          const durableFinal = Boolean(local && isFinalAttemptStatus(local.status) &&
            (local.submit_phase === 'acked' || local.submit_phase === 'reconciled'))
          submissionComplete = submissionComplete || durableFinal
          if (submissionComplete && local) {
            const view = localView(local, queue)
            show(view.view, `${view.text} Nilai akan diperbarui setelah internet tersambung kembali.`)
          } else {
            show('pending', `${COPY.student.offline} ${COPY.student.keepOpen}`)
          }
          schedule(5000)
          return
        }

        const status = await getAttemptStatus(id)
        if (!alive) return
        // Tab lain dapat menulis record/queue sementara status request berjalan.
        // Baca ulang SEBELUM memilih serverOnly agar device baru tetap terminal,
        // tetapi record yang baru muncul tidak dilewati atau di-recover sebagai null.
        local = (await getAttempt(id)) ?? null
        if (!alive) return
        if (local) setRec(local)
        setServerMeta(prev => ({
          name: status.exam_name ?? status.attempt?.exam_name ?? prev?.name,
          code: status.exam_code ?? status.attempt?.exam_code ?? prev?.code,
          count: status.question_count ?? prev?.count,
        }))
        const serverFinal = isFinalAttemptStatus(status.status)
        let queue = local ? await getQueueSnapshot(id) : EMPTY_QUEUE
        const statusChanged = Boolean(local && serverFinal && local.status !== status.status)
        const queueNeedsWork = queue.pending > 0 || queue.deadLetters > 0
        const needsSubmitRecovery = Boolean(local && (
          (serverFinal && (!submissionComplete || queueNeedsWork || statusChanged || !local.submit_queue_reconciled_at)) ||
          (!submissionComplete && (local.status !== 'in_progress' || local.submit_event_id || queueNeedsWork))
        ))

        const serverOnly = serverFinal ? serverOnlyFinalView(local, status.status) : null
        if (serverOnly) {
          // Device baru/IndexedDB bersih: status final server sudah cukup untuk
          // terminal dan polling hasil. Jangan recoverSubmit atau membuat event.
          submissionComplete = true
          show(
            serverOnly.view,
            serverOnly.view === 'done'
              ? COPY.student.receivedFinal
              : 'Ujian sudah berakhir dan belum tercatat sebagai pengiriman jawaban yang berhasil.',
          )
        } else if (needsSubmitRecovery && local) {
          const outcome = await recoverSubmit(id)
          const applied = applyOutcome(outcome, local)
          local = applied.local
          if (!applied.ready) {
            failures += 1
            schedule(backoffDelay(failures))
            return
          }
          queue = await getQueueSnapshot(id)
        } else if (submissionComplete && local) {
          // Even when recovery is skipped, the online queue was read above.
          const view = localView(local, queue)
          show(view.view, view.text)
        }

        if (!submissionComplete) {
          const clean = local ? await flushAndWait(id) : false
          if (!clean) {
            const snapshot = local ? await getQueueSnapshot(id) : EMPTY_QUEUE
            show(snapshot.deadLetters ? 'rejected' : 'pending', `Jawaban belum terkirim (${snapshot.pending} menunggu, ${snapshot.deadLetters} gagal).`)
            failures += 1
            schedule(backoffDelay(failures))
            return
          }
          show('pending', serverFinal
            ? 'Mencocokkan status ujian dengan data di perangkat ini…'
            : `${COPY.student.sendingFinal} Jangan tutup halaman ini.`)
          schedule(5000)
          return
        }

        // No answer timers may be removed before final queue reconciliation.
        queue = local ? await getQueueSnapshot(id) : EMPTY_QUEUE
        if (local && (queue.pending > 0 || queue.deadLetters > 0)) {
          const view = localView(local, queue)
          show(view.view, view.text)
          schedule(backoffDelay(++failures))
          return
        }
        unregisterAttempt(id)

        // Result polling is independent from submission ACK and continues for
        // submitted, pending manual score, and hidden/unreleased scores.
        const result = await getMyResult(id)
        if (!alive) return
        setRes(result)
        const resultStatus = typeof result?.status === 'string' ? result.status : ''
        if (local && isFinalAttemptStatus(resultStatus) && local.status !== resultStatus) {
          const outcome = await recoverSubmit(id)
          const applied = applyOutcome(outcome, local)
          local = applied.local
          if (!applied.ready) {
            schedule(backoffDelay(++failures))
            return
          }
        }
        const effectiveStatus = local?.status || resultStatus || status.status
        if (shouldStopDonePolling(effectiveStatus, result)) {
          stopped = true
          if (currentView === 'done') show('done', 'Jawaban dan nilai akhir sudah diterima server.')
          else if (currentView === 'partial') show('partial', `${currentMessage} Nilai tidak akan diperbarui lagi karena ujian sudah berakhir.`)
          else show('terminal', `Ujian sudah berakhir (${humanFinalStatus(effectiveStatus)}); ini belum tercatat sebagai pengiriman jawaban yang berhasil.`)
          return
        }

        failures = 0
        if (currentView === 'partial') {
          // Keep the durable audit message stable; appending it on every poll
          // would grow the UI text without adding new information.
        } else if (result?.final_score_pending) {
          show(currentView, 'Jawaban sudah terkirim. Nilai akhir menunggu koreksi uraian; halaman ini memperbarui otomatis.')
        } else if (result === null || result?.show_score === false) {
          show(currentView, 'Jawaban sudah terkirim. Nilai belum dirilis; halaman ini memperbarui otomatis.')
        } else if (effectiveStatus === 'submitted') {
          show(currentView, 'Jawaban sudah terkirim. Menunggu penilaian akhir; halaman ini memperbarui otomatis.')
        } else {
          show(currentView, 'Jawaban sudah terkirim. Memperbarui hasil…')
        }
        schedule(5000)
      } catch (e) {
        if (!alive || stopped) return
        failures += 1
        show(
          submissionComplete && currentView === 'pending' ? 'partial' : currentView,
          `${userFacingErrorMessage(e, 'Status dan nilai belum dapat dimuat')}. Mencoba lagi sebentar lagi.`,
        )
        schedule(backoffDelay(failures))
      } finally {
        inFlight = false
        setChecking(false)
        if (alive && !stopped && refreshRequested) {
          refreshRequested = false
          schedule(0)
        }
      }
    }

    manualRefreshRef.current = () => {
      stopped = false
      failures = 0
      refreshRequested = true
      if (timer) {
        clearTimeout(timer)
        timer = undefined
      }
      if (!inFlight) void check()
    }
    void check()
    return () => {
      alive = false
      stopped = true
      manualRefreshRef.current = () => {}
      if (timer) clearTimeout(timer)
      unregisterAttempt(id)
    }
  }, [id])

  const finalScore = typeof res?.final_score === 'number' ? res.final_score
    : typeof res?.score === 'number' ? res.score : null
  const pendingScore = Boolean(res?.final_score_pending)
  const penalty = Number(res?.penalty_points ?? 0)
  const violations = Number(res?.violations_count ?? 0)
  const done = syncState === 'done'
  const partial = syncState === 'partial'
  const terminal = syncState === 'terminal'
  const rejected = syncState === 'rejected'
  const settled = done || partial || terminal
  const hasScore = settled && finalScore !== null && res?.show_score !== false
  const examName = rec?.exam_name || serverMeta?.name || 'Ujian'
  const examCode = rec?.exam_code || serverMeta?.code || '—'
  const questionCount = rec?.questions?.length ?? serverMeta?.count ?? 0
  const attention = partial || terminal || rejected
  const heading = done ? 'Jawaban berhasil dikirim'
    : partial ? 'Jawaban tersimpan, ada catatan tambahan'
      : terminal ? 'Ujian berakhir, jawaban belum terkirim'
        : rejected ? 'Pengiriman perlu dicoba lagi' : 'Sedang mengirim jawaban'
  const answerState = done ? 'received' : (partial || terminal || rejected) ? 'failed' : 'sending'

  return (
    <SiswaLayout title="Ujian Selesai" titleIcon={<IconCheck size={17} />} width="md">
      <div className="space-y-4">
        <div className="overflow-hidden rounded-lg border border-border bg-surface shadow-xs">
          <div className="rule-accent flex items-start gap-3 border-b border-border p-4">
            <span aria-hidden className={`flex h-10 w-10 shrink-0 items-center justify-center rounded-md border ${done ? 'border-success-line bg-success-soft text-success' : attention ? 'border-warn-line bg-warn-soft text-warn' : 'border-warn-line bg-warn-soft text-warn'}`}>
              {attention ? <IconAlertCircle size={22} /> : done ? <IconCheck size={22} /> : <IconWifiOff size={22} />}
            </span>
            <div className="min-w-0">
              <h1 className="text-base font-bold leading-tight">{heading}</h1>
              <p className="mt-0.5 text-[13px] text-muted">{examName} {examCode && examCode !== '—' ? `· ${examCode}` : ''}</p>
            </div>
          </div>

          <div className="p-4">
            <div role={attention ? 'alert' : 'status'} className={`flex min-h-10 items-start gap-2 rounded border px-3 py-2 text-[13px] font-medium ${done ? 'border-success-line bg-success-soft text-success' : attention ? 'border-warn-line bg-warn-soft text-warn' : 'border-warn-line bg-warn-soft text-warn'}`}>
              {done ? <IconWifi size={15} className="mt-0.5 shrink-0" /> : attention ? <IconAlertCircle size={15} className="mt-0.5 shrink-0" /> : <IconWifiOff size={15} className="mt-0.5 shrink-0" />}
              <span>{message}</span>
            </div>

            {hasScore ? (
              <div className="mt-3 rounded-md border border-primary-line bg-primary-soft px-4 py-5 text-center">
                <div className="section-label text-primary">{pendingScore ? 'Nilai sementara' : 'Nilai akhir'}</div>
                <div className="mono mt-1 text-5xl font-bold leading-none tracking-tight text-primary" aria-label={`Nilai akhir ${finalScore}`}>{finalScore}</div>
                {typeof res?.score === 'number' && typeof res?.final_score === 'number' && (
                  <p className="mt-1.5 text-[11.5px] text-primary/80">Skor mentah <span className="mono font-bold">{res.score}</span> poin{penalty > 0 ? ` · penalti pelanggaran −${penalty} poin` : ''}</p>
                )}
                {pendingScore && <p className="mt-1 text-[11.5px] text-primary/80">Ada soal uraian yang masih menunggu penilaian guru.</p>}
              </div>
            ) : (
              <div className="mt-3 flex items-start gap-2 rounded-md border border-border bg-canvas p-3 text-[13px] text-muted">
                <IconTrophy size={16} className="mt-0.5 shrink-0" />
                {settled ? 'Nilai ditampilkan hanya bila dirilis dan diizinkan gurumu.' : 'Nilai hanya ditampilkan setelah pengiriman dikonfirmasi server.'}
              </div>
            )}

            <dl className="mt-3">
              <MetaRow label={COPY.student.statusTitle} value={studentAnswerLabel(answerState)} />
              <MetaRow label="Nama ujian" value={examName} />
              <MetaRow label="Kode ujian" value={examCode} mono />
              {res?.submitted_at && <MetaRow label="Waktu dikirim" value={fmtDateTime(res.submitted_at)} />}
              <MetaRow label="Jumlah soal" value={`${questionCount} butir`} mono />
              {violations > 0 && <MetaRow label="Catatan pengawas" value={`${violations} pelanggaran tata tertib tercatat${penalty > 0 ? ` (${penalty} poin penalti)` : ''}`} />}
            </dl>
            {(rec || partial || rejected) && (
              <details className="mt-3 text-xs text-muted">
                <summary className="cursor-pointer select-none">{COPY.common.technicalSummary}</summary>
                <p className="mono mt-1 break-words">
                  {technicalDetail({
                    code: rec?.status ?? syncState,
                    message: `fase=${rec?.submit_phase ?? '—'} · antrean=${rec ? 'ada' : 'tidak ada'}`,
                  })}
                </p>
              </details>
            )}
          </div>
        </div>

        <button type="button" className="btn-ghost btn-block" onClick={() => manualRefreshRef.current()} disabled={checking}>
          <IconWifi size={15} /> {checking ? 'Menyegarkan status & nilai…' : 'Segarkan status & nilai'}
        </button>

        <div className="grid gap-2 sm:grid-cols-2">
          <Link to="/s/history" className="btn btn-primary"><IconChart2 size={16} /> Lihat Riwayat</Link>
          <Link to="/s/exams" className="btn-ghost"><IconDashboard size={16} /> Kembali ke Dashboard</Link>
        </div>

        <Panel title="Apa selanjutnya?">
          <ul className="space-y-1.5 text-[13px] text-muted">
            <li>• {done ? 'Nilai tampil di menu Riwayat bila gurumu mengizinkannya.' : partial ? 'Jawaban utama sudah tersimpan, tetapi sebagian catatan tambahan belum dapat diproses. Simpan tangkapan layar ini dan hubungi pengawas.' : terminal ? 'Ujian belum tercatat selesai dengan normal. Simpan tangkapan layar ini dan segera hubungi pengawas.' : 'Jangan tutup halaman atau hapus data browser sebelum jawaban dinyatakan terkirim.'}</li>
            <li>• Simpan bukti status ini (tangkapan layar) bila diperlukan.</li>
            <li>• Hubungi pengawas bila status masih menunggu lebih dari 10 menit atau ada jawaban yang gagal dikirim.</li>
          </ul>
        </Panel>
      </div>
    </SiswaLayout>
  )
}
