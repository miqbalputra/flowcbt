import React, { useState } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { api, setAccessToken, setRefreshToken } from '@flowcbt/api-client';
import { Button, Input, useToast, Icon, AuthLayout } from '@flowcbt/ui';

export default function LoginPage() {
  const nav = useNavigate();
  const toast = useToast();
  const [form, setForm] = useState({ email: '', password: '' });
  const [busy, setBusy] = useState(false);
  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    setBusy(true);
    try {
      const r = await api<any>('POST', '/auth/login', form, { token: false });
      setAccessToken(r.tokens.access_token);
      setRefreshToken(r.tokens.refresh_token);
      nav('/dashboard');
    } catch (err: any) {
      toast(err.message || 'Login gagal. Periksa email dan password Anda.', 'danger');
    } finally { setBusy(false); }
  };
  return (
    <AuthLayout
      title="Selamat datang kembali"
      subtitle="Masuk untuk mengelola soal, ujian, dan nilai sekolah Anda."
      asideTitle="Ujian sekolah yang rapi dari awal sampai nilai."
      asidePoints={[
        'Bank soal, penugasan, dan pelaksanaan dalam satu alur.',
        'Pantau peserta live dengan pencatatan pelanggaran.',
        'Laporan instan siap diekspor ke Excel dan CSV.',
      ]}
      asideFoot="FlowCBT · Ruang guru & admin"
      footer={<>Belum punya akun? <Link to="/register">Daftarkan sekolah Anda</Link></>}
    >
        <form onSubmit={submit} style={{ display: 'grid', gap: 14 }}>
          <label className="field">
            <span>Email</span>
            <Input required type="email" autoComplete="email" placeholder="nama@sekolah.sch.id"
              value={form.email} onChange={(e) => setForm({ ...form, email: e.target.value })} />
          </label>
          <label className="field">
            <span>Password</span>
            <Input required type="password" autoComplete="current-password" placeholder="Password Anda"
              value={form.password} onChange={(e) => setForm({ ...form, password: e.target.value })} />
          </label>
          <Button type="submit" disabled={busy}>
            {busy ? <Icon name="clock" /> : <Icon name="key" />}
            {busy ? 'Memproses…' : 'Masuk'}
          </Button>
        </form>
    </AuthLayout>
  );
}
