// Login guru/admin dua tahap: password, lalu TOTP/kode cadangan bila diminta.
// pre2fa_token hanya hidup di state sementara dan tidak pernah dikirim ke setTokens.
import { useRef, useState, type FormEvent, type KeyboardEvent } from 'react'
import { Navigate, useLocation, useNavigate, Link } from 'react-router-dom'
import {
  api, clearStaffSession, getStaffTabBinding, runStaffAuth,
  type StaffAuthCommit,
} from '@/lib/api'
import { staffSessionGeneration, type StaffGenerationSnapshot } from '@/lib/staffSession'
import { useAuth } from '@/stores/auth'
import { toast } from '@/components/toast'
import { asDict, errCode, errMessage, unwrap, type Dict } from '../types'
import { AuthShell } from './shell'
import { IconEye, IconEyeOff, IconShield, IconWarn } from '@/components/icons'

function roleOf(u: { role?: string }): 'owner' | 'teacher' | 'superadmin' {
  return (['owner', 'teacher', 'superadmin'] as const).includes(u?.role as never)
    ? (u.role as 'owner' | 'teacher' | 'superadmin')
    : 'owner'
}

const PUBLIC_LOGIN_OPTIONS = {
  auth: false,
  refresh: false,
  redirectOnUnauthorized: false,
} as const

export default function Login() {
  const nav = useNavigate()
  const loc = useLocation()
  const { session, setSession } = useAuth()
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const [showPw, setShowPw] = useState(false)
  const [capsOn, setCapsOn] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [pre2faToken, setPre2faToken] = useState('')
  const [code, setCode] = useState('')
  const busyRef = useRef(false)
  const loginGenerationRef = useRef<StaffGenerationSnapshot | null>(null)

  if (session?.kind === 'staff') return <Navigate to="/dashboard" replace />

  function beginBusy(): boolean {
    if (busyRef.current) return false
    busyRef.current = true
    setBusy(true)
    return true
  }

  function endBusy() {
    busyRef.current = false
    setBusy(false)
  }

  async function finishLogin(res: Dict, loginEmail: string, commit: StaffAuthCommit) {
    const accessToken = String(res.access_token ?? '').trim()
    // Fail closed: respons 2FA/parse error tidak boleh membuat sesi palsu.
    if (!accessToken) throw new Error('Respons server tidak memuat access token. Silakan coba lagi.')
    const committed = await commit(accessToken, String(res.refresh_token ?? ''))
    // Tab lain boleh commit segera setelah lock dilepas; jangan isi Shell/navigasi
    // dengan respons yang sudah kalah generation.
    if (!staffSessionGeneration.isCurrent(committed)) {
      throw new Error('Sesi telah diganti oleh tab lain. Silakan ulangi login.')
    }
    const user = asDict(res.user ?? res)
    setSession({
      kind: 'staff',
      userId: String(user.id ?? user.user_id ?? ''),
      role: roleOf(user),
      tenantId: String(user.tenant_id ?? ''),
      name: String(user.full_name ?? user.name ?? loginEmail),
    })
    loginGenerationRef.current = null
    setPre2faToken('')
    setCode('')
    setPassword('')
    toast('Selamat datang kembali', 'success')
    nav((loc.state as { from?: string } | null)?.from || '/dashboard', { replace: true })
  }

  async function submit(event: FormEvent) {
    event.preventDefault()
    if (!beginBusy()) return
    setError('')
    const loginEmail = email.trim()
    const expected = getStaffTabBinding()
    loginGenerationRef.current = expected
    try {
      const res = await runStaffAuth(expected, async ({ commit }) => {
        const response = unwrap(await api('/auth/login', {
          method: 'POST',
          body: { email: loginEmail, password },
          ...PUBLIC_LOGIN_OPTIONS,
        }))
        if (response.requires_2fa !== true) await finishLogin(response, loginEmail, commit)
        return response
      })
      if (res.requires_2fa === true) {
        const token = String(res.pre2fa_token ?? '').trim()
        if (!token) throw new Error('Server meminta 2FA tetapi token sementara tidak tersedia. Silakan coba lagi.')
        // Jangan pernah meneruskan token ini ke setTokens/localStorage.
        setPre2faToken(token)
        setCode('')
        setPassword('')
      }
    } catch (err) {
      const message = errMessage(err)
      setError(message)
      toast(message, 'error')
    } finally {
      endBusy()
    }
  }

  async function submit2FA(event: FormEvent) {
    event.preventDefault()
    const normalized = code.trim().toUpperCase()
    if (!/^(?:\d{6}|[A-Z0-9]{4}-[A-Z0-9]{4})$/.test(normalized)) {
      setError('Masukkan 6 digit TOTP atau kode cadangan dengan format XXXX-XXXX.')
      return
    }
    if (!pre2faToken || !beginBusy()) return
    setError('')
    const expected = loginGenerationRef.current ?? getStaffTabBinding()
    loginGenerationRef.current = expected
    try {
      await runStaffAuth(expected, async ({ commit }) => {
        const res = unwrap(await api('/auth/2fa/login', {
          method: 'POST',
          body: { pre2fa_token: pre2faToken, code: normalized },
          ...PUBLIC_LOGIN_OPTIONS,
        }))
        await finishLogin(res, email.trim(), commit)
      })
    } catch (err) {
      const codeError = errCode(err)
      const expired = codeError === 'TOKEN_INVALID' || codeError === 'SESSION_EXPIRED'
      if (expired) {
        // Token pra-2FA kedaluwarsa/terikat password lama: kembali ke tahap 1.
        loginGenerationRef.current = null
        setPre2faToken('')
        setCode('')
      }
      const message = expired
        ? 'Sesi 2FA kedaluwarsa. Masukkan email dan password lagi.'
        : errMessage(err)
      setError(message)
      toast(message, 'error')
    } finally {
      endBusy()
    }
  }

  function backToPassword() {
    if (busyRef.current) return
    loginGenerationRef.current = null
    setPre2faToken('')
    setCode('')
    setError('')
  }

  const onPwKey = (event: KeyboardEvent<HTMLInputElement>) =>
    setCapsOn(Boolean(event.getModifierState?.('CapsLock')))

  const errorAlert = error ? (
    <div id="login-error" className="flex items-start gap-2 rounded-lg border border-danger-line bg-danger-soft px-3 py-2.5 text-sm text-danger" role="alert">
      <span className="mt-0.5 shrink-0" aria-hidden><IconWarn size={15} /></span>
      <span>{error}</span>
    </div>
  ) : null

  const twoFA = Boolean(pre2faToken)
  return (
    <AuthShell
      title={twoFA ? 'Verifikasi dua langkah' : 'Selamat datang kembali'}
      subtitle={twoFA
        ? 'Password Anda benar. Masukkan kode authenticator atau kode cadangan untuk melanjutkan.'
        : 'Masuk untuk mengelola ujian, nilai, dan laporan sekolah Anda.'}
    >
      <div className="grid gap-5">
        {twoFA ? (
          <form onSubmit={submit2FA} className="grid gap-4">
            <div className="flex items-start gap-3 rounded-lg border border-primary-line bg-primary-soft p-3 text-sm text-primary">
              <IconShield size={18} className="mt-0.5 shrink-0" aria-hidden />
              <p>Login sebagai <strong className="break-all">{email}</strong></p>
            </div>
            <div>
              <label className="auth-label" htmlFor="2fa-code">Kode TOTP atau kode cadangan</label>
              <input
                id="2fa-code"
                className="auth-input mono tracking-[0.14em]"
                type="text"
                required
                autoFocus
                autoComplete="one-time-code"
                autoCapitalize="characters"
                spellCheck={false}
                maxLength={9}
                placeholder="123456 atau ABCD-EFGH"
                value={code}
                disabled={busy}
                onChange={event => setCode(event.target.value.toUpperCase().replace(/\s/g, ''))}
                aria-invalid={Boolean(error)}
                aria-describedby={`2fa-hint${error ? ' login-error' : ''}`}
              />
              <p id="2fa-hint" className="hint mt-1.5">
                TOTP terdiri dari 6 digit. Kode cadangan terdiri dari 8 karakter dengan tanda hubung di tengah dan hanya dapat dipakai sekali.
              </p>
            </div>
            {errorAlert}
            <button type="submit" className="btn-primary flex h-11 w-full items-center justify-center gap-2 rounded-lg" disabled={busy || !code.trim()}>
              {busy && <span className="spinner" aria-hidden />}
              {busy ? 'Memverifikasi…' : 'Verifikasi & masuk'}
            </button>
            <button type="button" className="btn-ghost w-full" onClick={backToPassword} disabled={busy}>
              Kembali ke login password
            </button>
          </form>
        ) : (
          <form onSubmit={submit} className="grid gap-4" noValidate={false}>
            <div>
              <label className="auth-label" htmlFor="email">Email</label>
              <input
                id="email"
                className="auth-input"
                type="email"
                required
                autoComplete="email"
                placeholder="guru@sekolah.sch.id"
                value={email}
                disabled={busy}
                onChange={event => setEmail(event.target.value)}
                aria-invalid={Boolean(error)}
                aria-describedby={error ? 'login-error' : undefined}
              />
            </div>

            <div>
              <div className="flex items-center justify-between">
                <label className="auth-label" htmlFor="password">Password</label>
                <Link className="auth-label !mb-0 cursor-pointer font-medium text-muted underline-offset-4 hover:text-primary hover:underline" to="/forgot-password">
                  Lupa password?
                </Link>
              </div>
              <div className="relative">
                <input
                  id="password"
                  className="auth-input pr-11"
                  type={showPw ? 'text' : 'password'}
                  required
                  autoComplete="current-password"
                  placeholder="••••••••"
                  value={password}
                  disabled={busy}
                  onChange={event => setPassword(event.target.value)}
                  onKeyUp={onPwKey}
                  aria-invalid={Boolean(error)}
                  aria-describedby={error ? 'login-error' : undefined}
                />
                <button
                  type="button"
                  onClick={() => setShowPw(value => !value)}
                  className="absolute inset-y-0 right-0 grid w-11 place-items-center rounded-r-lg text-muted outline-none transition-colors hover:text-primary focus-visible:text-primary"
                  aria-label={showPw ? 'Sembunyikan password' : 'Tampilkan password'}
                  disabled={busy}
                >
                  {showPw ? <IconEyeOff size={15} /> : <IconEye size={15} />}
                </button>
              </div>
              {capsOn && (
                <p className="mt-1.5 flex items-center gap-1.5 text-xs text-warn" role="status">
                  <IconWarn size={13} /> Caps Lock aktif
                </p>
              )}
            </div>

            {errorAlert}
            <button type="submit" className="btn-primary flex h-11 w-full items-center justify-center gap-2 rounded-lg" disabled={busy}>
              {busy && <span className="spinner" aria-hidden />}
              {busy ? 'Memproses…' : 'Masuk'}
            </button>
          </form>
        )}

        {!twoFA && (
          <p className="text-center text-sm text-muted">
            Belum punya akun?{' '}
            <Link className="lnk font-medium text-primary underline-offset-4 hover:underline" to="/register">Daftar sekolah</Link>
          </p>
        )}

        {!twoFA && getStaffTabBinding().accessToken && (
          <button
            type="button"
            className="mx-auto min-h-11 text-xs text-muted underline-offset-4 hover:text-primary hover:underline"
            onClick={() => {
              const expected = getStaffTabBinding()
              void clearStaffSession(expected).then(cleared => {
                if (cleared) toast('Sesi staf lama dibersihkan', 'info')
              }).catch(err => toast(errMessage(err), 'error'))
            }}
          >
            Bersihkan sesi tersimpan
          </button>
        )}

        <p className="text-center text-[11px] leading-relaxed text-muted">
          Dengan melanjutkan, Anda menyetujui ketentuan layanan dan kebijakan privasi Nilayku.
        </p>
      </div>
    </AuthShell>
  )
}
