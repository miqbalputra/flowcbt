import React from 'react';
import { Routes, Route, Navigate, NavLink, useLocation, useNavigate } from 'react-router-dom';
import { getAccessToken, logout as logoutAll, SESSION_END_EVENT } from '@flowcbt/api-client';
import { Icon } from '@flowcbt/ui';
import LoginPage from './features/auth/LoginPage';
import GuestPage from './features/auth/GuestPage';
import ExamsPage from './features/exams/ExamsPage';
import StartPage from './features/exams/StartPage';
import AttemptPage from './features/attempt/AttemptPage';
import ReviewPage from './features/attempt/ReviewPage';
import DonePage from './features/attempt/DonePage';
import HistoryPage from './features/history/HistoryPage';

function RequireAuth({ children }: { children: React.ReactElement }) {
  if (!getAccessToken()) return <Navigate to="/login" replace />;
  return children;
}

// Bottom nav ringkas untuk layar <768px. Halaman ujian punya action bar sendiri.
function StudentBottomNav() {
  const { pathname } = useLocation();
  const nav = useNavigate();
  if (/^\/(login|guest|attempt)(\/|$)/.test(pathname)) return null;
  return (
    <nav className="st-bottomnav" aria-label="Navigasi siswa">
      <NavLink to="/exams" className={({ isActive }) => (isActive ? 'active' : '')}>
        <Icon name="exams" />
        <span>Ujian</span>
      </NavLink>
      <NavLink to="/history" className={({ isActive }) => (isActive ? 'active' : '')}>
        <Icon name="trophy" />
        <span>Riwayat</span>
      </NavLink>
      <button type="button" onClick={() => { void logoutAll().finally(() => nav('/login')); }}>
        <Icon name="logout" />
        <span>Keluar</span>
      </button>
    </nav>
  );
}

export default function App() {
  const nav = useNavigate();
  // Sesi berakhir (refresh ditolak server) → arahkan ke /login.
  React.useEffect(() => {
    const h = () => { if (!/^\/(login|guest)/.test(location.pathname)) nav('/login', { replace: true }); };
    window.addEventListener(SESSION_END_EVENT, h);
    return () => window.removeEventListener(SESSION_END_EVENT, h);
  }, [nav]);
  return (
    <>
      {/* A-10: skip-link untuk keyboard/screen reader */}
      <a href="#main" className="skip-link">Lewati ke konten</a>
      <main id="main">
      <Routes>
      <Route path="/login" element={<LoginPage />} />
      <Route path="/guest" element={<GuestPage />} />
      <Route path="/exams" element={<RequireAuth><ExamsPage /></RequireAuth>} />
      <Route path="/exams/:id/start" element={<RequireAuth><StartPage /></RequireAuth>} />
      <Route path="/attempt/:id" element={<RequireAuth><AttemptPage /></RequireAuth>} />
      <Route path="/attempt/:id/review" element={<RequireAuth><ReviewPage /></RequireAuth>} />
      <Route path="/attempt/:id/done" element={<RequireAuth><DonePage /></RequireAuth>} />
      <Route path="/history" element={<RequireAuth><HistoryPage /></RequireAuth>} />
      <Route path="*" element={<Navigate to="/exams" replace />} />
      </Routes>
      <StudentBottomNav />
      </main>
    </>
  );
}
