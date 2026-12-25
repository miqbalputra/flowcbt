// sanitize — TEKS SOAL: teks biasa + format ringan (tebal/miring/daftar/pangkat).
//
// Guru TIDAK menulis tag HTML: kotak teks soal kini WYSIWYG (RichEditor) yang
// menyimpan HTML aman dari allowlist di bawah. Teks tanpa tag tetap didukung
// (data lama & soal yang diketik apa adanya) lewat renderText().
//
// Keputusan produk: guru TIDAK menulis tag HTML. Semua teks (soal, wacana,
// opsi, pasangan menjodohkan) disimpan apa adanya sebagai teks biasa; FE yang
// mengubahnya menjadi HTML aman saat render:
//
//   • semua teks di-escape lebih dulu → tidak ada tag kiriman pengguna yang
//     lolos, jadi XSS mustahil (PRD §12 tetap terpenuhi, lebih ketat dari
//     whitelist tag versi lama);
//   • DAFTAR OTOMATIS: baris "1. …"/"1) …" → <ol>, "a. …" → <ol type="a">,
//     "- …"/"• …" → <ul>; baris menjorok menyambung butir terakhir;
//   • baris kosong memisahkan paragraf, baris lain disambung dengan <br>;
//   • HURUF KAPITAL OTOMATIS di awal teks, awal tiap baris, dan setelah
//     ".", "!", "?" (tidak menyentuh angka: "5 km" tetap kecil).
//
// Data lama dari masa "boleh HTML sederhana" tidak rusak: htmlToText()
// mengubah <p>/<br>/<li> dsb. menjadi teks biasa lebih dulu.

const NAMED_ENTITIES: Record<string, string> = {
  nbsp: ' ',
  amp: '&',
  lt: '<',
  gt: '>',
  quot: '"',
  apos: "'",
  ndash: '–',
  mdash: '—',
  hellip: '…',
  bull: '•',
}

/** Escape karakter HTML — satu-satunya jalan keluar teks pengguna ke DOM. */
export function escapeHtml(s: string): string {
  return String(s ?? '')
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
}

/** Ubah entitas HTML (&lt; &amp; &#8217; …) menjadi karakter aslinya (sekali jalan). */
export function decodeEntities(s: string): string {
  return String(s ?? '').replace(/&(#\d{1,6}|#[xX][0-9a-fA-F]{1,6}|[a-zA-Z]{2,8});/g, (all, code: string) => {
    if (code[0] === '#') {
      const hex = code[1] === 'x' || code[1] === 'X'
      const n = hex ? parseInt(code.slice(2), 16) : parseInt(code.slice(1), 10)
      return Number.isFinite(n) && n > 0 && n <= 0x10ffff ? String.fromCodePoint(n) : all
    }
    const v = NAMED_ENTITIES[code.toLowerCase()]
    return v === undefined ? all : v
  })
}

/** Teks lama masih memakai HTML sederhana? (hanya untuk kompatibilitas data lama) */
export function looksLikeHtml(s: string): boolean {
  return /<\/?(?:p|br|div|ul|ol|li|b|strong|i|em|u|s|strike|del|sub|sup|code|table|thead|tbody|tfoot|tr|td|th|caption|img|h[1-6])\b[^>]*>/i.test(String(s ?? ''))
}

/**
 * HTML sederhana (data lama / impor CSV) → teks biasa.
 * Aman untuk teks biasa juga: hanya meng-escape-balik entitas.
 */
export function htmlToText(raw: string): string {
  let s = String(raw ?? '')
  if (!s) return ''
  if (looksLikeHtml(s)) {
    s = s
      .replace(/<\s*br\s*\/?\s*>/gi, '\n')
      .replace(/<\s*(?:hr|img)\b[^>]*>/gi, '')
      .replace(/<\s*li\b[^>]*>/gi, '\n- ') // butir HTML lama → penanda teks biasa
      .replace(/<\s*\/\s*(?:p|div|tr|h[1-6]|blockquote|table|ul|ol)\s*>/gi, '\n')
      .replace(/<\s*(?:p|div|h[1-6]|blockquote|table|ul|ol)\b[^>]*>/gi, '\n')
      .replace(/<\s*\/\s*(?:td|th)\s*>/gi, ' | ') // tabel lama → kolom dipisah " | "
      .replace(/<[^>]*>/g, '') // sisa tag dibuang
    s = decodeEntities(s)
  } else {
    s = decodeEntities(s)
  }
  return s
    .replace(/\r\n?/g, '\n')
    .replace(/[ \t]+$/gm, '') // spasi di ujung baris
    .replace(/^\n+/, '')
    .replace(/\n{3,}/g, '\n\n')
    .replace(/[ \t]+$/, '')
}

/**
 * Huruf kapital otomatis: awal teks, awal tiap baris, setelah ".", "!", "?"
 * yang diikuti spasi/baris baru. Penanda daftar ("1. ", "- ") dilewati,
 * dan baris yang dimulai angka dibiarkan ("5 km" tidak jadi "5 Km").
 * Panjang teks TIDAK berubah → posisi kursor aman.
 */
export function autoCapitalize(input: string): string {
  // NBSP (U+00A0) muncul dari contenteditable saat spasi di ujung baris;
  // disamakan jadi spasi biasa agar aturan "setelah . ! ?" tetap berlaku.
  const s = String(input ?? '').replace(/\u00a0/g, ' ')
  if (!s) return ''
  let out = ''
  let atStart = true // sedang di posisi awal kalimat/baris?
  for (let i = 0; i < s.length; i++) {
    const ch = s[i]
    if (ch === '\n') {
      out += ch
      atStart = true
      continue
    }
    if (atStart) {
      // spasi/tab di awal baris: tetap menunggu huruf pertama
      if (ch === ' ' || ch === '\t') {
        out += ch
        continue
      }
      // penanda daftar "1. ", "2) ", "a. ", "ii. ", "- ", "• " dilewati utuh
      // (huruf penanda dibiarkan apa adanya, kata sesudahnya tetap dikapitalkan)
      const marker = /^(?:[A-Za-z][.)]|[ivxlc]{2,6}[.)]|\d{1,3}[.)]|[-*•·])[ \t]+/.exec(s.slice(i))
      if (marker) {
        out += marker[0]
        i += marker[0].length - 1
        continue
      }
      if (ch >= 'a' && ch <= 'z') {
        out += ch.toUpperCase()
        atStart = false
        continue
      }
      if (ch >= 'A' && ch <= 'Z') {
        out += ch
        atStart = false
        continue
      }
      if (ch >= '0' && ch <= '9') {
        // baris dimulai angka → jangan kapitalkan kata berikutnya
        out += ch
        atStart = false
        continue
      }
      // tanda kutip/kurung: tetap menunggu huruf pertama
      out += ch
      continue
    }
    out += ch
    if ((ch === '.' || ch === '!' || ch === '?') && /[ \t\n]/.test(s[i + 1] ?? '')) atStart = true
  }
  return out
}

/** Satu baris butir daftar: [indent, nomor, butir, huruf, spasi, isi] */
const LIST_ITEM_RE = /^([ \t]*)(?:(\d{1,3})[.)]|([-*•·])|([A-Za-z])[.)])([ \t]+)(.*)$/
const LETTER_ITEM_RE = /^[ \t]*[A-Za-z][.)][ \t]+/

type Block =
  | { t: 'p'; lines: string[] }
  | { t: 'ul'; items: string[] }
  | { t: 'ol'; start: number; style: '1' | 'a' | 'A'; items: string[] }

/** Pecah teks biasa menjadi blok paragraf + daftar (angka, butir, huruf). */
export function parseBlocks(text: string): Block[] {
  const lines = String(text ?? '').replace(/\r\n?/g, '\n').replace(/\u00a0/g, ' ').split('\n')
  const blocks: Block[] = []
  let para: string[] | null = null
  let list: Block | null = null

  const flushPara = () => {
    if (para && para.length) blocks.push({ t: 'p', lines: para })
    para = null
  }
  const flushList = () => {
    if (list) blocks.push(list)
    list = null
  }

  for (let i = 0; i < lines.length; i++) {
    const line = lines[i].replace(/[ \t]+$/, '')

    if (!line.trim()) {
      flushPara()
      flushList()
      continue
    }

    const m = LIST_ITEM_RE.exec(line)
    const alpha = m?.[4] ?? ''
    // daftar huruf hanya dianggap daftar bila baris berikutnya juga butir huruf
    // (atau daftar huruf sedang terbuka — butir terakhir tidak putus)
    const letterList = Boolean(alpha) && (
      LETTER_ITEM_RE.test(lines[i + 1] ?? '') ||
      Boolean(list && list.t === 'ol' && list.style !== '1')
    )

    if (m && (m[2] || m[3] || letterList)) {
      const isNumber = Boolean(m[2])
      const isBullet = Boolean(m[3])
      const style: '1' | 'a' | 'A' = isNumber ? '1' : alpha === alpha.toUpperCase() ? 'A' : 'a'
      const start = isNumber ? Number(m[2]) : alpha.toLowerCase().charCodeAt(0) - 96
      const item = m[6]
      if (list && !isBullet && list.t === 'ol' && list.style === style) {
        list.items.push(item)
      } else if (list && isBullet && list.t === 'ul') {
        list.items.push(item)
      } else {
        flushPara()
        flushList()
        list = isBullet
          ? { t: 'ul', items: [item] }
          : { t: 'ol', start: start || 1, style, items: [item] }
      }
      continue
    }

    // baris menjorok saat daftar terbuka → sambungan butir terakhir
    if (list && /^[ \t]/.test(line)) {
      const idx = list.items.length - 1
      list.items[idx] = `${list.items[idx]}\n${line.trim()}`
      continue
    }

    flushList()
    const plain = line.replace(/^[ \t]+/, '')
    if (para) para.push(plain)
    else para = [plain]
  }

  flushPara()
  flushList()
  return blocks
}

function renderItem(s: string): string {
  return `<li>${escapeHtml(s).replace(/\n/g, '<br>')}</li>`
}

function renderBlocks(blocks: Block[]): string {
  let html = ''
  for (const b of blocks) {
    if (b.t === 'p') {
      html += `<p>${b.lines.map(escapeHtml).join('<br>')}</p>`
    } else if (b.t === 'ul') {
      html += `<ul>${b.items.map(renderItem).join('')}</ul>`
    } else {
      const start = b.start !== 1 ? ` start="${b.start}"` : ''
      // `type` untuk fallback bawaan browser; `data-marker` untuk CSS kita
      // (atribut type cocok case-insensitive, jadi a/A tak bisa dibedakan).
      const type = b.style !== '1' ? ` type="${b.style}" data-marker="${b.style}"` : ''
      html += `<ol${type}${start}>${b.items.map(renderItem).join('')}</ol>`
    }
  }
  return html
}

/**
 * Teks biasa → HTML aman (paragraf + daftar otomatis + kapital otomatis).
 * Dipakai untuk badan soal dan isi wacana.
 */
export function renderText(raw: string): string {
  const text = autoCapitalize(htmlToText(raw))
  if (!text.trim()) return ''
  return renderBlocks(parseBlocks(text))
}

/* ------------------------------------------------------------------ *
 * MODE KAYA (format) — B / I / U / daftar / pangkat, seperti Google Form
 * ------------------------------------------------------------------ */

/** Tag yang boleh muncul dari editor/import + pemetaan ke tag kanonik. */
const RICH_TAGS: Record<string, string> = {
  b: 'b', strong: 'b',
  i: 'i', em: 'i',
  u: 'u',
  s: 's', strike: 's', del: 's',
  sup: 'sup', sub: 'sub', code: 'code',
  br: 'br', p: 'p', div: 'p', ul: 'ul', ol: 'ol', li: 'li',
  table: 'table', thead: 'thead', tbody: 'tbody', tfoot: 'tfoot',
  tr: 'tr', td: 'td', th: 'th', caption: 'caption', img: 'img',
}
const RICH_VOID = new Set(['br', 'img'])
const RAW_TEXT_TAGS = new Set(['script', 'style', 'iframe', 'object', 'embed', 'svg', 'math', 'template'])

/** Teks di antara tag: escape + baris baru lama tetap dihormati. */
function richText(t: string): string {
  if (!t) return ''
  const clean = t.replace(/\r\n?/g, '\n').replace(/[ \t]*\n[ \t]*/g, '\n')
  return escapeHtml(clean).replace(/\n/g, '<br>')
}

function escapeAttr(value: string): string {
  return escapeHtml(value).replace(/"/g, '&quot;').replace(/'/g, '&#39;')
}

/** Rapikan hasil tanpa membungkus tabel dalam paragraf yang tidak valid. */
function tidyRich(html: string): string {
  let out = html
  for (let n = 0; n < 3; n++) {
    out = out.replace(/<(b|i|u|s|sup|sub)>\s*<\/\1>/gi, '')
  }
  out = out.replace(/<br\s*\/?>\s*<\/(p|li)>/gi, '</$1>').replace(/<(p|li)>\s*<br\s*\/?\s*>/gi, '<$1>')
  out = out.replace(/<p>\s*<\/p>/gi, '')
  const hasBlock = /<(p|ul|ol|li|table|thead|tbody|tfoot|tr|td|th|caption)\b/i.test(out)
  if (!hasBlock && out.trim()) out = `<p>${out}</p>`
  return out.trim()
}

/** Temukan > di luar tanda kutip; > di dalam atribut tidak memotong tag. */
function findTagEnd(source: string, start: number): number {
  let quote = ''
  for (let i = start + 1; i < source.length; i++) {
    const char = source[i]
    if (quote) {
      if (char === quote) quote = ''
    } else if (char === '"' || char === "'") {
      quote = char
    } else if (char === '>') {
      return i
    }
  }
  return -1
}

/** Parser atribut kecil; hasil selalu dibangun ulang, bukan disalin mentah. */
function parseAttributes(source: string): Map<string, string> {
  const attrs = new Map<string, string>()
  let i = 0
  while (i < source.length) {
    while (i < source.length && /[\s/]/.test(source[i])) i++
    if (i >= source.length) break
    const start = i
    while (i < source.length && !/[\s=/>]/.test(source[i])) i++
    const name = source.slice(start, i).toLowerCase()
    if (!name) { i++; continue }
    while (i < source.length && /\s/.test(source[i])) i++
    let value = ''
    if (source[i] === '=') {
      i++
      while (i < source.length && /\s/.test(source[i])) i++
      const quote = source[i] === '"' || source[i] === "'" ? source[i] : ''
      if (quote) {
        i++
        const valueStart = i
        while (i < source.length && source[i] !== quote) i++
        value = source.slice(valueStart, i)
        if (source[i] === quote) i++
      } else {
        const valueStart = i
        while (i < source.length && !/\s/.test(source[i])) i++
        value = source.slice(valueStart, i)
      }
    }
    // Sesuai perilaku HTML, atribut duplikat pertama yang dipakai.
    if (/^[a-z_:][a-z0-9_.:-]*$/.test(name) && !attrs.has(name)) attrs.set(name, value)
  }
  return attrs
}

function numericAttr(value: string | undefined, min: number, max: number): string | undefined {
  if (value === undefined || value.trim() === '') return undefined
  const number = Number(value)
  return Number.isInteger(number) && number >= min && number <= max ? String(number) : undefined
}

/** Hanya media internal dan data raster base64; SVG/data aktif ditolak. */
function safeImageSrc(value: string | undefined): string {
  if (!value) return ''
  const decoded = decodeEntities(value).trim()
  const compact = decoded.replace(/[\u0000-\u0020\u007f]/g, '')
  if (compact.startsWith('/api/v1/media/') && !compact.includes('\\') && !compact.includes('..')) return compact
  if (/^data:image\/(?:png|jpe?g|gif|webp);base64,[a-z0-9+/=]+$/i.test(compact)) return compact
  return ''
}

function renderOpenTag(name: string, attrs: Map<string, string>): string {
  if (name === 'img') {
    const src = safeImageSrc(attrs.get('src'))
    if (!src) return ''
    let out = `<img src="${escapeAttr(src)}" alt="${escapeAttr(decodeEntities(attrs.get('alt') ?? ''))}"`
    const title = attrs.get('title')
    if (title !== undefined) out += ` title="${escapeAttr(decodeEntities(title))}"`
    const width = numericAttr(attrs.get('width'), 1, 5000)
    const height = numericAttr(attrs.get('height'), 1, 5000)
    if (width) out += ` width="${width}"`
    if (height) out += ` height="${height}"`
    const loading = attrs.get('loading')?.toLowerCase()
    if (loading === 'lazy' || loading === 'eager') out += ` loading="${loading}"`
    return out + '>'
  }
  if (name === 'td' || name === 'th') {
    let out = `<${name}`
    const colspan = numericAttr(attrs.get('colspan'), 1, 100)
    const rowspan = numericAttr(attrs.get('rowspan'), 1, 100)
    if (colspan) out += ` colspan="${colspan}"`
    if (rowspan) out += ` rowspan="${rowspan}"`
    const scope = attrs.get('scope')?.toLowerCase()
    if (scope && ['row', 'col', 'rowgroup', 'colgroup'].includes(scope)) out += ` scope="${scope}"`
    return out + '>'
  }
  if (name === 'ol') {
    let out = '<ol'
    const start = numericAttr(attrs.get('start'), -9999, 9999)
    const type = attrs.get('type')
    if (start) out += ` start="${start}"`
    if (type && ['1', 'a', 'A', 'i', 'I'].includes(type)) out += ` type="${type}"`
    const marker = attrs.get('data-marker')
    if (marker === 'a' || marker === 'A') out += ` data-marker="${marker}"`
    return out + '>'
  }
  return `<${name}>`
}

/**
 * HTML bebas → HTML aman berformat. Tag/atribut dibangun ulang dari allowlist;
 * konten script/style/embedded aktif dibuang beserta isinya.
 */
export function sanitizeRich(raw: string): string {
  const source = String(raw ?? '')
  if (!source) return ''
  let out = ''
  let i = 0
  while (i < source.length) {
    const lt = source.indexOf('<', i)
    if (lt < 0) {
      out += richText(decodeEntities(source.slice(i)))
      break
    }
    if (lt > i) out += richText(decodeEntities(source.slice(i, lt)))
    i = lt
    if (source.startsWith('<!--', i)) {
      const end = source.indexOf('-->', i + 4)
      i = end < 0 ? source.length : end + 3
      continue
    }
    const end = findTagEnd(source, i)
    if (end < 0) {
      // Tag tidak lengkap diperlakukan sebagai teks, bukan dibuang diam-diam.
      out += richText(decodeEntities(source.slice(i)))
      break
    }
    const token = source.slice(i + 1, end)
    const match = /^\s*(\/?)\s*([a-zA-Z][a-zA-Z0-9-]*)/.exec(token)
    if (!match) {
      if (/^\s*[!?]/.test(token)) { i = end + 1; continue }
      out += '&lt;'
      i += 1
      continue
    }
    const closing = match[1] === '/'
    const name = match[2].toLowerCase()
    if (RAW_TEXT_TAGS.has(name)) {
      if (closing) { i = end + 1; continue }
      const close = new RegExp(`</\\s*${name}(?:\\s[^>]*)?>`, 'ig')
      close.lastIndex = end + 1
      const found = close.exec(source)
      i = found ? close.lastIndex : source.length
      continue
    }
    const mapped = RICH_TAGS[name]
    if (mapped) {
      if (closing) {
        if (!RICH_VOID.has(mapped)) out += `</${mapped}>`
      } else {
        out += renderOpenTag(mapped, parseAttributes(token.slice(match[0].length)))
      }
    }
    i = end + 1
  }
  return tidyRich(out)
}

/**
 * Render teks soal untuk siswa/guru:
 * - teks biasa (data lama, ketikan apa adanya) → paragraf + daftar otomatis;
 * - HTML berformat dari editor → disanitasi (allowlist) saja.
 */
export function renderRich(raw: string): string {
  const s = String(raw ?? '')
  if (!s.trim()) return ''
  return looksLikeHtml(s) ? sanitizeRich(s) : renderText(s)
}

/** Satu baris pendek (opsi jawaban, kolom menjodohkan) → HTML aman tanpa blok. */
export function renderInline(raw: string): string {
  const text = autoCapitalize(htmlToText(raw)).replace(/\s*\n+\s*/g, ' ').trim()
  return escapeHtml(text)
}
