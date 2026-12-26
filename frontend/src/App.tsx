// Router aplikasi. Halaman di-lazy agar bundle awal tidak memuat seluruh area guru/siswa.
import { lazy, Suspense, useEffect, type ElementType } from 'react'
import { Link, Navigate, Route, Routes, useLocation } from 'react-router-dom'
import { ThemeToggle } from './components/ThemeToggle'
// Layout guru dimuat lazy agar bundel awal/offline siswa tidak membawa
// shell staf (CommandPalette, bantuan guru, ikon navigasi) — EF-03.
const ProtectedLayout = lazy(() => import('./guru/layout'))

const Login = lazy(() => import('./guru/auth/login'))
const Register = lazy(() => import('./guru/auth/register'))
const VerifyEmail = lazy(() => import('./guru/auth/verify-email'))
const Forgot = lazy(() => import('./guru/auth/forgot'))
const Reset = lazy(() => import('./guru/auth/reset'))
const Dashboard = lazy(() => import('./guru/dashboard'))
const Classes = lazy(() => import('./guru/classes'))
const Students = lazy(() => import('./guru/students'))
const StudentDetail = lazy(() => import('./guru/students/detail'))
const Qsets = lazy(() => import('./guru/qsets'))
const QsetEditor = lazy(() => import('./guru/qsets/editor'))
const Exams = lazy(() => import('./guru/exams'))
const ExamWizard = lazy(() => import('./guru/exams/wizard'))
const ExamDetail = lazy(() => import('./guru/exams/detail'))
const ExamCheating = lazy(() => import('./guru/exams/cheating'))
const CheatingOverview = lazy(() => import('./guru/cheating'))
const ExamGrading = lazy(() => import('./guru/exams/grading'))
const ExamCards = lazy(() => import('./guru/exams/cards'))
const ReportsHome = lazy(() => import('./guru/reports'))
const ReportsLive = lazy(() => import('./guru/reports/live'))
const ReportLiveExam = lazy(() => import('./guru/reports/live-detail'))
const ReportsHistory = lazy(() => import('./guru/reports/history'))
const ReportExam = lazy(() => import('./guru/reports/exam'))
const Billing = lazy(() => import('./guru/billing'))
const Settings = lazy(() => import('./guru/settings'))
const TelemetryPage = lazy(() => import('./guru/telemetry'))
const HelpCenter = lazy(() => import('./pages/HelpCenter'))
const AndroidDownload = lazy(() => import('./pages/AndroidDownload'))
const SiswaRoutes = lazy(() => import('./siswa/SiswaRoutes'))

function RouteFallback() {
  return (
    <div className="space-y-3 p-4" role="status">
      <h1 className="text-lg font-bold">Memuat halaman…</h1>
      <div className="skeleton h-24 w-full" aria-hidden />
      <div className="skeleton h-40 w-full" aria-hidden />
    </div>
  )
}

function page(Component: ElementType) {
  return <Suspense fallback={<RouteFallback />}><Component /></Suspense>
}

const TITLE_RULES: Array<[RegExp, string]> = [
  [/^\/login/, 'Masuk Guru'],
  [/^\/verify-email/, 'Verifikasi Email'],
  [/^\/register/, 'Daftar Sekolah'],
  [/^\/forgot-password/, 'Lupa Password'],
  [/^\/reset-password/, 'Reset Password'],
  [/^\/s\/login/, 'Masuk Siswa'],
  [/^\/s\/guest/, 'Ujian Tamu'],
  [/^\/s\/exams\/[^/]+\/start/, 'Mulai Ujian'],
  [/^\/s\/exams/, 'Daftar Ujian Siswa'],
  [/^\/s\/attempt\/[^/]+\/review/, 'Review Jawaban'],
  [/^\/s\/attempt\/[^/]+\/done/, 'Ujian Selesai'],
  [/^\/s\/attempt/, 'Mengerjakan Ujian'],
  [/^\/s\/history/, 'Riwayat Siswa'],
  [/^\/s\//, 'Portal Siswa'],
  [/^\/dashboard/, 'Dashboard'],
  [/^\/classes/, 'Kelas'],
  [/^\/students\/[^/]+/, 'Profil Siswa'],
  [/^\/students/, 'Siswa'],
  [/^\/question-sets\/[^/]+\/edit/, 'Editor Paket Soal'],
  [/^\/question-sets/, 'Bank Soal'],
  [/^\/exams\/new/, 'Buat Ujian'],
  [/^\/exams\/[^/]+\/cheating/, 'Laporan Kecurangan'],
  [/^\/exams\/[^/]+\/grading/, 'Koreksi Uraian'],
  [/^\/exams\/[^/]+\/cards/, 'Kartu Ujian'],
  [/^\/exams\/[^/]+/, 'Detail Ujian'],
  [/^\/exams/, 'Ujian'],
  [/^\/cheating/, 'Anti-Curang'],
  [/^\/reports\/live\/[^/]+/, 'Pantauan Live'],
  [/^\/reports\/live/, 'Laporan Live'],
  [/^\/reports\/history/, 'Riwayat Ujian'],
  [/^\/reports\/exams\/[^/]+/, 'Laporan Ujian'],
  [/^\/reports/, 'Laporan'],
  [/^\/billing/, 'Langganan'],
  [/^\/settings/, 'Pengaturan'],
  [/^\/telemetry/, 'Telemetri'],
  [/^\/help/, 'Pusat Bantuan'],
  [/^\/download\/android/, 'Unduh Aplikasi Android'],
]

function titleForPath(pathname: string, search = ''): string {
  // Link aktivasi lama memakai /register?token=..., termasuk token kosong yang
  // tetap membuka form verifikasi/manual alih-alih form pendaftaran.
  if (pathname === '/register' && new URLSearchParams(search).has('token')) return 'Verifikasi Email'
  return TITLE_RULES.find(([pattern]) => pattern.test(pathname))?.[1] ?? 'Halaman Tidak Ditemukan'
}

function DocumentTitleAndMain() {
  const location = useLocation()
  const title = titleForPath(location.pathname, location.search)
  useEffect(() => {
    document.title = `${title} — Nilayku`
    const root = document.getElementById('root')
    if (!root) return
    let observer: MutationObserver | undefined
    const assignMainId = () => {
      if (document.getElementById('main-content')) {
        observer?.disconnect()
        return
      }
      const main = root.querySelector('main')
      if (main) {
        main.id = 'main-content'
        main.tabIndex = -1
        observer?.disconnect()
      }
    }
    // Lazy route dapat mount setelah efek pertama; observer berhenti setelah ID tersedia.
    observer = new MutationObserver(assignMainId)
    observer.observe(root, { childList: true, subtree: true })
    assignMainId()
    return () => observer?.disconnect()
  }, [location.pathname, location.search, title])
  return null
}

function NotFound() {
  const location = useLocation()
  const student = location.pathname.startsWith('/s/')
  return (
    <main id="main-content" tabIndex={-1} className="flex min-h-dvh items-center justify-center bg-bg p-6">
      <div className="w-full max-w-sm space-y-3 rounded-lg border border-border bg-surface p-5 text-center shadow-xs">
        <div className="mono text-xs font-bold uppercase tracking-[0.14em] text-muted">404</div>
        <h1 className="text-lg font-bold tracking-tight">Halaman tidak ditemukan</h1>
        <p className="text-sm text-muted">Tautan mungkin sudah dipindahkan atau tidak lagi tersedia.</p>
        <Link to={student ? '/s/exams' : '/dashboard'} className="btn btn-primary btn-block">
          {student ? 'Ke daftar ujian' : 'Ke Dashboard'}
        </Link>
        <div className="flex justify-center pt-1"><ThemeToggle /></div>
      </div>
    </main>
  )
}

export default function App() {
  return (
    <>
      <a href="#main-content" className="skip-link">Lewati ke konten utama</a>
      <DocumentTitleAndMain />
      <Routes>
        <Route path="/" element={<Navigate to="/dashboard" replace />} />
        <Route path="/login" element={page(Login)} />
        <Route path="/verify-email" element={page(VerifyEmail)} />
        <Route path="/register" element={page(Register)} />
        <Route path="/forgot-password" element={page(Forgot)} />
        <Route path="/reset-password" element={page(Reset)} />
        <Route path="/help" element={page(HelpCenter)} />
        <Route path="/download/android" element={page(AndroidDownload)} />

        <Route element={<Suspense fallback={<RouteFallback />}><ProtectedLayout /></Suspense>}>
          <Route path="/dashboard" element={page(Dashboard)} />
          <Route path="/classes" element={page(Classes)} />
          <Route path="/students" element={page(Students)} />
          <Route path="/students/:id" element={page(StudentDetail)} />
          <Route path="/question-sets" element={page(Qsets)} />
          <Route path="/question-sets/:id/edit" element={page(QsetEditor)} />
          <Route path="/exams" element={page(Exams)} />
          <Route path="/exams/new" element={page(ExamWizard)} />
          <Route path="/exams/:id" element={page(ExamDetail)} />
          <Route path="/exams/:id/cheating" element={page(ExamCheating)} />
          <Route path="/exams/:id/grading" element={page(ExamGrading)} />
          <Route path="/exams/:id/cards" element={page(ExamCards)} />
          <Route path="/cheating" element={page(CheatingOverview)} />
          <Route path="/reports" element={page(ReportsHome)} />
          <Route path="/reports/live" element={page(ReportsLive)} />
          <Route path="/reports/live/:examId" element={page(ReportLiveExam)} />
          <Route path="/reports/history" element={page(ReportsHistory)} />
          <Route path="/reports/exams/:id" element={page(ReportExam)} />
          <Route path="/billing" element={page(Billing)} />
          <Route path="/settings" element={page(Settings)} />
          <Route path="/telemetry" element={page(TelemetryPage)} />
        </Route>

        <Route path="/s/*" element={page(SiswaRoutes)} />
        <Route path="*" element={<NotFound />} />
      </Routes>
    </>
  )
}
