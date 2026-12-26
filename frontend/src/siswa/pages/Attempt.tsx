// Attempt runner (/s/attempt/:id) — LAYAR UJIAN gaya portal ujian nasional.
// Struktur: kepala institusional (identitas ujian + timer) → strip peserta &
// status sinkron → grid [soal | panel Daftar Soal] → bar aksi bawah.
// LOGIKA TIDAK BERUBAH (offline-first, idempoten, AC-1..AC-12):
// - Jawaban ditulis SEGERA ke IndexedDB (queue event, seq monoton) — FR-7.3.
// - Engine sync (lib/sync.ts) mengirim batch saat online; status sinkron di
//   header memakai getEngineState/subscribeSync (FR-7.4, AC-2/AC-3).
// - Timer memakai deadline_at server + server_offset (epoch ms) — FR-7.5.
// - Merge recovery dgn getQueuedQuestionIds — FR-7.8.
// - Anti-cheat listeners (visibility/blur/fullscreen) — FR-5.8A.
import { useCallback, useEffect, useRef, useState } from 'react'
import { useNavigate, useParams } from 'react-router-dom'
import { getAttempt, getAnswers, putAnswer, saveAttempt, getQueuedQuestionIds } from '../db'
import {
  enqueue, registerAttempt, unregisterAttempt, uuid, setAttemptStart, kick,
  subscribeSync, getEngineState, type EngineState,
} from '../lib/sync'
import { COPY, studentAnswerLabel, submitOutcomeCopy, userFacingErrorMessage } from '@/lib/messageCatalog'
import { recoverSubmit } from '../lib/submit-recovery'
import { reportViolation, getServerAttempt, toEpochMs, normalizeQuestions, type ServerAttemptView } from '../lib/student-api'
import { fmtClock, getProfile } from '../lib/util'
import {
  QuestionView, StimulusCard, StudentRichContent, type AnswerValue,
} from '../components/QuestionView'
import { preloadStudentMedia } from '../lib/student-media'
import { ConnStatus } from '../components/ConnStatus'
import { AlertDialog, Modal } from '@/components/modal'
import { ThemeToggle } from '@/components/ThemeToggle'
import {
  IconAlertCircle, IconCheck, IconClock, IconExpand, IconFlag, IconGrid,
  IconLeft, IconRight, IconShrink, LogoMark,
} from '@/components/icons'
import { toast } from '@/components/toast'
import type { AttemptRecord, FetchedQuestion, StudentProfile } from '../types'

type Rules = {
  anti_cheat_enabled?: boolean
  tolerance_seconds?: number
  penalty_points?: number
  max_penalty?: number
  flag_threshold?: number
  auto_submit?: boolean
  camera_enabled?: boolean
}

/** Skala font 3 langkah: 14 / 16 / 18 px. */
const FS_STEPS = [14, 16, 18] as const
const FS_KEY = 'flowcbt.fsz'

const TYPE_LABEL: Record<string, string> = {
  mcq: 'Pilihan Ganda',
  mcq_complex: 'PG Kompleks',
  matching: 'Menjodohkan',
  short_answer: 'Isian Singkat',
  essay: 'Uraian',
}

export default function Attempt() {
  const { id = '' } = useParams()
  const nav = useNavigate()
  const [rec, setRec] = useState<AttemptRecord | null>(null)
  const [rules, setRules] = useState<Rules>({})
  const [answers, setAnswers] = useState<Record<string, AnswerValue>>({})
  const [flagged, setFlagged] = useState<Record<string, boolean>>({})
  const [dirty, setDirty] = useState<Record<string, boolean>>({}) // belum dicatat server
  const [idx, setIdx] = useState(0)
  const [now, setNow] = useState(Date.now())
  const [sheet, setSheet] = useState(false)
  const [confirmOpen, setConfirmOpen] = useState(false)
  const [violate, setViolate] = useState<{ n: number; left: number } | null>(null)
  const violationAckRef = useRef<HTMLButtonElement>(null)
  const [locked, setLocked] = useState(false)
  const [finishing, setFinishing] = useState(false)
  const [finishError, setFinishError] = useState('')
  const [syncState, setSyncState] = useState<EngineState>(() => getEngineState())
  const [isFs, setIsFs] = useState(false)
  const [fsStep, setFsStep] = useState<number>(() => {
    try {
      const v = Number(localStorage.getItem(FS_KEY))
      return Number.isInteger(v) && v >= 0 && v <= FS_STEPS.length - 1 ? v : 1
    } catch {
      return 1
    }
  })

  // Refs hold the latest durable overlay for async writers and server merge.
  const recRef = useRef<AttemptRecord | null>(null)
  const answersRef = useRef<Record<string, AnswerValue>>({})
  const flaggedRef = useRef<Record<string, boolean>>({})
  const dirtyRef = useRef<Record<string, boolean>>({})
  const writeChainRef = useRef<Promise<void>>(Promise.resolve())
  const failedWritesRef = useRef<Set<string>>(new Set())
  const finishingRef = useRef(false)
  const pendingFinishRef = useRef(false)
  const finishRef = useRef<(auto?: boolean) => Promise<void>>(async () => {})
  recRef.current = rec
  answersRef.current = answers
  flaggedRef.current = flagged
  dirtyRef.current = dirty

  useEffect(() => {
    let alive = true
    void (async () => {
      try {
        let r0 = await getAttempt(id)
        if (!alive) return

        // FR-7.8 — pemulihan lintas perangkat/tab bila paket lokal tidak ada.
        if (!r0) {
          try {
            const v = await getServerAttempt(id)
            const meta = (v.attempt ?? {}) as Record<string, unknown>
            const questions = normalizeQuestions((v.package?.questions ?? []) as FetchedQuestion[])
            if (meta.id && typeof meta.status === 'string' &&
              ['submitted', 'graded', 'expired', 'disqualified'].includes(meta.status)) {
              // Final status from another tab/device is durable before Done.
              const finalRec: AttemptRecord = {
                attempt_id: id,
                exam_name: String(meta.exam_name ?? 'Ujian'),
                exam_code: typeof meta.exam_code === 'string' ? meta.exam_code : undefined,
                subject_name: typeof meta.subject_name === 'string' ? meta.subject_name : undefined,
                questions,
                deadline_at: toEpochMs(meta.deadline_at) || 0,
                server_offset: v.server_offset_ms || 0,
                started_at: toEpochMs(meta.started_at) || Date.now(),
                status: meta.status as AttemptRecord['status'],
                profile: getProfile(),
                flags: v.flags ?? {},
                answers: v.answers ?? {},
                submit_phase: 'reconciled',
                submit_result: { attempt_id: id, status: meta.status, reconciled: true },
                submit_version: 1,
                submit_updated_at: Date.now(),
                submit_reconciled_at: Date.now(),
              }
              await saveAttempt(finalRec)
              toast('Ujian ini sudah dikirim. Menampilkan status pengiriman…', 'info')
              nav(`/s/attempt/${id}/done`, { replace: true })
              return
            }
            if (meta.id && questions.length) {
              r0 = {
                attempt_id: id,
                exam_name: String(meta.exam_name ?? 'Ujian'),
                exam_code: typeof meta.exam_code === 'string' ? meta.exam_code : undefined,
                subject_name: typeof meta.subject_name === 'string' ? meta.subject_name : undefined,
                questions,
                deadline_at: toEpochMs(meta.deadline_at) || 0,
                server_offset: v.server_offset_ms || 0,
                started_at: toEpochMs(meta.started_at) || Date.now(),
                status: 'in_progress',
                profile: getProfile(),
                flags: v.flags ?? {},
                answers: v.answers ?? {},
              }
            }
          } catch {
            /* offline / bukan pemilik → pesan pemulihan di bawah */
          }
        }
        if (!alive) return
        if (!r0) {
          toast('Ujian tidak ditemukan di perangkat ini dan gagal dimuat dari server.', 'error')
          nav('/s/exams', { replace: true })
          return
        }

        const normalized: AttemptRecord = {
          ...r0,
          questions: normalizeQuestions(r0.questions),
          deadline_at: toEpochMs(r0.deadline_at) || 0,
          started_at: toEpochMs(r0.started_at) || Date.now(),
          server_offset: Number(r0.server_offset) || 0,
        }
        if (['submitted', 'graded', 'expired', 'disqualified'].includes(normalized.status)) {
          nav(`/s/attempt/${id}/done`, { replace: true })
          return
        }

        // Hidrasi overlay lokal SEBELUM runner ditampilkan atau merge server
        // berjalan. answer_present membedakan jawaban null yang sengaja
        // dikosongkan dari baris flag-only.
        const localRows = await getAnswers(id)
        const hydratedAnswers = { ...(normalized.answers ?? {}) } as Record<string, AnswerValue>
        const hydratedFlags: Record<string, boolean> = { ...(normalized.flags ?? {}) }
        const hydratedDirty: Record<string, boolean> = {}
        for (const row of localRows) {
          const present = row.answer_present ?? (row.answer !== null && row.answer !== undefined)
          if (present) hydratedAnswers[row.question_id] = row.answer as AnswerValue
          hydratedFlags[row.question_id] = Boolean(row.flag)
          if (row.dirty) hydratedDirty[row.question_id] = true
        }
        const queued = await getQueuedQuestionIds(id)
        queued.forEach(qid => { hydratedDirty[qid] = true })
        const hydrated: AttemptRecord = {
          ...normalized,
          answers: hydratedAnswers,
          flags: hydratedFlags,
        }

        // Simpan paket + overlay dan baris server yang belum ada di store
        // lokal secara durabel sebelum setRec/status siap.
        const localIds = new Set(localRows.map(row => row.question_id))
        const missingQids = new Set([...Object.keys(hydratedAnswers), ...Object.keys(hydratedFlags)])
        await Promise.all([...missingQids].filter(qid => !localIds.has(qid)).map(qid => {
          const present = Object.prototype.hasOwnProperty.call(hydratedAnswers, qid)
          return putAnswer({
            attempt_id: id,
            question_id: qid,
            answer: present ? hydratedAnswers[qid] : null,
            answer_present: present,
            flag: Boolean(hydratedFlags[qid]),
            seq: 0,
            dirty: Boolean(hydratedDirty[qid]),
            updated_at: Date.now(),
          })
        }))
        await saveAttempt(hydrated)
        if (!alive) return
        // Warm the account-partitioned Blob cache while online; RichContent
        // still handles cache misses and aborts independently on unmount.
        void preloadStudentMedia(hydrated.questions)
        answersRef.current = hydratedAnswers
        flaggedRef.current = hydratedFlags
        dirtyRef.current = hydratedDirty
        setAnswers(hydratedAnswers)
        setFlagged(hydratedFlags)
        setDirty(hydratedDirty)
        setRec(hydrated)
        if (hydrated.status === 'pending_sync') {
          pendingFinishRef.current = true
          setLocked(true)
          setFinishError('Pengiriman sebelumnya belum terkonfirmasi. Retry tetap aktif dan memakai ID submit tersimpan.')
        }
        setAttemptStart(hydrated.started_at || Date.now())
        registerAttempt(id)
        void mergeFromServer(hydrated)
      } catch (e) {
        if (!alive) return
        toast(`Gagal menyiapkan ujian: ${userFacingErrorMessage(e, 'penyimpanan perangkat bermasalah')}`, 'error')
        nav('/s/exams', { replace: true })
      }
    })()
    return () => {
      alive = false
      unregisterAttempt(id)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [id])

  // detak detik + status penyimpanan persisten
  useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), 1000)
    return () => clearInterval(t)
  }, [])

  useEffect(() => subscribeSync(setSyncState), [])

  // status layar penuh (tombol di header)
  useEffect(() => {
    const on = () => setIsFs(Boolean(document.fullscreenElement))
    document.addEventListener('fullscreenchange', on)
    return () => document.removeEventListener('fullscreenchange', on)
  }, [])

  const qs: FetchedQuestion[] = rec?.questions ?? []
  const q = qs[Math.min(idx, Math.max(0, qs.length - 1))]
  const profile: StudentProfile = rec?.profile ?? getProfile()

  // Waktu server = acuan (FR-7.5)
  const deadlineEff = rec?.deadline_at ? rec.deadline_at - (rec.server_offset || 0) : 0
  const remainingMs = deadlineEff ? deadlineEff - now : 0
  const expired = (deadlineEff > 0 && remainingMs <= 0) || rec?.status === 'expired'

  // Serialize local writers so seq/order and answer+flag overlays cannot race.
  // Network flush is debounced/coalesced independently in sync.ts.
  const queueWrite = useCallback(<T,>(operation: () => Promise<T>): Promise<T> => {
    const result = writeChainRef.current.then(operation, operation)
    writeChainRef.current = result.then(() => undefined, () => undefined)
    return result
  }, [])

  const saveAnswer = useCallback(
    (qid: string, val: AnswerValue): Promise<boolean> => {
      if (locked || expired) return Promise.resolve(false)
      return queueWrite(async () => {
        if (locked || expired) return false
        const previous = answersRef.current[qid]
        const nextAnswers = { ...answersRef.current, [qid]: val }
        answersRef.current = nextAnswers
        setAnswers(nextAnswers)
        const nextDirty = { ...dirtyRef.current, [qid]: true }
        dirtyRef.current = nextDirty
        setDirty(nextDirty)
        try {
          // enqueue() persistAnswerEvent() menulis AnswerRecord + queue dalam
          // SATU transaksi dan di-await sebelum status tersimpan ditampilkan.
          await enqueue({
            client_event_id: uuid(),
            attempt_id: id,
            type: 'answer',
            question_id: qid,
            payload: { question_id: qid, answer: val, flag: Boolean(flaggedRef.current[qid]) },
            client_ts: Date.now(),
            seq: 0,
          })
          failedWritesRef.current.delete(qid)
          return true
        } catch (e) {
          failedWritesRef.current.add(qid)
          if (answersRef.current[qid] === val) {
            const rolledBack = { ...answersRef.current }
            if (previous === undefined) delete rolledBack[qid]
            else rolledBack[qid] = previous
            answersRef.current = rolledBack
            setAnswers(rolledBack)
          }
          toast(`Jawaban belum tersimpan: ${e instanceof Error ? e.message : 'periksa penyimpanan perangkat'}`, 'error')
          return false
        }
      })
    },
    [id, locked, expired, queueWrite],
  )

  const toggleFlag = useCallback(
    (qid: string | undefined): Promise<boolean> => {
      if (!qid || locked) return Promise.resolve(false)
      return queueWrite(async () => {
        if (locked) return false
        const previous = Boolean(flaggedRef.current[qid])
        const nextValue = !previous
        const nextFlags = { ...flaggedRef.current, [qid]: nextValue }
        flaggedRef.current = nextFlags
        setFlagged(nextFlags)
        const nextDirty = { ...dirtyRef.current, [qid]: true }
        dirtyRef.current = nextDirty
        setDirty(nextDirty)
        try {
          await enqueue({
            client_event_id: uuid(),
            attempt_id: id,
            type: 'flag',
            question_id: qid,
            payload: { question_id: qid, flag: nextValue },
            client_ts: Date.now(),
            seq: 0,
          })
          failedWritesRef.current.delete(qid)
          return true
        } catch (e) {
          failedWritesRef.current.add(qid)
          const rolledBack = { ...flaggedRef.current, [qid]: previous }
          flaggedRef.current = rolledBack
          setFlagged(rolledBack)
          toast(`Tanda ragu belum tersimpan: ${e instanceof Error ? e.message : 'periksa penyimpanan perangkat'}`, 'error')
          return false
        }
      })
    },
    [id, locked, queueWrite],
  )

  async function mergeFromServer(r: AttemptRecord) {
    if (typeof navigator !== 'undefined' && !navigator.onLine) return
    let rr: ServerAttemptView
    try { rr = await getServerAttempt(id) } catch { return /* offline — data lokal tetap dipakai */ }
    // Bagian overlay dimasukkan ke chain yang sama dengan penulis lokal. Dengan
    // demikian response server yang lambat tidak menimpa edit yang baru masuk.
    await queueWrite(async () => {
      try {
        const current = recRef.current ?? r
        const queuedQids = await getQueuedQuestionIds(id)
        const nextAnswers = { ...answersRef.current }
        const nextFlags = { ...flaggedRef.current }
        const srvAns = rr.answers ?? {}
        const srvFlags = rr.flags ?? {}
        const writes: Promise<void>[] = []
        for (const qid of Object.keys(srvAns)) {
          if (dirtyRef.current[qid] || queuedQids.has(qid)) continue
          nextAnswers[qid] = srvAns[qid] as AnswerValue
          writes.push(putAnswer({
            attempt_id: id, question_id: qid, answer: srvAns[qid], answer_present: true,
            flag: Boolean(srvFlags[qid] ?? nextFlags[qid]), seq: 0, dirty: false, updated_at: Date.now(),
          }))
        }
        for (const question of current.questions) {
          const qid = question.id
          if (dirtyRef.current[qid] || queuedQids.has(qid)) continue
          const nextFlag = Boolean(srvFlags[qid])
          if (nextFlags[qid] !== nextFlag || !Object.prototype.hasOwnProperty.call(srvAns, qid)) {
            nextFlags[qid] = nextFlag
            if (!Object.prototype.hasOwnProperty.call(srvAns, qid)) {
              const present = Object.prototype.hasOwnProperty.call(nextAnswers, qid)
              writes.push(putAnswer({
                attempt_id: id, question_id: qid, answer: present ? nextAnswers[qid] : null,
                answer_present: present, flag: nextFlag, seq: 0, dirty: false, updated_at: Date.now(),
              }))
            }
          }
        }
        const dl = rr.attempt?.deadline_at ?? 0
        const offset = rr.server_offset_ms || 0
        const nextRec: AttemptRecord = {
          ...current,
          deadline_at: dl || current.deadline_at,
          server_offset: offset || current.server_offset,
          answers: nextAnswers,
          flags: nextFlags,
        }
        await Promise.all(writes)
        await saveAttempt(nextRec)
        answersRef.current = nextAnswers
        flaggedRef.current = nextFlags
        recRef.current = nextRec
        setAnswers(nextAnswers)
        setFlagged(nextFlags)
        setRec(nextRec)
        if (rr.rules) setRules(rr.rules as Rules)
        if (['submitted', 'graded', 'expired', 'disqualified', 'pending_sync'].includes(rr.attempt?.status ?? '')) {
          setLocked(true)
        }
      } catch {
        // Kegagalan merge tidak boleh menghapus overlay lokal yang sudah durabel.
      }
    })
    const serverStatus = rr.attempt?.status ?? ''
    if (['submitted', 'graded', 'expired', 'disqualified'].includes(serverStatus)) {
      const outcome = await recoverSubmit(id)
      if (outcome.record) {
        recRef.current = outcome.record
        setRec(outcome.record)
      }
      if (outcome.final) {
        pendingFinishRef.current = false
        nav(`/s/attempt/${id}/done`, { replace: true })
      }
    }
  }

  // Rehidrasi perubahan durabel dari tab lain. Interval hanya membaca
  // IndexedDB; request server terjadi pada focus/online/retry dengan single-flight.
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
          setLocked(true)
          pendingFinishRef.current = true
          if (typeof navigator === 'undefined' || navigator.onLine) {
            const outcome = await recoverSubmit(id)
            if (outcome.record) {
              recRef.current = outcome.record
              setRec(outcome.record)
            }
            if (alive && outcome.final) {
              pendingFinishRef.current = false
              nav(`/s/attempt/${id}/done`, { replace: true })
            }
          } else if (alive) {
            pendingFinishRef.current = false
            nav(`/s/attempt/${id}/done`, { replace: true })
          }
        } else if (latest.status === 'pending_sync' && recRef.current?.status !== 'pending_sync') {
          recRef.current = latest
          setRec(latest)
          pendingFinishRef.current = true
          setLocked(true)
          setFinishError('Pengiriman dari tab lain ditemukan. Retry memakai ID submit tersimpan.')
        }
      } catch { /* retain the last durable overlay */ } finally {
        reading = false
      }
    }
    const onFocus = () => {
      void readLocal()
      const current = recRef.current
      if (current && (typeof navigator === 'undefined' || navigator.onLine)) void mergeFromServer(current)
    }
    const timer = setInterval(() => void readLocal(), 2000)
    window.addEventListener('focus', onFocus)
    window.addEventListener('online', onFocus)
    document.addEventListener('visibilitychange', onFocus)
    return () => {
      alive = false
      clearInterval(timer)
      window.removeEventListener('focus', onFocus)
      window.removeEventListener('online', onFocus)
      document.removeEventListener('visibilitychange', onFocus)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [id])

  // AUTO-SUBMIT saat waktu habis (FR-6.5)
  useEffect(() => {
    if (!rec || locked) return
    const dl = rec.deadline_at ? rec.deadline_at - (rec.server_offset || 0) : 0
    if (dl && Date.now() > dl) void finish(true)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [now, rec, locked])

  // Proteksi tata tertib ala ANBK/TKA: teks ujian tidak dapat disalin atau
  // klik-kanan selama pengerjaan (kolom jawaban tetap dapat diketik normal).
  useEffect(() => {
    const noCtx = (e: MouseEvent) => {
      const t = e.target as HTMLElement | null
      if (t && t.closest('input, textarea, [contenteditable]')) return
      e.preventDefault()
    }
    const noCopy = (e: ClipboardEvent) => { e.preventDefault() }
    document.addEventListener('contextmenu', noCtx)
    document.addEventListener('copy', noCopy)
    return () => {
      document.removeEventListener('contextmenu', noCtx)
      document.removeEventListener('copy', noCopy)
    }
  }, [])

  async function finish(auto = false) {
    if (!rec || finishingRef.current) return
    const recoveringExisting = rec.status === 'pending_sync' || Boolean(rec.submit_event_id)
    finishingRef.current = true
    setFinishing(true)
    setFinishError('')
    pendingFinishRef.current = true
    setLocked(true)
    try {
      // Jangan membuat event final sementara write lokal masih berjalan.
      await writeChainRef.current
      if (failedWritesRef.current.size) {
        throw new Error('Ada jawaban yang belum tersimpan di perangkat. Periksa penyimpanan lalu coba lagi.')
      }
      const outcome = await recoverSubmit(id)
      if (outcome.record) {
        recRef.current = outcome.record
        setRec(outcome.record)
      }
      if (!outcome.final || !outcome.reconciled) throw new Error(submitOutcomeCopy(outcome))
      pendingFinishRef.current = false
      setFinishError('')
      // Only a fully accepted, fully reconciled new submit returns through
      // Review. Terminal/partial and existing recovery go to Done with an
      // explicit non-success outcome and durable audit.
      const destination = recoveringExisting || outcome.outcome !== 'accepted'
        ? `/s/attempt/${id}/done` : `/s/attempt/${id}/review`
      nav(destination, { replace: auto })
    } catch (e) {
      const message = userFacingErrorMessage(e, 'Pengiriman jawaban belum selesai. Coba lagi.')
      setFinishError(message)
      toast(message, 'warn')
    } finally {
      finishingRef.current = false
      setFinishing(false)
    }
  }
  finishRef.current = finish

  // Retry engine dapat menyelesaikan pending finish tanpa menampilkan sukses
  // prematur. Dead-letter sengaja tidak memicu navigasi otomatis.
  useEffect(() => subscribeSync(s => {
    if (pendingFinishRef.current && !s.syncing && s.pending === 0 && s.deadLetters === 0 && s.online) {
      void finishRef.current(true)
    }
  }), [id])

  /* ============================ ANTI-CHEAT (FR-5.8A) ============================ */
  const awayRef = useRef<{ startedAt: number; type: 'tab_hidden' | 'blur' | 'fullscreen_exit' } | null>(null)
  const lastViolationAt = useRef(0)
  const violationN = useRef(0)

  useEffect(() => {
    const tol = (rules.tolerance_seconds ?? 3) * 1000
    function startAway(type: 'tab_hidden' | 'blur' | 'fullscreen_exit') {
      if (awayRef.current) return
      awayRef.current = { startedAt: Date.now(), type }
    }
    async function backOnline() {
      const away = awayRef.current
      awayRef.current = null
      if (!away || locked) return
      const dur = Date.now() - away.startedAt
      if (dur < tol) return
      if (Date.now() - lastViolationAt.current < 1500) return
      lastViolationAt.current = Date.now()
      const evId = uuid()
      let res: Awaited<ReturnType<typeof reportViolation>>
      try {
        res = await reportViolation(id, {
          type: away.type,
          started_at: new Date(away.startedAt).toISOString(),
          duration_ms: dur,
          client_event_id: evId,
        })
      } catch (e) {
        if ((e as { status?: number })?.status === 401) return
        // Simpan juga kegagalan non-transient agar penolakan terlihat sebagai
        // dead-letter, bukan menghilang dari jejak anti-cheat.
        res = undefined
      }
      if (res === undefined) {
        await enqueue({ client_event_id: evId, attempt_id: id, type: 'violation',
          payload: { violation_type: away.type, started_at: new Date(away.startedAt).toISOString(), duration_ms: dur },
          client_ts: Date.now(), seq: 0 })
        violationN.current += 1
        setViolate({ n: violationN.current, left: Math.max(0, (rules.flag_threshold ?? 3) - violationN.current) })
        kick()
        return
      }
      violationN.current = res.violations ?? violationN.current + 1
      setViolate({ n: violationN.current, left: res.warn_left ?? 0 })
      if (res.should_auto_submit) {
        toast('Karena pelanggaran berulang, ujianmu otomatis dikirim.', 'warn')
        await finish(true)
      }
    }
    function onVis() { document.hidden ? startAway('tab_hidden') : void backOnline() }
    function onBlur() { startAway('blur') }
    function onFocus() { void backOnline() }
    function onFs() {
      if ((document as any).fullscreenElement) void backOnline()
      else startAway('fullscreen_exit')
    }
    document.addEventListener('visibilitychange', onVis)
    window.addEventListener('blur', onBlur)
    window.addEventListener('focus', onFocus)
    document.addEventListener('fullscreenchange', onFs)
    return () => {
      document.removeEventListener('visibilitychange', onVis)
      window.removeEventListener('blur', onBlur)
      window.removeEventListener('focus', onFocus)
      document.removeEventListener('fullscreenchange', onFs)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [id, rules, locked, rec])

  /* ============================ KEYBOARD ============================ */
  useEffect(() => {
    function onKey(e: KeyboardEvent) {
      const t = e.target as HTMLElement | null
      const typing = !!t && (t.tagName === 'INPUT' || t.tagName === 'TEXTAREA' || t.tagName === 'SELECT' || t.isContentEditable)
      // Dialog modal mengambil alih keyboard. Tidak ada navigasi/jawaban/flag
      // shortcut yang boleh bocor dari panel, tombol, atau input di belakangnya.
      if (confirmOpen || violate) return
      if (sheet) {
        if (e.key === 'Escape') setSheet(false)
        return
      }
      if (typing || locked) return
      if (e.ctrlKey || e.metaKey || e.altKey || e.repeat) return
      if (e.key === 'ArrowLeft') {
        e.preventDefault()
        setIdx(i => Math.max(0, i - 1))
        return
      }
      if (e.key === 'ArrowRight') {
        e.preventDefault()
        setIdx(i => Math.min(qs.length - 1, i + 1))
        return
      }
      if (e.key === 'r' || e.key === 'R') {
        if (q) void toggleFlag(q.id)
        return
      }
      const letterMatch = /^[a-eA-E]$/.test(e.key)
      const numMatch = /^[1-5]$/.test(e.key)
      if (!q || (!letterMatch && !numMatch)) return
      if (q.type !== 'mcq' && q.type !== 'mcq_complex') return
      const i = letterMatch ? e.key.toLowerCase().charCodeAt(0) - 97 : Number(e.key) - 1
      const opt = q.options?.[i]
      if (!opt) return
      if (q.type === 'mcq') {
        void saveAnswer(q.id, opt.id)
      } else {
        const currentValue = answersRef.current[q.id]
        const arr: string[] = Array.isArray(currentValue) ? (currentValue as string[]) : []
        void saveAnswer(q.id, arr.includes(opt.id) ? arr.filter(x => x !== opt.id) : [...arr, opt.id])
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [sheet, confirmOpen, violate, locked, qs.length, q, id, answers, saveAnswer, toggleFlag])

  const fsVal = FS_STEPS[Math.min(Math.max(0, fsStep), FS_STEPS.length - 1)]
  useEffect(() => {
    try { localStorage.setItem(FS_KEY, String(fsStep)) } catch { /* ignore */ }
  }, [fsStep])

  if (!rec) {
    return (
      <div className="flex min-h-dvh items-center justify-center bg-bg text-text">
        <div className="text-center">
          <LogoMark size={30} />
          <p className="mt-3 animate-pulse text-sm text-muted">Menyiapkan soal…</p>
        </div>
      </div>
    )
  }

  const goNext = () => setIdx(i => (qs.length ? Math.min(qs.length - 1, i + 1) : 0))
  const goPrev = () => setIdx(i => Math.max(0, i - 1))
  const isLast = qs.length > 0 && idx >= qs.length - 1
  const hasDeadline = deadlineEff > 0
  const urgent = hasDeadline && remainingMs <= 5 * 60_000
  const answeredCount = Object.values(answers).filter(v =>
    Array.isArray(v) ? v.length > 0 : v !== null && v !== undefined && v !== '',
  ).length
  const flagCount = Object.values(flagged).filter(Boolean).length
  const total = qs.length

  const filled = (qid: string) => {
    const v = answers[qid]
    return Array.isArray(v) ? v.length > 0 : v !== null && v !== undefined && v !== ''
  }

  const qnavCls = (qi: number, qid: string) =>
    `q-nav ${filled(qid) ? 'q-nav-answered' : flagged[qid] ? 'q-nav-flag' : 'q-nav-clear'}${qi === idx ? ' q-nav-active' : ''}`

  const toggleFullscreen = async () => {
    try {
      if (document.fullscreenElement) await document.exitFullscreen()
      else await document.documentElement.requestFullscreen()
    } catch {
      toast('Peramban tidak mengizinkan mode layar penuh.', 'warn')
    }
  }

  return (
    <div className="exam-shell">
      {/* ===================== KEPALA INSTITUSIONAL ===================== */}
      <header className="appbar sticky top-0 z-40 shrink-0">
        <div className="mx-auto flex h-14 w-full max-w-[1440px] items-center gap-2.5 px-3 sm:px-4">
          <LogoMark size={20} />
          <div className="hidden shrink-0 border-l border-ink-line pl-2.5 sm:block">
            <div className="text-[9px] font-semibold uppercase tracking-[0.14em] text-ink-muted">Ujian Berbasis Komputer</div>
            <div className="max-w-[260px] truncate text-[13px] font-semibold leading-tight">{rec.exam_name}</div>
          </div>
          <span aria-hidden className="hidden h-7 w-px bg-ink-line sm:block" />

          <div className="min-w-0 flex-1">
            <div className="flex items-center gap-1.5">
              {rec.exam_code && (
                <span className="mono shrink-0 rounded border border-ink-line bg-white/5 px-1.5 py-0.5 text-[10px] font-bold tracking-wider">
                  {rec.exam_code}
                </span>
              )}
              <span className="truncate text-[11px] text-ink-muted sm:hidden">{rec.exam_name}</span>
              {rec.subject_name && (
                <span className="hidden truncate text-[11px] text-ink-muted sm:block">{rec.subject_name}</span>
              )}
            </div>
          </div>

          {hasDeadline && (
            <div
              className="hidden shrink-0 items-center gap-2 rounded-md border border-ink-line bg-white/5 px-2.5 py-1 md:flex"
              role="timer"
              aria-live="off"
              aria-label={`Sisa waktu ${fmtClock(remainingMs)}`}
            >
              <IconClock size={15} className="text-ink-muted" />
              <div>
                <div className="text-[8.5px] font-semibold uppercase tracking-[0.1em] text-ink-muted">Sisa waktu</div>
                <div className={`timer text-[17px] leading-none ${urgent ? 'text-onink-danger' : 'text-white'}`}>
                  {fmtClock(remainingMs)}
                </div>
                <div className="text-[8.5px] font-medium text-ink-muted/70">menit&nbsp;:&nbsp;detik</div>
              </div>
            </div>
          )}

          <div className="flex shrink-0 items-center gap-0.5">
            <button
              type="button"
              onClick={toggleFullscreen}
              title={isFs ? 'Keluar layar penuh' : 'Layar penuh'}
              aria-label={isFs ? 'Keluar layar penuh' : 'Masuk layar penuh'}
              className="hidden h-9 w-9 items-center justify-center rounded text-ink-muted hover:bg-white/10 hover:text-white md:flex"
            >
              {isFs ? <IconShrink size={17} /> : <IconExpand size={17} />}
            </button>
            <span className="hidden md:block"><ThemeToggle tone="inverse" /></span>
          </div>
        </div>
      </header>

      {/* ===================== STRIP PESERTA & STATUS ===================== */}
      <div className="sticky top-14 z-30 shrink-0 border-b border-border bg-surface">
        <div className="mx-auto flex h-11 w-full max-w-[1440px] items-center gap-2 px-3 sm:px-4">
          <span aria-hidden className="mono flex h-6 w-6 shrink-0 items-center justify-center rounded bg-ink text-[10px] font-bold text-ink-fg">
            {profile.name.trim().split(/\s+/).slice(0, 2).map(w => w.charAt(0)).join('').toUpperCase() || 'S'}
          </span>
          <span className="max-w-[9rem] truncate text-[12px] font-semibold sm:max-w-[16rem]">{profile.name}</span>
          <span className="hidden text-[11px] text-muted sm:inline">
            {profile.isGuest ? 'Peserta tamu' : profile.sid ? `NIS ${profile.sid}` : 'Peserta'}
          </span>
          <span aria-hidden className="hidden h-4 w-px bg-border sm:block" />
          <span className="hidden text-[11px] text-muted lg:inline">{rec.exam_name}</span>

          <div className="ml-auto flex items-center gap-2">
            <span className="sm:hidden"><ConnStatus short /></span>
            <span className="hidden sm:inline"><ConnStatus /></span>
            {hasDeadline && (
              <span
                role="timer"
                aria-live="off"
                className={`timer text-[15px] md:hidden ${urgent ? 'text-danger' : ''}`}
              >
                {fmtClock(remainingMs)}
              </span>
            )}
            <div className="hidden items-center rounded border border-border bg-surface sm:flex" role="group" aria-label="Ukuran teks soal">
              <button
                type="button"
                aria-label="Perkecil teks"
                disabled={fsStep <= 0}
                onClick={() => setFsStep(s => Math.max(0, s - 1))}
                className="mono h-8 w-8 rounded-l text-xs font-bold text-muted hover:bg-canvas disabled:opacity-40"
              >A−</button>
              <button
                type="button"
                aria-label="Kembalikan ukuran standar"
                onClick={() => setFsStep(1)}
                className="mono h-8 w-10 border-x border-border text-[11px] text-muted hover:bg-canvas"
              >{Math.round((FS_STEPS[fsStep] / 16) * 100)}%</button>
              <button
                type="button"
                aria-label="Perbesar teks"
                disabled={fsStep >= FS_STEPS.length - 1}
                onClick={() => setFsStep(s => Math.min(FS_STEPS.length - 1, s + 1))}
                className="mono h-8 w-8 rounded-r text-sm font-bold text-muted hover:bg-canvas disabled:opacity-40"
              >A+</button>
            </div>
            <button
              type="button"
              onClick={() => setSheet(true)}
              className="inline-flex h-8 items-center gap-1.5 rounded border border-border px-2 text-xs font-semibold text-text hover:bg-canvas lg:hidden"
              aria-label="Buka peta soal"
            >
              <IconGrid size={14} />
              <span className="mono">{answeredCount}/{total || '—'}</span>
            </button>
          </div>
        </div>
      </div>

      {urgent && !expired && (
        <div className="shrink-0 border-b border-warn-line bg-warn-soft px-3 py-1.5 text-center text-xs font-medium text-warn" role="status">
          Sisa waktu kurang dari 5 menit — periksa jawabanmu dan segera akhiri ujian.
        </div>
      )}
      {expired && (
        <div className="shrink-0 border-b border-danger-line bg-danger-soft px-3 py-1.5 text-center text-xs font-medium text-danger" role="status">
          Waktu pengerjaan habis — jawaban dikirim otomatis.
        </div>
      )}
      {finishError && (
        <div className="shrink-0 border-b border-warn-line bg-warn-soft px-3 py-2 text-center text-xs font-medium text-warn" role="alert">
          {finishError}{' '}
          <button type="button" className="ml-2 underline font-bold" onClick={() => void finish(false)} disabled={finishing}>
            Coba sinkronkan lagi
          </button>
        </div>
      )}
      {!syncState.online && !locked && (
        <div
          role="status"
          className="shrink-0 border-b border-primary-line bg-primary-soft px-3 py-2 text-center text-xs font-medium text-primary"
        >
          {COPY.student.offline}
        </div>
      )}

      {/* ===================== BADAN: SOAL + DAFTAR SOAL ===================== */}
      <main className="exam-main">
        <div className="exam-grid mx-auto w-full max-w-[1440px]">
          {/* --- kolom soal --- */}
          <section className="min-w-0" aria-label={`Soal ${idx + 1} dari ${total}`}>
            <div className="exam-content">
              <div className="mx-auto max-w-[780px]" style={{ fontSize: fsVal, lineHeight: 1.65 }}>
                {/* kepala soal */}
                <div className="mb-3 flex flex-wrap items-center gap-2 border-b border-border pb-2.5">
                  <span className="mono inline-flex items-baseline gap-1 rounded border border-border-strong bg-surface px-2 py-0.5 text-[13px] font-bold">
                    Soal {total ? idx + 1 : 0}
                    <span className="text-[11px] font-medium text-muted">/ {total || '—'}</span>
                  </span>
                  <span className="chip">{TYPE_LABEL[q?.type ?? ''] ?? 'Soal'}</span>
                  {q?.points !== undefined && <span className="chip">{q.points} poin</span>}
                  {q && flagged[q.id] && (
                    <span className="inline-flex items-center gap-1 rounded border border-warn-line bg-warn-soft px-1.5 py-0.5 text-[11px] font-semibold text-warn">
                      <IconFlag size={11} /> Ragu-ragu
                    </span>
                  )}
                  <span
                    className="ml-auto hidden text-[11px] text-muted sm:block"
                    role="status"
                    aria-live="polite"
                  >
                    {studentAnswerLabel(
                      syncState.deadLetters > 0 ? 'failed'
                        : !syncState.online ? 'saved'
                          : (syncState.syncing || syncState.pending > 0) ? 'sending'
                            : syncState.lastAckedAt ? 'received' : 'saved',
                    )}
                    {syncState.lastAckedAt
                      ? ` · terakhir terkirim ${new Date(syncState.lastAckedAt).toLocaleTimeString('id-ID', {
                        hour: '2-digit', minute: '2-digit', hourCycle: 'h23', timeZone: 'Asia/Jakarta',
                      })} WIB`
                      : ''}
                  </span>
                </div>

                {q ? (
                  <>
                    <StimulusCard text={stimContent(q)} title={stimTitle(q)} />
                    <StudentRichContent
                      text={String(q.body ?? '')}
                      className="question-body rich-text break-words [&_img]:my-2 [&_img]:max-w-full [&_img]:rounded [&_table]:my-2 [&_table]:w-full [&_table]:border-collapse [&_td]:border [&_td]:border-border [&_td]:p-1.5 [&_th]:border [&_th]:border-border [&_th]:bg-canvas [&_th]:p-1.5"
                    />
                    <div className="mt-5">
                      <div className="section-label mb-2">Pilih jawaban</div>
                      {locked && (
                        <p className="mb-3 rounded border border-border bg-canvas p-2 text-xs">
                          Ujian sudah dikirim — jawaban tidak dapat diubah.
                        </p>
                      )}
                      <QuestionView
                        q={q}
                        value={answers[q.id] ?? null}
                        onChange={v => void saveAnswer(q.id, v)}
                        disabled={locked || expired}
                      />
                    </div>

                    <p className="mt-6 hidden items-center gap-3 border-t border-border pt-3 text-[11px] text-muted lg:flex">
                      <span className="mono rounded border border-border bg-canvas px-1.5 py-0.5 font-semibold">←</span> sebelumnya
                      <span className="mono rounded border border-border bg-canvas px-1.5 py-0.5 font-semibold">→</span> berikutnya
                      <span className="mono rounded border border-border bg-canvas px-1.5 py-0.5 font-semibold">A–E</span> pilih
                      <span className="mono rounded border border-border bg-canvas px-1.5 py-0.5 font-semibold">R</span> ragu-ragu
                    </p>
                  </>
                ) : (
                  <p className="text-sm text-muted">Soal tidak tersedia.</p>
                )}
              </div>
            </div>
          </section>

          {/* --- panel Daftar Soal (desktop) --- */}
          <aside className="hidden border-l border-border bg-surface lg:block" aria-label="Daftar soal">
            <div className="sticky top-[100px] flex max-h-[calc(100dvh-100px)] flex-col">
              {/* identitas + sisa waktu ala ANBK */}
              <div className="border-b border-border bg-surface px-4 py-3">
                <div className="flex items-center gap-2.5">
                  <span aria-hidden className="mono flex h-9 w-9 shrink-0 items-center justify-center rounded-md border border-border bg-canvas text-xs font-bold">
                    {profile.name.trim().split(/\s+/).slice(0, 2).map(w => w.charAt(0)).join('').toUpperCase() || 'S'}
                  </span>
                  <div className="min-w-0">
                    <div className="truncate text-[13px] font-bold leading-tight">{profile.name}</div>
                    <div className="truncate text-[11px] text-muted">
                      {profile.isGuest ? 'Peserta tamu' : profile.sid ? `NIS ${profile.sid}` : 'Peserta'}
                    </div>
                  </div>
                </div>
                {hasDeadline && (
                  <div className="mt-2.5 rounded-md border border-border bg-canvas px-3 py-2 text-center" role="timer" aria-live="off" aria-label={`Sisa waktu ${fmtClock(remainingMs)}`}>
                    <div className="text-[9px] font-semibold uppercase tracking-[0.12em] text-muted">Sisa waktu</div>
                    <div className={`timer text-[28px] font-bold leading-tight tabular-nums ${urgent ? 'text-danger' : 'text-primary'}`}>
                      {fmtClock(remainingMs)}
                    </div>
                    <div className="text-[9.5px] text-muted">menit&nbsp;:&nbsp;detik</div>
                  </div>
                )}
              </div>
              <div className="flex items-center justify-between border-b border-border px-4 py-2.5">
                <div>
                  <div className="section-label">Navigasi</div>
                  <h2 className="text-[13px] font-bold">Daftar Soal</h2>
                </div>
                <span className="mono rounded border border-border bg-canvas px-1.5 py-0.5 text-xs font-semibold">
                  {total ? idx + 1 : 0}/{total || '—'}
                </span>
              </div>

              <div className="flex-1 overflow-y-auto px-4 py-3">
                <div className="mb-1.5 flex items-center justify-between text-[11px] text-muted">
                  <span>Terjawab</span>
                  <span className="mono font-semibold text-text">{answeredCount}/{total}</span>
                </div>
                <div className="progress mb-3" aria-hidden>
                  <span style={{ width: `${total ? (answeredCount / total) * 100 : 0}%` }} />
                </div>

                <div className="grid grid-cols-5 gap-1.5" role="group" aria-label="Nomor soal">
                  {qs.map((qq, i) => (
                    <button
                      key={qq.id}
                      type="button"
                      className={qnavCls(i, qq.id)}
                      onClick={() => setIdx(i)}
                      aria-label={`Soal ${i + 1} — ${filled(qq.id) ? 'terjawab' : flagged[qq.id] ? 'ragu-ragu' : 'belum dijawab'}${i === idx ? ', sedang dibuka' : ''}`}
                      aria-current={i === idx ? 'true' : undefined}
                    >
                      {i + 1}
                    </button>
                  ))}
                </div>

                <div className="mt-4 grid grid-cols-2 gap-x-2 gap-y-1.5 border-t border-border pt-3 text-[11px] text-muted">
                  <LegendBar tone="answered" label="Terjawab" count={answeredCount} />
                  <LegendBar tone="flag" label="Ragu-ragu" count={flagCount} />
                  <LegendBar tone="clear" label="Kosong" count={Math.max(0, total - answeredCount)} />
                  <LegendBar tone="active" label="Dibuka" />
                </div>
              </div>

              <div className="border-t border-border p-3">
                <button type="button" className="btn btn-dark btn-block" onClick={() => setConfirmOpen(true)} disabled={locked || finishing}>
                  <IconCheck size={16} />
                  Selesai Ujian
                </button>
                <p className="mt-1.5 text-center text-[10.5px] leading-snug text-muted">
                  Periksa kembali jawaban sebelum menyerahkan.
                </p>
              </div>
            </div>
          </aside>
        </div>
      </main>

      {/* ===================== BAR AKSI BAWAH ===================== */}
      <div className="safe-bottom sticky bottom-0 z-40 shrink-0 border-t border-border bg-surface">
        <div className="mx-auto flex h-16 w-full max-w-[1440px] items-center gap-2 px-3 sm:px-4">
          <button
            type="button"
            className="btn-ghost h-12 shrink-0 justify-center px-3 sm:w-auto"
            disabled={idx <= 0}
            onClick={goPrev}
            aria-label="Soal sebelumnya"
          >
            <IconLeft size={16} />
            <span className="sm:hidden">Kembali</span>
            <span className="hidden sm:inline">Sebelumnya</span>
          </button>

          <button
            type="button"
            onClick={() => q && void toggleFlag(q.id)}
            disabled={locked}
            aria-pressed={Boolean(q && flagged[q.id])}
            className={`inline-flex h-12 min-w-12 shrink-0 items-center justify-center gap-1.5 rounded-md border px-2.5 text-[13px] font-semibold transition-colors active:scale-[0.99] disabled:cursor-not-allowed disabled:opacity-45 sm:px-3 sm:text-sm ${
              q && flagged[q.id]
                ? 'border-warn-line bg-warn-soft text-warn'
                : 'border-border-strong bg-surface text-muted hover:bg-canvas hover:text-text'
            }`}
          >
            <IconFlag size={15} />
            <span className="sm:hidden">Ragu</span>
            <span className="hidden sm:inline">Ragu-ragu</span>
          </button>

          <div className="flex flex-1 items-center justify-center gap-2">
            <span className="mono hidden text-xs text-muted sm:block">Soal</span>
            <span className="mono rounded border border-border bg-canvas px-2 py-0.5 text-xs font-bold">{total ? idx + 1 : 0}/{total || '—'}</span>
            <span className="hidden text-xs text-muted md:block">· {answeredCount} terjawab</span>
          </div>

          {isLast ? (
            <button type="button" className="btn btn-primary h-12 shrink-0 px-3" onClick={() => setConfirmOpen(true)} disabled={locked || finishing}>
              <IconCheck size={16} />
              <span className="hidden sm:inline">Selesaikan Ujian</span>
              <span className="sm:hidden">Selesai</span>
            </button>
          ) : (
            <button type="button" className="btn btn-primary h-12 shrink-0 px-3" disabled={locked} onClick={goNext} aria-label="Soal berikutnya">
              <span className="sm:hidden">Lanjut</span>
              <span className="hidden sm:inline">Selanjutnya</span>
              <IconRight size={16} />
            </button>
          )}
        </div>
      </div>

      {/* ===================== PETA SOAL (sheet mobile) ===================== */}
      <Modal open={sheet} onClose={() => setSheet(false)} title="Daftar Soal">
        <div className="flex items-center justify-between text-xs text-muted">
          <span>Terjawab <b className="mono text-text">{answeredCount}</b> dari <b className="mono text-text">{total}</b></span>
          <span>Ragu <b className="mono text-warn">{flagCount}</b></span>
        </div>
        <div className="progress">
          <span style={{ width: `${total ? (answeredCount / total) * 100 : 0}%` }} />
        </div>
        <div className="grid grid-cols-6 gap-1.5 sm:grid-cols-8" role="group" aria-label="Daftar nomor soal">
          {qs.map((qq, i) => (
            <button
              key={qq.id}
              type="button"
              className={qnavCls(i, qq.id)}
              onClick={() => { setIdx(i); setSheet(false) }}
              aria-label={`Soal ${i + 1} — ${filled(qq.id) ? 'terjawab' : flagged[qq.id] ? 'ragu-ragu' : 'belum dijawab'}`}
            >
              {i + 1}
            </button>
          ))}
        </div>
        <div className="grid grid-cols-2 gap-2 text-[11px] text-muted">
          <LegendBar tone="answered" label="Terjawab" count={answeredCount} />
          <LegendBar tone="flag" label="Ragu-ragu" count={flagCount} />
          <LegendBar tone="clear" label="Kosong" count={Math.max(0, total - answeredCount)} />
          <LegendBar tone="active" label="Sedang dibuka" />
        </div>
        <button type="button" className="btn btn-dark btn-block" disabled={locked || finishing} onClick={() => { setSheet(false); setConfirmOpen(true) }}>
          <IconCheck size={16} /> Selesai &amp; kirim jawaban
        </button>
        <button type="button" className="btn-ghost btn-block" onClick={() => setSheet(false)}>Kembali ke soal</button>
      </Modal>

      {/* ===================== KONFIRMASI AKHIR UJIAN (ala ANBK/TKA) ===================== */}
      <Modal open={confirmOpen} onClose={() => setConfirmOpen(false)} title="Akhiri Ujian">
        <p className="text-sm text-muted">
          Periksa kembali jawaban Anda — setelah dikirim, jawaban tidak dapat diubah.
        </p>
        <div className="my-3 grid grid-cols-2 gap-2 sm:grid-cols-4">
          <div className="rounded-md border border-border bg-canvas p-2 text-center">
            <div className="mono text-lg font-bold text-primary">{answeredCount}</div>
            <div className="text-[10.5px] text-muted">Terjawab</div>
          </div>
          <div className="rounded-md border border-border bg-canvas p-2 text-center">
            <div className="mono text-lg font-bold text-warn">{flagCount}</div>
            <div className="text-[10.5px] text-muted">Ragu-ragu</div>
          </div>
          <div className="rounded-md border border-border bg-canvas p-2 text-center">
            <div className="mono text-lg font-bold text-danger">{Math.max(0, total - answeredCount)}</div>
            <div className="text-[10.5px] text-muted">Belum dijawab</div>
          </div>
          <div className="rounded-md border border-border bg-canvas p-2 text-center">
            <div className="mono text-lg font-bold">{total}</div>
            <div className="text-[10.5px] text-muted">Total soal</div>
          </div>
        </div>
        {total - answeredCount > 0 && (
          <p className="mb-3 flex items-start gap-2 rounded-md border border-warn-line bg-warn-soft p-2 text-[12.5px] text-warn" role="status">
            <IconAlertCircle size={15} className="mt-0.5 shrink-0" />
            <span>Masih ada <b>{total - answeredCount} soal belum dijawab</b>. Soal kosong dinilai salah.</span>
          </p>
        )}
        <div className="space-y-2">
          <button
            type="button"
            className="btn btn-dark btn-block btn-lg"
            disabled={finishing}
            onClick={() => { setConfirmOpen(false); void finish() }}
          >
            <IconCheck size={16} /> {finishing ? 'Mengirim jawaban…' : 'Ya, kirim jawaban'}
          </button>
          <button type="button" className="btn-ghost btn-block" onClick={() => setConfirmOpen(false)}>
            Kembali mengerjakan
          </button>
        </div>
      </Modal>

      {/* peringatan pelanggaran (AC-8+ FR-5.8) */}
      <AlertDialog
        open={Boolean(violate)}
        onAcknowledge={() => setViolate(null)}
        title={violate ? `Pelanggaran ke-${violate.n}` : 'Peringatan pelanggaran'}
        description={violate
          ? `Kamu keluar dari halaman ujian lebih dari ${rules.tolerance_seconds ?? 3} detik.${violate.left > 0
            ? ` Sisa kesempatan sebelum ujian dilaporkan: ${violate.left}.`
            : ' Kamu sudah dilaporkan ke pengawas.'}`
          : ''}
        initialFocusRef={violationAckRef}
        footer={(
          <button
            ref={violationAckRef}
            type="button"
            className="btn btn-primary btn-block min-h-11"
            onClick={() => setViolate(null)}
          >
            Saya mengerti — lanjutkan
          </button>
        )}
      >
        <div className="flex justify-center" aria-hidden>
          <span className="flex h-11 w-11 items-center justify-center rounded-lg border border-danger-line bg-danger-soft text-danger">
            <IconAlertCircle size={22} />
          </span>
        </div>
      </AlertDialog>
    </div>
  )
}

/* ------------------------------- fragmen kecil ------------------------------- */

function stimContent(q: FetchedQuestion): string | null {
  if (typeof q.stimulus === 'string') return q.stimulus || null
  if (q.stimulus && typeof q.stimulus === 'object') return q.stimulus.content ?? null
  return null
}

function stimTitle(q: FetchedQuestion): string | undefined {
  if (q.stimulus && typeof q.stimulus === 'object' && q.stimulus.title) return q.stimulus.title
  return undefined
}

function LegendBar({ tone, label, count }: { tone: 'answered' | 'flag' | 'clear' | 'active'; label: string; count?: number }) {
  const style =
    tone === 'answered'
      ? { background: 'var(--c-success-bg)', borderColor: 'var(--c-success-bg)' }
      : tone === 'flag'
        ? { background: 'var(--c-warn-bg)', borderColor: 'var(--c-warn-bg)' }
        : { background: 'var(--c-surface)', borderColor: 'var(--c-border-strong)' }
  return (
    <span className="inline-flex min-w-0 items-center gap-1.5">
      <span
        aria-hidden
        className="legend-dot"
        style={tone === 'active' ? { ...style, boxShadow: '0 0 0 2px var(--c-surface), 0 0 0 3.5px var(--c-primary)' } : style}
      />
      <span className="truncate">{label}</span>
      {typeof count === 'number' && <span className="mono ml-auto font-semibold text-text">{count}</span>}
    </span>
  )
}
