// Modal portal — bottom sheet pada mobile, dialog terpusat pada desktop.
import { useId, useRef, type ReactNode, type RefObject } from 'react'
import { createPortal } from 'react-dom'
import { IconX } from '@/components/icons'
import { useDialogA11y } from './useDialogA11y'

export function Modal({
  open, onClose, title, description, children, footer,
  role = 'dialog', closeOnEscape = true, closeOnBackdrop = true,
  showClose = true, initialFocusRef,
}: {
  open: boolean
  onClose: () => void
  title?: string
  description?: string
  children?: ReactNode
  footer?: ReactNode
  role?: 'dialog' | 'alertdialog'
  closeOnEscape?: boolean
  closeOnBackdrop?: boolean
  showClose?: boolean
  initialFocusRef?: RefObject<HTMLElement | null>
}) {
  const panelRef = useRef<HTMLDivElement>(null)
  const titleId = useId()
  const descriptionId = useId()
  useDialogA11y(open, onClose, panelRef, initialFocusRef, closeOnEscape)

  if (!open || typeof document === 'undefined') return null
  return createPortal(
    <div
      className="fixed inset-0 z-50 flex items-end justify-center bg-black/50 sm:items-center sm:p-4"
      onMouseDown={event => {
        if (closeOnBackdrop && event.target === event.currentTarget) onClose()
      }}
    >
      <div
        ref={panelRef}
        tabIndex={-1}
        role={role}
        aria-modal="true"
        aria-labelledby={titleId}
        aria-describedby={description ? descriptionId : undefined}
        className="max-h-[88vh] w-full max-w-lg overflow-y-auto rounded-t-lg border border-border bg-surface shadow-sm outline-none sm:rounded-lg"
      >
        <div className="sticky top-0 z-10 flex items-center justify-between gap-2 border-b border-border bg-surface px-4 py-3">
          <h2 id={titleId} className="min-w-0 truncate text-base font-semibold">{title || 'Dialog'}</h2>
          {showClose && (
            <button
              type="button"
              onClick={onClose}
              aria-label="Tutup dialog"
              className="btn-ghost touch-target h-11 w-11 shrink-0 !p-0"
            >
              <IconX size={16} />
            </button>
          )}
        </div>
        <div className="space-y-3 px-4 py-4">
          {description && <p id={descriptionId} className="text-sm text-muted">{description}</p>}
          {children}
        </div>
        {footer && (
          <div className="sticky bottom-0 z-10 flex flex-wrap justify-end gap-2 border-t border-border bg-surface px-4 py-3">
            {footer}
          </div>
        )}
      </div>
    </div>,
    document.body,
  )
}

/** Alert yang wajib diakui: Escape/backdrop tidak menutupnya secara tak sengaja.
 * Focus trap, inert background, dan return-focus tetap berasal dari Modal. */
export function AlertDialog({
  open, onAcknowledge, title, description, children, footer, initialFocusRef,
}: {
  open: boolean
  onAcknowledge: () => void
  title: string
  description?: string
  children?: ReactNode
  footer?: ReactNode
  initialFocusRef?: RefObject<HTMLElement | null>
}) {
  return (
    <Modal
      open={open}
      onClose={onAcknowledge}
      title={title}
      description={description}
      role="alertdialog"
      closeOnEscape={false}
      closeOnBackdrop={false}
      showClose={false}
      initialFocusRef={initialFocusRef}
      footer={footer}
    >
      {children}
    </Modal>
  )
}

export function ConfirmDialog({
  open, title = 'Yakin?', message, confirmLabel = 'Ya, lanjutkan', busy,
  danger, onConfirm, onClose,
}: {
  open: boolean
  title?: string
  message: string
  confirmLabel?: string
  busy?: boolean
  danger?: boolean
  onConfirm: () => void
  onClose: () => void
}) {
  return (
    <Modal
      open={open}
      onClose={onClose}
      title={title}
      description={message}
      footer={
        <>
          <button type="button" className="btn-ghost" onClick={onClose} disabled={busy}>Batal</button>
          <button
            type="button"
            className={danger ? 'btn-danger' : 'btn-primary'}
            onClick={onConfirm}
            disabled={busy}
          >
            {confirmLabel}
          </button>
        </>
      }
    />
  )
}
