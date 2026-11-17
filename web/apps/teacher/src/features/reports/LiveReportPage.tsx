import React, { useEffect, useMemo, useState } from 'react';
import { api, useApiQuery, getAccessToken, API_BASE, QueryError } from '@flowcbt/api-client';
import {
  Badge, SkeletonTableRows, PageHeader, EmptyState, Icon, Input,
  DataTableToolbar, SortTh, type SortState,
} from '@flowcbt/ui';
import { fmtDateTime } from '@flowcbt/shared';

// Laporan real-time (FR-9.1–9.5) via SSE + fallback polling 10 dtk.
export default function LiveReportPage() {
  const { data: live, isLoading: lLive, error: errLive, refetch: refLive } = useApiQuery<any[]>(['live'], '/reports/live');
  const [examId, setExamId] = useState<string>('');
  const [parts, setParts] = useState<any[]>([]);
  const [updatedAt, setUpdatedAt] = useState<Date | null>(null);
  const [q, setQ] = useState('');
  const [classFilter, setClassFilter] = useState('');
  const [statusFilter, setStatusFilter] = useState('');
  const [sort, setSort] = useState<SortState>({ col: 'name', dir: 'asc' });

  const onSort = (col: string) => setSort((v) => ({ col, dir: v.col === col && v.dir === 'asc' ? 'desc' : 'asc' }));

  useEffect(() => {
    if (!live) return;
    if (examId && live.some((e: any) => e.exam_id === examId)) return;
    const first = live[0];
    if (first) setExamId(first.exam_id);
  }, [live, examId]);

  useEffect(() => {
    if (!examId) return;
    let stopped = false;
    let controller: AbortController | null = null;
    let retryTimer: ReturnType<typeof setTimeout> | null = null;
    // Koalesensi: banyak frame SSE dalam satu gelombang (atau event beruntun)
    // tidak boleh memicu poll berlapis. Minimal 1 detik antar-poll.
    let polling = false;
    let lastPollAt = 0;

    const poll = async (force = false) => {
      const now = Date.now();
      if (polling || (!force && now - lastPollAt < 1000)) return;
      polling = true;
      lastPollAt = now;
      try {
        const r = await api<any>('GET', `/reports/live/${examId}`);
        setParts(r.participants || []);
        setUpdatedAt(new Date());
      } catch { /* fallback: state terakhir tetap ditampilkan */ } finally {
        polling = false;
      }
    };
    void poll(true);
    const pollTimer = setInterval(() => void poll(true), 10000); // fallback polling 10 dtk (FR-9.3)

    // B-07: EventSource tidak bisa mengirim header Authorization. Gunakan fetch-stream
    // agar endpoint SSE tetap terlindungi AuthN, dengan reconnect otomatis.
    const connect = async () => {
      if (stopped) return;
      controller = new AbortController();
      try {
        const token = getAccessToken();
        const res = await fetch(`${API_BASE}/reports/live/stream?examId=${encodeURIComponent(examId)}`, {
          headers: token ? { Authorization: 'Bearer ' + token } : {},
          signal: controller.signal,
          cache: 'no-store',
        });
        if (!res.ok || !res.body) throw new Error('SSE stream gagal: ' + res.status);
        const reader = res.body.getReader();
        const decoder = new TextDecoder();
        let buf = '';
        while (!stopped) {
          const { value, done } = await reader.read();
          if (done) break;
          buf += decoder.decode(value, { stream: true });
          let i: number;
          while ((i = buf.indexOf('\n\n')) >= 0) {
            const frame = buf.slice(0, i);
            buf = buf.slice(i + 2);
            if (frame.includes('data:')) void poll();
          }
        }
      } catch { /* akan mencoba lagi di bawah */ }
      if (!stopped) retryTimer = setTimeout(() => void connect(), 3000);
    };
    void connect();

    return () => {
      stopped = true;
      clearInterval(pollTimer);
      if (retryTimer) clearTimeout(retryTimer);
      controller?.abort();
    };
  }, [examId]);

  const exam = (live || []).find((e) => e.exam_id === examId);
  const done = parts.filter((p) => p.status !== 'not_started' && p.status !== 'in_progress').length;
  const inProg = parts.filter((p) => p.status === 'in_progress').length;
  const notStarted = parts.filter((p) => p.status === 'not_started').length;
  const offline = parts.filter((p) => p.offline).length;

  const classOptions = useMemo(() => {
    const set = new Set<string>();
    parts.forEach((p) => { if (p.class) set.add(p.class); });
    return Array.from(set).sort();
  }, [parts]);

  const filtered = useMemo(() => {
    const needle = q.trim().toLowerCase();
    const arr = parts.filter((p) => {
      const okQ = !needle || `${p.name} ${p.student_code || ''}`.toLowerCase().includes(needle);
      const okC = !classFilter || p.class === classFilter;
      const okS = !statusFilter || p.status === statusFilter;
      return okQ && okC && okS;
    });
    arr.sort((a, b) => {
      const pick = (p: any): string | number => {
        switch (sort.col) {
          case 'answered': return Number(p.answered || 0);
          case 'violation_count': return Number(p.violation_count || 0);
          case 'last_seen_at': return p.last_seen_at ? new Date(p.last_seen_at).getTime() : 0;
          case 'status': return String(p.status || '');
          default: return String(p[sort.col] || '').toLowerCase();
        }
      };
      const av = pick(a); const bv = pick(b);
      if (av < bv) return sort.dir === 'asc' ? -1 : 1;
      if (av > bv) return sort.dir === 'asc' ? 1 : -1;
      return 0;
    });
    return arr;
  }, [parts, q, classFilter, statusFilter, sort]);

  return (
    <div>
      <PageHeader title="Pantau Live" subtitle="Progres peserta diperbarui otomatis setiap beberapa detik." />

      {errLive && <QueryError error={errLive} onRetry={refLive} />}

      <div className="live-exams" role="tablist" aria-label="Pilih ujian">
        {(live || []).map((e) => (
          <button
            key={e.exam_id}
            role="tab"
            aria-selected={e.exam_id === examId}
            className={'btn btn-sm ' + (e.exam_id === examId ? 'btn-primary' : 'btn-ghost')}
            onClick={() => { setExamId(e.exam_id); setQ(''); setClassFilter(''); setStatusFilter(''); }}
          >
            <span className="dot live-dot" aria-hidden="true" />
            {e.name}
            <span className="count-pill">{e.in_progress}/{e.total}</span>
          </button>
        ))}
        {lLive && <span className="skeleton" style={{ width: 220, height: 32 }} aria-hidden="true" />}
      </div>

      {!lLive && !errLive && (live || []).length === 0 && (
        <div className="table-wrap">
          <EmptyState icon="report" title="Tidak ada ujian berjalan">
            Halaman ini aktif saat ada ujian yang dibuka atau sedang dikerjakan siswa.
          </EmptyState>
        </div>
      )}

      {exam && (
        <div className="live-summary">
          <div className="live-summary-main">
            <strong>{exam.name}</strong>
            <span className="card-sub">ditutup {fmtDateTime(exam.close_at)}</span>
          </div>
          <div className="live-summary-chips">
            <Badge tone="brand"><span className="dot pulse" aria-hidden="true" />Mengerjakan {inProg}</Badge>
            <Badge tone="ok">Selesai {done}</Badge>
            <Badge tone="muted">Belum mulai {notStarted}</Badge>
            {offline > 0 && <Badge tone="danger">{offline} offline</Badge>}
            <Badge tone="muted">Total {exam.total}</Badge>
          </div>
          <div className="live-updated">
            <Icon name="refresh" />
            <span className="mono">{updatedAt ? updatedAt.toLocaleTimeString('id-ID') : '—'}</span>
          </div>
        </div>
      )}

      {exam && (
        <>
          <DataTableToolbar>
            <Input placeholder="Cari nama atau kode siswa…" aria-label="Cari peserta" value={q} onChange={(e) => setQ(e.target.value)} />
            <select className="input" aria-label="Filter kelas" value={classFilter} onChange={(e) => setClassFilter(e.target.value)}>
              <option value="">Semua kelas</option>
              {classOptions.map((c) => <option key={c} value={c}>{c}</option>)}
            </select>
            <select className="input" aria-label="Filter status" value={statusFilter} onChange={(e) => setStatusFilter(e.target.value)}>
              <option value="">Semua status</option>
              <option value="in_progress">Mengerjakan</option>
              <option value="not_started">Belum mulai</option>
              <option value="submitted">Selesai</option>
              <option value="graded">Dinilai</option>
            </select>
            <span className="toolbar-spacer" />
            <span className="toolbar-meta">{filtered.length} dari {parts.length} peserta</span>
          </DataTableToolbar>

          <div className="table-wrap">
            <table className="table">
              <thead>
                <tr>
                  <SortTh label="Nama" col="name" sort={sort} onSort={onSort} />
                  <SortTh label="Kelas" col="class" sort={sort} onSort={onSort} />
                  <SortTh label="Status" col="status" sort={sort} onSort={onSort} />
                  <SortTh label="Progres" col="answered" sort={sort} onSort={onSort} className="num" />
                  <SortTh label="Terakhir aktif" col="last_seen_at" sort={sort} onSort={onSort} />
                  <SortTh label="Pelanggaran" col="violation_count" sort={sort} onSort={onSort} className="num" />
                </tr>
              </thead>
              {lLive || (parts.length === 0 && examId)
                ? <SkeletonTableRows cols={6} rows={5} />
                : (
                  <tbody>
                    {filtered.map((p) => (
                      <tr key={p.student_id}>
                        <td className="card-title">
                          <span className="cell-strong">{p.name}</span>
                          {p.is_guest && <span style={{ marginLeft: 6 }}><Badge tone="warn">tamu</Badge></span>}
                          <div className="card-sub mono">{p.student_code}</div>
                        </td>
                        <td className="cell-muted" data-label="Kelas">{p.class || '—'}</td>
                        <td data-label="Status">
                          <div style={{ display: 'flex', gap: 4, flexWrap: 'wrap' }}>
                            <Badge tone={p.status === 'in_progress' ? 'brand' : p.status === 'not_started' ? 'muted' : 'ok'}>
                              {p.status === 'in_progress' ? 'Mengerjakan' : p.status === 'not_started' ? 'Belum mulai' : 'Selesai'}
                            </Badge>
                            {p.offline && <Badge tone="danger">offline</Badge>}
                          </div>
                        </td>
                        <td className="num" data-label="Progres">{p.answered}/{p.total_questions}</td>
                        <td className="cell-muted" data-label="Terakhir aktif">{p.last_seen_at ? fmtDateTime(p.last_seen_at) : '—'}</td>
                        <td className="num" data-label="Pelanggaran">
                          {p.violation_count > 0
                            ? <Badge tone="danger">{p.violation_count}{p.cheating_status === 'flagged' ? ' · ditandai' : ''}</Badge>
                            : <span className="cell-muted">0</span>}
                        </td>
                      </tr>
                    ))}
                    {filtered.length === 0 && (
                      <tr><td colSpan={6}><EmptyState icon="students" title={parts.length ? 'Tidak ada peserta yang cocok' : 'Belum ada peserta'}>Ubah kata kunci atau filter.</EmptyState></td></tr>
                    )}
                  </tbody>
                )}
            </table>
          </div>
        </>
      )}
    </div>
  );
}
