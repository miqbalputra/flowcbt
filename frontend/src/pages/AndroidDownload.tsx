// Halaman unduhan APK Android Nilayku untuk peserta yang membuka ujian dari
// browser mobile. APK disajikan statis di /downloads/nilayku-android.apk.
import { Link } from 'react-router-dom'

export default function AndroidDownload() {
  return (
    <main id="main-content" className="mx-auto min-h-dvh w-full max-w-2xl px-5 py-10">
      <div className="card space-y-5">
        <div>
          <p className="section-label">Aplikasi peserta</p>
          <h1 className="mt-1 text-2xl font-bold tracking-tight">Nilayku untuk Android</h1>
          <p className="mt-1 text-sm font-semibold text-primary">Ujian tenang, nilai jelas.</p>
          <p className="mt-2 text-sm leading-relaxed text-muted">
            Ujian tertentu mewajibkan peserta membuka ujian dari aplikasi Android Nilayku.
            Aplikasi memeriksa kesiapan perangkat (Usage Access, DND, Lokasi/GPS, status root)
            sebelum ujian dimulai. Data yang dikirim hanya status boolean — tanpa koordinat GPS
            dan tanpa daftar aplikasi.
          </p>
        </div>

        <div className="rounded-md border border-border bg-canvas p-4">
          <h2 className="text-sm font-bold">Pemasangan</h2>
          <ol className="mt-2 list-decimal space-y-1.5 pl-5 text-sm leading-relaxed text-muted">
            <li>Unduh berkas APK di bawah ini dari perangkat Android.</li>
            <li>Buka berkas APK; jika diminta, izinkan pemasangan dari sumber ini atau browser.</li>
            <li>Pasang dan buka aplikasi <b className="text-text">Nilayku Ujian</b>.</li>
            <li>Lengkapi layar <b className="text-text">Persiapan Ujian → Status Perangkat</b>, lalu masuk dan pilih ujian.</li>
          </ol>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <a className="btn-primary" href="/downloads/nilayku-android.apk" download>
            Unduh APK Nilayku
          </a>
          <Link className="btn-ghost" to="/s/login">Buka halaman masuk siswa</Link>
        </div>

        <p className="text-xs leading-relaxed text-muted">
          Minimum Android 8.0 (API 26). Jika tautan unduhan belum tersedia atau pemasangan
          terkendala, hubungi pengawas/guru mata pelajaran. Jangan pasang APK dari sumber
          selain alamat resmi sekolah.
        </p>
      </div>
    </main>
  )
}
