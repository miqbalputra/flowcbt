// Pusat bantuan & panduan cetak (UX-06). Dapat dibuka dari area guru maupun siswa.
import { useMemo, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { LogoMark } from '@/components/icons'
import { ThemeToggle } from '@/components/ThemeToggle'
import {
  HELP_TOPICS, PRINTABLE_GUIDES, guideBySlug, searchHelp, type HelpTopic,
} from '@/lib/helpContent'

function Steps({ topic }: { topic: HelpTopic }) {
  return (
    <>
      <h2 className="text-xl font-bold tracking-tight">{topic.title}</h2>
      <p className="mt-1 text-sm leading-relaxed text-muted">{topic.summary}</p>

      <h3 className="section-label mt-5">Langkah singkat</h3>
      <ol className="mt-2 list-decimal space-y-2 pl-5 text-sm leading-relaxed">
        {topic.steps.map(step => <li key={step}>{step}</li>)}
      </ol>

      {topic.faqs.length > 0 && (
        <>
          <h3 className="section-label mt-5">Pertanyaan umum</h3>
          <div className="mt-2 space-y-2">
            {topic.faqs.map(faq => (
              <details key={faq.q} className="rounded-md border border-border bg-canvas px-3 py-2.5 text-sm">
                <summary className="cursor-pointer select-none font-semibold">{faq.q}</summary>
                <p className="mt-1.5 leading-relaxed text-muted">{faq.a}</p>
              </details>
            ))}
          </div>
        </>
      )}
    </>
  )
}

export default function HelpCenter() {
  const nav = useNavigate()
  const [params, setParams] = useSearchParams()
  const topicId = params.get('topic') ?? ''
  const guideSlug = params.get('guide') ?? ''
  const [query, setQuery] = useState('')
  const selectedTopic = useMemo(
    () => HELP_TOPICS.find(topic => topic.id === topicId) ?? null,
    [topicId],
  )
  const selectedGuide = guideSlug ? guideBySlug(guideSlug) ?? null : null
  const searchResults = query.trim().length >= 2 ? searchHelp(query) : []

  function showHome() {
    setQuery('')
    setParams({}, { replace: true })
  }

  function goBack() {
    if (window.history.length > 1) nav(-1)
    else nav('/dashboard')
  }

  return (
    <div className="min-h-dvh bg-bg text-text">
      <header className="no-print sticky top-0 z-30 border-b border-border bg-surface">
        <div className="mx-auto flex h-14 max-w-4xl items-center gap-2 px-4">
          <LogoMark size={22} />
          <div className="min-w-0">
            <div className="text-[13px] font-bold leading-tight">Nilayku</div>
            <div className="text-[10px] text-muted">Pusat Bantuan</div>
          </div>
          <div className="ml-auto flex items-center gap-1.5">
            <button type="button" className="btn-ghost btn-sm" onClick={goBack}>Kembali</button>
            <button type="button" className="btn-ghost btn-sm" onClick={() => window.print()}>
              Cetak halaman
            </button>
            <ThemeToggle />
          </div>
        </div>
      </header>

      <main id="main-content" tabIndex={-1} className="mx-auto w-full max-w-4xl px-4 py-6 outline-none print:max-w-none print:p-0">
        {topicId && selectedTopic ? (
          <section className="rounded-lg border border-border bg-surface p-5 print:border-0 print:p-0">
            <button type="button" className="no-print btn-quiet btn-sm mb-3" onClick={showHome}>
              ← Semua bantuan
            </button>
            <Steps topic={selectedTopic} />
          </section>
        ) : selectedGuide ? (
          <section className="rounded-lg border border-border bg-surface p-5 print:border-0 print:p-0">
            <button type="button" className="no-print btn-quiet btn-sm mb-3" onClick={showHome}>
              ← Semua bantuan
            </button>
            <article>
              <div className="section-label">Panduan siap cetak</div>
              <h1 className="mt-1 text-2xl font-bold tracking-tight">{selectedGuide.title}</h1>
              <p className="mt-1.5 text-sm leading-relaxed text-muted">{selectedGuide.intro}</p>
              <div className="mt-5 space-y-5">
                {selectedGuide.sections.map(section => (
                  <section key={section.heading} className="break-inside-avoid">
                    <h2 className="text-base font-bold">{section.heading}</h2>
                    <ul className="mt-2 space-y-1.5 text-sm leading-relaxed">
                      {section.items.map(item => (
                        <li key={item} className="flex items-start gap-2">
                          <span aria-hidden className="mt-1.5 h-1.5 w-1.5 shrink-0 rounded-full bg-primary" />
                          <span>{item}</span>
                        </li>
                      ))}
                    </ul>
                  </section>
                ))}
              </div>
              <p className="mt-6 border-t border-border pt-3 text-[11px] text-muted">
                Nilayku — Ujian tenang, nilai jelas. · dicetak dari Pusat Bantuan
              </p>
            </article>
          </section>
        ) : (
          <div className="space-y-6">
            <div>
              <div className="section-label">Bantuan & panduan</div>
              <h1 className="mt-1 text-2xl font-bold tracking-tight">Pusat Bantuan Nilayku</h1>
              <p className="mt-1.5 text-sm leading-relaxed text-muted">
                Cari jawaban berdasarkan tugas atau topik. Panduan di bawah juga dapat dicetak dan dibagikan ke guru, operator, atau siswa.
              </p>
            </div>

            <div className="no-print">
              <label className="label" htmlFor="help-search">Cari bantuan</label>
              <input
                id="help-search"
                type="search"
                className="input"
                value={query}
                onChange={e => setQuery(e.target.value)}
                placeholder="mis. kode ujian, offline, impor siswa, tipe soal…"
              />
              {query.trim().length >= 2 && (
                <div className="mt-2 rounded-md border border-border bg-surface p-2">
                  {searchResults.length === 0 ? (
                    <p className="px-1 py-2 text-sm text-muted">Belum ada bantuan yang cocok. Coba kata kunci lain atau hubungi admin/pengawas.</p>
                  ) : (
                    <ul className="space-y-1">
                      {searchResults.map(topic => (
                        <li key={topic.id}>
                          <button
                            type="button"
                            className="flex min-h-11 w-full flex-col items-start rounded-md px-2.5 py-1.5 text-left hover:bg-canvas"
                            onClick={() => setParams({ topic: topic.id }, { replace: true })}
                          >
                            <span className="text-sm font-semibold">{topic.title}</span>
                            <span className="text-xs text-muted">{topic.summary}</span>
                          </button>
                        </li>
                      ))}
                    </ul>
                  )}
                </div>
              )}
            </div>

            <section>
              <h2 className="text-base font-bold">Panduan siap cetak</h2>
              <div className="mt-2 grid gap-3 sm:grid-cols-2">
                {PRINTABLE_GUIDES.map(guide => (
                  <article key={guide.slug} className="rounded-lg border border-border bg-surface p-4">
                    <h3 className="text-sm font-bold">{guide.title}</h3>
                    <p className="mt-1 text-xs leading-relaxed text-muted">{guide.intro}</p>
                    <div className="no-print mt-3 flex gap-2">
                      <button
                        type="button"
                        className="btn-primary btn-sm"
                        onClick={() => setParams({ guide: guide.slug }, { replace: true })}
                      >
                        Buka panduan
                      </button>
                    </div>
                  </article>
                ))}
              </div>
            </section>

            <section>
              <h2 className="text-base font-bold">Topik bantuan</h2>
              <div className="mt-2 grid gap-2 sm:grid-cols-2">
                {HELP_TOPICS.map(topic => (
                  <button
                    key={topic.id}
                    type="button"
                    className="no-print flex min-h-11 flex-col items-start rounded-md border border-border bg-surface p-3 text-left transition-colors hover:border-primary hover:bg-primary-soft/30"
                    onClick={() => setParams({ topic: topic.id }, { replace: true })}
                  >
                    <span className="text-sm font-semibold">{topic.title}</span>
                    <span className="mt-0.5 text-xs leading-snug text-muted">{topic.summary}</span>
                  </button>
                ))}
              </div>
            </section>
          </div>
        )}
      </main>
    </div>
  )
}
