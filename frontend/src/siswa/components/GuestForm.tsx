// Formulir tamu anonim. Tidak ada lookup kartu, NIS, autofill identitas, atau
// matching ke akun terdaftar: backend selalu membuat identitas is_guest=true baru.
import { useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { guestLogin } from '../lib/student-api'
import { errMessage, rememberExamToken, saveLocalProfile } from '../lib/util'
import { TextField } from './SiswaLayout'
import {
  IconAlertCircle, IconClass, IconExam, IconInfo, IconKey, IconStudents,
} from '@/components/icons'

export function GuestForm() {
  const nav = useNavigate()
  const [examCode, setExamCode] = useState('')
  const [token, setToken] = useState('')
  const [name, setName] = useState('')
  const [cls, setCls] = useState('')
  const [gender, setGender] = useState('')
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)
  const busyRef = useRef(false)

  async function submit(e: React.FormEvent) {
    e.preventDefault()
    if (busyRef.current) return
    setErr('')
    const displayName = name.trim()
    if (displayName.length < 2 || displayName.length > 120) {
      setErr('Nama tampilan wajib diisi 2–120 karakter.')
      return
    }
    if (!gender) {
      setErr('Pilih jenis kelamin untuk melanjutkan sebagai tamu.')
      return
    }
    busyRef.current = true
    setBusy(true)
    try {
      const r = await guestLogin({
        exam_code: examCode.trim(),
        token: token.trim(),
        name: displayName,
        gender,
        // Hanya snapshot label tampilan; bukan bukti kelas/akun dan tidak
        // digunakan untuk mencocokkan siswa terdaftar.
        class_name: cls.trim() || undefined,
      })
      saveLocalProfile({ name: r.student?.name || displayName, isGuest: true })
      rememberExamToken(token)
      nav('/s/exams', { replace: true })
    } catch (er) {
      const code = (er as { code?: string })?.code
      setErr(code === 'ACCOUNT_LOGIN_REQUIRED' || code === 'GUEST_NOT_ALLOWED'
        ? 'Ujian ini memerlukan login akun sekolah. Pilih tab Akun sekolah dan gunakan username/NIS/kode siswa + kata sandi.'
        : errMessage(er))
      busyRef.current = false
      setBusy(false)
    }
  }

  return (
    <form onSubmit={submit} className="space-y-3.5">
      <div className="flex items-start gap-2 rounded-md border border-primary-line bg-primary-soft p-3 text-[12.5px] leading-relaxed text-text" role="note">
        <IconInfo size={16} className="mt-0.5 shrink-0 text-primary" />
        <div>
          <strong className="font-semibold">Tamu anonim — identitas baru untuk sesi ini.</strong>
          <p className="mt-1 text-muted">
            Nama dan kelas hanya label tampilan. Tidak ada pencocokan NIS/kartu atau penggabungan ke akun terdaftar.
            Jika Anda memiliki akun sekolah, pilih tab <b>Akun sekolah</b> agar riwayat tersimpan pada akun tersebut.
          </p>
        </div>
      </div>

      <div className="grid grid-cols-1 gap-3.5 sm:grid-cols-2">
        <TextField
          id="ec"
          label="Kode ujian"
          icon={<IconExam size={17} />}
          mono
          value={examCode}
          onChange={e => setExamCode(e.target.value.toUpperCase())}
          placeholder="DEMO01"
          autoComplete="off"
          required
        />
        <TextField
          id="tk"
          label="Token ujian"
          icon={<IconKey size={17} />}
          mono
          value={token}
          onChange={e => setToken(e.target.value.toUpperCase())}
          placeholder="••••••"
          autoComplete="off"
          required
        />
      </div>
      <TextField
        id="nm"
        label="Nama tampilan"
        icon={<IconStudents size={17} />}
        value={name}
        onChange={e => setName(e.target.value)}
        autoComplete="off"
        placeholder="Nama yang ditampilkan kepada pengawas"
        minLength={2}
        maxLength={120}
        required
        hint="Tidak dipakai untuk mencari atau menautkan akun sekolah."
      />
      <div className="grid grid-cols-1 gap-3.5 sm:grid-cols-2">
        <TextField
          id="cl"
          label="Kelas (opsional)"
          icon={<IconClass size={17} />}
          value={cls}
          onChange={e => setCls(e.target.value)}
          placeholder="mis. X IPA 1"
          maxLength={120}
          hint="Label tampilan saja, bukan verifikasi kelas."
        />
        <div>
          <label className="auth-label" htmlFor="gd">Jenis kelamin</label>
          <select
            id="gd"
            className="auth-input"
            value={gender}
            onChange={e => setGender(e.target.value)}
            required
          >
            <option value="">Pilih…</option>
            <option value="L">Laki-laki</option>
            <option value="P">Perempuan</option>
          </select>
        </div>
      </div>
      {err && (
        <p role="alert" className="flex items-start gap-1.5 rounded border border-danger-line bg-danger-soft p-2 text-[13px] text-danger">
          <IconAlertCircle size={15} className="mt-0.5 shrink-0" />
          {err}
        </p>
      )}
      <button type="submit" className="btn btn-primary btn-block btn-lg" disabled={busy}>
        {busy ? 'Membuat sesi tamu…' : 'Masuk sebagai tamu anonim'}
      </button>
      <p className="text-center text-[11px] leading-relaxed text-muted">
        Sesi tamu tidak dapat dikembalikan ke akun sekolah setelah ujian. Gunakan login akun jika Anda membutuhkan riwayat dan identitas terverifikasi.
      </p>
    </form>
  )
}
