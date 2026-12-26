// Mulai ujian — halaman konfirmasi gaya portal ujian: identitas ujian di kiri,
// token + tata tertib + persetujuan di kanan. Alur pra-muat TIDAK berubah
// (FR-7.2: server → simpan IndexedDB → buka runner).
import { useEffect, useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router-dom'
import { getAttempt, getAnswers, putAnswer, saveAttempt } from '../db'
import { getStudentAccountId } from '@/lib/api'
import { examDetail, getServerAttempt, normalizeQuestions, reportDeviceReadiness, startExam, toEpochMs } from '../lib/student-api'
import { isMobileBrowser, isNativeAndroidApp, openNativeDeviceCheck, readNativeDeviceStatus } from '../lib/device-bridge'
import { fmtDateTime, getProfile, lastExamToken } from '../lib/util'
import { examErrorCode, examErrorMessage } from '../lib/exam-errors'
import { preloadStudentMedia } from '../lib/student-media'
import { SiswaLayout, Panel, MetaRow, TextField } from '../components/SiswaLayout'
import { toast } from '@/components/toast'
import { trackEvent } from '@/lib/telemetry'
import {
  IconAlertCircle, IconCheck, IconClipboard, IconClock, IconExam, IconInfo,
  IconKey, IconMonitor, IconShield, IconStudents, IconWarn, IconWifi, IconWifiOff,
} from '@/components/icons'
import type { AttemptRecord, AttemptPackage, FetchedQuestion } from '../types'

type LoadStage = 'idle' | 'server' | 'save' | 'done'
const STAGE_PCT: Record<LoadStage, number> = { idle: 0, server: 12, save: 65, done: 100 }
const STAGE_LABEL: Record<LoadStage, string> = {
  idle: '',
  server: 'Mengambil paket soal dari server…',
  save: 'Menyimpan paket soal ke perangkat…',
  done: 'Paket siap — memulai ujian…',
}

type RulesCfg = {
  anti_cheat_enabled?: boolean
  tolerance_seconds?: number
  penalty_points?: number
  max_penalty?: number
  flag_threshold?: number
  auto_submit?: boolean
  camera_enabled?: boolean
  camera_required?: boolean
  require_android_app?: boolean
}

export default function Start() {
  const { id = '' } = useParams()
  const nav = useNavigate()
  const [detail, setDetail] = useState<Record<string, unknown> | null>(null)
  const [detailError, setDetailError] = useState<{ code: string; message: string } | null>(null)
  const [token, setToken] = useState(() => lastExamToken())
  const [agree, setAgree] = useState(false)
  const [camOk, setCamOk] = useState(false)
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)
  const [stage, setStage] = useState<LoadStage>('idle')
  const [online, setOnline] = useState(() => typeof navigator === 'undefined' ? true : navigator.onLine)
  const [storageOk] = useState(() => typeof indexedDB !== 'undefined')
  const [fullscreenOk] = useState(() => typeof document !== 'undefined' && Boolean(document.fullscreenEnabled))
  const [nativeApp] = useState(() => isNativeAndroidApp())
  const [mobileBrowser] = useState(() => isMobileBrowser())
  const [nativeReady, setNativeReady] = useState<boolean | null>(null)
  const [nativeDeviceError, setNativeDeviceError] = useState('')

  useEffect(() => {
    const on = () => setOnline(true)
    const off = () => setOnline(false)
    window.addEventListener('online', on)
    window.addEventListener('offline', off)
    return () => {
      window.removeEventListener('online', on)
      window.removeEventListener('offline', off)
    }
  }, [])

  useEffect(() => {
    if (!nativeApp) return
    let alive = true
    const sync = async () => {
      const status = readNativeDeviceStatus()
      if (!status) {
        if (alive) {
          setNativeReady(false)
          setNativeDeviceError('Status perangkat dari aplikasi Android tidak tersedia. Buka kembali aplikasi lalu periksa perangkat.')
        }
        return
      }
      try {
        const res = await reportDeviceReadiness(status)
        if (!alive) return
        setNativeReady(res.ready)
        setNativeDeviceError(res.ready
          ? ''
          : 'Status perangkat belum memenuhi syarat ujian. Periksa Usage Access, DND, Lokasi/GPS, dan status root.')
      } catch (er) {
        if (!alive) return
        setNativeReady(false)
        setNativeDeviceError(examErrorMessage(er, getProfile().isGuest))
      }
    }
    void sync()
    const onVisibility = () => { if (!document.hidden) void sync() }
    document.addEventListener('visibilitychange', onVisibility)
    return () => {
      alive = false
      document.removeEventListener('visibilitychange', onVisibility)
    }
  }, [nativeApp])

  useEffect(() => {
    let alive = true
    examDetail(id)
      .then(d => {
        if (!alive) return
        setDetail(d)
        setDetailError(null)
      })
      .catch(e => {
        if (!alive) return
        setDetail(null)
        setDetailError({ code: examErrorCode(e), message: examErrorMessage(e, getProfile().isGuest) })
      })
    return () => {
      alive = false
    }
  }, [id])

  const rules = (detail?.rules ?? {}) as RulesCfg
  const cameraOn = Boolean(rules.camera_enabled ?? detail?.camera_enabled)
  const cameraRequired = Boolean(rules.camera_required)
  const attemptsUsed = Number(detail?.attempts_used ?? 0)
  const maxAttempts = Number(detail?.max_attempts ?? 0)
  const detailBlocked = Boolean(detailError && ['NOT_OPEN', 'EXAM_CLOSED', 'NOT_ASSIGNED', 'FORBIDDEN'].includes(detailError.code))
  const requireAndroidApp = Boolean(rules.require_android_app)
  const mobileNeedsApp = requireAndroidApp && !nativeApp && mobileBrowser
  const nativeChecking = requireAndroidApp && nativeApp && nativeReady === null && !nativeDeviceError
  const nativeNeedsAttention = requireAndroidApp && nativeApp && nativeReady !== true

  const tokenOk = token.trim().length >= 4

  async function submit() {
    if (!agree) return
    if (detailBlocked) {
      setErr(detailError?.message ?? 'Ujian belum dapat dimulai.')
      return
    }
    if (!tokenOk) {
      setErr('Masukkan token ujian yang diberikan pengawas (4–12 karakter).')
      return
    }
    if (cameraRequired && cameraOn && !camOk) {
      setErr('Kamera wajib diizinkan untuk ujian ini. Centang persetujuan kamera terlebih dahulu.')
      return
    }
    if (mobileNeedsApp) {
      setErr(examErrorMessage({ code: 'ANDROID_APP_REQUIRED' }, getProfile().isGuest))
      return
    }
    if (requireAndroidApp && nativeApp) {
      const status = readNativeDeviceStatus()
      if (!status) {
        setNativeDeviceError('Status perangkat tidak tersedia. Periksa ulang perangkat di aplikasi Android.')
        setErr(examErrorMessage({ code: 'DEVICE_NOT_READY' }, getProfile().isGuest))
        return
      }
      try {
        const readiness = await reportDeviceReadiness(status)
        setNativeReady(readiness.ready)
        if (!readiness.ready) {
          setNativeDeviceError('Status perangkat belum memenuhi syarat ujian. Periksa Usage Access, DND, Lokasi/GPS, dan status root.')
          setErr(examErrorMessage({ code: 'DEVICE_NOT_READY' }, getProfile().isGuest))
          return
        }
        setNativeDeviceError('')
      } catch (er) {
        setNativeReady(false)
        const message = examErrorMessage(er, getProfile().isGuest)
        setNativeDeviceError(message)
        setErr(message)
        return
      }
    }
    setBusy(true)
    setErr('')
    try {
      setStage('server')
      const res = await startExam(id, token.trim())
      trackEvent('funnel.student_exam_started', { props: { page: '/s/exams/:id/start' } })
      const pack = (res.package ?? ({} as AttemptPackage)) as AttemptPackage
      const previous = await getAttempt(res.attempt_id)
      let view: Awaited<ReturnType<typeof getServerAttempt>> | null = null
      try { view = await getServerAttempt(res.attempt_id) } catch { /* pakai paket start/lokal */ }

      let questions = normalizeQuestions((pack.questions ?? []) as FetchedQuestion[])
      if (!questions.length) questions = normalizeQuestions((view?.package?.questions ?? []) as FetchedQuestion[])
      if (!questions.length && previous) questions = normalizeQuestions(previous.questions)
      if (!questions.length) throw new Error('Paket soal belum tersimpan. Periksa koneksi lalu coba mulai lagi.')

      // Resume tidak boleh menimpa overlay lokal dengan record kosong.
      const localRows = previous ? await getAnswers(res.attempt_id) : []
      const answers: Record<string, unknown> = { ...(view?.answers ?? previous?.answers ?? {}) }
      const flags: Record<string, boolean> = { ...(view?.flags ?? previous?.flags ?? {}) }
      for (const row of localRows) {
        const present = row.answer_present ?? (row.answer !== null && row.answer !== undefined)
        if (present) answers[row.question_id] = row.answer
        flags[row.question_id] = Boolean(row.flag)
      }
      const localIds = new Set(localRows.map(row => row.question_id))
      const allQids = new Set([...Object.keys(answers), ...Object.keys(flags)])
      await Promise.all([...allQids].filter(qid => !localIds.has(qid)).map(qid => {
        const present = Object.prototype.hasOwnProperty.call(answers, qid)
        return putAnswer({
          attempt_id: res.attempt_id, question_id: qid,
          answer: present ? answers[qid] : null, answer_present: present,
          flag: Boolean(flags[qid]), seq: 0, dirty: false, updated_at: Date.now(),
        })
      }))

      setStage('save')
      const serverStatus = String(view?.attempt?.status ?? '')
      const status = ['submitted', 'graded', 'expired', 'disqualified'].includes(serverStatus)
        ? serverStatus as AttemptRecord['status']
        : previous?.status === 'pending_sync' ? 'pending_sync' : 'in_progress'
      const rec: AttemptRecord = {
        attempt_id: res.attempt_id,
        exam_name: String(pack.name ?? view?.attempt?.exam_name ?? previous?.exam_name ?? detail?.name ?? 'Ujian'),
        // Jangan jadikan kode pada view detail sebagai dependency: kontrak yang
        // tidak menyerialisasi field itu harus tetap didukung. Kode lama hanya
        // dipakai bila memang sudah ada di paket/resume yang berwenang.
        exam_code: String(pack.exam_code ?? previous?.exam_code ?? ''),
        subject_name: String(pack.subject_name ?? previous?.subject_name ?? detail?.subject_name ?? ''),
        questions,
        deadline_at: res.deadline_at || toEpochMs(view?.attempt?.deadline_at) || previous?.deadline_at || 0,
        server_offset: res.server_offset_ms || view?.server_offset_ms || previous?.server_offset || 0,
        started_at: res.started_at || toEpochMs(view?.attempt?.started_at) || previous?.started_at || Date.now(),
        status,
        profile: previous?.profile ?? getProfile(),
        answers,
        flags,
        account_id: getStudentAccountId() || undefined,
      }
      // Paket dan overlay harus durabel sebelum runner/status sukses dibuka.
      await saveAttempt(rec)
      // Package is durable first; media then warms in the background without
      // holding the exam start hostage to a slow image host.
      void preloadStudentMedia(questions)
      setStage('done')
      nav(['submitted', 'graded', 'expired', 'disqualified'].includes(status)
        ? `/s/attempt/${res.attempt_id}/done`
        : `/s/attempt/${res.attempt_id}`)
    } catch (er) {
      trackEvent('funnel.student_exam_started', {
        outcome: 'error', errorCode: examErrorCode(er), props: { page: '/s/exams/:id/start' },
      })
      setErr(examErrorMessage(er, getProfile().isGuest))
      setStage('idle')
      setBusy(false)
    }
  }

  return (
    <SiswaLayout
      title="Konfirmasi Ujian"
      subtitle={String(detail?.name ?? 'Persiapan sebelum mulai')}
      titleIcon={<IconExam size={17} />}
      width="lg"
    >
      {!online && (
        <div
          role="status"
          className="mb-4 flex items-start gap-2 rounded-md border border-warn-line bg-warn-soft p-3 text-[13px] leading-relaxed text-warn"
        >
          <IconWifiOff size={16} className="mt-0.5 shrink-0" aria-hidden />
          <span>
            <b>Tidak ada internet.</b> Sambungkan internet untuk memulai ujian. Setelah mulai, jawabanmu tetap
            tersimpan di perangkat ini dan akan dikirim otomatis.
          </span>
        </div>
      )}

      {mobileNeedsApp && (
        <div role="alert" className="mb-4 rounded-md border border-warn-line bg-warn-soft p-3 text-[13px] leading-relaxed text-warn">
          <b>Ujian ini wajib menggunakan aplikasi Android FlowCBT di ponsel.</b> Browser mobile tidak dapat
          memulai ujian ini. Pasang aplikasi terlebih dahulu lalu masuk kembali dari aplikasi.
          <div className="mt-2">
            <Link to="/download/android" className="btn-primary btn-sm">Unduh aplikasi Android</Link>
          </div>
        </div>
      )}
      {nativeNeedsAttention && !nativeChecking && (
        <div role="alert" className="mb-4 rounded-md border border-warn-line bg-warn-soft p-3 text-[13px] leading-relaxed text-warn">
          <b>Status perangkat belum siap.</b> {nativeDeviceError || 'Lengkapi pemeriksaan perangkat di aplikasi Android FlowCBT.'}
          <div className="mt-2">
            <button
              type="button"
              className="btn-primary btn-sm"
              onClick={() => { if (!openNativeDeviceCheck()) window.location.reload() }}
            >
              Periksa Perangkat
            </button>
          </div>
        </div>
      )}
      {nativeChecking && (
        <div role="status" className="mb-4 rounded-md border border-border bg-canvas p-3 text-[13px] text-muted">
          Memeriksa status perangkat Android…
        </div>
      )}

      <div className="grid grid-cols-1 gap-4 lg:grid-cols-[minmax(0,1fr)_minmax(0,1.05fr)]">
        {/* ---------------- identitas ujian ---------------- */}
        <div className="space-y-4">
          <Panel title="Identitas Ujian" icon={<IconClipboard size={15} />}>
            <h2 className="text-base font-bold leading-snug">{String(detail?.name ?? 'Ujian')}</h2>
            <p className="mt-0.5 text-xs text-muted">
              {String(detail?.subject_name ?? 'Mata pelajaran')} · Akses diverifikasi melalui sesi dan token ujian.
            </p>
            <dl className="mt-3">
              <MetaRow label="Jadwal buka" value={fmtDateTime(detail?.open_at as string)} />
              <MetaRow label="Jadwal tutup" value={fmtDateTime(detail?.close_at as string)} />
              <MetaRow label="Durasi pengerjaan" value={`${Number(detail?.duration_minutes ?? 0)} menit`} mono />
              <MetaRow label="Jumlah soal" value={`${Number(detail?.question_count ?? 0)} butir`} mono />
              <MetaRow label="Total poin" value={String(detail?.total_points ?? '—')} mono />
              <MetaRow
                label="Percobaan"
                value={maxAttempts > 0 ? `${attemptsUsed} dari ${maxAttempts}` : `${attemptsUsed} (tak terbatas)`}
                mono
              />
              <MetaRow
                label="Navigasi"
                value={detail?.free_navigation === false ? 'Satu arah (tidak bisa kembali)' : 'Bebas'}
              />
            </dl>
          </Panel>

          <Panel title="Pemeriksaan Perangkat" icon={<IconMonitor size={15} />}>
            <ul className="space-y-2 text-[13px]">
              <li className="flex items-start justify-between gap-3">
                <span className="inline-flex items-center gap-2 text-muted">
                  {online ? <IconWifi size={15} className="text-success" aria-hidden /> : <IconWifiOff size={15} className="text-danger" aria-hidden />}
                  Internet
                </span>
                <span className={`text-right font-semibold ${online ? 'text-success' : 'text-danger'}`}>
                  {online ? 'Terhubung' : 'Tidak ada internet'}
                </span>
              </li>
              <li className="flex items-start justify-between gap-3">
                <span className="inline-flex items-center gap-2 text-muted">
                  {storageOk ? <IconCheck size={15} className="text-success" aria-hidden /> : <IconWarn size={15} className="text-danger" aria-hidden />}
                  Penyimpanan perangkat
                </span>
                <span className={`text-right font-semibold ${storageOk ? 'text-success' : 'text-danger'}`}>
                  {storageOk ? 'Siap menyimpan jawaban' : 'Tidak didukung'}
                </span>
              </li>
              {cameraOn && (
                <li className="flex items-start justify-between gap-3">
                  <span className="text-muted">Persetujuan kamera</span>
                  <span className={`text-right font-semibold ${camOk ? 'text-success' : cameraRequired ? 'text-warn' : 'text-muted'}`}>
                    {camOk ? 'Disetujui' : cameraRequired ? 'Wajib disetujui' : 'Opsional'}
                  </span>
                </li>
              )}
              <li className="flex items-start justify-between gap-3">
                <span className="text-muted">Mode layar penuh</span>
                <span className={`text-right font-semibold ${fullscreenOk ? 'text-success' : 'text-muted'}`}>
                  {fullscreenOk ? 'Didukung' : 'Tidak tersedia'}
                </span>
              </li>
              {nativeApp && (
                <li className="flex items-start justify-between gap-3">
                  <span className="inline-flex items-center gap-2 text-muted">
                    <IconShield size={15} className="text-success" aria-hidden />
                    Aplikasi Android FlowCBT
                  </span>
                  <span className="text-right font-semibold text-success">Aktif</span>
                </li>
              )}
              {requireAndroidApp && nativeApp && (
                <li className="flex items-start justify-between gap-3">
                  <span className="text-muted">Kesiapan perangkat</span>
                  <span className={`text-right font-semibold ${nativeReady ? 'text-success' : nativeChecking ? 'text-muted' : 'text-danger'}`}>
                    {nativeReady ? 'Siap' : nativeChecking ? 'Memeriksa…' : 'Belum siap'}
                  </span>
                </li>
              )}
            </ul>
            {(!online || !storageOk) && (
              <p role="status" className="mt-2.5 rounded border border-warn-line bg-warn-soft p-2 text-[12px] leading-relaxed text-warn">
                {!online
                  ? 'Sambungkan internet untuk mengunduh paket soal dan memulai ujian.'
                  : 'Perangkat ini tidak menyediakan penyimpanan lokal yang diperlukan. Gunakan peramban lain atau hubungi pengawas.'}
              </p>
            )}
          </Panel>

          <div className="rounded-md border border-primary-line bg-primary-soft p-3 text-[13px] leading-relaxed">
            <div className="mb-1 flex items-center gap-1.5 font-semibold text-primary">
              <IconInfo size={15} /> Sebelum menekan Mulai
            </div>
            <ul className="list-disc space-y-1 pl-5 text-text">
              <li>Pastikan perangkat terhubung internet — paket soal diunduh sekali di awal.</li>
              <li>Setelah paket tersimpan, pengerjaan tetap berjalan walau koneksi terputus.</li>
              <li>Tidak ada internet? Jawabanmu tetap tersimpan di perangkat ini dan akan dikirim otomatis.</li>
              <li>Jangan menutup atau menghapus data peramban selama ujian berlangsung.</li>
              <li>Waktu dihitung server sejak kamu menekan Mulai.</li>
            </ul>
          </div>
        </div>

        {/* ---------------- token + tata tertib ---------------- */}
        <div className="space-y-4">
          <Panel
            title="Token Ujian"
            icon={<IconKey size={15} />}
            footer={
              <p className="text-[11px] leading-snug text-muted">
                Token diberikan pengawas di ruang ujian. Token salah akan ditolak server.
              </p>
            }
          >
            <TextField
              id="tk"
              label="Masukkan token"
              icon={<IconKey size={17} />}
              mono
              value={token}
              onChange={e => setToken(e.target.value.toUpperCase())}
              placeholder="••••••"
              autoComplete="off"
              autoCapitalize="characters"
              required
              hint={
                tokenOk
                  ? 'Token diterima. Tidak peka huruf besar/kecil.'
                  : 'Wajib diisi — 4–12 karakter, tidak peka huruf besar/kecil.'
              }
            />
            {detailError && (
              <p role="alert" className="mt-2 flex items-start gap-1.5 rounded border border-warn-line bg-warn-soft p-2 text-[13px] text-warn">
                <IconWarn size={14} className="mt-0.5 shrink-0" />
                {detailError.message}
              </p>
            )}
          </Panel>

          <Panel title="Tata Tertib Ujian" icon={<IconShield size={15} />}>
            <div className="mb-2.5 flex flex-wrap gap-1.5 text-[11px]">
              <span className="badge border border-border bg-canvas text-muted">
                Durasi <b className="mono text-text">{Number(detail?.duration_minutes ?? 0)} menit</b>
              </span>
              <span className="badge border border-border bg-canvas text-muted">
                {detail?.free_navigation === false ? 'Satu arah' : 'Navigasi bebas'}
              </span>
              <span className="badge border border-border bg-canvas text-muted">
                {rules.anti_cheat_enabled === false ? 'Tanpa deteksi keluar' : 'Anti-curat aktif'}
              </span>
              {rules.camera_enabled && <span className="badge border border-border bg-canvas text-muted">Kamera berkala</span>}
              {rules.require_android_app && <span className="badge border border-border bg-canvas text-muted">Wajib aplikasi Android</span>}
            </div>
            <ul className="space-y-1.5">
              {ruleItems(rules).map((r, i) => (
                <li key={i} className="flex items-start gap-2 text-[13px] leading-relaxed">
                  <span
                    aria-hidden
                    className="mono mt-0.5 flex h-4 w-4 shrink-0 items-center justify-center rounded-sm text-[10px] font-bold"
                    style={
                      r.forbidden
                        ? { background: 'var(--c-danger-soft)', color: 'var(--c-danger)' }
                        : { background: 'var(--c-primary-soft)', color: 'var(--c-primary)' }
                    }
                  >
                    {i + 1}
                  </span>
                  <span className="min-w-0">{r.text}</span>
                </li>
              ))}
            </ul>

            <label className="mt-3 flex min-h-11 cursor-pointer items-start gap-2 rounded-md border border-border bg-canvas p-2.5 text-[13px] leading-relaxed">
              <input type="checkbox" className="mt-0.5" checked={agree} onChange={e => setAgree(e.target.checked)} />
              <span>
                Saya telah membaca dan menyetujui seluruh tata tertib ujian, serta mengerjakan ujian secara mandiri.
              </span>
            </label>

            {cameraOn && (
              <label className="mt-2 flex min-h-11 cursor-pointer items-start gap-2 rounded-md border border-border bg-canvas p-2.5 text-[13px] leading-relaxed">
                <input type="checkbox" className="mt-0.5" checked={camOk} onChange={e => setCamOk(e.target.checked)} />
                <span>
                  Saya mengizinkan kamera dipakai untuk pengawasan selama ujian{!cameraRequired && ' (opsional)'}. Foto
                  diambil berkala beresolusi rendah dan dihapus otomatis.
                </span>
              </label>
            )}

            {err && (
              <p role="alert" className="mt-2 flex items-start gap-1.5 rounded border border-danger-line bg-danger-soft p-2 text-[13px] text-danger">
                <IconAlertCircle size={15} className="mt-0.5 shrink-0" />
                {err}
              </p>
            )}

            {busy && (
              <div className="mt-3" aria-busy="true">
                <div className="progress">
                  <span style={{ width: `${STAGE_PCT[stage]}%` }} />
                </div>
                <p className="mt-1 text-xs text-muted" role="status">{STAGE_LABEL[stage]}</p>
              </div>
            )}

            <div className="mt-3 space-y-2">
              <button
                type="button"
                className="btn btn-primary btn-block btn-lg"
                disabled={busy || detailBlocked || !agree || !tokenOk || (cameraRequired && cameraOn && !camOk) || !online || !storageOk || mobileNeedsApp || nativeNeedsAttention}
                onClick={submit}
                aria-describedby="start-explain"
              >
                <IconCheck size={18} />
                {busy ? 'Menyiapkan…' : 'Mulai Ujian'}
              </button>
              <p id="start-explain" className="text-center text-[11px] leading-relaxed text-muted">
                Setelah menekan <b>Mulai Ujian</b>: paket soal disimpan ke perangkat, waktu mulai berjalan di
                server, lalu kamu dibawa ke halaman soal.
                {!agree && ' Centang persetujuan tata tertib untuk mengaktifkan tombol.'}
                {agree && !tokenOk && ' Masukkan token ujian terlebih dahulu.'}
                {agree && tokenOk && !online && ' Sambungkan internet untuk memulai.'}
                {agree && tokenOk && online && cameraRequired && cameraOn && !camOk && ' Persetujuan kamera wajib dicentang.'}
                {mobileNeedsApp && ' Ujian ini wajib dibuka melalui aplikasi Android FlowCBT.'}
                {nativeNeedsAttention && ' Selesaikan pemeriksaan perangkat di aplikasi Android terlebih dahulu.'}
              </p>
              <Link to="/s/exams" className="btn-ghost btn-block">Batal, kembali ke daftar</Link>
            </div>
          </Panel>
        </div>
      </div>

      <p className="mt-4 flex items-center justify-center gap-1.5 text-center text-[11px] text-muted">
        <IconStudents size={13} /> Butuh bantuan? Hubungi pengawas atau guru mata pelajaran.
      </p>
    </SiswaLayout>
  )
}

/** Susun butir tata tertib dari konfigurasi anti-cheat + aturan umum. */
function ruleItems(rules: RulesCfg): { text: string; forbidden: boolean }[] {
  const items: { text: string; forbidden: boolean }[] = [
    { text: 'Kerjakan sendiri. Bertanya atau bekerja sama dengan peserta lain tidak diperbolehkan.', forbidden: true },
  ]
  if (rules.require_android_app) {
    items.push({
      text: 'Di ponsel, ujian wajib dibuka melalui aplikasi Android FlowCBT dengan Status Perangkat yang siap.',
      forbidden: false,
    })
  }
  if (rules.anti_cheat_enabled !== false) {
    const tol = Number(rules.tolerance_seconds ?? 3)
    const penalty = Number(rules.penalty_points ?? 5)
    const maxPenalty = Number(rules.max_penalty ?? 30)
    const threshold = Number(rules.flag_threshold ?? 3)
    items.push({
      text: `Jangan meninggalkan halaman ujian lebih dari ${tol} detik. Pelanggaran dicatat dan dapat mengurangi nilai (${penalty} poin per pelanggaran, maksimal ${maxPenalty} poin).`,
      forbidden: true,
    })
    items.push({
      text: `Setelah ${threshold} pelanggaran, ujian dilaporkan kepada pengawas${rules.auto_submit ? ' dan dapat diakhiri otomatis' : ''}.`,
      forbidden: true,
    })
  }
  if (rules.camera_enabled) {
    items.push({
      text: 'Kamera mengambil foto berkala sebagai bukti kehadiran. Tidak ada rekaman video atau audio.',
      forbidden: false,
    })
  }
  items.push({ text: 'Jawaban tersimpan otomatis di perangkat. Jangan menutup peramban atau menghapus data situs.', forbidden: false })
  items.push({ text: 'Waktu mengikuti server. Ujian berakhir otomatis saat waktu habis.', forbidden: false })
  items.push({ text: 'Hubungi pengawas bila perangkat bermasalah — jangan memulai ulang sendiri.', forbidden: false })
  return items
}
