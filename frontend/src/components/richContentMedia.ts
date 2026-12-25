import { authenticatedBlob, ObjectUrlRegistry } from '@/lib/authenticatedBlob'
import {
  isSupportedRichImageContentType,
  richMediaErrorText,
  RICH_MEDIA_ERROR_ATTRIBUTE,
  RICH_MEDIA_SRC_ATTRIBUTE,
} from './richContentUtils'

export type RichMediaLoader = (
  src: string,
  context: { scope: 'staff' | 'student'; signal: AbortSignal },
) => Promise<Blob>

function removeErrorPlaceholder(img: HTMLImageElement) {
  const next = img.nextElementSibling
  if (next?.hasAttribute(RICH_MEDIA_ERROR_ATTRIBUTE)) next.remove()
}

function errorDetail(error: unknown): string {
  if (error instanceof Error) return error.message
  const message = (error as { message?: unknown } | null)?.message
  return typeof message === 'string' ? message : ''
}

/** Hydrasi media dengan core blob bersama; cleanup abort + revoke ada di satu owner. */
export function loadRichContentMedia(
  container: HTMLElement,
  options: { scope: 'staff' | 'student'; loader?: RichMediaLoader },
): () => void {
  let cancelled = false
  const controllers = new Set<AbortController>()
  const objectUrls = new ObjectUrlRegistry()
  const images = Array.from(
    container.querySelectorAll<HTMLImageElement>(`img[${RICH_MEDIA_SRC_ATTRIBUTE}]`),
  )

  const releaseImageUrl = (img: HTMLImageElement) => {
    const current = img.getAttribute('src') ?? ''
    if (current.startsWith('blob:')) objectUrls.revoke(current)
  }

  const showError = (img: HTMLImageElement, detail = '') => {
    if (cancelled || !img.isConnected) return
    removeErrorPlaceholder(img)
    releaseImageUrl(img)
    img.hidden = true
    img.removeAttribute('src')
    img.removeAttribute('aria-busy')
    img.dataset.richMediaState = 'error'
    const base = richMediaErrorText(img.getAttribute('alt') ?? '')
    const text = detail.trim() ? `${base} ${detail.trim()}` : base
    const placeholder = img.ownerDocument.createElement('span')
    placeholder.className = 'rich-media-error'
    placeholder.setAttribute(RICH_MEDIA_ERROR_ATTRIBUTE, 'true')
    placeholder.setAttribute('role', 'img')
    placeholder.setAttribute('aria-label', text)
    placeholder.setAttribute('contenteditable', 'false')
    placeholder.textContent = text
    img.insertAdjacentElement('afterend', placeholder)
  }

  const listeners = new Map<HTMLImageElement, () => void>()
  for (const img of images) {
    removeErrorPlaceholder(img)
    releaseImageUrl(img)
    img.hidden = false
    img.removeAttribute('src')
    img.dataset.richMediaState = 'loading'
    img.setAttribute('aria-busy', 'true')
    const source = img.getAttribute(RICH_MEDIA_SRC_ATTRIBUTE) ?? ''

    const onError = () => {
      if (img.dataset.richMediaState === 'loaded') {
        showError(img, 'Format gambar tidak dapat dibaca.')
      }
    }
    img.addEventListener('error', onError)
    listeners.set(img, onError)

    const controller = new AbortController()
    controllers.add(controller)
    const load = async () => {
      try {
        const blob = options.loader
          ? await options.loader(source, { scope: options.scope, signal: controller.signal })
          : await authenticatedBlob(source, options.scope, {
              headers: { Accept: 'image/*' },
              signal: controller.signal,
            })
        if (!isSupportedRichImageContentType(blob.type)) {
          throw new Error('Respons media bukan format gambar yang didukung.')
        }
        if (cancelled || controller.signal.aborted || !img.isConnected) return
        const objectUrl = objectUrls.open(blob)
        removeErrorPlaceholder(img)
        img.hidden = false
        img.src = objectUrl
        img.dataset.richMediaState = 'loaded'
        img.removeAttribute('aria-busy')
      } catch (error) {
        if (cancelled || controller.signal.aborted) return
        showError(img, errorDetail(error))
      } finally {
        controllers.delete(controller)
      }
    }
    void load()
  }

  return () => {
    cancelled = true
    for (const controller of controllers) controller.abort()
    for (const [img, listener] of listeners) img.removeEventListener('error', listener)
    objectUrls.clear()
  }
}
