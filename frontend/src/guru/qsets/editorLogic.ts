// Logika murni editor bank soal (dipisah dari komponen agar bisa diuji).
// Kontrak server: tipe kanonik mcq/mcq_complex/matching/short_answer/essay,
// kunci di answer_key. Editor memakai nama ramah pg/pg_kompleks/menjodohkan/
// isian/uraian.
import { htmlToText, renderRich } from '../../lib/sanitize.ts'

export type EditorQuestionType = 'pg' | 'pg_kompleks' | 'menjodohkan' | 'isian' | 'uraian'
export type Dict = Record<string, any>

export const LETTERS = ['A', 'B', 'C', 'D', 'E'] as const
export const EDITOR_TYPES: EditorQuestionType[] = ['pg', 'pg_kompleks', 'menjodohkan', 'isian', 'uraian']

/** Contoh singkat tiap tipe AKM untuk membantu guru memilih tipe. */
export const QUESTION_EXAMPLES: Record<EditorQuestionType, string> = {
  pg: 'Contoh: “Hasil 12 × 8 adalah …” dengan satu jawaban benar.',
  pg_kompleks: 'Contoh: “Manakah pernyataan yang benar?” — centang lebih dari satu.',
  menjodohkan: 'Contoh: pasangkan “Indonesia — Jakarta”, “Jepang — Tokyo”.',
  isian: 'Contoh: “Ibu kota Indonesia adalah …” dengan jawaban singkat “Jakarta”.',
  uraian: 'Contoh: “Jelaskan penyebab banjir dan solusinya.” Dinilai dengan rubrik.',
}

export const asDict = (v: unknown): Dict => (v && typeof v === 'object' ? (v as Dict) : {})
export const asList = (v: unknown): Dict[] => (Array.isArray(v) ? v.map(asDict) : [])

export function strArr(v: unknown): string[] {
  if (!Array.isArray(v)) return []
  return v
    .map(x => {
      if (typeof x === 'string' || typeof x === 'number') return String(x)
      const o = asDict(x)
      return String(o.value ?? o.text ?? o.label ?? o.id ?? '')
    })
    .filter(Boolean)
}

let uid = 0
export function newQuestion(type: EditorQuestionType): Dict {
  uid += 1
  const base: Dict = { _uid: `q${uid}`, type, body: '', points: 1 }
  if (type === 'pg') {
    base.options = LETTERS.slice(0, 2).map(l => ({ label: l, text: '' }))
    base.key = ''
    base.shuffle_options = false
  } else if (type === 'pg_kompleks') {
    base.options = LETTERS.slice(0, 2).map(l => ({ label: l, text: '' }))
    base.correct = [] as string[]
    base.scoring = 'all'
    base.shuffle_options = false
  } else if (type === 'menjodohkan') {
    base.pairs = [{ left: '', right: '' }, { left: '', right: '' }]
    base.scoring = 'all'
  } else if (type === 'isian') {
    base.keys = ['']
  } else {
    base.rubric = ''
  }
  return base
}

export function duplicateQuestion(q: Dict): Dict {
  uid += 1
  return { ...q, _uid: `q${uid}`, id: undefined }
}

const FROM_SERVER: Record<string, EditorQuestionType> = {
  mcq: 'pg',
  mcq_complex: 'pg_kompleks',
  matching: 'menjodohkan',
  short_answer: 'isian',
  essay: 'uraian',
  pg: 'pg',
  pg_kompleks: 'pg_kompleks',
  menjodohkan: 'menjodohkan',
  isian: 'isian',
  uraian: 'uraian',
}

const TO_SERVER: Record<string, string> = {
  pg: 'mcq',
  pg_kompleks: 'mcq_complex',
  menjodohkan: 'matching',
  isian: 'short_answer',
  uraian: 'essay',
}

/** Normalisasi soal dari API ke bentuk editor (options/key/pairs/keys/rubric). */
export function fromServerQuestion(raw: Dict): Dict {
  const q = { ...raw }
  const type = FROM_SERVER[String(q.type ?? '')] ?? 'pg'
  const key = asDict(q.answer_key)
  q.type = type
  const sid = String(q.stimulus_id ?? q.stimuli_id ?? '')
  if (sid) {
    q.stimulus_id = sid
    q.stimuli_id = sid
  }
  q.body = renderRich(String(q.body ?? ''))
  q.explanation = htmlToText(String(q.explanation ?? ''))
  if (type === 'pg' || type === 'pg_kompleks') {
    q.options = asList(q.options).map((o, i) => ({
      label: String(o.label ?? o.id ?? LETTERS[i] ?? ''),
      text: htmlToText(String(o.text ?? '')),
    }))
    q.shuffle_options = Boolean(q.shuffle_options)
  }
  if (type === 'pg') q.key = String(key.correct ?? q.key ?? '')
  if (type === 'pg_kompleks') {
    q.correct = strArr(key.correct ?? q.correct)
    q.scoring = String(q.scoring_mode ?? '') === 'partial' ? 'partial' : 'all'
  }
  if (type === 'menjodohkan') {
    q.pairs = asList(key.pairs ?? q.pairs).map(p => ({
      left: htmlToText(String(p.left ?? '')),
      right: htmlToText(String(p.right ?? '')),
    }))
    q.scoring = String(q.scoring_mode ?? '') === 'partial' ? 'partial' : 'all'
  }
  if (type === 'isian') q.keys = strArr(key.answers ?? q.keys).map(htmlToText)
  if (type === 'uraian') q.rubric = htmlToText(String(key.rubric ?? q.rubric ?? ''))
  return q
}

/** Ganti tipe soal mempertahankan teks, poin, pembahasan, wacana, opsi PG. */
export function changeQuestionType(q: Dict, type: EditorQuestionType): Dict {
  if (String(q.type) === type) return q
  const prevType = String(q.type)
  const next = newQuestion(type)
  const keep: Dict = {
    _uid: q._uid,
    type,
    body: q.body ?? '',
    points: q.points ?? 1,
    explanation: q.explanation ?? '',
  }
  if (q.stimulus_id ?? q.stimuli_id) keep.stimulus_id = q.stimulus_id ?? q.stimuli_id
  if (typeof q.id === 'string' && q.id) keep.id = q.id
  const wasPg = prevType === 'pg' || prevType === 'pg_kompleks'
  if (wasPg && (type === 'pg' || type === 'pg_kompleks') && asList(q.options).length) {
    keep.options = asList(q.options)
  }
  return { ...next, ...keep }
}

export function compactOptions(q: Dict): { options: { id: string; text: string }[]; relabel: Record<string, string> } {
  const raw = asList(q.options).map((o, i) => ({
    id: String(o.label ?? LETTERS[i] ?? ''),
    text: String(o.text ?? '').trim(),
  }))
  const kept = raw.filter(o => o.text)
  const relabel: Record<string, string> = {}
  const options = kept.map((o, i) => {
    const id = LETTERS[i] ?? o.id
    relabel[o.id] = id
    return { id, text: o.text }
  })
  return { options, relabel }
}

export function questionPayload(q: Dict): Dict {
  const type = String(q.type ?? 'pg')
  const key: Dict = {}
  const payload: Dict = {
    type: TO_SERVER[type] ?? 'mcq',
    body: String(q.body ?? ''),
    points: Number(q.points) || 1,
    explanation: String(q.explanation ?? ''),
  }
  if (q.stimulus_id ?? q.stimuli_id) payload.stimulus_id = String(q.stimulus_id ?? q.stimuli_id)
  if (type === 'pg' || type === 'pg_kompleks') {
    const { options, relabel } = compactOptions(q)
    payload.options = options
    payload.shuffle_options = Boolean(q.shuffle_options)
    if (type === 'pg') key.correct = relabel[String(q.key ?? '')] ?? ''
    else key.correct = strArr(q.correct).map(l => relabel[l]).filter(Boolean)
  }
  if (type === 'menjodohkan') {
    const pairs = asList(q.pairs)
      .map(pr => ({ left: String(pr.left ?? '').trim(), right: String(pr.right ?? '').trim() }))
      .filter(pr => pr.left && pr.right)
    key.pairs = pairs
    payload.options = {
      left: pairs.map(pr => pr.left),
      right: pairs.map(pr => pr.right),
    }
  }
  if (type === 'isian') key.answers = strArr(q.keys).map(v => v.trim()).filter(Boolean)
  if (type === 'uraian') key.rubric = String(q.rubric ?? '')
  payload.answer_key = key
  payload.scoring_mode = type === 'pg_kompleks' || type === 'menjodohkan'
    ? (String(q.scoring ?? 'all') === 'partial' ? 'partial' : 'all_or_nothing')
    : 'all_or_nothing'
  if (typeof q.id === 'string' && q.id) payload.id = q.id
  return payload
}

export function payloadProblem(q: Dict, index: number): string {
  const n = index + 1
  const type = String(q.type ?? 'pg')
  if (!htmlToText(String(q.body ?? '')).trim()) return `Soal ${n}: teks soal masih kosong.`
  if (type === 'pg' || type === 'pg_kompleks') {
    const filled = asList(q.options).filter(o => String(o.text ?? '').trim()).length
    if (filled < 2) return `Soal ${n}: isi minimal 2 pilihan jawaban.`
    if (type === 'pg' && !String(q.key ?? '')) return `Soal ${n}: pilih kunci jawaban (klik bulatan di kiri opsi).`
    if (type === 'pg_kompleks' && strArr(q.correct).length === 0) return `Soal ${n}: centang minimal satu jawaban benar.`
  }
  if (type === 'menjodohkan') {
    const pairs = asList(q.pairs).filter(pr => String(pr.left ?? '').trim() && String(pr.right ?? '').trim())
    if (pairs.length < 2) return `Soal ${n}: isi minimal 2 pasangan (kiri dan kanan).`
  }
  if (type === 'isian' && strArr(q.keys).filter(k => k.trim()).length === 0) {
    return `Soal ${n}: isi minimal satu kunci jawaban.`
  }
  return ''
}

export function keyProblem(q: Dict): string {
  if (!htmlToText(String(q.body ?? '')).trim()) return 'Teks soal masih kosong'
  if (q.type === 'pg' && !String(q.key ?? '')) return 'Kunci jawaban PG belum dipilih'
  if (q.type === 'pg_kompleks' && strArr(q.correct).length === 0) return 'Minimal satu kunci PG kompleks'
  if (q.type === 'menjodohkan' && asList(q.pairs).filter(p => String(p.left ?? '').trim() && String(p.right ?? '').trim()).length < 1) {
    return 'Minimal satu pasangan lengkap (kiri & kanan)'
  }
  if (q.type === 'isian' && strArr(q.keys).length === 0) return 'Minimal satu kunci isian'
  return ''
}

export function infoProblem(info: Dict): string {
  if (!String(info.title ?? '').trim()) return 'Judul paket wajib diisi'
  if (!String(info.subject_name ?? '').trim()) return 'Mata pelajaran wajib diisi'
  return ''
}
