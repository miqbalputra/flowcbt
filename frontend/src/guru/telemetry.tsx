// Dashboard ringkas telemetri produk/performa tanpa PII (EF-07).
import { useQuery } from '@tanstack/react-query'
import { api } from '@/lib/api'
import { Callout, EmptyState, ErrorBox, PageHeader, Panel, SkeletonRows, StatCard } from './ui'
import { asDict, asList, fmtDateTime, unwrap } from './types'
import { IconAlertCircle, IconChart2, IconCheck, IconClock, IconShield, IconTrendUp } from '@/components/icons'

type FunnelRow = { event: string; outcome: string; count: number }
type VitalsRow = { event: string; p75: number | null; count: number }

const EVENT_LABELS: Record<string, string> = {
  'funnel.dashboard_view': 'Dashboard dibuka',
  'funnel.student_import_started': 'Impor siswa dimulai',
  'funnel.student_import_completed': 'Impor siswa selesai',
  'funnel.question_set_created': 'Paket soal dibuat',
  'funnel.exam_published': 'Ujian diterbitkan',
  'funnel.student_exam_started': 'Siswa mulai ujian',
  'funnel.answer_saved_ack': 'Jawaban diterima server',
  'funnel.submit_completed': 'Ujian dikirim',
  'funnel.score_released_view': 'Nilai dilihat siswa',
  'sync.batch_sent': 'Batch jawaban terkirim',
  'sync.retry': 'Percobaan kirim ulang',
  'sync.dead_letter': 'Jawaban gagal terkirim',
}

export default function TelemetryPage() {
  const q = useQuery({
    queryKey: ['telemetry', 'summary'],
    queryFn: async () => unwrap(await api('/telemetry/summary')),
    staleTime: 60_000,
  })
  const funnelRows = asList(q.data?.funnel) as unknown as FunnelRow[]
  const vitalsRows = asList(q.data?.web_vitals) as unknown as VitalsRow[]
  const windowDays = Number(q.data?.window_days ?? 30)

  const byEvent = new Map<string, { ok: number; error: number; cancelled: number; total: number }>()
  for (const row of funnelRows) {
    const cur = byEvent.get(row.event) ?? { ok: 0, error: 0, cancelled: 0, total: 0 }
    const n = Number(row.count ?? 0)
    if (row.outcome === 'error') cur.error += n
    else if (row.outcome === 'cancelled') cur.cancelled += n
    else cur.ok += n
    cur.total += n
    byEvent.set(row.event, cur)
  }
  const funnel = [...byEvent.entries()]
    .filter(([event]) => event.startsWith('funnel.'))
    .sort((a, b) => a[0].localeCompare(b[0]))
  const syncRows = [...byEvent.entries()]
    .filter(([event]) => event.startsWith('sync.'))
    .sort((a, b) => a[0].localeCompare(b[0]))
  const totalEvents = funnelRows.reduce((sum, row) => sum + Number(row.count ?? 0), 0)
  const totalErrors = funnelRows.filter(row => row.outcome === 'error').reduce((sum, row) => sum + Number(row.count ?? 0), 0)
  const errorRate = totalEvents > 0 ? (totalErrors / totalEvents) * 100 : 0

  const vitals = new Map<string, VitalsRow>()
  for (const row of vitalsRows) vitals.set(row.event, row)
  const lcp = vitals.get('web_vital.lcp')?.p75
  const inp = vitals.get('web_vital.inp')?.p75
  const cls = vitals.get('web_vital.cls')?.p75

  return (
    <div className="space-y-4">
      <PageHeader
        eyebrow="Analitik · Privasi"
        title="Telemetri Produk"
        desc={`Ringkasan ${windowDays} hari terakhir — tanpa nama, jawaban, token, atau isi soal.`}
        icon={<IconTrendUp size={18} />}
      />

      <Callout tone="info" title="Privasi terlindungi" icon={<IconShield size={16} />}>
        Identitas pengguna disamarkan memakai ID semu (HMAC) dan event disimpan maksimal 90 hari.
        Telemetri hanya aktif pada build produksi; nonaktifkan dengan mengatur
        <code className="mono mx-1">localStorage['flowcbt.telemetry.optout']='1'</code>.
      </Callout>

      {q.isLoading ? (
        <Panel title="Ringkasan telemetri"><SkeletonRows rows={5} cols={4} /></Panel>
      ) : q.isError ? (
        <Panel title="Ringkasan telemetri">
          <ErrorBox error={q.error} onRetry={() => void q.refetch()} />
        </Panel>
      ) : (
        <>
          <div className="grid grid-cols-2 gap-2.5 sm:gap-3 lg:grid-cols-4">
            <StatCard label="Total event" value={String(totalEvents)} hint={`${windowDays} hari`} tone="primary" icon={<IconChart2 size={14} />} />
            <StatCard
              label="Tingkat error"
              value={`${errorRate.toFixed(1)}%`}
              hint={`${totalErrors} event error`}
              tone={errorRate > 1 ? 'warn' : 'success'}
              icon={<IconAlertCircle size={14} />}
            />
            <StatCard
              label="LCP p75"
              value={lcp !== undefined && lcp !== null ? `${Math.round(Number(lcp))} ms` : '—'}
              hint="target ≤ 2.500 ms"
              tone={lcp !== undefined && lcp !== null && Number(lcp) > 2500 ? 'warn' : 'success'}
              icon={<IconClock size={14} />}
            />
            <StatCard
              label="INP p75"
              value={inp !== undefined && inp !== null ? `${Math.round(Number(inp))} ms` : '—'}
              hint="target ≤ 200 ms"
              tone={inp !== undefined && inp !== null && Number(inp) > 200 ? 'warn' : 'success'}
              icon={<IconClock size={14} />}
            />
          </div>

          <div className="grid grid-cols-1 gap-4 lg:grid-cols-[minmax(0,1.4fr)_minmax(0,1fr)]">
            <Panel title="Funnel tugas" icon={<IconChart2 size={15} />} flush>
              {funnel.length === 0 ? (
                <EmptyState icon={<IconChart2 size={20} />} title="Belum ada event funnel">
                  Data akan muncul setelah pengguna memakai aplikasi pada build produksi.
                </EmptyState>
              ) : (
                <div className="table-scroll">
                  <table className="table-base responsive-table">
                    <thead>
                      <tr>
                        <th scope="col">Langkah</th>
                        <th scope="col" className="num">Total</th>
                        <th scope="col" className="num">Berhasil</th>
                        <th scope="col" className="num">Error</th>
                      </tr>
                    </thead>
                    <tbody>
                      {funnel.map(([event, counts]) => (
                        <tr key={event}>
                          <td data-th="Langkah">
                            <div className="font-semibold">{EVENT_LABELS[event] ?? event}</div>
                            <div className="mono text-[11px] text-muted">{event}</div>
                          </td>
                          <td data-th="Total" className="num font-semibold">{counts.total}</td>
                          <td data-th="Berhasil" className="num text-success">{counts.ok}</td>
                          <td data-th="Error" className={`num ${counts.error > 0 ? 'font-semibold text-danger' : 'text-muted'}`}>{counts.error}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
            </Panel>

            <div className="space-y-4">
              <Panel title="Web Vitals (p75)" icon={<IconClock size={15} />}>
                {vitalsRows.length === 0 ? (
                  <p className="text-sm text-muted">Belum ada sampel Web Vitals. Dikumpulkan dari pengguna nyata pada build produksi (sampling 50%).</p>
                ) : (
                  <ul className="space-y-2 text-sm">
                    <li className="flex items-center justify-between gap-2">
                      <span className="text-muted">LCP (Largest Contentful Paint)</span>
                      <span className="mono font-semibold">{lcp !== undefined && lcp !== null ? `${Math.round(Number(lcp))} ms` : '—'}</span>
                    </li>
                    <li className="flex items-center justify-between gap-2">
                      <span className="text-muted">INP (Interaction to Next Paint)</span>
                      <span className="mono font-semibold">{inp !== undefined && inp !== null ? `${Math.round(Number(inp))} ms` : '—'}</span>
                    </li>
                    <li className="flex items-center justify-between gap-2">
                      <span className="text-muted">CLS (Cumulative Layout Shift)</span>
                      <span className="mono font-semibold">{cls !== undefined && cls !== null ? Number(cls).toFixed(3) : '—'}</span>
                    </li>
                    <li className="flex items-center justify-between gap-2 border-t border-border pt-2 text-xs text-muted">
                      <span>Sampel LCP / INP / CLS</span>
                      <span className="mono">
                        {vitals.get('web_vital.lcp')?.count ?? 0} / {vitals.get('web_vital.inp')?.count ?? 0} / {vitals.get('web_vital.cls')?.count ?? 0}
                      </span>
                    </li>
                  </ul>
                )}
              </Panel>

              <Panel title="Kesehatan sinkronisasi siswa" icon={<IconCheck size={15} />}>
                {syncRows.length === 0 ? (
                  <p className="text-sm text-muted">Belum ada event sinkronisasi.</p>
                ) : (
                  <ul className="space-y-2 text-sm">
                    {syncRows.map(([event, counts]) => (
                      <li key={event} className="flex items-center justify-between gap-2">
                        <span className="text-muted">{EVENT_LABELS[event] ?? event}</span>
                        <span className={`mono font-semibold ${counts.error > 0 ? 'text-danger' : ''}`}>{counts.total}</span>
                      </li>
                    ))}
                  </ul>
                )}
                <p className="hint mt-2.5 border-t border-border pt-2">
                  Tidak memuat isi jawaban atau identitas siswa.
                </p>
              </Panel>

              <p className="hint">
                Terakhir diperbarui: {q.dataUpdatedAt ? fmtDateTime(new Date(q.dataUpdatedAt).toISOString()) : '—'}
              </p>
            </div>
          </div>
        </>
      )}
    </div>
  )
}
