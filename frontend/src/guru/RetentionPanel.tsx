// Panel "Data & retensi" — status hak akses lembaga + zona bahaya:
// hapus permanen seluruh data lembaga (owner saja, konfirmasi password).
// Backend: GET /api/v1/tenant/retention, DELETE /api/v1/tenant (PRD AC-11).
import { useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from '@/lib/api'
import { toast } from '@/components/toast'
import { Modal } from '@/components/modal'
import { Panel } from './ui'
import { asDict, errMessage, fmtDateTime, unwrap } from './types'
import { IconTrash } from '@/components/icons'
import { useAuth } from '@/stores/auth'

export default function RetentionPanel() {
  const qc = useQueryClient()
  const { session, logout } = useAuth()
  const retention = useQuery({
    queryKey: ['tenant', 'retention'],
    queryFn: async () => {
      const res = unwrap(await api('/tenant/retention'))
      return asDict(res.data ?? res)
    },
  })
  const d = retention.data ?? {}
  const status = String(d.tenant_status ?? 'active')
  const isOwner = session?.kind === 'staff' && session.role === 'owner'

  const [delOpen, setDelOpen] = useState(false)
  const [pw, setPw] = useState('')
  const [busy, setBusy] = useState(false)

  async function doDelete() {
    setBusy(true)
    try {
      await api('/tenant', { method: 'DELETE', body: { password: pw } })
      toast('Data lembaga dihapus permanen', 'success')
      logout()
      location.assign('/login')
    } catch (e) {
      toast(errMessage(e), 'error')
    } finally {
      setBusy(false)
      void qc.invalidateQueries({ queryKey: ['tenant', 'retention'] })
    }
  }

  return (
    <Panel
      title="Data & retensi"
      icon={<IconTrash size={15} />}
      action={
        isOwner ? (
          <button type="button" className="btn-danger btn-sm" onClick={() => { setDelOpen(true); setPw('') }}>
            Hapus data lembaga
          </button>
        ) : undefined
      }
    >
      <dl className="grid grid-cols-1 gap-2 text-sm sm:grid-cols-2">
        <div>
          <dt className="section-label">Status lembaga</dt>
          <dd>
            <span className={`badge ${status === 'active' ? 'border-success-line bg-success-soft text-success' : 'border-warn-line bg-warn-soft text-warn'}`}>
              {status === 'active' ? 'Aktif' : status === 'read_only' ? 'Baca-saja (masa retensi)' : status}
            </span>
          </dd>
        </div>
        {d.subscription_ends_at && (
          <div>
            <dt className="section-label">Langganan aktif sampai</dt>
            <dd className="mono text-xs">{fmtDateTime(d.subscription_ends_at)}</dd>
          </div>
        )}
        {d.rights_ends_at && (
          <div>
            <dt className="section-label">Hak akses berakhir</dt>
            <dd className="mono text-xs">{fmtDateTime(d.rights_ends_at)}</dd>
          </div>
        )}
        {d.retention_delete_at && (
          <div>
            <dt className="section-label">Penghapusan permanen otomatis</dt>
            <dd className="mono text-xs">
              {fmtDateTime(d.retention_delete_at)}
              {Number(d.retention_days_left) >= 0 && (
                <span className="ml-1 text-muted">(sisa {d.retention_days_left} hari)</span>
              )}
            </dd>
          </div>
        )}
      </dl>
      <p className="hint mt-2">
        Setelah hak akses berakhir, data lembaga masuk mode baca-saja selama 7 hari, lalu dihapus permanen
        otomatis oleh worker (PRD AC-11). Anda juga dapat menghapusnya lebih awal secara manual (owner).
      </p>

      <Modal
        open={delOpen}
        onClose={() => setDelOpen(false)}
        title="Hapus permanen data lembaga?"
        footer={
          <div className="flex justify-end gap-2">
            <button type="button" className="btn-quiet" onClick={() => setDelOpen(false)}>Batal</button>
            <button type="button" className="btn-danger" disabled={busy || !pw} onClick={() => void doDelete()}>
              {busy ? 'Menghapus…' : 'Ya, hapus permanen'}
            </button>
          </div>
        }
      >
        <p className="mb-2 text-sm text-muted">
          Semua data lembaga — akun guru, siswa, kelas, bank soal, ujian, nilai, kartu, dan berkas media —
          akan <b className="text-danger">dihapus permanen dan tidak dapat dikembalikan</b>.
          Masukkan password akun Anda untuk konfirmasi.
        </p>
        <input
          className="input"
          type="password"
          autoComplete="current-password"
          placeholder="Password akun Anda"
          value={pw}
          onChange={e => setPw(e.target.value)}
        />
      </Modal>
    </Panel>
  )
}
