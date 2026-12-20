// Panel "Verifikasi dua langkah (2FA)" — TOTP authenticator + kode cadangan.
// Backend: /auth/2fa/status|setup|confirm|disable|backup-codes (handlers_2fa.go).
import { useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from '@/lib/api'
import { send } from './rpc'
import { toast } from '@/components/toast'
import { Modal } from '@/components/modal'
import { Panel } from './ui'
import { asDict, copyText, errMessage, unwrap } from './types'
import { IconShield, IconCopy } from '@/components/icons'

type SetupData = { secret: string; otpauth_url: string; qr_data_url: string }

export default function TwoFAPanel() {
  const qc = useQueryClient()
  const status = useQuery({
    queryKey: ['2fa', 'status'],
    queryFn: async () => unwrap(await api('/auth/2fa/status')),
    staleTime: 30_000,
  })
  const enabled = Boolean(status.data?.enabled)
  const backupLeft = Number(status.data?.backup_codes_left ?? 0)

  const [setup, setSetup] = useState<SetupData | null>(null)
  const [code, setCode] = useState('')
  const [backup, setBackup] = useState<string[] | null>(null)
  const [busy, setBusy] = useState(false)
  const [disableOpen, setDisableOpen] = useState(false)
  const [pw, setPw] = useState('')
  const [regenOpen, setRegenOpen] = useState(false)

  async function startSetup() {
    setBusy(true)
    try {
      const d = unwrap(await send('/auth/2fa/setup', {}, 'POST'))
      setSetup({ secret: String(d.secret ?? ''), otpauth_url: String(d.otpauth_url ?? ''), qr_data_url: String(d.qr_data_url ?? '') })
      setCode('')
      setBackup(null)
    } catch (err) {
      toast(errMessage(err), 'error')
    } finally {
      setBusy(false)
    }
  }

  async function confirmSetup() {
    if (code.trim().length < 6) { toast('Masukkan kode 6 digit', 'error'); return }
    setBusy(true)
    try {
      const d = unwrap(await send('/auth/2fa/confirm', { code: code.trim() }, 'POST'))
      const codes = Array.isArray(d.backup_codes) ? d.backup_codes.map(String) : []
      setBackup(codes)
      setCode('')
      toast('2FA aktif — simpan kode cadangan Anda', 'success')
      void qc.invalidateQueries({ queryKey: ['2fa', 'status'] })
    } catch (err) {
      toast(errMessage(err), 'error')
    } finally {
      setBusy(false)
    }
  }

  async function doDisable() {
    setBusy(true)
    try {
      await send('/auth/2fa/disable', { password: pw }, 'POST')
      setDisableOpen(false)
      setPw('')
      toast('2FA dinonaktifkan', 'success')
      void qc.invalidateQueries({ queryKey: ['2fa', 'status'] })
    } catch (err) {
      toast(errMessage(err), 'error')
    } finally {
      setBusy(false)
    }
  }

  async function doRegen() {
    if (code.trim().length < 6) { toast('Masukkan kode 6 digit dari authenticator', 'error'); return }
    setBusy(true)
    try {
      const d = unwrap(await send('/auth/2fa/backup-codes', { code: code.trim() }, 'POST'))
      const codes = Array.isArray(d.backup_codes) ? d.backup_codes.map(String) : []
      setBackup(codes)
      setRegenOpen(false)
      setCode('')
      toast('Kode cadangan baru dibuat (kode lama tidak berlaku)', 'success')
      void qc.invalidateQueries({ queryKey: ['2fa', 'status'] })
    } catch (err) {
      toast(errMessage(err), 'error')
    } finally {
      setBusy(false)
    }
  }

  return (
    <Panel
      title="Verifikasi dua langkah (2FA)"
      icon={<IconShield size={15} />}
      action={
        enabled ? (
          <span className="inline-flex items-center gap-1.5 rounded-md border border-success-line bg-success-soft px-2 py-1 text-xs font-semibold text-success">
            <IconShield size={12} aria-hidden /> Aktif
          </span>
        ) : (
          <button type="button" className="btn-primary btn-sm" disabled={busy} onClick={() => void startSetup()}>
            Aktifkan 2FA
          </button>
        )
      }
    >
      <p className="text-sm text-muted">
        {enabled
          ? 'Setiap login membutuhkan kode 6 digit dari aplikasi authenticator (Google Authenticator, Authy, dsb) setelah password benar.'
          : 'Tambahkan lapisan keamanan pada akun Anda: saat login,selain password, diminta kode dari aplikasi authenticator di HP Anda.'}
      </p>
      {enabled && (
        <div className="mt-3 flex flex-wrap items-center gap-2">
          <span className="text-xs text-muted">Kode cadangan tersisa: <b className="text-text">{backupLeft}</b></span>
          <button type="button" className="btn-quiet btn-sm" onClick={() => { setRegenOpen(true); setCode(''); setBackup(null) }}>
            Buat ulang kode cadangan
          </button>
          <button type="button" className="btn-quiet btn-sm !text-danger" onClick={() => { setDisableOpen(true); setPw('') }}>
            Nonaktifkan 2FA
          </button>
        </div>
      )}

      {/* modal setup / konfirmasi */}
      <Modal
        open={!!setup && !backup}
        onClose={() => setSetup(null)}
        title="Aktifkan 2FA"
        footer={
          <div className="flex justify-end gap-2">
            <button type="button" className="btn-quiet" onClick={() => setSetup(null)}>Batal</button>
            <button type="button" className="btn-primary" disabled={busy || code.trim().length < 6} onClick={() => void confirmSetup()}>
              {busy ? 'Memeriksa…' : 'Verifikasi & aktifkan'}
            </button>
          </div>
        }
      >
        {setup && (
          <div className="grid gap-4">
            <ol className="list-decimal space-y-1.5 pl-5 text-sm text-muted">
              <li>Buka aplikasi authenticator, pilih <b className="text-text">Tambah akun → Pindai QR</b>.</li>
              <li>Pindai kode di bawah, atau masukkan kunci manual.</li>
              <li>Masukkan kode 6 digit yang muncul untuk mengaktifkan.</li>
            </ol>
            <div className="flex flex-col items-center gap-3 rounded-lg border border-border bg-canvas p-4">
              <img src={setup.qr_data_url} alt="QR 2FA FlowCBT" width={180} height={180} className="rounded-md bg-white" />
              <div className="flex w-full items-center justify-center gap-1.5">
                <code className="mono rounded border border-border bg-surface px-2 py-1 text-xs tracking-widest">{setup.secret}</code>
                <button type="button" className="btn-quiet h-8 w-8 !p-0" aria-label="Salin kunci" title="Salin kunci"
                  onClick={() => { copyText(setup.secret); toast('Kunci disalin', 'info') }}>
                  <IconCopy size={13} />
                </button>
              </div>
            </div>
            <div>
              <label className="label" htmlFor="totp-code">Kode 6 digit</label>
              <input
                id="totp-code"
                className="input mono text-center tracking-[0.35em]"
                inputMode="numeric"
                autoComplete="one-time-code"
                maxLength={6}
                placeholder="000000"
                value={code}
                onChange={e => setCode(e.target.value.replace(/\D/g, '').slice(0, 6))}
              />
            </div>
          </div>
        )}
      </Modal>

      {/* modal hasil: kode cadangan */}
      <Modal
        open={!!backup}
        onClose={() => setBackup(null)}
        title="Kode cadangan 2FA"
        footer={
          <div className="flex justify-end gap-2">
            <button type="button" className="btn-quiet" onClick={() => { if (backup) { copyText(backup.join('\n')); toast('Semua kode disalin', 'info') } }}>
              <IconCopy size={13} /> Salin semua
            </button>
            <button type="button" className="btn-primary" onClick={() => { setBackup(null); setSetup(null) }}>Selesai</button>
          </div>
        }
      >
        <p className="mb-2 text-sm text-muted">
          Simpan kode di bawah di pengelola password. Tiap kode hanya bisa dipakai <b className="text-text">sekali</b> saat login
          (berguna bila HP Anda tidak ada). Kode ini hanya ditampilkan sekarang.
        </p>
        <div className="grid grid-cols-2 gap-1.5">
          {(backup ?? []).map(c => (
            <code key={c} className="mono rounded border border-border bg-canvas px-2 py-1.5 text-center text-xs tracking-widest">{c}</code>
          ))}
        </div>
      </Modal>

      {/* modal nonaktifkan */}
      <Modal
        open={disableOpen}
        onClose={() => setDisableOpen(false)}
        title="Nonaktifkan 2FA"
        footer={
          <div className="flex justify-end gap-2">
            <button type="button" className="btn-quiet" onClick={() => setDisableOpen(false)}>Batal</button>
            <button type="button" className="btn-danger" disabled={busy || !pw} onClick={() => void doDisable()}>
              {busy ? 'Memproses…' : 'Nonaktifkan'}
            </button>
          </div>
        }
      >
        <p className="mb-2 text-sm text-muted">Masukkan password akun untuk menonaktifkan verifikasi dua langkah.</p>
        <input className="input" type="password" autoComplete="current-password" placeholder="Password akun"
          value={pw} onChange={e => setPw(e.target.value)} />
      </Modal>

      {/* modal buat ulang kode cadangan */}
      <Modal
        open={regenOpen && !backup}
        onClose={() => setRegenOpen(false)}
        title="Buat ulang kode cadangan"
        footer={
          <div className="flex justify-end gap-2">
            <button type="button" className="btn-quiet" onClick={() => setRegenOpen(false)}>Batal</button>
            <button type="button" className="btn-primary" disabled={busy || code.trim().length < 6} onClick={() => void doRegen()}>
              {busy ? 'Memproses…' : 'Buat kode baru'}
            </button>
          </div>
        }
      >
        <p className="mb-2 text-sm text-muted">Masukkan kode 6 digit saat ini dari authenticator. Kode cadangan lama akan langsung tidak berlaku.</p>
        <input className="input mono text-center tracking-[0.35em]" inputMode="numeric" maxLength={6} placeholder="000000"
          value={code} onChange={e => setCode(e.target.value.replace(/\D/g, '').slice(0, 6))} />
      </Modal>
    </Panel>
  )
}
