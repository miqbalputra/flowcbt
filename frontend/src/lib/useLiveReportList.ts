// Satu sumber data untuk daftar ujian berjalan di Dashboard, indeks Laporan,
// dan halaman Laporan Live. Stream aktif menggantikan polling; polling hanya
// menjadi cadangan saat koneksi otomatis gagal.
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from './api'
import { useLiveStream } from './useLiveStream'
import { unwrap } from '@/guru/types'

export function useLiveReportList(pollMs = 30_000) {
  const qc = useQueryClient()
  const status = useLiveStream('/reports/live/stream', {}, data => {
    qc.setQueryData(['reports', 'live'], data)
  })
  const query = useQuery({
    queryKey: ['reports', 'live'],
    queryFn: async () => unwrap(await api('/reports/live')),
    refetchInterval: status === 'live' ? false : pollMs,
  })
  return { liveStatus: status, ...query }
}
