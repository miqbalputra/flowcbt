/** Panduan ringkas dashboard: langkah persiapan dan saran berikutnya.
 *  Murni dihitung dari data dashboard yang sudah ada, sehingga tidak ada
 *  status onboarding yang bisa berbohong atau perlu disimpan di server. */

export const GUIDE_DISMISS_KEY = 'flowcbt.guru.mulai-disini.v1'

export type DashboardGuideData = {
  classes_count?: unknown
  students_count?: unknown
  question_sets_count?: unknown
  exams_running?: unknown
  exams_scheduled?: unknown
  exams_draft_count?: unknown
  exams_total?: unknown
  exams_published_count?: unknown
}

function publishedExamCount(data: DashboardGuideData): number {
  const explicit = count(data.exams_published_count)
  if (explicit > 0) return explicit
  // Fallback kompatibel untuk respons lama tanpa exams_published_count.
  return Math.max(0, count(data.exams_total) - count(data.exams_draft_count))
}

export type SetupStep = {
  key: 'classes' | 'students' | 'qsets' | 'exam'
  title: string
  desc: string
  to: string
  action: string
  done: boolean
}

export type NextAction = {
  title: string
  desc: string
  to: string
  cta: string
  tone: 'primary' | 'warn'
}

function count(value: unknown): number {
  const n = Number(value)
  return Number.isFinite(n) && n > 0 ? Math.floor(n) : 0
}

export function setupSteps(data: DashboardGuideData): SetupStep[] {
  return [
    {
      key: 'classes',
      title: 'Siapkan kelas',
      desc: 'Buat kelas, atau biarkan terisi otomatis saat Anda mengimpor siswa.',
      to: '/classes',
      action: 'Atur kelas',
      done: count(data.classes_count) > 0,
    },
    {
      key: 'students',
      title: 'Tambahkan siswa',
      desc: 'Impor daftar siswa dari Excel/CSV atau tambahkan satu per satu.',
      to: '/students?import=1',
      action: 'Import siswa',
      done: count(data.students_count) > 0,
    },
    {
      key: 'qsets',
      title: 'Buat bank soal',
      desc: 'Susun paket soal AKM dan terbitkan agar siap dipakai ujian.',
      to: '/question-sets/new/edit',
      action: 'Buat bank soal',
      done: count(data.question_sets_count) > 0,
    },
    {
      key: 'exam',
      title: 'Terbitkan ujian pertama',
      desc: 'Pilih paket soal, peserta, dan jadwal. Kode serta token dibuat otomatis saat ujian terbit.',
      to: '/exams/new',
      action: 'Buat ujian',
      done: publishedExamCount(data) > 0,
    },
  ]
}

export function setupProgress(steps: SetupStep[]): { done: number; total: number; percent: number } {
  const total = steps.length
  const done = steps.filter(step => step.done).length
  return { done, total, percent: total > 0 ? Math.round((done / total) * 100) : 0 }
}

export function nextAction(data: DashboardGuideData): NextAction | null {
  const running = count(data.exams_running)
  const scheduled = count(data.exams_scheduled)
  const drafts = count(data.exams_draft_count)
  const students = count(data.students_count)
  const qsets = count(data.question_sets_count)
  const exams = count(data.exams_total)

  if (running > 0) {
    return {
      tone: 'primary',
      title: `${running} ujian sedang berjalan`,
      desc: 'Pantau peserta yang terputus, terlambat, atau perlu bantuan.',
      to: '/reports/live',
      cta: 'Pantau ujian',
    }
  }
  if (drafts > 0) {
    return {
      tone: 'warn',
      title: `${drafts} ujian masih berupa draf`,
      desc: 'Lengkapi jadwal dan peserta, lalu terbitkan agar siswa dapat mulai.',
      to: '/exams',
      cta: 'Lanjutkan draf',
    }
  }
  if (students === 0) {
    return {
      tone: 'primary',
      title: 'Belum ada siswa',
      desc: 'Impor daftar siswa agar mereka dapat ditugaskan ke ujian.',
      to: '/students?import=1',
      cta: 'Import siswa',
    }
  }
  if (qsets === 0) {
    return {
      tone: 'primary',
      title: 'Belum ada bank soal',
      desc: 'Buat paket soal pertama sebelum menjadwalkan ujian.',
      to: '/question-sets/new/edit',
      cta: 'Buat bank soal',
    }
  }
  if (exams === 0) {
    return {
      tone: 'primary',
      title: 'Saatnya membuat ujian',
      desc: 'Bank soal dan siswa sudah siap. Atur jadwal dan bagikan kode ujian.',
      to: '/exams/new',
      cta: 'Buat ujian',
    }
  }
  if (scheduled > 0) {
    return {
      tone: 'primary',
      title: `${scheduled} ujian terjadwal`,
      desc: 'Pastikan kode dan token sudah dibagikan sebelum waktu buka.',
      to: '/exams',
      cta: 'Lihat jadwal',
    }
  }
  return {
    tone: 'primary',
    title: 'Lihat hasil belajar siswa',
    desc: 'Telusuri nilai, analisis butir soal, dan riwayat ujian.',
    to: '/reports',
    cta: 'Buka laporan',
  }
}
