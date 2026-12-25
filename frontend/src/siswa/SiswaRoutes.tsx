// Router Area Siswa — setiap halaman di-split agar deploy baru tidak memuat seluruh engine.
import { lazy, Suspense } from 'react'
import { Route, Routes } from 'react-router-dom'

const Login = lazy(() => import('./pages/Login'))
const Guest = lazy(() => import('./pages/Guest'))
const Dashboard = lazy(() => import('./pages/Dashboard'))
const Start = lazy(() => import('./pages/Start'))
const Attempt = lazy(() => import('./pages/Attempt'))
const Review = lazy(() => import('./pages/Review'))
const Done = lazy(() => import('./pages/Done'))
const History = lazy(() => import('./pages/History'))

const pageFallback = (
  <div className="flex min-h-[50dvh] items-center justify-center gap-2 p-6 text-sm text-muted" role="status">
    <span className="spinner" aria-hidden />
    <span>Memuat halaman…</span>
  </div>
)

export default function SiswaRoutes() {
  return (
    <Suspense fallback={pageFallback}>
      <Routes>
        <Route path="login" element={<Login />} />
        <Route path="guest" element={<Guest />} />
        <Route path="exams" element={<Dashboard />} />
        <Route path="exams/:id/start" element={<Start />} />
        <Route path="attempt/:id" element={<Attempt />} />
        <Route path="attempt/:id/review" element={<Review />} />
        <Route path="attempt/:id/done" element={<Done />} />
        <Route path="history" element={<History />} />
      </Routes>
    </Suspense>
  )
}
