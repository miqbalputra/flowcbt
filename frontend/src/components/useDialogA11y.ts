import { useEffect, useRef, type RefObject } from 'react'

const FOCUSABLE = [
  'a[href]',
  'button:not([disabled])',
  'input:not([disabled]):not([type="hidden"])',
  'select:not([disabled])',
  'textarea:not([disabled])',
  '[contenteditable="true"]',
  '[tabindex]:not([tabindex="-1"])',
].join(',')

const stack: symbol[] = []
let lockCount = 0
let previousOverflow = ''
let previousAriaHidden: string | null = null
let rootHadInert = false

function lockBackground() {
  if (lockCount === 0) {
    const root = document.getElementById('root')
    previousOverflow = document.body.style.overflow
    previousAriaHidden = root?.getAttribute('aria-hidden') ?? null
    rootHadInert = root?.hasAttribute('inert') ?? false
    root?.setAttribute('inert', '')
    root?.setAttribute('aria-hidden', 'true')
    document.body.style.overflow = 'hidden'
  }
  lockCount += 1
}

function unlockBackground() {
  lockCount = Math.max(0, lockCount - 1)
  if (lockCount > 0) return
  const root = document.getElementById('root')
  if (root) {
    if (rootHadInert) root.setAttribute('inert', '')
    else root.removeAttribute('inert')
    if (previousAriaHidden === null) root.removeAttribute('aria-hidden')
    else root.setAttribute('aria-hidden', previousAriaHidden)
  }
  document.body.style.overflow = previousOverflow
}

function focusable(panel: HTMLElement): HTMLElement[] {
  return Array.from(panel.querySelectorAll<HTMLElement>(FOCUSABLE)).filter(el =>
    el.getAttribute('aria-hidden') !== 'true' && el.getClientRects().length > 0,
  )
}

/** Focus trap, Escape, scroll lock, inert background, dan return focus untuk dialog portal. */
export function useDialogA11y(
  open: boolean,
  onClose: () => void,
  panelRef: RefObject<HTMLElement | null>,
  initialFocusRef?: RefObject<HTMLElement | null>,
  closeOnEscape = true,
) {
  const closeRef = useRef(onClose)
  closeRef.current = onClose

  useEffect(() => {
    if (!open) return
    const token = Symbol('dialog')
    const previousFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null
    stack.push(token)
    lockBackground()

    const panel = panelRef.current
    const initial = initialFocusRef?.current ?? panel
    initial?.focus({ preventScroll: true })

    const onKey = (event: KeyboardEvent) => {
      if (stack[stack.length - 1] !== token) return
      if (event.key === 'Escape') {
        event.preventDefault()
        event.stopPropagation()
        if (closeOnEscape) closeRef.current()
        return
      }
      if (event.key !== 'Tab' || !panelRef.current) return
      const panelEl = panelRef.current
      const items = focusable(panelEl)
      if (items.length === 0) {
        event.preventDefault()
        panelEl.focus()
        return
      }
      const first = items[0]
      const last = items[items.length - 1]
      const active = document.activeElement
      if (active === panelEl || !panelEl.contains(active)) {
        event.preventDefault()
        const target = event.shiftKey ? last : first
        target.focus()
      } else if (event.shiftKey && active === first) {
        event.preventDefault()
        last.focus()
      } else if (!event.shiftKey && active === last) {
        event.preventDefault()
        first.focus()
      }
    }

    document.addEventListener('keydown', onKey, true)
    return () => {
      document.removeEventListener('keydown', onKey, true)
      const index = stack.lastIndexOf(token)
      if (index >= 0) stack.splice(index, 1)
      unlockBackground()
      if (previousFocus?.isConnected) previousFocus.focus({ preventScroll: true })
    }
  }, [open, panelRef, initialFocusRef, closeOnEscape])
}
