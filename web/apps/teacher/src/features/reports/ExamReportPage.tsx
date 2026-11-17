import React, { useMemo, useState } from 'react';
import { useParams } from 'react-router-dom';
import { useApiQuery, apiDownload, QueryError } from '@flowcbt/api-client';
import {
  Badge, Button, SkeletonCards, SkeletonTableRows, useToast, PageHeader, Icon,
  StatCard, Input, EmptyState, DataTableToolbar, SortTh, type SortState,
} from '@flowcbt/ui';
import { QUESTION_TYPE_LABEL, statusLabel, statusTone } from '@flowcbt/shared';

const fmt = (v: any) => (v == null ? '—' : Number(v).toFixed(2));

// Detail laporan ujian (FR-9.8/9.9): statistik + histogram + analisis butir + export.
export default function ExamReportPage() {
  const { id } = useParams();
  const toast = useToast();
  const { data: rep, error: errRep, refetch: refetchRep, isLoading: lRep } = useApiQuery<any>(['rep-' + id], `/reports/exams/${id}`);
  const { data: items, isLoading: lItems, error: errItems, refetch: refetchItems } = useApiQuery<any[]>(['items-' + id], `/reports/exams/${id}/item-analysis`);
  const { data: attempts, isLoading: lAtt, error: errAtt, refetch: refetchAtt } = useApiQuery<any>(['rep-att-' + id], `/reports/exams/${id}/attempts`);

  const [q, setQ] = useState('');
  const [classFilter, setClassFilter] = useState('');
  const [sort, setSort] = useState<SortState>({ col: 'name', dir: 'asc' });
  const onSort = (col: string) => setSort((v) => ({ col, dir: v.col === col && v.dir === 'asc' ? 'desc' : 'asc' }));

  const classOptions = useMemo(() => {
    const set = new Set<string>();
    (attempts?.attempts || []).forEach((a: any) => { if (a.class) set.add(a.class); });
    return Array.from(set).sort();
  }, [attempts]);

  const attList = useMemo(() => {
    const arr = (attempts?.attempts || []).filter((a: any) => {
      const okQ = !q || `${a.name} ${a.student_code || ''}`.toLowerCase().includes(q.toLowerCase());
      const okC = !classFilter || a.class === classFilter;
      return okQ && okC;
    });
    const pick = (a: any): string | number => {
      switch (sort.col) {
        case 'final_score': return a.final_score == null ? -1 : Number(a.final_score);
        case 'attempt_no': return Number(a.attempt_no || 0);
        case 'duration_s': return a.duration_s == null ? -1 : Number(a.duration_s);
        case 'status': return statusLabel(a.status).toLowerCase();
        default: return String(a[sort.col] || '').toLowerCase();
      }
    };
    arr.sort((a: any, b: any) => {
      const av = pick(a); const bv = pick(b);
      if (av < bv) return sort.dir === 'asc' ? -1 : 1;
      if (av > bv) return sort.dir === 'asc' ? 1 : -1;
      return 0;
    });
    return arr;
  }, [attempts, q, classFilter, sort]);

  if (errRep) return <div style={{ padding: 16 }}><QueryError error={errRep} onRetry={refetchRep} /></div>;

  const hist = (rep?.histogram || {}) as Record<string, number>;
  const histMax = Math.max(1, ...Object.values(hist).map((n) => Number(n) || 0));

  return (
    <div style={{ display: 'grid', gap: 12 }}>
      <div className="report-head">
        <PageHeader
          title={rep?.name || 'Rekap ujian'}
          subtitle={`${rep?.subject || '—'} · KKM ${rep?.passing_score ?? '—'}`}
          actions={<>
            <Button variant="ghost" onClick={() => apiDownload(`/reports/exams/${id}/export?format=xlsx`, 'rekap-ujian.xlsx').catch((e) => toast(e.message, 'danger'))}><Icon name="download" /> Excel</Button>
            <Button variant="ghost" onClick={() => apiDownload(`/reports/exams/${id}/export?format=csv`, 'rekap-ujian.csv').catch((e) => toast(e.message, 'danger'))}><Icon name="download" /> CSV</Button>
          </>}
        />
      </div>

      {lRep ? <SkeletonCards count={4} /> : (
        <div className="metric-grid">
          <StatCard label="Peserta dinilai" value={rep?.count ?? 0} hint={`${rep?.passed ?? 0} lulus · ${rep?.pass_rate ?? '—'}`} />
          <StatCard label="Rata-rata" value={fmt(rep?.avg)} hint="nilai akhir" />
          <StatCard label="Median" value={fmt(rep?.median)} hint={`maks ${fmt(rep?.max)} · min ${fmt(rep?.min)}`} />
          <StatCard label="Tingkat kelulusan" value={rep?.pass_rate ?? '—'} hint={`KKM ${rep?.passing_score ?? '—'}`} />
        </div>
      )}

      {!lRep && Object.keys(hist).length > 0 && (
        <div className="card">
          <div className="card-title" style={{ marginBottom: 10 }}>Distribusi nilai</div>
          <div className="histogram" role="img" aria-label="Histogram distribusi nilai">
            {Object.entries(hist).map(([range, count]) => (
              <div key={range} className="hist-col">
                <span className="hist-count mono">{count}</span>
                <span className="hist-bar" style={{ height: `${Math.max(4, (Number(count) / histMax) * 100)}%` }} title={`${range}: ${count} peserta`} />
                <span className="hist-label mono">{range.replace('-', '–')}</span>
              </div>
            ))}
          </div>
        </div>
      )}

      <div className="table-wrap">
        <div className="table-wrap-head">
          <span className="card-title">Analisis butir soal</span>
          <span className="toolbar-meta">{items?.length ?? 0} butir</span>
        </div>
        <table className="table table-stats">
          <thead><tr><th className="num">#</th><th>Tipe</th><th className="num">Poin</th><th className="num">Terjawab</th><th className="num">Benar</th><th className="num">% benar</th></tr></thead>
          {lItems
            ? <SkeletonTableRows cols={6} rows={5} />
            : (
              <tbody>
                {(items || []).map((it) => (
                  <tr key={it.question_id}>
                    <td className="num" data-label="Butir">{it.order_no}</td>
                    <td className="cell-muted" data-label="Tipe">{QUESTION_TYPE_LABEL[it.type as keyof typeof QUESTION_TYPE_LABEL] || it.type}</td>
                    <td className="num" data-label="Poin">{it.points}</td>
                    <td className="num" data-label="Terjawab">{it.answered}</td>
                    <td className="num" data-label="Benar">{it.correct}</td>
                    <td data-label="% benar">
                      <Badge tone={Number(it.pct_correct) >= 70 ? 'ok' : Number(it.pct_correct) >= 40 ? 'warn' : 'danger'}>
                        {it.pct_correct}%
                      </Badge>
                    </td>
                  </tr>
                ))}
                {errItems && <tr><td colSpan={6}><QueryError error={errItems} onRetry={refetchItems} /></td></tr>}
                {!errItems && (items || []).length === 0 && <tr><td colSpan={6}><EmptyState icon="report" title="Belum ada jawaban">Analisis muncul setelah peserta mengumpulkan ujian.</EmptyState></td></tr>}
              </tbody>
            )}
        </table>
      </div>

      <div>
        <DataTableToolbar>
          <Input value={q} onChange={(e) => setQ(e.target.value)} placeholder="Cari nama atau kode siswa…" aria-label="Cari peserta" />
          <select className="input" value={classFilter} onChange={(e) => setClassFilter(e.target.value)} aria-label="Filter kelas">
            <option value="">Semua kelas</option>
            {classOptions.map((c) => <option key={c} value={c}>{c}</option>)}
          </select>
          <span className="toolbar-spacer" />
          <span className="toolbar-meta">{attList.length} percobaan</span>
          {attempts?.score_policy && <Badge tone="muted">kebijakan {attempts.score_policy}</Badge>}
        </DataTableToolbar>

        {errAtt && <QueryError error={errAtt} onRetry={refetchAtt} />}

        {!errAtt && (
          <div className="table-wrap">
            <table className="table">
              <thead>
                <tr>
                  <SortTh label="Nama" col="name" sort={sort} onSort={onSort} />
                  <th>Kelas</th>
                  <SortTh label="Percobaan" col="attempt_no" sort={sort} onSort={onSort} className="num" />
                  <SortTh label="Nilai akhir" col="final_score" sort={sort} onSort={onSort} className="num" />
                  <th className="num">Penalti</th>
                  <SortTh label="Status" col="status" sort={sort} onSort={onSort} />
                  <SortTh label="Durasi" col="duration_s" sort={sort} onSort={onSort} className="num" />
                </tr>
              </thead>
              {lAtt
                ? <SkeletonTableRows cols={7} rows={5} />
                : (
                  <tbody>
                    {attList.map((a: any, i: number) => (
                      <tr key={a.attempt_id || i}>
                        <td className="card-title">
                          <span className="cell-strong">{a.name}</span>
                          {a.cheating_status === 'flagged' && <span style={{ marginLeft: 6 }}><Badge tone="danger">ditandai</Badge></span>}
                          <div className="card-sub mono">{a.student_code}</div>
                        </td>
                        <td className="cell-muted" data-label="Kelas">{a.class || '—'}</td>
                        <td className="num" data-label="Percobaan">#{a.attempt_no}</td>
                        <td className="num" data-label="Nilai akhir"><strong>{fmt(a.final_score)}</strong></td>
                        <td className="num" data-label="Penalti">{a.penalty_points || 0}</td>
                        <td data-label="Status"><Badge tone={statusTone(a.status)}>{statusLabel(a.status)}</Badge></td>
                        <td className="num cell-muted" data-label="Durasi">{a.duration_s != null ? `${a.duration_s} dtk` : '—'}</td>
                      </tr>
                    ))}
                    {attList.length === 0 && (
                      <tr><td colSpan={7}><EmptyState icon="students" title={q || classFilter ? 'Tidak ada peserta yang cocok' : 'Belum ada percobaan'}>Ubah kata kunci atau filter kelas.</EmptyState></td></tr>
                    )}
                  </tbody>
                )}
            </table>
          </div>
        )}
      </div>
    </div>
  );
}
