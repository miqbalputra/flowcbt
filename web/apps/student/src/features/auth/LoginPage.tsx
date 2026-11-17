import React, { useState } from 'react';
import { useNavigate, Link } from 'react-router-dom';
import { api, setAccessToken, setRefreshToken } from '@flowcbt/api-client';
import { Button, Input, useToast, Icon, AuthLayout } from '@flowcbt/ui';

export default function LoginPage() {
  const nav = useNavigate();
  const toast = useToast();
  const [form, setForm] = useState({ tenant_code: '', username: '', password: '' });
  const [busy, setBusy] = useState(false);

  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    setBusy(true);
    try {
      const r = await api<any>('POST', '/student/auth/login', form, { token: false });
      setAccessToken(r.tokens.access_token);
      setRefreshToken(r.tokens.refresh_token);
      try {
        if (r.student?.name) localStorage.setItem('flowcbt-student-name', r.student.name);
        localStorage.setItem('flowcbt-tenant-code', form.tenant_code);
      } catch { /* localStorage tidak tersedia */ }
      nav('/exams');
    } catch (err: any) {
      toast(err.message || 'Login gagal. Periksa kode sekolah, username, dan password Anda.', 'danger');
    } finally {
      setBusy(false);
    }
  };

  return (
    <AuthLayout
      title="Masuk untuk mengerjakan ujian"
      subtitle="Gunakan akun yang diberikan sekolah Anda."
      asideTitle="Fokus mengerjakan, sisanya kami urus."
      asidePoints={[
        'Timer berjalan dari server, adil untuk semua peserta.',
        'Jawaban tersimpan otomatis di perangkat dan tersinkron saat online.',
        'Soal tampil nyaman dengan pengaturan ukuran teks dan mode gelap.',
      ]}
      asideFoot="FlowCBT · Ujian siswa"
      footer={<>Tidak punya akun? <Link to="/guest">Masuk dengan kode ujian</Link></>}
    >
        <form onSubmit={submit} style={{ display: 'grid', gap: 14 }}>
          <label className="field">
            <span>Kode sekolah</span>
            <Input required value={form.tenant_code} onChange={(e) => setForm({ ...form, tenant_code: e.target.value.toUpperCase() })} placeholder="cth. 7HERWX" />
          </label>
          <label className="field">
            <span>Username</span>
            <Input required autoComplete="username" value={form.username} onChange={(e) => setForm({ ...form, username: e.target.value })} />
          </label>
          <label className="field">
            <span>Password</span>
            <Input required type="password" autoComplete="current-password" value={form.password} onChange={(e) => setForm({ ...form, password: e.target.value })} />
          </label>
          <Button type="submit" disabled={busy}>
            {busy ? <Icon name="clock" /> : <Icon name="play" />}
            {busy ? 'Memproses…' : 'Masuk'}
          </Button>
        </form>
    </AuthLayout>
  );
}
