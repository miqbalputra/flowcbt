import React from 'react';
import { Link } from 'react-router-dom';
import { useApiQuery, QueryError } from '@flowcbt/api-client';
import { Card, Badge, Button, SkeletonCards, Icon, PageHeader, StatCard, EmptyState } from '@flowcbt/ui';
import { fmtDateTime } from '@flowcbt/shared';

// Dashboard guru/admin (FR-2.1/2.2).
export default function DashboardPage() {
  const { data: exams, isLoading: lExams, error: eExams } = useApiQuery<any[]>(['exams'], '/exams');
  const { data: students, isLoading: lStudents, error: eStudents } = useApiQuery<any[]>(['students'], '/students');
  const { data: sets, isLoading: lSets, error: eSets } = useApiQuery<any[]>(['qs'], '/question-sets');
  const { data: sub, isLoading: lSub, error: eSub, refetch: refSub } = useApiQuery<any>(['sub'], '/billing/subscription');
  const { data: live, isLoading: lLive, error: eLive } = useApiQuery<any[]>(['live'], '/reports/live');
  const running = (live || []);
  const loadingAny = lExams || lStudents || lSets;
  const inProgress = running.reduce((n, e) => n + Number(e.in_progress || 0), 0);
  const participants = running.reduce((n, e) => n + Number(e.total || 0), 0);
  const published = (exams || []).filter((e: any) => e.status === 'published').length;

  const shortcuts = [
    { to: '/question-sets', icon: 'bank', label: 'Buat Soal' },
    { to: '/exams/new', icon: 'exams', label: 'Buat Ujian' },
    { to: '/students', icon: 'upload', label: 'Import Siswa' },
    { to: '/reports/history', icon: 'report', label: 'Lihat Laporan' },
  ] as const;

  const health = [
    {
      label: 'API & basis data',
      ok: !eExams && !eStudents,
      detail: eExams || eStudents ? 'gangguan koneksi' : 'normal',
    },
    {
      label: 'Umpan live (SSE)',
      ok: !eLive,
      detail: eLive ? 'stream terputus' : 'aktif · polling 10 dtk',
    },
    {
      label: 'Kuota langganan',
      ok: !!sub?.has_active_quota,
      detail: sub?.read_only ? 'mode baca-saja' : sub?.has_active_quota ? `batas ${sub?.student_limit ?? '—'} siswa` : 'kuota habis',
      danger: !!sub?.read_only || (!lSub && !eSub && !sub?.has_active_quota),
    },
  ];

  return (
    <div style={{ display: 'grid', gap: 16 }}>
      <PageHeader
        title="Dashboard"
        subtitle={sub?.read_only ? 'Akun dalam mode baca-saja.' : 'Ringkasan aktivitas sekolah Anda hari ini.'}
        actions={running.length > 0 && <Link to="/reports/live"><Button><Icon name="report" /> Pantau Ujian Live</Button></Link>}
      />

      {loadingAny ? (
        <SkeletonCards count={4} />
      ) : (
        <div className="metric-grid">
          <StatCard
            label="Peserta mengerjakan"
            value={eLive ? '—' : inProgress}
            hint={eLive ? 'gagal memuat' : inProgress > 0
              ? <span className="trend"><span className="dot pulse" aria-hidden="true" />live · {participants} terdaftar</span>
              : <span className="stat-hint">tidak ada sesi aktif</span>}
          />
          <StatCard
            label="Ujian berjalan"
            value={eLive ? '—' : running.length}
            hint={running.length > 0 ? <span className="trend">dibuka sekarang</span> : <span className="stat-hint">tidak ada</span>}
          />
          <StatCard
            label="Total ujian"
            value={eExams ? '—' : (exams || []).length}
            hint={<span className="stat-hint">{published} terbit</span>}
          />
          <StatCard
            label="Siswa aktif"
            value={eStudents ? '—' : (students || []).length}
            hint={<span className="stat-hint">kuota {sub?.student_limit ?? '—'} · {eSets ? '—' : (sets || []).length} paket soal</span>}
          />
        </div>
      )}

      <div className="dash-split">
        <Card>
          <div className="card-title" style={{ marginBottom: 10 }}>Kesehatan sistem</div>
          <ul className="health-list">
            {health.map((h) => (
              <li key={h.label}>
                <span className="health-name">{h.label}</span>
                <span className="health-detail">{h.detail}</span>
                <Badge tone={h.danger ? 'danger' : h.ok ? 'ok' : 'warn'}>{h.danger ? 'perlu tindakan' : h.ok ? 'normal' : 'terganggu'}</Badge>
              </li>
            ))}
          </ul>
        </Card>

        <Card>
          <div className="card-title" style={{ marginBottom: 12 }}>Status langganan</div>
          {eSub ? (
            <QueryError error={eSub} onRetry={refSub} />
          ) : lSub ? (
            <span className="card-sub" aria-busy="true">Memuat status…</span>
          ) : (
            <div style={{ display: 'flex', gap: 6, flexWrap: 'wrap' }}>
              {sub?.monthly_active && <Badge tone="ok"><Icon name="check" size={12} />Bulanan s/d {fmtDateTime(sub.monthly_ends_at)}</Badge>}
              {sub?.trial_active && <Badge tone="brand"><Icon name="clock" size={12} />Trial — sisa {sub.trial_exams_left} ujian</Badge>}
              {sub?.credits_left > 0 && <Badge tone="ok"><Icon name="check" size={12} />Kredit ujian: {sub.credits_left}</Badge>}
              {!sub?.has_active_quota && <Badge tone="danger"><Icon name="alert" size={12} />Kuota habis — <Link to="/billing" style={{ color: 'inherit', textDecoration: 'underline' }}>upgrade</Link></Badge>}
              {sub?.read_only && <Badge tone="danger"><Icon name="alert" size={12} />Mode baca-saja (masa retensi)</Badge>}
            </div>
          )}
        </Card>
      </div>

      <div>
        <div className="card-title" style={{ marginBottom: 10 }}>Mulai cepat</div>
        <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(170px, 1fr))', gap: 8 }}>
          {shortcuts.map((s) => (
            <Link key={s.to} to={s.to} className="quick-link">
              <Icon name={s.icon} />
              {s.label}
            </Link>
          ))}
        </div>
      </div>

      {lLive ? (
        <Card aria-busy="true">
          <div className="card-title">Ujian berjalan saat ini</div>
          <div style={{ marginTop: 10 }}><span className="skeleton" style={{ width: '60%' }} /></div>
        </Card>
      ) : running.length > 0 && (
        <Card>
          <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', marginBottom: 6 }}>
            <div className="card-title">Ujian berjalan saat ini</div>
            <Link to="/reports/live" className="card-sub">Lihat semua →</Link>
          </div>
          {running.map((e) => (
            <div key={e.exam_id} className="live-row">
              <span className="live-dot" role="img" aria-label="berjalan" />
              <Link to="/reports/live" style={{ fontWeight: 600 }}>{e.name}</Link>
              <span className="card-sub">
                {e.in_progress} dari {e.total} peserta mengerjakan · tutup {fmtDateTime(e.close_at)}
              </span>
            </div>
          ))}
        </Card>
      )}

      {!lLive && running.length === 0 && !lExams && (exams || []).length === 0 && (
        <Card><EmptyState icon="play" title="Belum ada ujian">Buat paket soal pertama Anda, lalu jadwalkan ujian.</EmptyState></Card>
      )}
    </div>
  );
}
