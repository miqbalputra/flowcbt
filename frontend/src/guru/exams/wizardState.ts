import { wibInputToIso } from '../time.ts'

export type ExamForm = {
  name: string
  question_set_id: string
  subject_name: string
  class_ids: string[]
  student_ids: string[]
  open_at: string
  close_at: string
  duration_minutes: number
  max_attempts: number
  score_policy: 'highest' | 'last' | 'avg'
  show_score: boolean
  close_policy: 'grace' | 'hard_close'
  login_mode: 'account' | 'guest' | 'both'
  shuffle_questions: boolean
  shuffle_options: boolean
  free_navigation: boolean
  require_all_answered: boolean
  kkm_score: number
  anti_cheat_enabled: boolean
  anti_cheat_tolerance_seconds: number
  anti_cheat_penalty_points: number
  anti_cheat_max_penalty: number
  anti_cheat_flag_threshold: number
  anti_cheat_auto_submit: boolean
  anti_cheat_camera: boolean
  anti_cheat_require_android_app: boolean
}

export const DEFAULT_EXAM_FORM: ExamForm = {
  name: '', question_set_id: '', subject_name: '',
  class_ids: [], student_ids: [], open_at: '', close_at: '',
  duration_minutes: 60, max_attempts: 1, score_policy: 'highest', show_score: true,
  close_policy: 'grace', login_mode: 'both', shuffle_questions: false,
  shuffle_options: false, free_navigation: true, require_all_answered: false, kkm_score: 70,
  anti_cheat_enabled: true, anti_cheat_tolerance_seconds: 3, anti_cheat_penalty_points: 5,
  anti_cheat_max_penalty: 30, anti_cheat_flag_threshold: 3,
  anti_cheat_auto_submit: false, anti_cheat_camera: false, anti_cheat_require_android_app: false,
}

export type QuestionSetChoice = Record<string, any>

/** Hanya baris/detail dengan ID pilihan aktif yang boleh divalidasi/dieksekusi. */
export function matchingQuestionSet(
  loaded: QuestionSetChoice | undefined,
  detail: unknown,
  selectedId: string,
): QuestionSetChoice | null {
  if (!selectedId) return null
  if (loaded && String(loaded.id ?? '') === selectedId) return loaded
  if (!detail || typeof detail !== 'object' || Array.isArray(detail)) return null
  const row = detail as QuestionSetChoice
  return String(row.id ?? '') === selectedId ? row : null
}

export function verifiedStudentChoices(
  selectedIds: string[],
  currentRows: QuestionSetChoice[],
  detailRows: Record<string, QuestionSetChoice | undefined> | undefined,
  requestedDetailIds: string[],
): QuestionSetChoice[] {
  const active = new Set(selectedIds)
  const requested = new Set(requestedDetailIds)
  const byId = new Map<string, QuestionSetChoice>()
  for (const row of currentRows) {
    const id = String(row.id ?? '')
    if (id && !byId.has(id)) byId.set(id, row)
  }
  for (const id of requested) {
    // Detail lama di luar request aktif/seleksi aktif tidak boleh diaktifkan.
    if (!active.has(id)) continue
    const row = detailRows?.[id]
    if (row && String(row.id ?? '') === id) byId.set(id, row)
  }
  return selectedIds.map(id => byId.get(id)).filter((row): row is QuestionSetChoice => Boolean(row))
}

/** ID terpilih boleh bertahan lintas halaman/filter, tetapi hanya ID dengan
 * baris/detail yang cocok yang boleh dianggap terverifikasi untuk dieksekusi. */
export function studentSelectionProblem(
  selectedIds: string[],
  verifiedIds: string[],
  pending: boolean,
): string {
  const verified = new Set(verifiedIds)
  const unresolved = selectedIds.filter(id => !verified.has(id))
  if (unresolved.length === 0) return ''
  return pending
    ? `Memverifikasi ${unresolved.length} siswa terpilih sebelum melanjutkan…`
    : `${unresolved.length} siswa terpilih belum terverifikasi atau datanya stale. Muat ulang detail atau hapus pilihan tersebut.`
}

export type WizardDone = { token: string; code: string }
export type WizardState = {
  form: ExamForm
  step: number
  examId: string
  assignmentsSaved: boolean
  done: WizardDone | null
  idempotencyKey: string
}
export type FormProblem = { step: number; message: string }
export type QuestionSetSummary = {
  status?: unknown
  question_count?: unknown
  questions_count?: unknown
}

const dict = (value: unknown): Record<string, unknown> =>
  value && typeof value === 'object' && !Array.isArray(value) ? value as Record<string, unknown> : {}
const text = (value: unknown, fallback = '') => typeof value === 'string' ? value : fallback
const number = (value: unknown, fallback: number) => typeof value === 'number' && Number.isFinite(value) ? value : fallback
const bool = (value: unknown, fallback: boolean) => typeof value === 'boolean' ? value : fallback
const ids = (value: unknown) => Array.isArray(value)
  ? [...new Set(value.filter((item): item is string => typeof item === 'string' && item.length > 0))]
  : []
const oneOf = <T extends string>(value: unknown, allowed: readonly T[], fallback: T): T =>
  allowed.includes(value as T) ? value as T : fallback

export function freshExamForm(): ExamForm {
  return { ...DEFAULT_EXAM_FORM, class_ids: [], student_ids: [] }
}

export type ExamTemplate = {
  id: 'ulangan' | 'tryout' | 'remedial'
  label: string
  desc: string
  patch: Partial<ExamForm>
}

/** Preset wajar untuk mempercepat pembuatan ujian (UX-02). Hanya mengisi
 *  default; nama, jadwal, peserta, dan paket soal tidak dikunci/ditimpa. */
export const EXAM_TEMPLATES: ExamTemplate[] = [
  {
    id: 'ulangan',
    label: 'Ulangan harian',
    desc: '60 menit · 1 percobaan · KKM 70',
    patch: {
      duration_minutes: 60,
      max_attempts: 1,
      score_policy: 'highest',
      kkm_score: 70,
      anti_cheat_enabled: true,
      shuffle_questions: false,
      shuffle_options: false,
    },
  },
  {
    id: 'tryout',
    label: 'Try out',
    desc: '120 menit · acak soal & opsi · KKM 75',
    patch: {
      duration_minutes: 120,
      max_attempts: 1,
      score_policy: 'highest',
      kkm_score: 75,
      anti_cheat_enabled: true,
      shuffle_questions: true,
      shuffle_options: true,
    },
  },
  {
    id: 'remedial',
    label: 'Remedial',
    desc: '45 menit · 2 percobaan · ambil nilai terbaik',
    patch: {
      duration_minutes: 45,
      max_attempts: 2,
      score_policy: 'highest',
      kkm_score: 70,
      anti_cheat_enabled: true,
      shuffle_questions: false,
      shuffle_options: false,
    },
  },
]

export function applyExamTemplate(form: ExamForm, templateId: string): ExamForm {
  const template = EXAM_TEMPLATES.find(item => item.id === templateId)
  if (!template) return form
  return { ...form, ...template.patch }
}

export function normalizeExamForm(value: unknown): ExamForm {
  const input = dict(value)
  const defaults = DEFAULT_EXAM_FORM
  return {
    name: text(input.name),
    question_set_id: text(input.question_set_id),
    subject_name: text(input.subject_name),
    class_ids: ids(input.class_ids),
    student_ids: ids(input.student_ids),
    open_at: text(input.open_at),
    close_at: text(input.close_at),
    duration_minutes: number(input.duration_minutes, defaults.duration_minutes),
    max_attempts: number(input.max_attempts, defaults.max_attempts),
    score_policy: oneOf(input.score_policy, ['highest', 'last', 'avg'] as const, defaults.score_policy),
    show_score: bool(input.show_score, defaults.show_score),
    close_policy: oneOf(input.close_policy, ['grace', 'hard_close'] as const, defaults.close_policy),
    login_mode: oneOf(input.login_mode, ['account', 'guest', 'both'] as const, defaults.login_mode),
    shuffle_questions: bool(input.shuffle_questions, defaults.shuffle_questions),
    shuffle_options: bool(input.shuffle_options, defaults.shuffle_options),
    free_navigation: bool(input.free_navigation, defaults.free_navigation),
    require_all_answered: bool(input.require_all_answered, defaults.require_all_answered),
    kkm_score: number(input.kkm_score, defaults.kkm_score),
    anti_cheat_enabled: bool(input.anti_cheat_enabled, defaults.anti_cheat_enabled),
    anti_cheat_tolerance_seconds: number(input.anti_cheat_tolerance_seconds, defaults.anti_cheat_tolerance_seconds),
    anti_cheat_penalty_points: number(input.anti_cheat_penalty_points, defaults.anti_cheat_penalty_points),
    anti_cheat_max_penalty: number(input.anti_cheat_max_penalty, defaults.anti_cheat_max_penalty),
    anti_cheat_flag_threshold: number(input.anti_cheat_flag_threshold, defaults.anti_cheat_flag_threshold),
    anti_cheat_auto_submit: bool(input.anti_cheat_auto_submit, defaults.anti_cheat_auto_submit),
    anti_cheat_camera: bool(input.anti_cheat_camera, defaults.anti_cheat_camera),
    anti_cheat_require_android_app: bool(input.anti_cheat_require_android_app, defaults.anti_cheat_require_android_app),
  }
}

export function createIdempotencyKey(): string {
  if (typeof globalThis.crypto?.randomUUID === 'function') return globalThis.crypto.randomUUID()
  return `wizard-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 12)}`
}

export function emptyWizardState(): WizardState {
  return {
    form: freshExamForm(),
    step: 0,
    examId: '',
    assignmentsSaved: false,
    done: null,
    idempotencyKey: createIdempotencyKey(),
  }
}

export function loadWizardState(storage: Pick<Storage, 'getItem'> | undefined, key: string): WizardState {
  const fallback = emptyWizardState()
  if (!storage) return fallback
  try {
    const stored = dict(JSON.parse(storage.getItem(key) || 'null'))
    if (stored.version !== 1) return fallback
    const rawDone = dict(stored.done)
    const done = stored.done && typeof rawDone.token === 'string' && typeof rawDone.code === 'string'
      ? { token: rawDone.token, code: rawDone.code }
      : null
    const step = number(stored.step, 0)
    const idempotencyKey = text(stored.idempotencyKey)
    return {
      form: normalizeExamForm(stored.form),
      step: Math.max(0, Math.min(4, Math.round(step))),
      examId: text(stored.examId),
      assignmentsSaved: bool(stored.assignmentsSaved, false),
      done,
      idempotencyKey: idempotencyKey.length >= 8 && idempotencyKey.length <= 200 ? idempotencyKey : createIdempotencyKey(),
    }
  } catch {
    return fallback
  }
}

export function saveWizardState(
  storage: Pick<Storage, 'setItem'> | undefined,
  key: string,
  state: WizardState,
): void {
  try {
    storage?.setItem(key, JSON.stringify({ version: 1, ...state }))
  } catch { /* quota/private mode: wizard tetap dapat dipakai tanpa persistensi */ }
}

export function clearWizardState(storage: Pick<Storage, 'removeItem'> | undefined, key: string): void {
  try { storage?.removeItem(key) } catch { /* abaikan */ }
}

/** Validasi seluruh aturan, bukan hanya langkah yang sedang terbuka. */
export function validateExamForm(
  form: ExamForm,
  options: { publish?: boolean; questionSet?: QuestionSetSummary | null; studentProblem?: string } = {},
): FormProblem[] {
  const problems: FormProblem[] = []
  const add = (step: number, message: string) => problems.push({ step, message })
  if (form.name.trim().length < 2 || form.name.trim().length > 200) add(0, 'Nama ujian harus 2–200 karakter')
  if (!form.question_set_id) add(0, 'Pilih paket soal dahulu')
  if (options.publish) {
    if (!options.questionSet) add(0, 'Paket soal belum dimuat; muat ulang data sebelum menerbitkan')
    else {
      if (String(options.questionSet.status ?? '') !== 'published') add(0, 'Paket soal harus diterbitkan sebelum ujian diterbitkan')
      const count = Number(options.questionSet.question_count ?? options.questionSet.questions_count ?? 0)
      if (!Number.isFinite(count) || count <= 0) add(0, 'Paket soal belum memiliki soal')
    }
  }
  if (form.login_mode !== 'guest' && form.class_ids.length === 0 && form.student_ids.length === 0) {
    add(1, 'Pilih minimal satu kelas atau siswa, atau gunakan mode tanpa akun')
  }
  if (options.studentProblem) add(1, options.studentProblem)
  const open = wibInputToIso(form.open_at)
  const close = wibInputToIso(form.close_at)
  if (!open || !close) add(2, 'Isi jadwal buka dan tutup yang valid dalam WIB')
  else if (Date.parse(close) <= Date.parse(open)) add(2, 'Waktu tutup harus setelah waktu buka')
  if (!Number.isInteger(form.duration_minutes) || form.duration_minutes < 1 || form.duration_minutes > 600) {
    add(2, 'Durasi harus berupa bilangan bulat 1–600 menit')
  }
  if (!Number.isInteger(form.max_attempts) || form.max_attempts < 1 || form.max_attempts > 10) {
    add(2, 'Percobaan maksimal harus berupa bilangan bulat 1–10')
  }
  if (!Number.isFinite(form.kkm_score) || form.kkm_score < 0 || form.kkm_score > 100) {
    add(3, 'Nilai KKM harus antara 0–100')
  }
  if (form.anti_cheat_enabled) {
    if (!Number.isInteger(form.anti_cheat_tolerance_seconds) || form.anti_cheat_tolerance_seconds < 0 || form.anti_cheat_tolerance_seconds > 3600) {
      add(3, 'Toleransi anti-curang harus berupa bilangan bulat 0–3600 detik')
    }
    if (!Number.isFinite(form.anti_cheat_penalty_points) || form.anti_cheat_penalty_points < 0 || form.anti_cheat_penalty_points > 100) {
      add(3, 'Penalti per pelanggaran harus antara 0–100 poin')
    }
    if (!Number.isFinite(form.anti_cheat_max_penalty) || form.anti_cheat_max_penalty < 0 || form.anti_cheat_max_penalty > 100) {
      add(3, 'Batas total penalti harus antara 0–100 poin')
    } else if (form.anti_cheat_max_penalty < form.anti_cheat_penalty_points) {
      add(3, 'Batas total penalti tidak boleh lebih kecil dari penalti per pelanggaran')
    }
    if (!Number.isInteger(form.anti_cheat_flag_threshold) || form.anti_cheat_flag_threshold < 1 || form.anti_cheat_flag_threshold > 10) {
      add(3, 'Ambang laporan curang harus berupa bilangan bulat 1–10')
    }
  }
  return problems
}

/** Payload sesuai saveExamReq backend; bukan field flat yang diabaikan server. */
export function examPayload(form: ExamForm): Record<string, unknown> {
  const openAt = wibInputToIso(form.open_at)
  const closeAt = wibInputToIso(form.close_at)
  if (!openAt || !closeAt) throw new Error('Jadwal WIB tidak valid')
  return {
    name: form.name.trim(),
    question_set_id: form.question_set_id,
    open_at: openAt,
    close_at: closeAt,
    duration_minutes: form.duration_minutes,
    time_style: form.close_policy,
    max_attempts: form.max_attempts,
    score_policy: form.score_policy,
    show_score_immediately: form.show_score,
    shuffle_questions: form.shuffle_questions,
    shuffle_options: form.shuffle_options,
    free_navigation: form.free_navigation,
    require_all_answered: form.require_all_answered,
    login_mode: form.login_mode,
    passing_score: form.kkm_score,
    anti_cheat: {
      enabled: form.anti_cheat_enabled,
      tolerance_seconds: form.anti_cheat_tolerance_seconds,
      penalty_points: form.anti_cheat_penalty_points,
      max_penalty: form.anti_cheat_max_penalty,
      flag_threshold: form.anti_cheat_flag_threshold,
      auto_submit: form.anti_cheat_auto_submit,
      auto_submit_at: form.anti_cheat_flag_threshold,
      camera_enabled: form.anti_cheat_camera,
      camera_mode: form.anti_cheat_camera ? 'strict' : 'notify',
      require_android_app: form.anti_cheat_require_android_app,
      snapshot_min_s: 30,
      snapshot_max_s: 90,
    },
  }
}
