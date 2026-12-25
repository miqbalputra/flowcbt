import { decodeEntities, sanitizeRich } from '../lib/sanitize.ts'

export const RICH_MEDIA_SRC_ATTRIBUTE = 'data-rich-media-src'
export const RICH_MEDIA_ERROR_ATTRIBUTE = 'data-rich-media-error'
export const INTERNAL_MEDIA_PREFIX = '/api/v1/media/'

const SAFE_IMAGE_CONTENT_TYPES = new Set([
  'image/png',
  'image/jpeg',
  'image/gif',
  'image/webp',
])

/** Normalisasi defensif; sanitizeRich tetap menjadi boundary utama sebelum HTML dirender. */
export function normalizeInternalRichMediaSrc(value: unknown): string {
  const compact = decodeEntities(String(value ?? ''))
    .trim()
    .replace(/[\u0000-\u0020\u007f]/g, '')
  return compact.startsWith(INTERNAL_MEDIA_PREFIX) &&
    !compact.includes('\\') && !compact.includes('..')
    ? compact
    : ''
}

/**
 * Sanitasi HTML lalu netralkan src media internal sebelum dangerouslySetInnerHTML.
 * Tanpa langkah ini browser dapat mengirim request gambar tanpa Authorization
 * sebelum effect React sempat menggantinya dengan blob URL.
 */
export function prepareRichContentHtml(html: string, inline = false): string {
  let sanitized = sanitizeRich(html)
  if (inline && sanitized.startsWith('<p>') && sanitized.endsWith('</p>')) {
    const inner = sanitized.slice(3, -4)
    // renderInline menghasilkan satu fragmen teks; jangan merusak beberapa blok
    // apabila pemanggil keliru memberikan HTML rich block dengan inline=true.
    if (!/<\/?p\b/i.test(inner)) sanitized = inner
  }

  return sanitized.replace(/<img\b[^>]*>/gi, tag => {
    const match = /(?:^|\s)src="([^"]*)"/.exec(tag)
    if (!match) return tag
    const rawSrc = match[1]
    if (!normalizeInternalRichMediaSrc(rawSrc)) return tag
    // rawSrc berasal dari tag kanonik hasil sanitizeRich, sehingga escaping-nya
    // tetap utuh ketika dipindahkan ke atribut data sementara.
    return tag.replace(match[0], ` ${RICH_MEDIA_SRC_ATTRIBUTE}="${rawSrc}"`)
  })
}

export function isSupportedRichImageContentType(value: unknown): boolean {
  const mime = String(value ?? '').split(';', 1)[0].trim().toLowerCase()
  return SAFE_IMAGE_CONTENT_TYPES.has(mime)
}

export function richMediaErrorText(alt: string): string {
  const label = alt.trim()
  return `Gambar tidak dapat dimuat${label ? `: ${label}` : ''}`
}
