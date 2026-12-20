import React, { useState } from 'react';
import { api, useApiQuery } from '@flowcbt/api-client';
import { Card, ThemeToggle, SkeletonList, PageHeader, Icon, Button, Input, Modal, useToast, Badge } from '@flowcbt/ui';

// Pengaturan: profil, tema (FR-11.1), info tenant + kelola guru (khusus owner).
export default function SettingsPage() {
  const { data: me, isLoading } = useApiQuery<any>(['me'], '/auth/me');
  const roleLabel: Record<string, string> = { admin: 'Admin sekolah', owner: 'Admin sekolah', guru: 'Guru', teacher: 'Guru' };
  const isOwner = me?.role === 'owner';
  return (
    <div style={{ maxWidth: 720, display: 'grid', gap: 14 }}>
      <PageHeader title="Pengaturan" subtitle="Profil akun, preferensi tampilan, dan pengelolaan guru." />
      <Card>
        <div className="card-title" style={{ marginBottom: 10 }}>Profil</div>
        {isLoading ? (
          <SkeletonList rows={4} gap={10} />
        ) : me ? (
          <div style={{ display: 'grid', gap: 12 }}>
            <label className="field">
              <span className="field-label">Nama</span>
              <input className="input" value={me.name} readOnly />
            </label>
            <label className="field">
              <span className="field-label">Email</span>
              <input className="input" value={me.email} readOnly />
            </label>
            <div style={{ display: 'grid', gap: 12, gridTemplateColumns: 'repeat(auto-fit, minmax(160px, 1fr))' }}>
              <label className="field">
                <span className="field-label">Peran</span>
                <input className="input" value={roleLabel[me.role] || me.role} readOnly />
              </label>
              <label className="field">
                <span className="field-label">Sekolah / lembaga</span>
                <input className="input" value={me.tenant?.name || '-'} readOnly />
              </label>
            </div>
            <div style={{ fontSize: 13, color: 'var(--text-muted)', display: 'flex', gap: 6, alignItems: 'center' }}>
              <Icon name="info" size={14} /> Kode lembaga: <strong>{me.tenant?.code}</strong> — dibutuhkan siswa saat login tanpa akun.
            </div>
          </div>
        ) : (
          <div style={{ color: 'var(--text-muted)' }}>Gagal memuat profil.</div>
        )}
      </Card>
      <Card>
        <div className="card-title" style={{ marginBottom: 10 }}>Tampilan</div>
        <div style={{ display: 'flex', gap: 12, alignItems: 'center' }}>
          <ThemeToggle />
          <span style={{ color: 'var(--text-muted)', fontSize: 14 }}>Terang · Gelap · Ikuti sistem</span>
        </div>
      </Card>
      {isOwner && <TeachersCard />}
    </div>
  );
}

// Kelola guru (owner-only): undang guru, atur kelas yang bisa diakses, nonaktifkan akun.
// Server menegakkan scope: guru hanya melihat/mengubah kelas pada penugasannya.
function TeachersCard() {
  const toast = useToast();
  const { data: teachers, refetch, isLoading } = useApiQuery<any[]>(['teachers'], '/teachers');
  const { data: classes } = useApiQuery<any[]>(['classes'], '/classes');
  const [inviteOpen, setInviteOpen] = useState(false);
  const [inviteEmail, setInviteEmail] = useState('');
  const [inviteClasses, setInviteClasses] = useState<string[]>([]);
  const [busy, setBusy] = useState(false);
  const [editFor, setEditFor] = useState<any | null>(null);
  const [editClasses, setEditClasses] = useState<string[]>([]);

  const toggle = (list: string[], setList: (v: string[]) => void, id: string) =>
    setList(list.includes(id) ? list.filter((x) => x !== id) : [...list, id]);

  const doInvite = async () => {
    if (busy) return;
    setBusy(true);
    try {
      await api('POST', '/teachers/invite', { email: inviteEmail.trim(), role: 'teacher', class_ids: inviteClasses });
      toast('Undangan terkirim ke ' + inviteEmail.trim(), 'ok');
      setInviteOpen(false); setInviteEmail(''); setInviteClasses([]);
      refetch();
    } catch (err: any) { toast(err.message, 'danger'); } finally { setBusy(false); }
  };

  const doSaveClasses = async () => {
    if (!editFor || busy) return;
    setBusy(true);
    try {
      await api('PUT', `/teachers/${editFor.id}/classes`, { class_ids: editClasses });
      toast(`Kelas ${editFor.name} diperbarui`, 'ok');
      setEditFor(null);
      refetch();
    } catch (err: any) { toast(err.message, 'danger'); } finally { setBusy(false); }
  };

  const doDisable = async (u: any) => {
    if (busy) return;
    setBusy(true);
    try {
      await api('POST', `/teachers/${u.id}/disable`, {});
      toast(`${u.name} dinonaktifkan`, 'ok');
      refetch();
    } catch (err: any) { toast(err.message, 'danger'); } finally { setBusy(false); }
  };

  return (
    <Card>
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
        <div>
          <div className="card-title">Guru</div>
          <div style={{ fontSize: 13, color: 'var(--text-muted)' }}>
            Guru hanya mengakses kelas yang ditugaskan. Penugasan berlaku segera setelah diubah.
          </div>
        </div>
        <Button onClick={() => setInviteOpen(true)}><Icon name="plus" /> Undang guru</Button>
      </div>
      {isLoading && <SkeletonList rows={3} gap={10} />}
      {!isLoading && (teachers || []).map((u) => (
        <div key={u.id} style={{ display: 'flex', alignItems: 'center', gap: 10, padding: '10px 0', borderTop: '1px solid var(--muted)', flexWrap: 'wrap' }}>
          <div style={{ flex: 1, minWidth: 180 }}>
            <strong>{u.name}</strong> <Badge tone={u.role === 'owner' ? 'brand' : 'muted'}>{u.role === 'owner' ? 'Admin' : 'Guru'}</Badge>{' '}
            <Badge tone={u.status === 'active' ? 'ok' : 'danger'}>{u.status}</Badge>
            <div style={{ fontSize: 12, color: 'var(--text-muted)' }}>{u.email}</div>
            <div style={{ fontSize: 12, color: 'var(--text-muted)' }}>Kelas: {(u.classes || []).join(', ') || '—'}</div>
          </div>
          {u.role === 'teacher' && (
            <>
              <Button variant="ghost" onClick={() => { setEditFor(u); setEditClasses((classes || []).filter((c) => (u.classes || []).includes(c.name)).map((c) => c.id)); }}>Atur kelas</Button>
              <Button variant="danger" disabled={busy} onClick={() => doDisable(u)}>Nonaktifkan</Button>
            </>
          )}
        </div>
      ))}

      <Modal open={inviteOpen} onClose={() => setInviteOpen(false)} title="Undang guru">
        <div style={{ display: 'grid', gap: 12 }}>
          <label className="field">
            <span>Email guru</span>
            <Input type="email" required value={inviteEmail} onChange={(e) => setInviteEmail(e.target.value)} placeholder="guru@sekolah.sch.id" />
          </label>
          <div>
            <div style={{ fontSize: 12.5, fontWeight: 550, color: 'var(--text-muted)', marginBottom: 6 }}>Kelas yang bisa diakses</div>
            <div style={{ display: 'grid', gap: 6, maxHeight: 220, overflow: 'auto' }}>
              {(classes || []).map((c) => (
                <label key={c.id} style={{ display: 'flex', gap: 8, alignItems: 'center', fontSize: 13.5 }}>
                  <input type="checkbox" className="table-check" checked={inviteClasses.includes(c.id)} onChange={() => toggle(inviteClasses, setInviteClasses, c.id)} />
                  {c.name}
                </label>
              ))}
              {(classes || []).length === 0 && <div style={{ color: 'var(--text-muted)', fontSize: 13 }}>Belum ada kelas — buat kelas lebih dulu.</div>}
            </div>
          </div>
          <div style={{ display: 'flex', gap: 8, justifyContent: 'flex-end' }}>
            <Button variant="ghost" onClick={() => setInviteOpen(false)}>Batal</Button>
            <Button disabled={busy || !inviteEmail.trim()} onClick={doInvite}>{busy ? 'Mengirim…' : 'Kirim undangan'}</Button>
          </div>
        </div>
      </Modal>

      <Modal open={!!editFor} onClose={() => setEditFor(null)} title={`Atur kelas — ${editFor?.name || ''}`}>
        <div style={{ display: 'grid', gap: 6, maxHeight: 260, overflow: 'auto' }}>
          {(classes || []).map((c) => (
            <label key={c.id} style={{ display: 'flex', gap: 8, alignItems: 'center', fontSize: 13.5 }}>
              <input type="checkbox" className="table-check" checked={editClasses.includes(c.id)} onChange={() => toggle(editClasses, setEditClasses, c.id)} />
              {c.name}
            </label>
          ))}
        </div>
        <div style={{ display: 'flex', gap: 8, justifyContent: 'flex-end', marginTop: 14 }}>
          <Button variant="ghost" onClick={() => setEditFor(null)}>Batal</Button>
          <Button disabled={busy} onClick={doSaveClasses}>{busy ? 'Menyimpan…' : 'Simpan'}</Button>
        </div>
      </Modal>
    </Card>
  );
}
