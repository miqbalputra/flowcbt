// Komponen presentasi editor bank soal (dipisah dari halaman utama agar
// tanggung jawab jelas: modal pilih tipe & panel kesiapan terbit).
import { Modal } from '@/components/modal'
import { Callout, Panel, ProgressBar } from '../ui'
import { IconCheck } from '@/components/icons'
import { QTYPES, type QType } from '../types'
import { QUESTION_EXAMPLES } from './editorLogic'

export function QuestionTypeModal({
  open, onClose, onPick,
}: {
  open: boolean
  onClose: () => void
  onPick: (type: QType) => void
}) {
  return (
    <Modal open={open} onClose={onClose} title="Tambah soal — pilih tipe">
      <p className="mb-3 text-sm text-muted">
        Pilih tipe soal. Setelah ditambahkan, isi teks &amp; kunci di kartu soal, lalu gunakan tombol
        Pratinjau untuk melihat tampilan siswa sebelum menyimpan.
      </p>
      <div className="grid grid-cols-1 gap-2">
        {QTYPES.map(t => (
          <button
            key={t.value}
            type="button"
            className="flex min-h-11 items-start gap-2.5 rounded-md border border-border bg-surface px-3 py-2 text-left text-sm transition-colors hover:border-primary hover:bg-primary-soft"
            onClick={() => onPick(t.value)}
          >
            <span aria-hidden className="mt-0.5 flex h-7 w-7 shrink-0 items-center justify-center rounded border border-border bg-canvas text-primary">
              <t.ico size={15} />
            </span>
            <span className="min-w-0">
              <span className="block font-semibold">{t.label}</span>
              <span className="mt-0.5 block text-xs leading-snug text-muted">
                {QUESTION_EXAMPLES[t.value as keyof typeof QUESTION_EXAMPLES]}
              </span>
            </span>
          </button>
        ))}
      </div>
    </Modal>
  )
}

export function PublishPanel({
  infoWarning, problemList, questionsCount, readyCount, busy, loading, published,
  onJump, onSave, onPublish, onUnpublish,
}: {
  infoWarning: string
  problemList: { no: number; message: string }[]
  questionsCount: number
  readyCount: number
  busy: boolean
  loading: boolean
  published: boolean
  onJump: (no: number) => void
  onSave: () => void
  onPublish: () => void
  onUnpublish: () => void
}) {
  return (
    <Panel title="Publikasi" icon={<IconCheck size={15} />}>
      <div className="space-y-3">
        <div>
          <div className="mb-1 flex items-center justify-between gap-2 text-xs">
            <span className="text-muted">Kelengkapan soal</span>
            <span className="mono font-semibold">{readyCount}/{questionsCount}</span>
          </div>
          <ProgressBar
            value={readyCount}
            max={Math.max(1, questionsCount)}
            tone={questionsCount > 0 && problemList.length === 0 ? 'success' : 'warn'}
            label="Kelengkapan soal"
          />
          <p className="hint mt-1">Soal dihitung lengkap bila teks dan kunci jawabannya terisi.</p>
        </div>

        {infoWarning && <Callout tone="warn" title="Info paket belum lengkap">{infoWarning}</Callout>}

        {problemList.length > 0 ? (
          <Callout tone="warn" title={`${problemList.length} soal belum siap terbit`}>
            <ul className="mt-1 space-y-0.5">
              {problemList.slice(0, 5).map(p => (
                <li key={p.no}>
                  <button
                    type="button"
                    className="text-left font-semibold underline decoration-primary/40 underline-offset-2 hover:!text-primary"
                    onClick={() => onJump(p.no)}
                  >
                    <span className="mono">#{p.no}</span> {p.message}
                  </button>
                </li>
              ))}
              {problemList.length > 5 && (
                <li className="text-muted">dan {problemList.length - 5} soal lainnya…</li>
              )}
            </ul>
          </Callout>
        ) : questionsCount > 0 ? (
          <Callout tone="success" title="Siap diterbitkan">Semua soal sudah punya teks dan kunci jawaban.</Callout>
        ) : (
          <Callout tone="info" title="Belum ada soal">Tambahkan minimal satu soal sebelum menerbitkan paket.</Callout>
        )}

        <div className="space-y-2">
          <button type="button" className="btn-ghost btn-block" disabled={busy || loading} onClick={onSave}>
            {busy ? 'Menyimpan…' : 'Simpan Draft'}
          </button>
          {published ? (
            <button type="button" className="btn-ghost btn-block" disabled={busy} onClick={onUnpublish}>
              Tarik Terbit
            </button>
          ) : (
            <button type="button" className="btn-primary btn-block" disabled={busy || loading} onClick={onPublish}>
              Publish
            </button>
          )}
          <p className="hint">Draft bisa disimpan kapan saja; publish memerlukan kunci jawaban lengkap.</p>
        </div>
      </div>
    </Panel>
  )
}
