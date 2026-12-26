// Kontrak data Area Siswa — FlowCBT client offline-first (PWA).

export type QuestionType = 'mcq' | 'mcq_complex' | 'matching' | 'short_answer' | 'essay'

export interface McqOption {
  id: string
  text: string
}

/** Soal dari server. Kunci jawaban TIDAK pernah dikirim ke klien (prinsip aman). */
export interface FetchedQuestion {
  id: string
  type: QuestionType
  body: string
  stimulus?: { id?: string; title?: string; content?: string } | string
  points?: number
  options?: McqOption[]
  left?: McqOption[]
  right?: McqOption[]
}

export interface AntiCheatCfg {
  enabled?: boolean
  tolerance_seconds?: number
  warn_threshold?: number
  auto_submit_at?: number
  require_android_app?: boolean
}

/** Paket soal (respons POST start) — bentuk fleksibel, wave-2 backend. */
export interface AttemptPackage {
  attempt_id?: string
  deadline_at?: number
  questions?: FetchedQuestion[]
  exam?: {
    name?: string
    subject_name?: string
    camera_enabled?: boolean
    anti_cheat?: AntiCheatCfg
    require_all_answered?: boolean
    [k: string]: unknown
  }
  name?: string
  subject_name?: string
  [k: string]: unknown
}

export type SubmitTransport = 'answers:sync' | 'direct'

/** Exact replay envelope retained before a queue row can be ACKed/retired. */
export interface StoredSubmitEnvelope {
  client_event_id: string
  attempt_id: string
  type: 'submit'
  payload: Record<string, unknown>
  client_ts: number
  seq: number
  transport: SubmitTransport
}

/** Satu attempt (persis struktur store "attempts" di IndexedDB). */
export interface AttemptRecord {
  attempt_id: string
  exam_name: string
  /** Kode ujian utk header runner (opsional — tidak ada di data lama). */
  exam_code?: string
  subject_name?: string
  questions: FetchedQuestion[]
  deadline_at: number
  server_offset: number
  started_at: number
  status: 'in_progress' | 'pending_sync' | 'submitted' | 'graded' | 'expired' | 'disqualified'
  profile?: StudentProfile
  flags?: Record<string, boolean>
  answers?: Record<string, unknown>
  /** Local partition owner, populated for newly written records when known. */
  account_id?: string
  /** Durable submit identity/state. Queue absence is never proof of no submit. */
  submit_event_id?: string
  submit_phase?: 'pending' | 'send_attempted' | 'acked' | 'reconciled' | 'rejected'
  submit_result?: Record<string, unknown>
  submit_version?: number
  submit_updated_at?: number
  submit_reject_reason?: string
  submit_reconciled_at?: number
  /** Immutable final elapsed value captured before the first send/retry. */
  submit_client_elapsed_ms?: number
  submit_transport?: SubmitTransport
  submit_envelope?: StoredSubmitEnvelope
  /** Durable non-submit reconciliation outcome for Done/cross-tab reload. */
  submit_partial?: boolean
  submit_rejected_count?: number
  submit_queue_reconciled_at?: number
}

/** Satu baris store "answers" (jawaban terkini per soal). */
export interface AnswerRecord {
  attempt_id: string
  question_id: string
  answer: unknown
  /** Distinguishes an intentional null/cleared answer from a flag-only row. */
  answer_present?: boolean
  flag: boolean
  seq: number
  dirty: boolean
  updated_at: number
}

/** Baris antrean event sinkron (store "queue"). */
export interface QueueEvent {
  client_event_id: string
  attempt_id: string
  type: 'answer' | 'flag' | 'violation' | 'submit' | 'nav'
  question_id?: string
  payload: Record<string, unknown>
  client_ts: number
  seq: number
  dead_letter?: boolean
  reject_reason?: string
  rejected_at?: number
  send_attempted?: boolean
  /** Writer/claim identity prevents cross-tab ID reuse and stale ACK deletion. */
  writer_id?: string
  claim_id?: string
  claim_expires_at?: number
  /** Resolved rejections remain auditable but no longer block final UI. */
  resolved_at?: number
  resolution?: string
  dirty?: boolean
}

/** Baris antrean event sinkron (store "queue") = QueueEvent. */
export type QueueRow = QueueEvent

/** Profil siswa yang sedang login (versi ringan untuk UI). */
export interface StudentProfile {
  id?: string
  sid?: string
  name: string
  isGuest?: boolean
}

/** Daftar ujian siswa — GET /student/me/exams. */
export interface StudentExam {
  id: string
  name: string
  subject_name?: string
  exam_code?: string
  open_at?: string
  close_at?: string
  duration_minutes?: number
  attempts_used?: number
  max_attempts?: number
  best_score?: number | null
  active_attempt_id?: string
  scheduled_at?: string
  [k: string]: unknown
}

/** Bentuk fleksibel; getter membaca via util.pick agar tahan perubahan backend. */
export type Loose = Record<string, unknown>

export function pick<T>(obj: Loose | null | undefined, key: string, def: T): T {
  const v = (obj as Loose | undefined)?.[key]
  return (v === undefined || v === null ? def : v) as T
}

export function num(obj: Loose | null | undefined, key: string, def: number): number {
  const v = pick<unknown>(obj, key, def)
  const n = typeof v === 'string' ? Number(v) : typeof v === 'number' ? v : NaN
  return Number.isFinite(n) ? n : def
}

export function str(obj: Loose | null | undefined, key: string, def: string): string {
  const v = pick<unknown>(obj, key, def)
  return typeof v === 'string' ? v : def
}

export function fmtClock(ms: number): string {
  if (!Number.isFinite(ms) || ms < 0) ms = 0
  const total = Math.floor(ms / 1000)
  const hh = Math.floor(total / 3600)
  const mm = String(Math.floor((total % 3600) / 60)).padStart(2, '0')
  const ss = String(total % 60).padStart(2, '0')
  return hh > 0 ? `${String(hh).padStart(2, '0')}:${mm}:${ss}` : `${mm}:${ss}`
}

export function fmtDateTime(iso?: string): string {
  if (!iso) return '—'
  try {
    return new Date(iso).toLocaleString('id-ID', {
      day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit',
      hourCycle: 'h23', timeZone: 'Asia/Jakarta',
    })
  } catch {
    return iso
  }
}
