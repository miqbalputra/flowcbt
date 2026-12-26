// Logika Ruang Kendali Ujian (murni, teruji): siapa yang perlu ditangani,
// alasan, urutan berdasarkan dampak, dan filter peserta yang dipertahankan.
export type LiveStudentRow = Record<string, any>

export type AttentionCode =
  | 'flagged'
  | 'violations'
  | 'offline'
  | 'pending_sync'
  | 'not_started'
  | 'score_pending'

export type AttentionReason = {
  code: AttentionCode
  label: string
  weight: number
}

export type AttentionItem = {
  key: string
  student: LiveStudentRow
  reasons: AttentionReason[]
  score: number
}

export const NOT_STARTED_ATTENTION_MS = 5 * 60_000

export function liveStudentKey(s: LiveStudentRow, fallback = ''): string {
  const attemptId = String(s.attempt_id ?? '')
  if (attemptId) return attemptId
  const studentId = String(s.student_id ?? fallback)
  return `${studentId}-${String(s.attempt_no ?? 0)}`
}

function statusOf(s: LiveStudentRow): string {
  return String(s.status ?? 'not_started')
}

export function isStudentFlagged(s: LiveStudentRow): boolean {
  const cheating = String(s.cheating ?? s.cheating_status ?? 'none')
  return !['', 'none', '0', 'false', 'undefined', 'null'].includes(cheating)
}

export function isStudentOnline(s: LiveStudentRow): boolean {
  return Boolean(s.online ?? String(s.connection ?? 'online') === 'online')
}

export function progressPercent(s: LiveStudentRow): number {
  const total = Number(s.total ?? s.total_questions ?? 0)
  const answered = Number(s.answered ?? 0)
  if (total <= 0 || answered <= 0) return 0
  return Math.min(100, Math.round((answered / total) * 100))
}

/** Alasan peserta perlu ditangani + bobot dampak (terbesar paling mendesak). */
export function attentionReasons(
  s: LiveStudentRow,
  options: { nowMs?: number; openAt?: unknown; notStartedAfterMs?: number } = {},
): AttentionReason[] {
  const reasons: AttentionReason[] = []
  const status = statusOf(s)
  const active = status === 'in_progress' || status === 'working'
  const violations = Number(s.violations ?? 0)
  const nowMs = options.nowMs ?? Date.now()
  const threshold = options.notStartedAfterMs ?? NOT_STARTED_ATTENTION_MS

  if (isStudentFlagged(s)) {
    reasons.push({ code: 'flagged', label: 'Dilaporkan sistem', weight: 100 })
  }
  if (violations > 0) {
    reasons.push({
      code: 'violations',
      label: `${violations} pelanggaran`,
      weight: 80 + Math.min(19, violations),
    })
  }
  if (active && !isStudentOnline(s)) {
    reasons.push({ code: 'offline', label: 'Terputus — tidak ada aktivitas', weight: 70 })
  }
  if (status === 'pending_sync') {
    reasons.push({ code: 'pending_sync', label: 'Jawaban belum terkirim', weight: 60 })
  }
  if (status === 'not_started') {
    const openMs = Date.parse(String(options.openAt ?? ''))
    const runningMs = Number.isFinite(openMs) ? Math.max(0, nowMs - openMs) : threshold
    if (runningMs >= threshold) {
      reasons.push({ code: 'not_started', label: 'Belum mulai padahal ujian berjalan', weight: 40 })
    }
  }
  if (status === 'submitted' && s.final_score === null && s.score === null) {
    reasons.push({ code: 'score_pending', label: 'Nilai belum lengkap / menunggu koreksi', weight: 30 })
  }
  return reasons.sort((a, b) => b.weight - a.weight)
}

/** Daftar peserta yang perlu ditangani, diurutkan berdasarkan dampak. */
export function buildAttentionList(
  students: LiveStudentRow[],
  options: { nowMs?: number; openAt?: unknown; notStartedAfterMs?: number } = {},
): AttentionItem[] {
  const items: AttentionItem[] = []
  for (const student of students) {
    const reasons = attentionReasons(student, options)
    if (reasons.length === 0) continue
    items.push({
      key: liveStudentKey(student),
      student,
      reasons,
      score: reasons.reduce((total, reason) => total + reason.weight, 0),
    })
  }
  return items.sort((a, b) =>
    b.score - a.score ||
    String(a.student.name ?? a.student.student_name ?? '').localeCompare(
      String(b.student.name ?? b.student.student_name ?? ''), 'id',
    ))
}

export type LiveStatusFilter = '' | 'attention' | 'working' | 'not_started' | 'done' | 'offline'

export function filterLiveStudents(
  students: LiveStudentRow[],
  filter: {
    classId?: string
    search?: string
    status?: LiveStatusFilter
    attentionKeys?: Set<string>
  },
): LiveStudentRow[] {
  const keyword = String(filter.search ?? '').trim().toLowerCase()
  return students.filter(s => {
    if (filter.classId && String(s.class_id ?? s.class ?? s.student_class ?? '') !== filter.classId) return false
    if (keyword && !String(s.name ?? s.student_name ?? '').toLowerCase().includes(keyword)) return false
    const status = statusOf(s)
    switch (filter.status ?? '') {
      case 'attention':
        if (!filter.attentionKeys?.has(liveStudentKey(s))) return false
        break
      case 'working':
        if (!(status === 'in_progress' || status === 'working')) return false
        break
      case 'not_started':
        if (status !== 'not_started') return false
        break
      case 'done':
        if (!['submitted', 'graded', 'expired', 'disqualified'].includes(status)) return false
        break
      case 'offline':
        if (isStudentOnline(s)) return false
        break
      default:
        break
    }
    return true
  })
}
