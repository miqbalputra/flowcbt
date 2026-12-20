import React, { useMemo, useState } from 'react';
import { api, useApiQuery, useApiMutation, QueryError } from '@flowcbt/api-client';
import {
  Button, Input, Modal, useToast, SkeletonTableRows, PageHeader, EmptyState, Icon,
  DataTableToolbar, SortTh, type SortState,
} from '@flowcbt/ui';

// CRUD kelas (FR-3.1).
export default function ClassesPage() {
  const toast = useToast();
  const { data: classes, refetch, error, isLoading } = useApiQuery<any[]>(['classes'], '/classes');
  const [open, setOpen] = useState(false);
  const [toArchive, setToArchive] = useState<any>(null);
  const [form, setForm] = useState({ name: '', academic_year: '2026/2027' });
  const [q, setQ] = useState('');
  const [sort, setSort] = useState<SortState>({ col: 'name', dir: 'asc' });
  const create = useApiMutation(async (f: any) => { await api('POST', '/classes', f); });

  const onSort = (col: string) => setSort((v) => ({ col, dir: v.col === col && v.dir === 'asc' ? 'desc' : 'asc' }));

  const list = useMemo(() => {
    const needle = q.trim().toLowerCase();
    const arr = (classes || []).filter((c) => !needle || c.name.toLowerCase().includes(needle) || (c.academic_year || '').toLowerCase().includes(needle));
    arr.sort((a, b) => {
      const pick = (c: any) => (sort.col === 'student_count' ? Number(c.student_count || 0) : String(c[sort.col] || '').toLowerCase());
      const av = pick(a); const bv = pick(b);
      if (av < bv) return sort.dir === 'asc' ? -1 : 1;
      if (av > bv) return sort.dir === 'asc' ? 1 : -1;
      return 0;
    });
    return arr;
  }, [classes, q, sort]);

  const totalStudents = list.reduce((n, c) => n + Number(c.student_count || 0), 0);

  const submit = async () => {
    try {
      await create.mutateAsync(form);
      toast('Kelas dibuat', 'ok');
      setOpen(false); setForm({ name: '', academic_year: '2026/2027' });
      refetch();
    } catch (err: any) { toast(err.message, 'danger'); }
  };

  return (
    <div>
      <PageHeader
        title="Kelas"
        subtitle="Kelompokkan siswa per kelas untuk penugasan ujian."
        actions={<Button onClick={() => setOpen(true)}><Icon name="plus" /> Kelas</Button>}
      />

      <DataTableToolbar>
        <Input placeholder="Cari kelas atau tahun ajaran…" aria-label="Cari kelas" value={q} onChange={(e) => setQ(e.target.value)} />
        <span className="toolbar-spacer" />
        <span className="toolbar-meta">{list.length} kelas · {totalStudents} siswa aktif</span>
      </DataTableToolbar>

      {error && <QueryError error={error} onRetry={refetch} />}

      {!error && (
        <div className="table-wrap">
          <table className="table">
            <thead>
              <tr>
                <SortTh label="Nama kelas" col="name" sort={sort} onSort={onSort} />
                <SortTh label="Tahun ajaran" col="academic_year" sort={sort} onSort={onSort} />
                <SortTh label="Siswa aktif" col="student_count" sort={sort} onSort={onSort} className="num" />
                <th>Dibuat</th>
                <th style={{ textAlign: 'right' }}>Aksi</th>
              </tr>
            </thead>
            {isLoading
              ? <SkeletonTableRows cols={5} rows={5} />
              : (
                <tbody>
                  {list.map((c) => (
                    <tr key={c.id}>
                      <td className="cell-strong card-title">{c.name}</td>
                      <td className="cell-muted mono" data-label="Tahun ajaran">{c.academic_year}</td>
                      <td className="num" data-label="Siswa">{c.student_count ?? 0}</td>
                      <td className="cell-muted" data-label="Dibuat">{c.created_at ? new Date(c.created_at).toLocaleDateString('id-ID') : '—'}</td>
                      <td style={{ textAlign: 'right' }} data-label="Aksi">
                        <Button variant="ghost" className="btn-sm" aria-label={`Arsipkan kelas ${c.name}`} onClick={() => setToArchive(c)}>Arsipkan</Button>
                      </td>
                    </tr>
                  ))}
                  {list.length === 0 && (
                    <tr><td colSpan={5}><EmptyState icon="classes" title={q ? 'Kelas tidak ditemukan' : 'Belum ada kelas'}>{q ? 'Ubah kata kunci pencarian.' : 'Buat kelas pertama, lalu isi dengan siswa.'}</EmptyState></td></tr>
                  )}
                </tbody>
              )}
          </table>
        </div>
      )}

      <Modal open={open} onClose={() => setOpen(false)} title="Kelas baru">
        <div style={{ display: 'grid', gap: 14 }}>
          <label className="field"><span>Nama kelas</span><Input value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} placeholder="cth. IX A" /></label>
          <label className="field"><span>Tahun ajaran</span><Input value={form.academic_year} onChange={(e) => setForm({ ...form, academic_year: e.target.value })} placeholder="2026/2027" /></label>
          <Button onClick={submit} disabled={create.isPending}>{create.isPending ? 'Menyimpan…' : 'Simpan'}</Button>
        </div>
      </Modal>
      {toArchive && (
        <Modal open onClose={() => setToArchive(null)} title="Arsipkan kelas">
          <p>Kelas <strong>{toArchive.name}</strong> akan diarsipkan.</p>
          <div style={{ display: 'flex', gap: 8, justifyContent: 'flex-end', marginTop: 14 }}>
            <Button variant="ghost" onClick={() => setToArchive(null)}>Batal</Button>
            <Button variant="danger" onClick={async () => {
              const c = toArchive; setToArchive(null);
              try { await api('DELETE', `/classes/${c.id}`); toast(`Kelas ${c.name} diarsipkan`, 'ok'); refetch(); }
              catch (err: any) { toast(err.message, 'danger'); }
            }}>Ya, arsipkan</Button>
          </div>
        </Modal>
      )}
    </div>
  );
}
