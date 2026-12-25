import type { LiveStreamStatus } from '@/lib/useLiveStream'

/** Indikator sumber data yang ramah pengguna: tersambung otomatis atau
 *  diperbarui berkala. Istilah internal (SSE/polling) tidak ditampilkan. */
const LABEL: Record<LiveStreamStatus, { text: string; cls: string; title: string }> = {
  live: {
    text: 'Diperbarui otomatis',
    cls: 'border-success-line bg-success-soft text-success',
    title: 'Data terhubung dan berubah tanpa perlu memuat ulang halaman.',
  },
  connecting: {
    text: 'Menyambungkan…',
    cls: 'border-warn-line bg-warn-soft text-warn',
    title: 'Sedang menyiapkan pembaruan otomatis.',
  },
  polling: {
    text: 'Diperbarui berkala',
    cls: 'border-border bg-canvas text-muted',
    title: 'Pembaruan otomatis sedang tidak tersedia. Data disegarkan setiap 30 detik.',
  },
}

export function LiveStatusBadge({ status, className = '' }: { status: LiveStreamStatus; className?: string }) {
  const item = LABEL[status]
  return (
    <span
      className={`badge border ${item.cls} ${className}`.trim()}
      title={item.title}
      data-live-status={status}
    >
      <span aria-hidden className="h-1.5 w-1.5 rounded-full bg-current" />
      {item.text}
    </span>
  )
}
