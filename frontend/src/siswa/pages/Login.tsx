// Login peserta dengan pilihan yang eksplisit: akun sekolah terverifikasi atau
// tamu anonim yang selalu membuat identitas baru. Deep-link lama tetap dibaca,
// tetapi tidak lagi menjalankan lookup/autofill kartu.
import { useState, type FormEvent } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { studentLogin } from '../lib/student-api'
import { errMessage, saveLocalProfile } from '../lib/util'
import { AuthPortal } from '../components/AuthPortal'
import { GuestForm } from '../components/GuestForm'
import { TextField } from '../components/SiswaLayout'
import { IconAlertCircle, IconExam, IconKey, IconStudents } from '@/components/icons'

type Jalur = 'akun' | 'tamu'

export default function Login() {
  const [params, setParams] = useSearchParams()
  const requested = params.get('jalur')
  // ?jalur=kartu dari materi lama diarahkan ke form tamu anonim; tidak ada
  // request lookup nomor peserta dan tidak ada nomor peserta yang diminta.
  const start: Jalur = requested === 'akun' ? 'akun' : 'tamu'
  const [jalur, setJalur] = useState<Jalur>(start)
  const pick = (j: Jalur) => {
    setJalur(j)
    setParams({ jalur: j }, { replace: true })
  }

  return (
    <AuthPortal
      title="Masuk ke ruang ujian"
      subtitle={jalur === 'akun'
        ? 'Gunakan akun sekolah dengan username, NIS, atau kode siswa + kata sandi. Identitas dan riwayat terhubung ke akun Anda.'
        : 'Gunakan kode ujian + token untuk membuat sesi tamu anonim. Tidak ada penautan NIS/kartu atau pengisian identitas akun otomatis.'}
    >
      <div
        role="tablist"
        aria-label="Pilih cara masuk"
        className="mb-5 grid grid-cols-2 gap-1.5 rounded-lg border border-border bg-canvas p-1.5"
      >
        <button
          type="button"
          role="tab"
          id="tab-akun"
          aria-selected={jalur === 'akun'}
          aria-controls="panel-masuk"
          onClick={() => pick('akun')}
          className={`flex min-h-11 items-center justify-center gap-1.5 rounded-md border px-2 text-[13px] font-semibold transition-colors ${
            jalur === 'akun' ? 'border-primary-line bg-surface text-text shadow-xs' : 'border-transparent text-muted hover:text-text'
          }`}
        >
          <IconStudents size={15} />
          Akun sekolah
        </button>
        <button
          type="button"
          role="tab"
          id="tab-tamu"
          aria-selected={jalur === 'tamu'}
          aria-controls="panel-masuk"
          onClick={() => pick('tamu')}
          className={`flex min-h-11 items-center justify-center gap-1.5 rounded-md border px-2 text-[13px] font-semibold transition-colors ${
            jalur === 'tamu' ? 'border-primary-line bg-surface text-text shadow-xs' : 'border-transparent text-muted hover:text-text'
          }`}
        >
          <IconExam size={15} />
          Tamu anonim
        </button>
      </div>

      <div className="mb-4 rounded-md border border-border bg-canvas px-3 py-2 text-[12px] leading-relaxed text-muted" role="note">
        {jalur === 'akun'
          ? 'Pilih ini jika Anda sudah memiliki kredensial dari sekolah. NIS hanya dipakai sebagai username pada jalur akun, bukan pada jalur tamu.'
          : 'Pilih ini hanya untuk partisipasi sekali pakai. Identitas tamu selalu baru dan tidak dapat diklaim sebagai akun sekolah.'}
      </div>
      <div id="panel-masuk" role="tabpanel" aria-labelledby={jalur === 'akun' ? 'tab-akun' : 'tab-tamu'}>
        {jalur === 'akun' ? <AkunForm /> : <GuestForm />}
      </div>
    </AuthPortal>
  )
}

function AkunForm() {
  const nav = useNavigate()
  const [id, setId] = useState('')
  const [pw, setPw] = useState('')
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)

  async function submit(e: FormEvent) {
    e.preventDefault()
    setErr('')
    setBusy(true)
    try {
      const r = await studentLogin(id.trim(), pw)
      if (!r.access_token) {
        setErr('Server tidak mengembalikan sesi. Coba lagi.')
        setBusy(false)
        return
      }
      saveLocalProfile({
        id: r.student?.id,
        name: r.student?.name || id.trim(),
        sid: r.student?.nis || r.student?.username,
        isGuest: false,
      })
      nav('/s/exams', { replace: true })
    } catch (er) {
      setErr(errMessage(er))
      setBusy(false)
    }
  }

  return (
    <form onSubmit={submit} className="space-y-3.5">
      <TextField
        id="id"
        label="Username / NIS / Kode siswa"
        icon={<IconStudents size={17} />}
        value={id}
        onChange={e => setId(e.target.value)}
        autoComplete="username"
        placeholder="mis. siswa2001 / NIS: 2001"
        hint="Kredensial akun sekolah — berbeda dari sesi tamu anonim."
        required
      />
      <TextField
        id="pw"
        type="password"
        label="Kata sandi"
        icon={<IconKey size={17} />}
        value={pw}
        onChange={e => setPw(e.target.value)}
        autoComplete="current-password"
        placeholder="••••••••"
        required
      />
      {err && (
        <p role="alert" className="flex items-start gap-1.5 rounded border border-danger-line bg-danger-soft p-2 text-[13px] text-danger">
          <IconAlertCircle size={15} className="mt-0.5 shrink-0" />
          {err}
        </p>
      )}
      <button type="submit" className="btn btn-primary btn-block btn-lg" disabled={busy}>
        {busy ? 'Memproses…' : 'Masuk dengan akun sekolah'}
      </button>
      <p className="text-center text-[11px] leading-relaxed text-muted">
        Lupa kata sandi? Hubungi guru atau pengawas untuk direset. Tidak memiliki akun? Pilih tab Tamu anonim.
      </p>
    </form>
  )
}
