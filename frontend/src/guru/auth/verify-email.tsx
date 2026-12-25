// Verifikasi aktivasi akun awal dan perubahan email (pending_new_email).
// Token dari query hanya mengisi form; konsumsi token tetap memerlukan submit eksplisit.
import { useEffect, useRef, useState, type FormEvent } from 'react'
import { Link, useLocation, useNavigate, useSearchParams } from 'react-router-dom'
import { useQueryClient } from '@tanstack/react-query'
import { api } from '@/lib/api'
import { toast } from '@/components/toast'
import { asDict, errMessage } from '../types'
import { AuthShell } from './shell'
import {
  cleanVerifyEmailToken,
  resolveVerifyEmailContext,
  verifyEmailDestination,
  verifyEmailSuccessMessage,
  type VerifyEmailContext,
} from './verifyEmailUtils'

const PUBLIC_VERIFY_OPTIONS = {
  auth: false,
  refresh: false,
  redirectOnUnauthorized: false,
} as const

export default function VerifyEmailPage({
  contextOverride,
}: {
  /** Link lama /register?token=... selalu merupakan aktivasi akun awal. */
  contextOverride?: VerifyEmailContext
}) {
  const nav = useNavigate()
  const location = useLocation()
  const qc = useQueryClient()
  const [searchParams] = useSearchParams()
  const queryToken = cleanVerifyEmailToken(searchParams.get('token'))
  const [token, setToken] = useState(queryToken)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const busyRef = useRef(false)

  useEffect(() => {
    setToken(queryToken)
    setError('')
  }, [queryToken])

  const state = (location.state ?? {}) as { context?: unknown; verifyContext?: unknown }
  const context = resolveVerifyEmailContext({
    override: contextOverride ?? state.verifyContext ?? state.context,
    query: searchParams.get('context'),
  })
  const changeEmail = context === 'change-email'

  async function submit(event: FormEvent) {
    event.preventDefault()
    const normalized = cleanVerifyEmailToken(token)
    if (!normalized) {
      setError('Masukkan token verifikasi dari email Anda.')
      return
    }
    if (busyRef.current) return
    busyRef.current = true
    setBusy(true)
    setError('')
    try {
      const raw = asDict(await api('/auth/verify-email', {
        method: 'POST',
        body: { token: normalized },
        ...PUBLIC_VERIFY_OPTIONS,
      }))
      const data = asDict(raw.data ?? raw)
      const verifiedContext = resolveVerifyEmailContext({
        override: contextOverride ?? state.verifyContext ?? state.context,
        query: searchParams.get('context'),
        response: { ...raw, ...data },
      })
      if (!verifiedContext) {
        // Token mungkin sudah terpakai; jangan menebak tujuan dari sesi atau retry buta.
        void qc.invalidateQueries({ queryKey: ['auth', 'me'] })
        const message = 'Email mungkin sudah terverifikasi, tetapi respons server tidak menyebut purpose/context. Jangan mengulang token; periksa login atau settings untuk memastikan status akun.'
        setError(message)
        toast(message, 'warn')
        return
      }
      if (verifiedContext === 'change-email') {
        // Email pada cache /auth/me masih memuat alamat lama.
        void qc.invalidateQueries({ queryKey: ['auth', 'me'] })
      }
      toast(verifyEmailSuccessMessage(verifiedContext), 'success')
      nav(verifyEmailDestination(verifiedContext), {
        replace: true,
        state: { emailVerified: true, context: verifiedContext },
      })
    } catch (err) {
      setError(errMessage(err))
    } finally {
      busyRef.current = false
      setBusy(false)
    }
  }

  return (
    <AuthShell
      title="Verifikasi Email"
      subtitle={!context
        ? 'Masukkan token dari email. Tujuan aktivasi atau perubahan email ditentukan oleh purpose/context pada respons server.'
        : changeEmail
          ? 'Konfirmasi token yang dikirim ke email baru. Email lama tetap berlaku sampai verifikasi berhasil.'
          : 'Masukkan token dari email untuk mengaktifkan akun sekolah Anda.'}
    >
      <div className="grid gap-4">
        {queryToken && (
          <p className="rounded-lg border border-primary-line bg-primary-soft p-3 text-sm text-primary" role="status">
            Token dari tautan sudah diisi. Pilih “Verifikasi email” untuk melanjutkan.
          </p>
        )}
        <form onSubmit={submit} className="grid gap-4">
          <div>
            <label className="auth-label" htmlFor="verify-email-token">Token verifikasi</label>
            <input
              id="verify-email-token"
              className="auth-input mono"
              type="text"
              required
              maxLength={512}
              autoComplete="one-time-code"
              autoCapitalize="off"
              spellCheck={false}
              value={token}
              disabled={busy}
              onChange={event => setToken(event.target.value)}
              placeholder="Tempel token dari email"
              aria-invalid={Boolean(error)}
              aria-describedby={`verify-email-hint${error ? ' verify-email-error' : ''}`}
            />
            <p id="verify-email-hint" className="hint mt-1.5">
              Token hanya dapat dipakai sekali. Anda juga dapat menempel token secara manual bila tautan tidak terbuka.
            </p>
          </div>
          {error && (
            <div id="verify-email-error" className="rounded-lg border border-danger-line bg-danger-soft px-3 py-2.5 text-sm text-danger" role="alert">
              {error}
            </div>
          )}
          <button
            type="submit"
            className="btn-primary flex h-11 w-full items-center justify-center gap-2 rounded-lg"
            disabled={busy || !token.trim()}
          >
            {busy && <span className="spinner" aria-hidden />}
            {busy ? 'Memverifikasi…' : 'Verifikasi email'}
          </button>
        </form>
        {context ? (
          <Link
            to={verifyEmailDestination(context)}
            className="lnk mx-auto block w-fit text-center text-sm text-primary hover:underline"
          >
            {changeEmail ? 'Kembali ke pengaturan' : 'Kembali ke masuk'}
          </Link>
        ) : (
          <div className="mx-auto flex flex-wrap justify-center gap-4 text-center text-sm">
            <Link to="/login" className="lnk text-primary hover:underline">Periksa dari halaman masuk</Link>
            <Link to="/settings" className="lnk text-primary hover:underline">Periksa settings</Link>
          </div>
        )}
      </div>
    </AuthShell>
  )
}
