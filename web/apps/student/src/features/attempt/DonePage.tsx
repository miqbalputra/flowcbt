import React, { useEffect, useState } from 'react';
import { Link, useParams } from 'react-router-dom';
import { api } from '@flowcbt/api-client';
import { Button, Card, Badge, ConnectionBadge, Icon } from '@flowcbt/ui';
import { db } from '../offline/db';
import { drainOutbox } from '../offline/engine';

// Layar selesai (FR-6.5): status sinkron + nilai bila diizinkan; tetap menyinkron di background saat offline (AC-4).
export default function DonePage() {
  const { id } = useParams();
  const [online, setOnline] = useState(navigator.onLine);
  const [pending, setPending] = useState(0);
  const [result, setResult] = useState<any>(null);
  const [lastAckAt, setLastAckAt] = useState<string | null>(null);
  const [syncTick, setSyncTick] = useState(0);

  useEffect(() => {
    const sync = async () => {
      const events = await db.outbox.where('attemptId').equals(id!).toArray();
      setPending(events.length);
      if (navigator.onLine && events.length) {
        try {
          await drainOutbox(id!, {
            getAll: (a) => db.outbox.where('attemptId').equals(a).toArray(),
            put: async (e) => { await db.outbox.put({ ...e, attemptId: id } as any); },
            deleteMany: async (ids) => { await db.outbox.where('client_event_id').anyOf(ids).delete(); },
          }, async (attemptId, evs) => api('POST', `/attempts/${attemptId}/answers:sync`, { events: evs, submitted: true, submit_reason: 'offline_sync' }), setPending);
          // A-15: ACK server benar-benar diterima — baru tampilkan status "tersinkron".
          const left = await db.outbox.where('attemptId').equals(id!).count();
          if (left === 0) setLastAckAt(new Date().toLocaleTimeString('id-ID'));
        } catch { /* belum tersinkron; panel tetap menunggu */ }
      } else if (navigator.onLine) {
        // Tidak ada event pending (submit sudah terkirim di halaman review):
        // pastikan server memang sudah menerima pengumpulan sebelum menyatakan tersinkron.
        try {
          const att = await api<any>('GET', `/attempts/${id}`);
          if (att?.status && att.status !== 'in_progress') {
            setLastAckAt((prev) => prev ?? new Date().toLocaleTimeString('id-ID'));
          }
        } catch { /* abaikan; badge koneksi tetap jadi acuan */ }
      }
      try { setResult(await api('GET', `/attempts/${id}/result`)); } catch {}
    };
    void sync();
    const t = setInterval(sync, 5000);
    const on = () => { setOnline(true); void sync(); };
    window.addEventListener('online', on);
    return () => { clearInterval(t); window.removeEventListener('online', on); };
  }, [id, syncTick]);

  return (
    <div className="app-wrap done-shell">
      <Card className="done-card">
        <span className="done-mark" aria-hidden="true"><Icon name="check" /></span>
        <h1>Ujian selesai</h1>
        <p className="card-sub" style={{ margin: '4px 0 0' }}>Jawaban Anda sudah dikirim ke server.</p>
        <p style={{ margin: '12px 0 0' }}><ConnectionBadge online={online} pending={pending} /></p>

        {/* A-15: panel status sinkronisasi eksplisit */}
        <div className="done-panel" role="status" aria-live="polite">
          <div>
            {pending > 0
              ? `${pending} jawaban menunggu terkirim.`
              : lastAckAt
                ? `Semua jawaban tersinkron pukul ${lastAckAt}.`
                : 'Menunggu konfirmasi server…'}
          </div>
          <Button variant="ghost" className="btn-sm" onClick={() => setSyncTick((t) => t + 1)}>
            <Icon name="refresh" /> Sinkron sekarang
          </Button>
        </div>

        {pending > 0 && (
          <div className="banner banner-warn" style={{ width: '100%', textAlign: 'left' }}>
            Jawaban tersimpan di perangkat — menunggu internet untuk terkirim ({pending} kelompok data). Jangan hapus data browser.
          </div>
        )}

        {result?.score_visible ? (
          <div className="done-score">
            <span className="stat-label">Nilai Anda</span>
            <span className="done-score-value mono">{result.final_score}</span>
            <span className="card-sub">dari 100</span>
            <div style={{ display: 'flex', gap: 6, justifyContent: 'center', marginTop: 6, flexWrap: 'wrap' }}>
              {result.provisional && <Badge tone="warn">Sementara — menunggu penilaian uraian</Badge>}
              {result.passed != null && <Badge tone={result.passed ? 'ok' : 'danger'}>{result.passed ? 'Lulus' : 'Belum lulus'}</Badge>}
            </div>
          </div>
        ) : (
          <p className="card-sub" style={{ marginTop: 14 }}>Nilai akan diumumkan oleh guru.</p>
        )}

        <div style={{ display: 'flex', gap: 8, marginTop: 18, justifyContent: 'center', flexWrap: 'wrap' }}>
          <Link to="/exams"><Button>Kembali ke Ujian</Button></Link>
          <Link to="/history"><Button variant="ghost">Riwayat</Button></Link>
        </div>
      </Card>
    </div>
  );
}
