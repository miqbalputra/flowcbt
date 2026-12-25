// Panel "Verifikasi dua langkah (2FA)" — TOTP authenticator + kode cadangan.
// Backend: /auth/2fa/status|setup|confirm|disable|backup-codes (handlers_2fa.go).
import { useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from '@/lib/api'
import { send } from './rpc'
import { toast } from '@/components/toast'
import { Modal } from '@/components/modal'
import { ErrorBox, Panel } from './ui'
import { copyText, errMessage, fmtDateTime, unwrap } from './types'
import { IconShield, IconCopy } from '@/components/icons'
import { createUUIDv4 } from '@/lib/uuid'
import { canReplayTwoFAConfirm, classifyTwoFAConfirmError, parseTwoFAConfirmResponse, readBackupCodes } from './twoFAConfirm'

type SetupData = { secret: string; otpauth_url: string; qr_data_url: string }

export default function TwoFAPanel({ active = true }: { active?: boolean }) {
  const qc = useQueryClient()
  const status = useQuery({
    queryKey: ['2fa', 'status'],
    queryFn: async () => {
      const data = unwrap(await api('/auth/2fa/status'))
      const backupLeft = Number(data.backup_codes_left ?? 0)
      if (typeof data.enabled !== 'boolean' || !Number.isFinite(backupLeft) || backupLeft < 0) {
        throw new Error('Respons status 2FA tidak valid.')
      }
      return {
        enabled: data.enabled as boolean,
        confirmed_at: typeof data.confirmed_at === 'string' ? data.confirmed_at : null,
        backup_codes_left: backupLeft,
      }
    },
    enabled: active,
    staleTime: 30_000,
  })
  const enabled = status.data?.enabled === true
  const backupLeft = Number(status.data?.backup_codes_left ?? 0)
  const confirmedAt = typeof status.data?.confirmed_at === 'string' ? status.data.confirmed_at : ''

  const [setup, setSetup] = useState<SetupData | null>(null)
  const [code, setCode] = useState('')
  const [backup, setBackup] = useState<string[] | null>(null)
  const [busy, setBusy] = useState(false)
  const [disableOpen, setDisableOpen] = useState(false)
  const [pw, setPw] = useState('')
  const [regenOpen, setRegenOpen] = useState(false)
  const [confirmKey, setConfirmKey] = useState('')
  const [confirmAmbiguous, setConfirmAmbiguous] = useState(false)
  const [confirmCommitted, setConfirmCommitted] = useState(false)

  async function startSetup() {
    if (confirmAmbiguous) {
      toast('Status pengaturan 2FA belum pasti. Periksa status terlebih dahulu sebelum memulai pengaturan baru.', 'error')
      return
    }
    setBusy(true)
    try {
      const d = unwrap(await send('/auth/2fa/setup', {}, 'POST'))
      const next = {
        secret: String(d.secret ?? '').trim(),
        otpauth_url: String(d.otpauth_url ?? '').trim(),
        qr_data_url: String(d.qr_data_url ?? '').trim(),
      }
      if (!/^[A-Z2-7]+=*$/i.test(next.secret) ||
          !/^otpauth:\/\/totp\/\S+$/i.test(next.otpauth_url) ||
          !/^data:image\/png;base64,[A-Z0-9+/]+={0,2}$/i.test(next.qr_data_url)) {
        throw new Error('Respons setup 2FA tidak lengkap atau tidak valid.')
      }
      const key = createUUIDv4('setup 2FA')
      setConfirmKey(key)
      setConfirmAmbiguous(false)
      setConfirmCommitted(false)
      setSetup(next)
      setCode('')
      setBackup(null)
    } catch (err) {
      toast(errMessage(err), 'error')
    } finally {
      setBusy(false)
    }
  }

  async function confirmSetup() {
    const normalized = code.trim()
    if (!canReplayTwoFAConfirm(confirmCommitted, confirmKey, normalized)) {
      if (normalized.length < 6) toast('Masukkan kode 6 digit', 'error')
      else if (confirmCommitted) toast('2FA sudah aktif dan kode cadangan dari percobaan tadi tidak dapat ditampilkan lagi. Buat ulang kode cadangan atau nonaktifkan 2FA.', 'error')
      else toast('Sesi pengaturan 2FA sudah tidak berlaku. Tutup dialog lalu mulai pengaturan baru.', 'error')
      return
    }
    setBusy(true)
    try {
      const d = unwrap(await api('/auth/2fa/confirm', {
        method: 'POST',
        body: { code: normalized },
        headers: { 'Idempotency-Key': confirmKey },
      }))
      const parsed = parseTwoFAConfirmResponse(d)
      if (parsed.status === 'invalid') {
        setConfirmAmbiguous(true)
        void qc.invalidateQueries({ queryKey: ['2fa', 'status'] })
        toast('Konfirmasi 2FA belum selesai. Coba lagi dengan kode yang sama atau periksa status; jangan mulai pengaturan baru.', 'error')
        return
      }
      if (parsed.status === 'already-confirmed') {
        setConfirmAmbiguous(true)
        setConfirmCommitted(true)
        setConfirmKey('')
        setCode('')
        void qc.invalidateQueries({ queryKey: ['2fa', 'status'] })
        toast('2FA sudah aktif, tetapi kode cadangan dari percobaan tadi tidak dapat ditampilkan lagi. Jangan ulangi konfirmasi; buat ulang kode cadangan bila diperlukan.', 'warn')
        return
      }
      setBackup(parsed.codes)
      setCode('')
      setConfirmKey('')
      setConfirmAmbiguous(false)
      setConfirmCommitted(false)
      toast('2FA aktif — simpan kode cadangan Anda', 'success')
      void qc.invalidateQueries({ queryKey: ['2fa', 'status'] })
    } catch (err) {
      const kind = classifyTwoFAConfirmError(err)
      if (kind === 'rejected') {
        // CODE_INVALID/VALIDATION terjadi sebelum UPDATE; key boleh dipakai lagi.
        setConfirmAmbiguous(false)
        setConfirmCommitted(false)
        toast(errMessage(err), 'error')
      } else if (kind === 'invalid-key') {
        setConfirmAmbiguous(false)
        setConfirmCommitted(false)
        setConfirmKey('')
        toast('Sesi pengaturan 2FA sudah tidak berlaku. Tutup dialog lalu mulai pengaturan baru.', 'error')
      } else {
        // Network/5xx/response hilang: key+code dipertahankan untuk replay aman.
        setConfirmAmbiguous(true)
        toast('Status konfirmasi 2FA belum pasti. Coba lagi dengan kode yang sama atau periksa status; jangan mulai pengaturan baru.', 'error')
      }
    } finally {
      setBusy(false)
    }
  }

  async function checkConfirmStatus() {
    if (!confirmAmbiguous) return
    setBusy(true)
    try {
      const result = await status.refetch()
      if (result.error) throw result.error
      const freshEnabled = result.data?.enabled
      if (typeof freshEnabled !== 'boolean') throw new Error('Respons status 2FA tidak valid.')
      if (freshEnabled) {
        setConfirmCommitted(true)
        setConfirmKey('')
        setCode('')
        toast('2FA sudah aktif. Kode cadangan dari percobaan tadi tidak dapat ditampilkan lagi; buat ulang kode cadangan atau nonaktifkan 2FA.', 'warn')
      } else {
        // Status baru yang authoritative false membuktikan tidak ada commit.
        setConfirmAmbiguous(false)
        setConfirmCommitted(false)
        toast('2FA belum aktif. Silakan coba lagi dengan kode yang sama.', 'success')
      }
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
      setConfirmAmbiguous(false)
      setConfirmCommitted(false)
      setConfirmKey('')
      setSetup(null)
      setBackup(null)
      setCode('')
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
      const codes = readBackupCodes(d.backup_codes)
      if (codes.length === 0) {
        void qc.invalidateQueries({ queryKey: ['2fa', 'status'] })
        throw new Error('Kode cadangan mungkin sudah diganti, tetapi respons tidak valid. Muat ulang halaman sebelum mencoba lagi.')
      }
      setBackup(codes)
      setRegenOpen(false)
      setCode('')
      setConfirmKey('')
      setConfirmAmbiguous(false)
      setConfirmCommitted(false)
      toast('Kode cadangan baru dibuat (kode lama tidak berlaku)', 'success')
      void qc.invalidateQueries({ queryKey: ['2fa', 'status'] })
    } catch (err) {
      toast(errMessage(err), 'error')
    } finally {
      setBusy(false)
    }
  }

  if (!active) return null

  return (
    <Panel
      title="Verifikasi dua langkah (2FA)"
      icon={<IconShield size={15} />}
      action={status.isLoading || status.isError ? undefined : enabled ? (
        <span className="inline-flex items-center gap-1.5 rounded-md border border-success-line bg-success-soft px-2 py-1 text-xs font-semibold text-success">
          <IconShield size={12} aria-hidden /> Aktif
        </span>
      ) : (
        <button type="button" className="btn-primary btn-sm" disabled={busy || confirmAmbiguous} onClick={() => void startSetup()}>
          Aktifkan 2FA
        </button>
      )}
    >
      {confirmAmbiguous && (
        <div className="mb-3 rounded-lg border border-warn-line bg-warn-soft p-3 text-sm text-text" role="alert" aria-describedby="twofa-confirm-recovery-text">
          <p id="twofa-confirm-recovery-text">
            {confirmCommitted
              ? '2FA sudah aktif, tetapi kode cadangan dari percobaan tadi tidak dapat ditampilkan lagi. Buat kode baru dengan authenticator atau nonaktifkan 2FA lalu ulangi pengaturan.'
              : 'Konfirmasi 2FA belum selesai. Jangan mulai pengaturan baru; coba lagi dengan kode yang sama atau periksa status terbaru.'}
          </p>
          <div className="mt-2 flex flex-wrap items-center gap-2">
            {confirmCommitted ? (
              <>
                <button type="button" className="btn-primary min-h-11" disabled={busy} onClick={() => { setRegenOpen(true); setCode(''); setBackup(null) }}>
                  Buat ulang kode cadangan
                </button>
                <button type="button" className="btn-quiet min-h-11 !text-danger" disabled={busy} onClick={() => { setDisableOpen(true); setPw('') }}>
                  Nonaktifkan 2FA
                </button>
              </>
            ) : (
              <>
                <button type="button" className="btn-primary min-h-11" disabled={busy || !canReplayTwoFAConfirm(confirmCommitted, confirmKey, code)} onClick={() => void confirmSetup()}>
                  {busy ? 'Memproses…' : 'Coba lagi dengan kode yang sama'}
                </button>
                <button type="button" className="btn-quiet min-h-11" disabled={busy} onClick={() => void checkConfirmStatus()}>
                  Periksa status terbaru
                </button>
              </>
            )}
          </div>
        </div>
      )}
      {status.isLoading ? (
        <p className="text-sm text-muted" role="status">Memuat status 2FA…</p>
      ) : status.isError ? (
        <ErrorBox error={status.error} onRetry={() => void status.refetch()} />
      ) : (
        <>
          <p className="text-sm text-muted">
            {enabled
              ? 'Setiap login membutuhkan kode 6 digit dari aplikasi authenticator (Google Authenticator, Authy, dsb) setelah password benar.'
              : 'Tambahkan lapisan keamanan pada akun Anda: saat login, selain password, diminta kode dari aplikasi authenticator di HP Anda.'}
          </p>
          {enabled && (
            <div className="mt-3 flex flex-wrap items-center gap-2">
              <span className="text-xs text-muted">Kode cadangan tersisa: <b className="text-text">{backupLeft}</b></span>
              {confirmedAt && <span className="text-xs text-muted">Aktif sejak {fmtDateTime(confirmedAt)}</span>}
              <button type="button" className="btn-quiet btn-sm" onClick={() => { setRegenOpen(true); setCode(''); setBackup(null) }}>
                Buat ulang kode cadangan
              </button>
              <button type="button" className="btn-quiet btn-sm !text-danger" onClick={() => { setDisableOpen(true); setPw('') }}>
                Nonaktifkan 2FA
              </button>
            </div>
          )}
        </>
      )}

      {/* modal setup / konfirmasi */}
      <Modal
        open={!!setup && !backup}
        onClose={() => setSetup(null)}
        title="Aktifkan 2FA"
        footer={
          <div className="flex justify-end gap-2">
            <button type="button" className="btn-quiet" onClick={() => setSetup(null)}>Batal</button>
            <button type="button" className="btn-primary" disabled={busy || !canReplayTwoFAConfirm(confirmCommitted, confirmKey, code)} onClick={() => void confirmSetup()}>
              {busy ? 'Memeriksa…' : confirmAmbiguous ? 'Coba lagi dengan kode yang sama' : 'Verifikasi & aktifkan'}
            </button>
          </div>
        }
      >
        {setup && (
          <div className="grid gap-4">
            <ol className="list-decimal space-y-1.5 pl-5 text-sm text-muted">
              <li>Buka aplikasi authenticator, pilih <b className="text-text">Tambah akun</b> lalu <b className="text-text">Pindai QR</b>.</li>
              <li>Pindai kode di bawah, atau masukkan kunci manual.</li>
              <li>Masukkan kode 6 digit yang muncul untuk mengaktifkan.</li>
            </ol>
            <div className="flex flex-col items-center gap-3 rounded-lg border border-border bg-canvas p-4">
              <img src={setup.qr_data_url} alt="QR 2FA FlowCBT" width={180} height={180} className="rounded-md bg-white" />
              <div className="flex w-full items-center justify-center gap-1.5">
                <code className="mono break-all rounded border border-border bg-surface px-2 py-1 text-xs tracking-widest">{setup.secret}</code>
                <button type="button" className="btn-quiet h-11 w-11 shrink-0 !p-0" aria-label="Salin kunci" title="Salin kunci"
                  onClick={() => void copyText(setup.secret)}>
                  <IconCopy size={13} />
                </button>
              </div>
              <a href={setup.otpauth_url} className="lnk text-center text-xs text-primary">
                Buka di aplikasi authenticator
              </a>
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
                disabled={busy || confirmAmbiguous}
                onChange={e => setCode(e.target.value.replace(/\D/g, '').slice(0, 6))}
              />
            </div>
          </div>
        )}
      </Modal>

      {/* modal hasil: kode cadangan */}
      <Modal
        open={!!backup}
        onClose={() => { setBackup(null); setSetup(null) }}
        title="Kode cadangan 2FA"
        footer={
          <div className="flex justify-end gap-2">
            <button type="button" className="btn-quiet" onClick={() => { if (backup) void copyText(backup.join('\n')) }}>
              <IconCopy size={13} /> Salin semua
            </button>
            <button type="button" className="btn-primary" onClick={() => { setBackup(null); setSetup(null) }}>Selesai</button>
          </div>
        }
      >
        <p className="mb-2 text-sm text-muted">
          Simpan kode di bawah di pengelola password. Tiap kode hanya bisa dipakai <b className="text-text">sekali</b> saat login
          (berguna bila HP Anda tidak ada). Kode ini hanya ditampilkan satu kali.
        </p>
        <div className="grid grid-cols-1 gap-1.5 sm:grid-cols-2">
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
        <p id="totp-disable-hint" className="mb-2 text-sm text-muted">Masukkan password akun untuk menonaktifkan verifikasi dua langkah.</p>
        <label className="label" htmlFor="totp-disable-password">Password akun</label>
        <input id="totp-disable-password" className="input" type="password" autoComplete="current-password" placeholder="Password akun"
          value={pw} onChange={e => setPw(e.target.value)} aria-describedby="totp-disable-hint" />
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
        <p id="totp-regen-hint" className="mb-2 text-sm text-muted">Masukkan kode 6 digit saat ini dari authenticator. Kode cadangan lama akan langsung tidak berlaku.</p>
        <label className="label" htmlFor="totp-regen-code">Kode authenticator</label>
        <input id="totp-regen-code" className="input mono text-center tracking-[0.35em]" inputMode="numeric"
          autoComplete="one-time-code" maxLength={6} placeholder="000000"
          value={code} onChange={e => setCode(e.target.value.replace(/\D/g, '').slice(0, 6))} aria-describedby="totp-regen-hint" />
      </Modal>
    </Panel>
  )
}
