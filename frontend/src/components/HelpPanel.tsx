// Panel bantuan kontekstual (UX-06): mengikuti halaman aktif, langkah singkat,
// FAQ, salin detail dukungan tanpa data sensitif, dan tautan panduan cetak.
import { useState } from 'react'
import { Link, useLocation } from 'react-router-dom'
import { Modal } from './modal'
import { toast } from './toast'
import { IconBook, IconCopy, IconInfo } from './icons'
import { PRINTABLE_GUIDES, helpTopicForPath } from '@/lib/helpContent'

async function copyText(text: string): Promise<boolean> {
  try {
    if (navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(text)
      return true
    }
  } catch { /* fallback di bawah */ }
  try {
    const area = document.createElement('textarea')
    area.value = text
    area.setAttribute('readonly', '')
    area.style.position = 'fixed'
    area.style.opacity = '0'
    document.body.appendChild(area)
    area.select()
    const ok = document.execCommand('copy')
    area.remove()
    return ok
  } catch {
    return false
  }
}

export function HelpButton({ compact = false }: { compact?: boolean }) {
  const [open, setOpen] = useState(false)
  const loc = useLocation()
  const topic = helpTopicForPath(loc.pathname)
  const timeText = new Date().toLocaleString('id-ID', {
    day: '2-digit', month: 'short', year: 'numeric', hour: '2-digit', minute: '2-digit',
    hourCycle: 'h23', timeZone: 'Asia/Jakarta',
  })

  async function copySupportDetail() {
    const text = [
      'Nilayku — detail halaman untuk dukungan',
      `Topik bantuan: ${topic.title}`,
      `Halaman: ${loc.pathname}${loc.search}`,
      `Waktu: ${timeText} WIB`,
      `Peramban: ${typeof navigator === 'undefined' ? '—' : navigator.userAgent}`,
    ].join('\n')
    const ok = await copyText(text)
    toast(
      ok ? 'Detail halaman disalin — kirim ke admin/pengawas bila perlu bantuan.' : 'Gagal menyalin otomatis. Salin alamat halaman dari bilah peramban.',
      ok ? 'success' : 'error',
      { duration: ok ? 4500 : 0 },
    )
  }

  return (
    <>
      <button
        type="button"
        onClick={() => setOpen(true)}
        className="btn-quiet h-11 shrink-0 !px-2 text-xs text-muted"
        title="Bantuan halaman ini"
        aria-label="Buka bantuan halaman ini"
      >
        <IconInfo size={16} />
        {!compact && <span className="hidden lg:inline">Bantuan</span>}
      </button>

      <Modal
        open={open}
        onClose={() => setOpen(false)}
        title="Bantuan untuk halaman ini"
        footer={
          <div className="flex flex-wrap items-center justify-end gap-2">
            <button type="button" className="btn-ghost btn-sm" onClick={() => void copySupportDetail()}>
              <IconCopy size={13} /> Salin detail untuk admin/pengawas
            </button>
            <Link
              to={`/help?topic=${encodeURIComponent(topic.id)}`}
              className="btn-primary btn-sm"
              onClick={() => setOpen(false)}
            >
              Pusat bantuan
            </Link>
          </div>
        }
      >
        <div className="space-y-3">
          <div>
            <h3 className="text-sm font-bold">{topic.title}</h3>
            <p className="mt-0.5 text-xs leading-relaxed text-muted">{topic.summary}</p>
          </div>

          <div>
            <div className="section-label mb-1.5 flex items-center gap-1.5">
              <IconBook size={12} aria-hidden /> Langkah singkat
            </div>
            <ol className="list-decimal space-y-1.5 pl-5 text-[13px] leading-relaxed text-text">
              {topic.steps.map(step => <li key={step}>{step}</li>)}
            </ol>
          </div>

          {topic.faqs.length > 0 && (
            <div className="space-y-1.5">
              <div className="section-label">Pertanyaan umum</div>
              {topic.faqs.map(faq => (
                <details key={faq.q} className="rounded-md border border-border bg-canvas px-2.5 py-2 text-[13px]">
                  <summary className="cursor-pointer select-none font-semibold">{faq.q}</summary>
                  <p className="mt-1.5 leading-relaxed text-muted">{faq.a}</p>
                </details>
              ))}
            </div>
          )}

          <div className="rounded-md border border-border bg-canvas p-2.5 text-xs">
            <div className="mb-1 font-semibold">Panduan siap cetak</div>
            <div className="flex flex-wrap gap-x-3 gap-y-1">
              {PRINTABLE_GUIDES.map(guide => (
                <Link
                  key={guide.slug}
                  to={`/help?guide=${guide.slug}`}
                  className="lnk text-primary hover:underline"
                  onClick={() => setOpen(false)}
                >
                  {guide.title}
                </Link>
              ))}
            </div>
          </div>
        </div>
      </Modal>
    </>
  )
}
