import React, { useState } from 'react';
import { Link, useNavigate, useParams } from 'react-router-dom';
import { api, useApiQuery } from '@flowcbt/api-client';
import { Button, Input, Card, useToast, Badge, Icon, ThemeToggle } from '@flowcbt/ui';
import { db } from '../offline/db';
import { fmtDateTime } from '@flowcbt/shared';

// Alur mulai ujian (FR-6.2): token → tata tertib → mulai; paket soal di-cache ke IndexedDB (FR-7.2).
export default function StartPage() {
  const { id } = useParams();
  const nav = useNavigate();
  const toast = useToast();
  const [token, setToken] = useState('');
  const [agreed, setAgreed] = useState(false);
  const [busy, setBusy] = useState(false);
  const { data: exams, isLoading: lExams } = useApiQuery<any[]>(['my-exams'], '/me/exams');
  const exam = (exams || []).find((e) => e.exam_id === id);

  const start = async () => {
    setBusy(true);
    try {
      const packet = await api<any>('POST', `/exams/${id}/start`, { token: token.toUpperCase() });
      // simpan paket soal ke IndexedDB sebelum mulai (FR-7.2) — ujian baru jalan setelah tersimpan penuh
      const startedPerf = performance.now();
      await db.attempts.put({
        attemptId: packet.attempt_id,
        examId: id!,
        packet,
        startedPerf,
        serverNowIso: packet.server_now,
        deadlineIso: packet.deadline_at,
        submittedLocal: false,
        status: 'in_progress',
      });
      await db.questions.bulkPut(packet.questions.map((q: any) => ({ attemptId: packet.attempt_id, question: q })));
      toast('Ujian dimulai. Soal sudah tersimpan di perangkat.', 'ok');
      nav(`/attempt/${packet.attempt_id}`);
    } catch (err: any) {
      toast(err.message || 'Gagal memulai ujian', 'danger');
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="start-shell">
      <div className="st-head">
        <Link to="/exams" className="btn btn-ghost btn-sm" aria-label="Kembali ke daftar ujian"><Icon name="chevron-left" /></Link>
        <span style={{ fontWeight: 650, fontSize: 13.5 }}>Mulai ujian</span>
        <span style={{ marginLeft: 'auto' }}><ThemeToggle /></span>
      </div>

      <div className="start-grid">
      <div className="start-hero">
        <Badge tone={exam?.state === 'open' ? 'ok' : 'muted'}>
          <Icon name="calendar" size={12} />
          {exam?.state === 'open' ? 'Sesi dibuka' : 'Persiapan'}
        </Badge>
        <h1>{exam?.name || (lExams ? 'Memuat ujian…' : 'Mulai Ujian')}</h1>
        {exam && (
          <p className="card-sub">
            {exam.subject} · kode <span className="mono">{exam.exam_code}</span>
          </p>
        )}
        {exam && (
          <dl className="start-facts">
            <div><dt>Mata pelajaran</dt><dd>{exam.subject}</dd></div>
            <div><dt>Durasi</dt><dd className="mono">{exam.duration_minutes} menit</dd></div>
            <div><dt>Jadwal</dt><dd className="mono">{fmtDateTime(exam.open_at)} – {fmtDateTime(exam.close_at)}</dd></div>
            <div><dt>Kesempatan</dt><dd>{exam.max_attempts ?? 1}× percobaan</dd></div>
          </dl>
        )}
        <div className="start-note">
          <Icon name="shield" size={16} />
          <div>
            <strong>Soal diunduh ke perangkat</strong>
            <p>Setelah dimulai, soal tersimpan lokal dan jawaban tersinkron otomatis. Jangan menutup browser sebelum status ujian terkirim.</p>
          </div>
        </div>
      </div>

      <Card aria-busy={lExams || undefined} className="start-card">
        <label className="field">
          <span>Token ujian dari pengawas</span>
          <Input
            value={token}
            onChange={(e) => setToken(e.target.value.toUpperCase())}
            placeholder="10 KARAKTER"
            maxLength={12}
            autoComplete="off"
            autoCapitalize="characters"
            aria-describedby="token-hint"
            style={{ letterSpacing: '0.25em', fontWeight: 650, textAlign: 'center', fontSize: 18, minHeight: 52, fontFamily: 'var(--font-mono)' }}
          />
          <span id="token-hint" className="card-sub" style={{ fontSize: 11.5 }}>Token berlaku untuk satu sesi dan tidak boleh dibagikan.</span>
        </label>

        <div className="rules-box">
          <strong>Tata tertib ujian</strong>
          <ul>
            <li>Kerjakan sendiri; jangan berpindah aplikasi atau tab — tercatat sebagai pelanggaran.</li>
            <li>Jika koneksi terputus, jawaban tetap tersimpan dan terkirim otomatis saat online kembali.</li>
            <li>Jangan menutup atau menghapus data browser sebelum status <strong>Terkirim</strong>.</li>
            <li>Waktu dihitung dari server saat Anda menekan Mulai.</li>
          </ul>
          <label className="check">
            <input type="checkbox" checked={agreed} onChange={(e) => setAgreed(e.target.checked)} />
            <span>Saya membaca dan menyetujui tata tertib di atas</span>
          </label>
        </div>

        <Button style={{ width: '100%', marginTop: 14 }} onClick={start} disabled={busy || lExams || !exam || !token || !agreed}>
          <Icon name={busy ? 'clock' : 'play'} />
          {busy ? 'Mengunduh soal…' : 'Mulai Ujian'}
        </Button>
      </Card>
      </div>
    </div>
  );
}
