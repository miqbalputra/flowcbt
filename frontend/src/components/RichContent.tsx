// Render HTML rich yang sudah dibuat oleh renderRich/renderInline.
// Media internal selalu dimuat dengan Bearer token lalu diganti menjadi blob URL.
import {
  useCallback,
  useEffect,
  useMemo,
  useRef,
  type HTMLAttributes,
} from 'react'
import { getAccessToken } from '@/lib/api'
import { loadRichContentMedia, type RichMediaLoader } from './richContentMedia'
import { prepareRichContentHtml } from './richContentUtils'

export type { RichMediaLoader } from './richContentMedia'
export type RichContentScope = 'staff' | 'student'

export type RichContentProps = Omit<
  HTMLAttributes<HTMLElement>,
  'children' | 'dangerouslySetInnerHTML'
> & {
  /** Hasil renderRich/renderInline; komponen selalu menyanitasi ulang nilai ini. */
  html: string
  /** Pilih partisi token; siswa wajib meneruskan scope="student". */
  scope: RichContentScope
  /** Pertahankan fragmen inline dari renderInline tanpa wrapper <p>. */
  inline?: boolean
  /** Default div; gunakan span untuk opsi/fragmen inline. */
  as?: 'div' | 'span'
  /** Opsional untuk cache/offline; default tetap fetch Bearer dan validasi HTTP/MIME. */
  mediaLoader?: RichMediaLoader
}

export function RichContent({
  html,
  scope,
  inline = false,
  as = 'div',
  mediaLoader,
  ...rest
}: RichContentProps) {
  const containerRef = useRef<HTMLElement | null>(null)
  const setContainer = useCallback((node: HTMLElement | null) => {
    containerRef.current = node
  }, [])
  const preparedHtml = useMemo(() => prepareRichContentHtml(html, inline), [html, inline])
  const accessToken = getAccessToken(scope).trim()

  useEffect(() => {
    const container = containerRef.current
    if (!container) return
    return loadRichContentMedia(container, { scope, loader: mediaLoader })
  }, [preparedHtml, scope, accessToken, mediaLoader])

  const shared = {
    ...rest,
    ref: setContainer,
    dangerouslySetInnerHTML: { __html: preparedHtml },
  }
  return as === 'span' ? <span {...shared} /> : <div {...shared} />
}

export default RichContent
