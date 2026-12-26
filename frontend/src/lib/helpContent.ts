// Konten bantuan kontekstual & panduan cetak (UX-06). Murni agar dapat diuji.
export type HelpFaq = { q: string; a: string }
export type HelpTopic = {
  id: string
  title: string
  summary: string
  /** Pola path yang memakai topik ini; urutan array menentukan prioritas. */
  patterns: RegExp[]
  steps: string[]
  faqs: HelpFaq[]
  keywords: string[]
}

export const HELP_TOPICS: HelpTopic[] = [
  {
    id: 'student-done',
    title: 'Menyelesaikan ujian & melihat nilai',
    summary: 'Memastikan jawaban sudah diterima server dan memahami status nilai.',
    patterns: [/^\/s\/attempt\/[^/]+\/(done|review)/, /^\/s\/history/],
    steps: [
      'Periksa status jawaban di halaman selesai: sudah diterima, masih mengirim, atau perlu dicoba lagi.',
      'Jika masih mengirim, biarkan halaman terbuka sampai internet tersambung; jawaban tetap aman di perangkat.',
      'Nilai bisa tampil sementara bila masih ada soal uraian yang menunggu koreksi guru.',
      'Jika status gagal lebih dari 10 menit, simpan tangkapan layar dan hubungi pengawas.',
    ],
    faqs: [
      { q: 'Apakah jawaban saya hilang bila internet putus saat mengirim?', a: 'Tidak. Jawaban tersimpan di perangkat dan akan dikirim otomatis saat internet kembali.' },
      { q: 'Mengapa nilai saya belum muncul?', a: 'Nilai dapat ditahan sampai guru merilisnya atau sampai koreksi uraian selesai.' },
    ],
    keywords: ['selesai', 'nilai', 'kirim', 'selesai ujian', 'riwayat', 'hasil'],
  },
  {
    id: 'student-attempt',
    title: 'Mengerjakan ujian dengan tenang',
    summary: 'Status jawaban, mode offline, tanda ragu-ragu, dan waktu ujian.',
    patterns: [/^\/s\/attempt\/[^/]+/],
    steps: [
      'Pilih jawaban seperti biasa; setiap perubahan langsung tersimpan di perangkat ini.',
      'Lihat indikator status di atas: Tersimpan di perangkat, Sedang dikirim, atau Sudah diterima server.',
      'Gunakan tombol Ragu-ragu untuk menandai soal yang ingin diperiksa lagi.',
      'Saat offline, tetap kerjakan soal; jawaban dikirim otomatis ketika internet kembali.',
      'Waktu berjalan mengikuti server, bukan jam perangkat.',
    ],
    faqs: [
      { q: 'Apa yang terjadi bila siswa offline?', a: 'Tidak ada internet. Jawabanmu tetap tersimpan di perangkat ini dan akan dikirim otomatis saat koneksi kembali.' },
      { q: 'Apakah saya bisa kembali ke soal sebelumnya?', a: 'Bisa, kecuali pengawas mengatur ujian menjadi satu arah. Navigasi bebas ditampilkan di halaman mulai.' },
    ],
    keywords: ['ujian', 'jawaban', 'offline', 'ragu', 'timer', 'waktu', 'soal'],
  },
  {
    id: 'student-start',
    title: 'Persiapan sebelum menekan Mulai',
    summary: 'Pemeriksaan perangkat, token, tata tertib, dan apa yang terjadi setelah mulai.',
    patterns: [/^\/s\/exams\/[^/]+\/start/],
    steps: [
      'Pastikan internet terhubung dan perangkat mendukung penyimpanan browser.',
      'Masukkan token ujian dari pengawas (4–12 karakter).',
      'Baca ringkasan tata tertib lalu centang persetujuan.',
      'Tekan Mulai Ujian: paket soal disimpan ke perangkat dan waktu mulai berjalan di server.',
    ],
    faqs: [
      { q: 'Kapan kode dan token ujian dibagikan?', a: 'Setelah ujian diterbitkan guru/pengawas. Kode dan token ada di halaman detail ujian, kartu ujian, atau pesan yang dibagikan pengawas.' },
      { q: 'Bagaimana jika internet putus setelah mulai?', a: 'Paket sudah tersimpan di perangkat. Kamu tetap bisa menjawab dan jawaban dikirim otomatis saat online.' },
    ],
    keywords: ['mulai', 'token', 'perangkat', 'tata tertib', 'pemeriksaan'],
  },
  {
    id: 'student-home',
    title: 'Masuk & daftar ujian siswa',
    summary: 'Pilihan akun sekolah atau tamu anonim serta daftar ujian yang tersedia.',
    patterns: [/^\/s\/login/, /^\/s\/exams/, /^\/s\/guest/, /^\/s\//],
    steps: [
      'Pilih tab Akun sekolah untuk memakai username/NIS dan kata sandi dari sekolah.',
      'Pilih Tamu anonim bila hanya memiliki kode ujian dan token dari pengawas.',
      'Di daftar ujian, tekan Mulai atau Lanjutkan untuk membuka halaman persiapan.',
      'Gunakan menu Riwayat untuk melihat nilai yang sudah dirilis.',
    ],
    faqs: [
      { q: 'Apa bedanya akun sekolah dan tamu anonim?', a: 'Akun sekolah menyimpan riwayat ke identitas siswa. Tamu anonim membuat sesi sekali pakai tanpa menautkan akun.' },
      { q: 'Lupa kata sandi?', a: 'Hubungi guru atau pengawas sekolah untuk mereset kata sandi.' },
    ],
    keywords: ['login', 'masuk', 'tamu', 'akun', 'daftar ujian', 'siswa'],
  },
  {
    id: 'question-editor',
    title: 'Menyusun soal di editor paket',
    summary: 'Tipe soal AKM, menyimpan draf, pratinjau, dan syarat terbit.',
    patterns: [/^\/question-sets\/[^/]+\/edit/],
    steps: [
      'Isi info paket (mata pelajaran, judul) lalu pilih tipe soal dari tombol Tambah Soal.',
      'Untuk pilihan ganda, klik bulatan di kiri opsi sebagai kunci; untuk PG kompleks centang semua jawaban benar.',
      'Tekan Ctrl/Cmd+S atau Simpan Draft kapan saja; status simpan tampil di header.',
      'Gunakan Pratinjau untuk melihat tampilan siswa sebelum menerbitkan.',
      'Perbaiki semua item di panel Publikasi yang masih bertanda belum lengkap, lalu Terbitkan.',
    ],
    faqs: [
      { q: 'Apa yang dimaksud tipe soal ini?', a: 'Pilihan Ganda punya satu jawaban benar; PG Kompleks bisa lebih dari satu; Menjodohkan memasangkan dua kolom; Isian jawaban singkat; Uraian dinilai dengan rubrik.' },
      { q: 'Apakah perubahan langsung terbit ke siswa?', a: 'Tidak. Simpan Draft hanya menyimpan perubahan; siswa memakai versi yang sudah diterbitkan sampai Anda menekan Terbitkan.' },
    ],
    keywords: ['soal', 'bank soal', 'tipe soal', 'pratinjau', 'simpan draft', 'terbit', 'pg', 'uraian'],
  },
  {
    id: 'question-sets',
    title: 'Bank soal & paket soal',
    summary: 'Membuat paket, menduplikasi, mengarsipkan, dan mengekspor soal.',
    patterns: [/^\/question-sets/],
    steps: [
      'Klik Buat Paket untuk mulai menyusun bank soal baru.',
      'Gunakan Buat soal pertama/editor untuk mengisi soal dan kunci jawaban.',
      'Duplikat menyalin paket beserta soalnya; Arsipkan menyembunyikan paket dari pilihan ujian baru.',
      'Terbitkan paket agar bisa dipilih saat membuat ujian.',
    ],
    faqs: [
      { q: 'Kapan paket soal harus diterbitkan?', a: 'Sebelum ujian diterbitkan. Ujian hanya bisa memakai paket berstatus Terbit.' },
    ],
    keywords: ['bank soal', 'paket', 'duplikat', 'arsip', 'ekspor'],
  },
  {
    id: 'exam-wizard',
    title: 'Membuat & menerbitkan ujian',
    summary: 'Template, peserta, jadwal WIB, aturan, dan pembagian kode/token.',
    patterns: [/^\/exams\/new/, /^\/exams\/[^/]+\/(cards|grading|cheating)/, /^\/exams\/[^/]+/, /^\/exams/],
    steps: [
      'Pilih template (Ulangan harian, Try out, Remedial) atau gunakan mode Atur lengkap.',
      'Pilih paket soal yang sudah terbit, lalu tentukan kelas/siswa peserta.',
      'Isi jadwal buka dan tutup dalam WIB; contoh tanggal panjang tampil di bawah isian.',
      'Periksa Ringkasan Berjalan dan daftar masalah kesiapan sebelum menekan Buat & Publish.',
      'Bagikan kode ujian dan token yang muncul setelah terbit, atau unduh Kartu Ujian.',
    ],
    faqs: [
      { q: 'Kapan kode ujian dibagikan?', a: 'Setelah ujian berhasil diterbitkan. Kode dan token muncul di layar sukses, halaman detail ujian, kartu ujian, dan pesan WhatsApp siap salin.' },
      { q: 'Apa yang terjadi bila siswa offline?', a: 'Setelah paket tersimpan, siswa tetap bisa menjawab; jawaban dikirim otomatis saat koneksi kembali.' },
      { q: 'Apakah draft ujian aman bila halaman tertutup?', a: 'Ya, progres wizard tersimpan di tab peramban ini dan dapat dilanjutkan.' },
    ],
    keywords: ['ujian', 'buat ujian', 'jadwal', 'token', 'kode ujian', 'kartu', 'peserta', 'template', 'publish'],
  },
  {
    id: 'live-control',
    title: 'Ruang Kendali Ujian (pantau live)',
    summary: 'Menemukan peserta yang perlu ditangani dan menjalankan aksi pengawas.',
    patterns: [/^\/reports\/live/, /^\/cheating/],
    steps: [
      'Lihat panel Perlu perhatian di atas daftar; peserta diurutkan berdasarkan dampak terbesar.',
      'Klik peserta untuk membuka baris detail, lalu gunakan filter kelas/status/pencarian bila perlu.',
      'Aksi + Waktu, Reset percobaan, dan Paksa selesai selalu meminta konfirmasi yang menyebut nama siswa.',
      'Hasil aksi tampil pada baris peserta; halaman memperbarui otomatis saat terhubung.',
    ],
    faqs: [
      { q: 'Apa arti Terputus?', a: 'Siswa sedang mengerjakan tetapi tidak ada aktivitas tercatat lebih dari 60 detik. Periksa perangkat atau koneksinya.' },
      { q: 'Apakah data selalu real-time?', a: 'Saat koneksi otomatis aktif, data berubah tanpa dimuat ulang. Jika terganggu, data disegarkan berkala.' },
    ],
    keywords: ['pantau', 'live', 'perlu perhatian', 'terputus', 'pelanggaran', 'paksa selesai', 'tambah waktu'],
  },
  {
    id: 'reports',
    title: 'Laporan & analisis',
    summary: 'Membaca nilai, riwayat ujian, analisis butir, dan ekspor.',
    patterns: [/^\/reports/],
    steps: [
      'Buka Laporan untuk ringkasan ujian berjalan dan arsip.',
      'Pilih Riwayat Ujian untuk memfilter mapel, status, dan rentang tanggal.',
      'Gunakan tombol XLSX/CSV/PDF untuk mengunduh rekap sesuai filter.',
      'Gunakan Track record siswa untuk melihat perjalanan nilai satu siswa.',
    ],
    faqs: [
      { q: 'Kapan nilai siswa muncul di laporan?', a: 'Setelah jawaban terkirim dan nilai dirilis; nilai uraian menunggu koreksi guru.' },
    ],
    keywords: ['laporan', 'nilai', 'riwayat', 'ekspor', 'analisis', 'statistik'],
  },
  {
    id: 'students',
    title: 'Mengelola siswa & impor massal',
    summary: 'Tambah satu siswa, impor Excel/CSV, berkas koreksi, dan aksi massal.',
    patterns: [/^\/students\/[^/]+/, /^\/students/, /^\/classes/],
    steps: [
      'Gunakan Tambah siswa untuk satu siswa, atau Impor banyak untuk file Excel/CSV.',
      'Unduh template, isi kolom Nama, Jenis Kelamin, Kelas, NIS, lalu unggah.',
      'Periksa pratinjau; baris error bisa diperbaiki lewat tombol Unduh berkas koreksi lalu unggah ulang.',
      'Pilih beberapa siswa untuk memindahkan kelas atau menghapus; ringkasan hasil tampil per siswa.',
    ],
    faqs: [
      { q: 'Kelas belum ada, apakah harus dibuat dulu?', a: 'Tidak. Kelas yang belum ada pada file impor dibuat otomatis.' },
      { q: 'Mengapa impor saya sebagian gagal?', a: 'Lihat kolom Catatan pada pratinjau dan unduh berkas koreksi; perbaiki baris tersebut lalu unggah ulang.' },
    ],
    keywords: ['siswa', 'impor', 'excel', 'csv', 'kelas', 'koreksi', 'pindah kelas', 'hapus'],
  },
  {
    id: 'dashboard',
    title: 'Dashboard & langkah persiapan',
    summary: 'Urutan menyiapkan ujian pertama dan membaca saran berikutnya.',
    patterns: [/^\/dashboard/],
    steps: [
      'Ikuti kartu Mulai dari sini: kelas → siswa → bank soal → ujian terbit.',
      'Tanda centang muncul otomatis dari data sekolah, bukan diisi manual.',
      'Gunakan Saran berikutnya untuk melihat tindakan paling relevan saat ini.',
      'Kartu panduan dapat ditutup kapan saja.',
    ],
    faqs: [
      { q: 'Mengapa panduan hilang?', a: 'Panduan disembunyikan setelah semua langkah selesai atau setelah Anda menutupnya.' },
    ],
    keywords: ['dashboard', 'mulai', 'panduan', 'langkah', 'saran'],
  },
  {
    id: 'telemetry',
    title: 'Telemetri produk & privasi',
    summary: 'Funnel tugas, Web Vitals, dan kesehatan sinkronisasi tanpa data pribadi.',
    patterns: [/^\/telemetry/],
    steps: [
      'Buka menu Telemetri untuk melihat ringkasan 30 hari terakhir.',
      'Panel Funnel menampilkan jumlah langkah berhasil dan error per tugas.',
      'Panel Web Vitals menampilkan p75 LCP, INP, dan CLS dari sampel pengguna nyata.',
      'Event tidak memuat nama, jawaban, token, atau isi soal; identitas memakai ID semu.',
    ],
    faqs: [
      { q: 'Bagaimana menonaktifkan telemetri di perangkat?', a: 'Atur localStorage flowcbt.telemetry.optout menjadi 1 pada peramban tersebut.' },
      { q: 'Berapa lama data disimpan?', a: 'Event telemetri dihapus otomatis setelah 90 hari oleh worker.' },
    ],
    keywords: ['telemetri', 'metrik', 'web vitals', 'privasi', 'funnel', 'performa'],
  },
  {
    id: 'billing',
    title: 'Langganan & kuota',
    summary: 'Paket aktif, kuota siswa/ujian, dan perpanjangan.',
    patterns: [/^\/billing/],
    steps: [
      'Lihat paket aktif dan sisa kuota di kartu Langganan.',
      'Pilih paket yang sesuai; selesaikan pembayaran melalui tautan yang tersedia.',
      'Jika kuota ujian habis, terbitkan ulang setelah paket/kredit bertambah.',
    ],
    faqs: [
      { q: 'Mengapa tombol Terbitkan ujian ditolak?', a: 'Kemungkinan kuota ujian paket sudah habis; periksa halaman Langganan.' },
    ],
    keywords: ['langganan', 'paket', 'kuota', 'billing', 'bayar', 'kredit'],
  },
  {
    id: 'settings',
    title: 'Pengaturan akun & keamanan',
    summary: 'Profil, ganti sandi, verifikasi dua langkah, dan kelola guru.',
    patterns: [/^\/settings/],
    steps: [
      'Perbarui nama/nomor HP lalu klik Simpan profil.',
      'Aktifkan Verifikasi dua langkah (2FA) dan simpan kode cadangan di tempat aman.',
      'Owner dapat menambah guru dan membatasi kelas yang dikelola.',
      'Tema terang/gelap tersimpan di perangkat ini.',
    ],
    faqs: [
      { q: 'Bagaimana bila kode cadangan 2FA hilang?', a: 'Gunakan kode cadangan yang tersisa, atau nonaktifkan lalu atur ulang 2FA dengan aplikasi authenticator.' },
    ],
    keywords: ['pengaturan', 'profil', 'password', '2fa', 'guru', 'tema', 'keamanan'],
  },
]

export function helpTopicsForPath(pathname: string): HelpTopic[] {
  const matches = HELP_TOPICS.filter(topic => topic.patterns.some(pattern => pattern.test(pathname)))
  const direct = matches.find(topic => topic.patterns[0]?.test(pathname))
  return matches.sort((a, b) => {
    if (a === direct) return -1
    if (b === direct) return 1
    return 0
  })
}

export function helpTopicForPath(pathname: string): HelpTopic {
  return helpTopicsForPath(pathname)[0] ?? HELP_TOPICS[HELP_TOPICS.length - 1]
}

export function searchHelp(query: string): HelpTopic[] {
  const tokens = query.trim().toLowerCase().split(/\s+/).filter(Boolean)
  if (!tokens.length) return []
  return HELP_TOPICS.map(topic => {
    const haystack = [
      topic.title, topic.summary, topic.keywords.join(' '), topic.steps.join(' '),
      topic.faqs.map(f => `${f.q} ${f.a}`).join(' '),
    ].join(' ').toLowerCase()
    if (!tokens.every(token => haystack.includes(token))) return null
    const title = topic.title.toLowerCase()
    const score = tokens.every(token => title.includes(token)) ? 3
      : tokens.some(token => topic.keywords.some(k => k.toLowerCase().includes(token))) ? 2 : 1
    return { topic, score }
  }).filter((item): item is { topic: HelpTopic; score: number } => item !== null)
    .sort((a, b) => b.score - a.score || a.topic.title.localeCompare(b.topic.title, 'id'))
    .map(item => item.topic)
}

export type PrintableGuide = {
  slug: string
  title: string
  intro: string
  sections: { heading: string; items: string[] }[]
}

export const PRINTABLE_GUIDES: PrintableGuide[] = [
  {
    slug: 'persiapan-hari-ujian',
    title: 'Persiapan Hari Ujian',
    intro: 'Daftar periksa singkat untuk guru dan operator sekolah sebelum peserta mulai mengerjakan.',
    sections: [
      {
        heading: 'H-1 sampai H-2',
        items: [
          'Pastikan kelas, siswa, dan paket soal sudah terisi benar.',
          'Terbitkan ujian dan periksa jadwal buka/tutup dalam WIB.',
          'Unduh atau bagikan kartu ujian berisi kode ujian, token, dan tautan masuk.',
          'Siapkan ruang ujian dengan listrik dan jaringan internet yang memadai.',
        ],
      },
      {
        heading: '30 menit sebelum mulai',
        items: [
          'Buka halaman Pantauan Live untuk ujian yang akan berjalan.',
          'Pastikan token aktif dan peserta sudah menerima kode/token.',
          'Ingatkan peserta: jangan menutup atau menghapus data peramban selama ujian.',
          'Cek perangkat peserta; gunakan peramban modern yang mendukung penyimpanan lokal.',
        ],
      },
      {
        heading: 'Saat ujian berjalan',
        items: [
          'Pantau panel Perlu perhatian untuk peserta terputus, pelanggaran, atau belum mulai.',
          'Gunakan + Waktu atau Paksa selesai hanya setelah konfirmasi dan sesuai tata tertib.',
          'Bila internet sekolah terganggu, peserta tetap dapat menjawab dan jawaban dikirim otomatis.',
          'Bila ada masalah, catat nama peserta, waktu, dan pesan yang tampil untuk dukungan.',
        ],
      },
    ],
  },
  {
    slug: 'panduan-siswa',
    title: 'Panduan Siswa',
    intro: 'Langkah singkat yang bisa dicetak atau dibagikan kepada peserta sebelum ujian.',
    sections: [
      {
        heading: 'Sebelum mulai',
        items: [
          'Pastikan peramban terhubung internet dan jangan menggunakan mode penyamaran.',
          'Masukkan kode ujian dan token dari pengawas, lalu pilih Mulai atau Lanjutkan.',
          'Baca tata tertib, centang persetujuan, lalu tekan Mulai Ujian.',
          'Tunggu sampai halaman soal terbuka; paket soal disimpan di perangkatmu.',
        ],
      },
      {
        heading: 'Saat mengerjakan',
        items: [
          'Pilih jawaban; setiap perubahan tersimpan otomatis di perangkat.',
          'Lihat indikator status: Tersimpan di perangkat, Sedang dikirim, atau Sudah diterima server.',
          'Tandai soal ragu-ragu agar mudah diperiksa lagi.',
          'Bila internet putus, tetap kerjakan. Jawaban dikirim otomatis saat internet kembali.',
          'Waktu mengikuti server; jangan menunggu sampai waktu habis untuk menekan Selesai.',
        ],
      },
      {
        heading: 'Setelah selesai',
        items: [
          'Tekan Selesai Ujian, periksa ringkasan, lalu konfirmasi kirim.',
          'Tunggu sampai status jawaban “Sudah diterima server”.',
          'Jangan tutup atau hapus data peramban sebelum status terkirim.',
          'Bila muncul pesan gagal, coba lagi atau hubungi pengawas dengan menunjukkan tangkapan layar.',
        ],
      },
    ],
  },
]

export function guideBySlug(slug: string): PrintableGuide | undefined {
  return PRINTABLE_GUIDES.find(guide => guide.slug === slug)
}
