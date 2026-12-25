// Panel "Notifikasi push" — mengaktifkan/mematikan Web Push PWA untuk perangkat ini.
// Backend: /push/vapid-key, /push/subscribe, /push/unsubscribe (internal/push).
import { useEffect, useState } from 'react'
import { toast } from '@/components/toast'
import { Panel } from './ui'
import { errMessage } from './types'
import { IconBell } from '@/components/icons'
import { pushStatus, subscribePush, unsubscribePush, type PushState } from '@/lib/push'

const LABEL: Record<PushState, string> = {
  loading: 'Memeriksa…',
  unsupported: 'Tidak didukung browser ini',
  denied: 'Diblokir — aktifkan izin notifikasi di pengaturan browser',
  subscribed: 'Aktif di perangkat ini',
  'not-subscribed': 'Belum aktif',
}

/** Label pendek khusus kepala panel: label panjang akan mendesak judulnya. */
const SHORT: Record<PushState, string> = {
  loading: 'Memeriksa…',
  unsupported: 'Tak didukung',
  denied: 'Diblokir',
  subscribed: 'Aktif',
  'not-subscribed': 'Belum aktif',
}

export default function PushPanel() {
  const [state, setState] = useState<PushState>('loading')
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    void pushStatus().then(setState).catch(() => setState('unsupported'))
  }, [])

  async function toggle() {
    setBusy(true)
    try {
      if (state === 'subscribed') {
        await unsubscribePush()
        setState('not-subscribed')
        toast('Notifikasi push dimatikan untuk perangkat ini', 'info')
      } else {
        await subscribePush()
        setState('subscribed')
        toast('Notifikasi push aktif — ujian baru & nilai rilis akan muncul sebagai notifikasi', 'success')
      }
    } catch (e) {
      toast(errMessage(e), 'error')
    } finally {
      setBusy(false)
    }
  }

  const on = state === 'subscribed'
  return (
    <Panel
      title="Notifikasi push"
      icon={<IconBell size={15} />}
      action={
        state === 'subscribed' || state === 'not-subscribed' ? (
          <button
            type="button"
            className={on ? 'btn-ghost btn-sm' : 'btn-primary btn-sm'}
            disabled={busy}
            onClick={() => void toggle()}
          >
            {busy ? 'Memproses…' : on ? 'Matikan' : 'Aktifkan'}
          </button>
        ) : (
          <span
            className={`badge ${on ? 'border-success-line bg-success-soft text-success' : 'border-border bg-canvas text-muted'}`}
            title={LABEL[state]}
          >
            {SHORT[state]}
          </span>
        )
      }
    >
      <div className="space-y-2">
        <p className="text-sm text-muted">
          Saat aktif, perangkat ini menerima notifikasi ketika ujian dipublish, nilai dirilis,
          atau ada aktivitas penting lain — termasuk saat aplikasi sedang tertutup.
        </p>
        <p className="flex items-start gap-2 rounded-md border border-border bg-canvas px-3 py-2 text-xs text-muted">
          <span aria-hidden className="mt-0.5 shrink-0 text-muted"><IconBell size={13} /></span>
          <span>
            <strong className="text-text">Status perangkat ini:</strong> {LABEL[state]}.
            {state === 'denied' && ' Buka ikon gembok pada bilah alamat browser, pilih Notifikasi, lalu pilih Izinkan, kemudian muat ulang halaman.'}
            {state === 'unsupported' && ' Gunakan Chrome, Edge, atau Safari terbaru untuk menerima notifikasi.'}
          </span>
        </p>
      </div>
    </Panel>
  )
}
