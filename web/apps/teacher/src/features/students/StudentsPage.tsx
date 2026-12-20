import React, { useEffect, useMemo, useRef, useState } from 'react';
import { Link } from 'react-router-dom';
import { api, useApiQuery, useApiPage, apiDownload, getAccessToken, API_BASE, QueryError } from '@flowcbt/api-client';
import {
  Button, Modal, useToast, Badge, Input, SkeletonTableRows, PageHeader, EmptyState, Icon,
  DataTableToolbar, SortTh, type SortState,
} from '@flowcbt/ui';
import { statusLabel, statusTone } from '@flowcbt/shared';

// Manajemen siswa (FR-3.2/3.3/3.4): tabel padat, import 3 langkah, export, pindah kelas massal.
export default function StudentsPage() {
  const toast = useToast();
  // Server-side pagination + pencarian (Y2): q/class_id diproses di server via limit/offset.
  const PAGE_SIZE = 50;
  const [page, setPage] = useState(0);
  const [qInput, setQInput] = useState('');
  const [q, setQ] = useState('');
  useEffect(() => {
    const t = setTimeout(() => { setQ(qInput.trim()); setPage(0); }, 350);
    return () => clearTimeout(t);
  }, [qInput]);
  const [classFilter, setClassFilter] = useState('');
  const { data: pageData, refetch, error: errStudents, isLoading: lStudents } = useApiPage<any>(['students'], '/students', {
    guests: 1, q, class_id: classFilter, limit: PAGE_SIZE, offset: page * PAGE_SIZE,
  });
  const students = pageData?.items;
  const total = pageData?.total ?? 0;
  const totalPages = Math.max(1, Math.ceil(total / PAGE_SIZE));
  const { data: classes } = useApiQuery<any[]>(['classes'], '/classes');
  const [typeFilter, setTypeFilter] = useState('');
  const [importOpen, setImportOpen] = useState(false);
  const [preview, setPreview] = useState<any>(null);
  const [jobId, setJobId] = useState('');
  const fileRef = useRef<HTMLInputElement>(null);
  const [credModal, setCredModal] = useState<{ name: string; username: string; password: string } | null>(null);
  const [resetting, setResetting] = useState<Record<string, boolean>>({});
  const [selected, setSelected] = useState<string[]>([]);
  const [sort, setSort] = useState<SortState>({ col: 'name', dir: 'asc' });
  const [moveTarget, setMoveTarget] = useState('');

  const onSort = (col: string) => setSort((v) => ({ col, dir: v.col === col && v.dir === 'asc' ? 'desc' : 'asc' }));

  const list = useMemo(() => {
    // q & classFilter sudah difilter di server; di sini tinggal filter tipe + sort per halaman
    const arr = (students || []).filter((s) => {
      const okT = !typeFilter || (typeFilter === 'guest' ? s.is_guest : !s.is_guest);
      return okT;
    });
    arr.sort((a, b) => {
      const av = String(a[sort.col] ?? '').toLowerCase();
      const bv = String(b[sort.col] ?? '').toLowerCase();
      if (av < bv) return sort.dir === 'asc' ? -1 : 1;
      if (av > bv) return sort.dir === 'asc' ? 1 : -1;
      return 0;
    });
    return arr;
  }, [students, typeFilter, sort]);

  const allSelected = list.length > 0 && list.every((s) => selected.includes(s.id));
  const toggleAll = (checked: boolean) => setSelected(checked ? list.map((s) => s.id) : []);
  const toggleOne = (id: string, checked: boolean) => setSelected((v) => (checked ? [...v, id] : v.filter((x) => x !== id)));

  const doResetPassword = async (s: any) => {
    setResetting((v) => ({ ...v, [s.id]: true }));
    try {
      const r = await api<any>('POST', `/students/${s.id}/reset-password`, {});
      setCredModal({ name: s.name, username: r.username || s.username || '-', password: r.new_password || r.password || '-' });
      refetch();
    } catch (err: any) { toast(err.message || 'Gagal mereset password', 'danger'); }
    finally { setResetting((v) => ({ ...v, [s.id]: false })); }
  };

  const doMove = async () => {
    if (!moveTarget) return toast('Pilih kelas tujuan dulu', 'danger');
    try {
      const r = await api<any>('POST', '/students/move-class', { student_ids: selected, class_id: moveTarget });
      toast(`${r.moved} siswa dipindahkan`, 'ok');
      setSelected([]); setMoveTarget(''); refetch();
    } catch (err: any) { toast(err.message, 'danger'); }
  };

  const doPreview = async () => {
    const f = fileRef.current?.files?.[0];
    if (!f) return toast('Pilih file .xlsx/.csv dulu', 'danger');
    try {
      const fd = new FormData();
      fd.append('file', f);
      const token = getAccessToken();
      const res = await fetch(API_BASE + '/students/import/preview', { method: 'POST', headers: { Authorization: 'Bearer ' + token }, body: fd });
      const j = await res.json();
      if (!res.ok) throw new Error(j.error?.message || 'Gagal mempratinjau file');
      setPreview(j.data); setJobId(j.data.job_id);
    } catch (err: any) { toast(err.message, 'danger'); }
  };

  const doCommit = async () => {
    try {
      const r = await api<any>('POST', '/students/import/commit', { job_id: jobId });
      toast(`Import selesai: ${r.created} siswa dibuat`, 'ok');
      setImportOpen(false); setPreview(null); refetch();
    } catch (err: any) { toast(err.message, 'danger'); }
  };

  const [addOpen, setAddOpen] = useState(false);
  const [form, setForm] = useState({ name: '', gender: 'L', class_id: '', nis: '' });

  return (
    <div>
      <PageHeader
        title="Siswa"
        subtitle={`${(students || []).length} siswa terdaftar — termasuk peserta tamu.`}
        actions={<>
          <Button variant="ghost" onClick={() => apiDownload('/students/import/template', 'template-siswa.xlsx').catch((e) => toast(e.message, 'danger'))}><Icon name="download" /> Template</Button>
          <Button variant="ghost" onClick={() => setImportOpen(true)}><Icon name="upload" /> Import</Button>
          <Button variant="ghost" onClick={() => apiDownload('/students/export', 'siswa.xlsx').catch((e) => toast(e.message, 'danger'))}><Icon name="download" /> Export</Button>
          <Button onClick={() => setAddOpen(true)}><Icon name="plus" /> Siswa</Button>
        </>}
      />

      <DataTableToolbar>
        <Input placeholder="Cari nama, kode, atau NIS…" aria-label="Cari siswa" value={qInput} onChange={(e) => setQInput(e.target.value)} />
        <select className="input" aria-label="Filter kelas" value={classFilter} onChange={(e) => setClassFilter(e.target.value)}>
          <option value="">Semua kelas</option>
          {(classes || []).map((c) => <option key={c.id} value={c.id}>{c.name}</option>)}
        </select>
        <select className="input" aria-label="Filter tipe akun" value={typeFilter} onChange={(e) => setTypeFilter(e.target.value)}>
          <option value="">Semua tipe</option>
          <option value="account">Akun siswa</option>
          <option value="guest">Peserta tamu</option>
        </select>
        <span className="toolbar-spacer" />
        <span className="toolbar-meta">{total} siswa total</span>
      </DataTableToolbar>

      {selected.length > 0 && (
        <div className="batch-bar" style={{ marginBottom: 8 }}>
          <strong>{selected.length}</strong> siswa terpilih
          <select className="input" aria-label="Kelas tujuan" value={moveTarget} onChange={(e) => setMoveTarget(e.target.value)} style={{ minWidth: 160 }}>
            <option value="">Pindah ke kelas…</option>
            {(classes || []).map((c) => <option key={c.id} value={c.id}>{c.name}</option>)}
          </select>
          <Button variant="ghost" onClick={doMove} disabled={!moveTarget}><Icon name="chevron-right" /> Pindahkan</Button>
          <span className="toolbar-spacer" />
          <Button variant="ghost" onClick={() => setSelected([])}>Batal</Button>
        </div>
      )}

      {errStudents && <QueryError error={errStudents} onRetry={refetch} />}

      {!errStudents && (
        <div className="table-wrap">
          <table className="table">
            <thead>
              <tr>
                <th style={{ width: 36 }}>
                  <input type="checkbox" className="table-check" aria-label="Pilih semua siswa" checked={allSelected} onChange={(e) => toggleAll(e.target.checked)} />
                </th>
                <SortTh label="Nama" col="name" sort={sort} onSort={onSort} />
                <SortTh label="Kode" col="student_code" sort={sort} onSort={onSort} />
                <SortTh label="Kelas" col="class_name" sort={sort} onSort={onSort} />
                <th>JK</th>
                <SortTh label="Username" col="username" sort={sort} onSort={onSort} />
                <th>Status</th>
                <th style={{ textAlign: 'right' }}>Aksi</th>
              </tr>
            </thead>
            {lStudents
              ? <SkeletonTableRows cols={8} rows={6} />
              : (
                <tbody>
                  {list.map((s) => (
                    <tr key={s.id} className={selected.includes(s.id) ? 'selected' : undefined}>
                      <td className="td-check"><input type="checkbox" className="table-check" aria-label={`Pilih ${s.name}`} checked={selected.includes(s.id)} onChange={(e) => toggleOne(s.id, e.target.checked)} /></td>
                      <td className="card-title">
                        <Link to={`/students/${s.id}`} className="cell-strong">{s.name}</Link>
                        {s.is_guest && <span style={{ marginLeft: 6 }}><Badge tone="warn">tamu</Badge></span>}
                        {s.nis && <div className="card-sub mono">NIS {s.nis}</div>}
                      </td>
                      <td className="mono cell-muted" data-label="Kode">{s.student_code}</td>
                      <td data-label="Kelas">{s.class_name || <span className="cell-muted">—</span>}</td>
                      <td className="cell-muted" data-label="JK">{s.gender}</td>
                      <td className="mono cell-muted" data-label="Username">{s.username || '—'}</td>
                      <td data-label="Status"><Badge tone={statusTone(s.status)}>{statusLabel(s.status)}</Badge></td>
                      <td data-label="Aksi" style={{ textAlign: 'right' }}>
                        <Button variant="ghost" className="btn-sm" aria-label={`Reset password ${s.name}`} disabled={!!resetting[s.id]} onClick={() => doResetPassword(s)}>
                          {resetting[s.id] ? 'Memproses…' : 'Reset pw'}
                        </Button>
                      </td>
                    </tr>
                  ))}
                  {list.length === 0 && (
                    <tr>
                      <td colSpan={8}>
                        <EmptyState icon="students" title={q || classFilter || typeFilter ? 'Tidak ada siswa yang cocok' : 'Belum ada siswa'}>
                          {q || classFilter || typeFilter ? 'Ubah kata kunci atau filter.' : 'Tambahkan satu per satu, atau import dari file Excel.'}
                        </EmptyState>
                      </td>
                    </tr>
                  )}
                </tbody>
              )}
          </table>
        </div>
      )}

      {!errStudents && totalPages > 1 && (
        <div style={{ display: 'flex', alignItems: 'center', gap: 8, marginTop: 8, justifyContent: 'flex-end' }}>
          <span className="toolbar-meta">Hal. {page + 1} dari {totalPages} · {total} siswa</span>
          <Button variant="ghost" disabled={page === 0} onClick={() => setPage(page - 1)}><Icon name="chevron-left" /> Prev</Button>
          <Button variant="ghost" disabled={page + 1 >= totalPages} onClick={() => setPage(page + 1)}>Next <Icon name="chevron-right" /></Button>
        </div>
      )}

      <Modal open={importOpen} onClose={() => { setImportOpen(false); setPreview(null); }} title="Import siswa (3 langkah)">
        <div style={{ display: 'grid', gap: 10 }}>
          <div>
            <input ref={fileRef} type="file" accept=".xlsx,.csv" />
            <Button variant="ghost" onClick={doPreview} style={{ marginLeft: 8 }}>1. Preview & validasi</Button>
          </div>
          {preview && (
            <div>
              <Badge tone="ok">Valid: {preview.valid}</Badge> <Badge tone="danger">Error: {preview.invalid}</Badge>
              {preview.errors?.length > 0 && (
                <table className="table" style={{ marginTop: 8 }}>
                  <thead><tr><th>Baris</th><th>Alasan</th></tr></thead>
                  <tbody>{preview.errors.map((e: any) => <tr key={e.row}><td>{e.row}</td><td>{e.reason}</td></tr>)}</tbody>
                </table>
              )}
              <Button onClick={doCommit} style={{ marginTop: 8 }}>2. Konfirmasi & simpan ({preview.valid} baris)</Button>
            </div>
          )}
        </div>
      </Modal>

      <Modal open={addOpen} onClose={() => setAddOpen(false)} title="Tambah siswa">
        <div style={{ display: 'grid', gap: 14 }}>
          <label className="field"><span>Nama lengkap</span><Input value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} placeholder="cth. Ahmad Fauzi" /></label>
          <label className="field"><span>Jenis kelamin</span>
            <select className="input" value={form.gender} onChange={(e) => setForm({ ...form, gender: e.target.value })}>
              <option value="L">Laki-laki</option><option value="P">Perempuan</option>
            </select>
          </label>
          <label className="field"><span>Kelas</span>
            <select className="input" value={form.class_id} onChange={(e) => setForm({ ...form, class_id: e.target.value })}>
              <option value="">Pilih kelas…</option>
              {(classes || []).map((c) => <option key={c.id} value={c.id}>{c.name}</option>)}
            </select>
          </label>
          <label className="field"><span>NIS <em style={{ fontStyle: 'normal', color: 'var(--text-muted)' }}>(opsional)</em></span><Input value={form.nis} onChange={(e) => setForm({ ...form, nis: e.target.value })} /></label>
          <Button onClick={async () => {
            try {
              const r = await api<any>('POST', '/students', form);
              toast(`Siswa dibuat. Username: ${r.username}, password: ${r.password}`, 'ok');
              setAddOpen(false); refetch();
            } catch (err: any) { toast(err.message, 'danger'); }
          }}>Simpan</Button>
        </div>
      </Modal>

      <Modal open={!!credModal} onClose={() => setCredModal(null)} title={`Password baru — ${credModal?.name || ''}`}>
        {credModal && (
          <div style={{ display: 'grid', gap: 10 }}>
            <p style={{ margin: 0, fontSize: 14, color: 'var(--text-muted)' }}>Password lama tidak berlaku lagi. Berikan kredensial berikut ke siswa:</p>
            <div>
              <strong>Username</strong>
              <div className="card" style={{ padding: '8px 12px', userSelect: 'all' }}>{credModal.username}</div>
            </div>
            <div>
              <strong>Password baru</strong>
              <div className="card" style={{ padding: '8px 12px', userSelect: 'all' }}>{credModal.password}</div>
            </div>
            <p style={{ margin: 0, fontSize: 13, color: 'var(--warn)' }}>Password ini hanya ditampilkan sekali. Catat sebelum menutup dialog ini.</p>
            <Button onClick={() => {
              navigator.clipboard?.writeText(`Username: ${credModal.username}\nPassword: ${credModal.password}`).then(
                () => toast('Kredensial disalin', 'ok'),
                () => toast('Gagal menyalin — salin manual', 'danger'),
              );
            }}>Salin kredensial</Button>
          </div>
        )}
      </Modal>
    </div>
  );
}
