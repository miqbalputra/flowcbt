import React, { useMemo, useState } from 'react';
import { Link } from 'react-router-dom';
import { useApiQuery, QueryError } from '@flowcbt/api-client';
import {
  Badge, SkeletonTableRows, PageHeader, EmptyState, Button, Icon, Input,
  DataTableToolbar, SortTh, type SortState,
} from '@flowcbt/ui';
import { fmtDateTime, statusLabel, statusTone } from '@flowcbt/shared';

// Laporan historis (FR-9.6/9.7): daftar ujian + pencarian, filter, dan pengurutan.
export default function HistoryReportPage() {
  const [q, setQ] = useState('');
  const [status, setStatus] = useState('');
  const { data: rows, refetch, error, isLoading } = useApiQuery<any[]>(['hist', q], `/reports/history?q=${encodeURIComponent(q)}`);
  const [sort, setSort] = useState<SortState>({ col: 'close_at', dir: 'desc' });
  const onSort = (col: string) => setSort((v) => ({ col, dir: v.col === col && v.dir === 'asc' ? 'desc' : 'asc' }));

  const list = useMemo(() => {
    const arr = (rows || []).filter((e) => !status || e.status === status);
    const pick = (e: any): string | number => {
      switch (sort.col) {
        case 'attempts': return Number(e.attempts || 0);
        case 'avg_score': return e.avg_score == null ? -1 : Number(e.avg_score);
        case 'close_at': {
          const t = e.close_at || e.published_at;
          return t ? new Date(t).getTime() : 0;
        }
        case 'status': return String(statusLabel(e.status)).toLowerCase();
        default: return String(e[sort.col] || '').toLowerCase();
      }
    };
    arr.sort((a, b) => {
      const av = pick(a); const bv = pick(b);
      if (av < bv) return sort.dir === 'asc' ? -1 : 1;
      if (av > bv) return sort.dir === 'asc' ? 1 : -1;
      return 0;
    });
    return arr;
  }, [rows, status, sort]);

  const totalAttempts = list.reduce((n, e) => n + Number(e.attempts || 0), 0);
  const scored = list.filter((e) => e.avg_score != null);
  const overallAvg = scored.length
    ? scored.reduce((n, e) => n + Number(e.avg_score), 0) / scored.length
    : null;

  return (
    <div>
      <PageHeader title="Hasil & Rekap" subtitle="Riwayat ujian yang sudah atau sedang berlangsung." />

      <DataTableToolbar>
        <Input value={q} onChange={(e) => setQ(e.target.value)} placeholder="Cari nama, mapel, atau kode ujian…" aria-label="Cari ujian" />
        <select className="input" value={status} onChange={(e) => setStatus(e.target.value)} aria-label="Filter status">
          <option value="">Semua status</option>
          <option value="published">Terbit</option>
          <option value="closed">Ditutup</option>
          <option value="paused">Dijeda</option>
        </select>
        <span className="toolbar-spacer" />
        <span className="toolbar-meta">{list.length} ujian · {totalAttempts} percobaan</span>
        {overallAvg != null && <Badge tone="muted">rata-rata {overallAvg.toFixed(2)}</Badge>}
      </DataTableToolbar>

      {error && <QueryError error={error} onRetry={refetch} />}

      {!error && (
        <div className="table-wrap">
          <table className="table">
            <thead>
              <tr>
                <SortTh label="Ujian" col="name" sort={sort} onSort={onSort} />
                <SortTh label="Mapel" col="subject" sort={sort} onSort={onSort} />
                <th>Kode</th>
                <SortTh label="Status" col="status" sort={sort} onSort={onSort} />
                <SortTh label="Percobaan" col="attempts" sort={sort} onSort={onSort} className="num" />
                <SortTh label="Rata-rata" col="avg_score" sort={sort} onSort={onSort} className="num" />
                <SortTh label="Ditutup" col="close_at" sort={sort} onSort={onSort} />
                <th style={{ textAlign: 'right' }}>Aksi</th>
              </tr>
            </thead>
            {isLoading
              ? <SkeletonTableRows cols={8} rows={6} />
              : (
                <tbody>
                  {list.map((e) => (
                    <tr key={e.exam_id}>
                      <td className="card-title"><Link to={`/reports/exams/${e.exam_id}`} className="cell-strong">{e.name}</Link></td>
                      <td className="cell-muted" data-label="Mapel">{e.subject}</td>
                      <td className="mono" data-label="Kode">{e.exam_code}</td>
                      <td data-label="Status"><Badge tone={statusTone(e.status)}>{statusLabel(e.status)}</Badge></td>
                      <td className="num" data-label="Percobaan">{e.attempts}</td>
                      <td className="num" data-label="Rata-rata">{e.avg_score != null ? Number(e.avg_score).toFixed(2) : '—'}</td>
                      <td className="cell-muted" data-label="Ditutup">{e.close_at ? fmtDateTime(e.close_at) : '—'}</td>
                      <td style={{ textAlign: 'right' }} data-label="Aksi">
                        <Link to={`/reports/exams/${e.exam_id}`}>
                          <Button variant="ghost" className="btn-sm">Lihat detail <Icon name="chevron-right" /></Button>
                        </Link>
                      </td>
                    </tr>
                  ))}
                  {list.length === 0 && (
                    <tr>
                      <td colSpan={8}>
                        <EmptyState icon="trophy" title={q || status ? 'Tidak ada ujian yang cocok' : 'Belum ada laporan'}>
                          {q || status ? 'Ubah kata kunci atau filter status.' : 'Laporan muncul setelah siswa mulai mengerjakan ujian.'}
                        </EmptyState>
                      </td>
                    </tr>
                  )}
                </tbody>
              )}
          </table>
        </div>
      )}
    </div>
  );
}
